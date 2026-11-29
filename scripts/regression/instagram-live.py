#!/usr/bin/env python3
"""Ordinary-user Instagram canary through public UniPost APIs. No provider tokens."""
import argparse
import io
import subprocess
import zipfile
from dataclasses import dataclass, replace
from datetime import date, datetime, timezone
import json
import os
from pathlib import Path
import re
import sys
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import Request, build_opener, HTTPRedirectHandler


class Failure(Exception):
    pass


def utc_now():
    return datetime.now(timezone.utc)


def redact(text, secrets=()):
    for secret in secrets:
        if secret:
            text = text.replace(secret, '[REDACTED]')
    text = re.sub(r'(?i)(access_token|refresh_token|client_secret|api_key)([=\s"\x27:]+)[^&\s"\x27}]+',
                  r'\1\2[REDACTED]', text)
    text = re.sub(r'(?i)Bearer\s+[^\s"\x27]+', 'Bearer [REDACTED]', text)
    # Never persist signed upload links or hosted authorization capabilities.
    return re.sub(r'https?://[^\s"\x27<>]+\?[^\s"\x27<>]+', '[URL QUERY REDACTED]', text)


@dataclass(frozen=True)
class Config:
    base: str
    key: str
    account: str
    username: str
    connection: str
    verified_at: str

    @classmethod
    def from_env(cls, env):
        required = ['UNIPOST_API_KEY', 'INSTAGRAM_ACCOUNT_ID', 'INSTAGRAM_USERNAME',
                    'INSTAGRAM_CONNECTION_TYPE', 'INSTAGRAM_NON_ROLE_VERIFIED_AT']
        for name in required:
            if not env.get(name, '').strip():
                raise Failure(f'{name} is required; mandatory live checks cannot skip')
        username = env['INSTAGRAM_USERNAME'].strip().lstrip('@').lower()
        if username in {'magicxiaobo416'}:
            raise Failure('Known Meta Instagram Tester cannot be the ordinary-user fixture')
        try:
            age = (utc_now().date() - date.fromisoformat(env['INSTAGRAM_NON_ROLE_VERIFIED_AT'])).days
        except ValueError:
            raise Failure('Invalid non-role verification date') from None
        if not 0 <= age <= 30:
            raise Failure('Non-role audit must be renewed every 30 days; future dates are invalid')
        if env['INSTAGRAM_CONNECTION_TYPE'] not in {'byo', 'managed'}:
            raise Failure('Expected connection type must be byo or managed')
        base = env.get('BASE_URL', 'https://api.unipost.dev').rstrip('/')
        if base != 'https://api.unipost.dev':
            raise Failure('This ordinary-user production canary requires https://api.unipost.dev')
        if not re.fullmatch(r'[A-Za-z0-9_-]+', env['INSTAGRAM_ACCOUNT_ID']):
            raise Failure('Invalid pinned account ID')
        return cls(base, env['UNIPOST_API_KEY'], env['INSTAGRAM_ACCOUNT_ID'], username,
                   env['INSTAGRAM_CONNECTION_TYPE'], env['INSTAGRAM_NON_ROLE_VERIFIED_AT'])


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None  # Never forward the UniPost credential to another host.


class API:
    def __init__(self, config):
        self.config = config
        self.opener = build_opener(NoRedirect)

    def __call__(self, method, path, body=None, headers=None):
        payload = None if body is None else json.dumps(body).encode()
        req = Request(self.config.base + path, data=payload, method=method, headers={
            'Authorization': 'Bearer ' + self.config.key,
            'Content-Type': 'application/json', 'User-Agent': 'UniPost-Regression/1.0',
            'Cache-Control': 'no-cache', **(headers or {})})
        try:
            with self.opener.open(req, timeout=30) as response:
                raw = response.read(1024 * 1024)
                result = json.loads(raw)
        except HTTPError as error:
            detail = error.read(16000).decode(errors='replace')
            raise Failure(redact(f'{method} {path} HTTP {error.code}: {detail}', [self.config.key, os.getenv('INSTAGRAM_OAUTH_SESSION_ID', '')])) from None
        except (URLError, TimeoutError, OSError, ValueError) as error:
            raise Failure(redact(f'{method} {path} request failed: {error}', [self.config.key, os.getenv('INSTAGRAM_OAUTH_SESSION_ID', '')])) from None
        if not isinstance(result, dict) or 'data' not in result or result.get('error'):
            raise Failure(f'{method} {path} returned no success data')
        return result['data']


def check_account(config, api):
    accounts = api('GET', '/v1/accounts')
    matches = [a for a in accounts if a.get('id') == config.account]
    if len(matches) != 1:
        raise Failure('Pinned ordinary account is missing or duplicated; no fallback selection')
    account = matches[0]
    if (account.get('id') != config.account or account.get('platform') != 'instagram'
            or account.get('status') != 'active' or account.get('connection_type') != config.connection
            or str(account.get('username') or account.get('account_name') or '').lstrip('@').lower() != config.username):
        raise Failure('Pinned ordinary account identity, active status or connection type mismatch')
    # This endpoint calls InstagramAdapter.FetchProfile on every request (no DB profile cache).
    profile = api('GET', f'/v1/accounts/{config.account}/instagram/profile')
    if (not profile.get('id') or profile.get('social_account_id') != config.account
            or profile.get('platform') != 'instagram'
            or str(profile.get('username', '')).lower() != config.username):
        raise Failure('Live Instagram profile identity mismatch')
    try:
        timestamp = datetime.fromisoformat(profile['fetched_at'].replace('Z', '+00:00'))
        age = (utc_now() - timestamp).total_seconds()
    except (KeyError, TypeError, ValueError):
        raise Failure('Live profile has no valid fetched_at') from None
    if not -60 <= age <= 120:
        raise Failure('Live Instagram profile response is stale')
    print(f'PASS live Instagram profile: @{config.username}, account={config.account}, connection={config.connection}', flush=True)
    return account


def claim_publish_attempt(config):
    # Workflow uploads this intent as an immutable daily artifact BEFORE invoking
    # publish. Its job concurrency lock and cross-run artifact lookup protect
    # reruns/cancellations/lost responses; the API's immediate enqueue is NOT idempotent.
    path = Path(os.getenv('INSTAGRAM_PUBLISH_INTENT', 'missing-publish-intent'))
    try:
        guard = json.loads(path.read_text())
    except (OSError, ValueError):
        raise Failure('Missing durable daily publishing intent; refusing to publish') from None
    if (guard.get('day') != utc_now().date().isoformat() or guard.get('account_id') != config.account
            or not os.getenv('GITHUB_RUN_ID') or guard.get('run_id') != os.getenv('GITHUB_RUN_ID')
            or guard.get('run_attempt') != os.getenv('GITHUB_RUN_ATTEMPT')
            or guard.get('sha') != os.getenv('GITHUB_SHA')):
        raise Failure('Publishing intent identity/day/run mismatch')
    try:
        with open(str(path) + '.consumed', 'x') as output:
            output.write(utc_now().isoformat())
    except FileExistsError:
        raise Failure('Publishing intent already consumed; no repeat after unknown outcomes') from None


def publish(config, api, image_url, deadline_seconds=600, sleep=time.sleep, claim=claim_publish_attempt):
    if urlsplit(image_url).scheme != 'https' or not urlsplit(image_url).netloc:
        raise Failure('Publishing requires a public HTTPS JPEG fixture URL')
    check_account(config, api)
    day = utc_now().date().isoformat()
    payload = {'platform_posts': [{'account_id': config.account,
                'caption': f'UniPost automated service check — {day}. Dedicated regression account.',
                'media_urls': [image_url]}]}
    claim(config)
    post = api('POST', '/v1/posts', payload)
    post_id = post.get('id')
    if not post_id or not re.fullmatch(r'[A-Za-z0-9_-]+', post_id):
        raise Failure('Publish enqueue returned no valid post ID')
    print(f'Queued canary post={post_id}; waiting for actual provider delivery', flush=True)
    deadline = time.monotonic() + deadline_seconds
    while True:
        post = api('GET', f'/v1/posts/{post_id}')
        results = post.get('results', [])
        if results and (len(results) != 1 or results[0].get('social_account_id') != config.account
                        or results[0].get('platform') != 'instagram'):
            raise Failure(f'post={post_id} has unexpected target results')
        result = results[0] if results else {}
        if post.get('status') in {'failed', 'partial', 'canceled', 'cancelled'} or result.get('status') == 'failed':
            raise Failure(f'post={post_id} delivery failed: {result.get("error_message") or result.get("error_code") or post.get("status")}')
        if post.get('status') == 'published':
            link = urlsplit(result.get('url') or '')
            if (result.get('status') != 'published' or not result.get('external_id')
                    or link.scheme != 'https' or link.hostname not in {'www.instagram.com', 'instagram.com'}
                    or not link.path.startswith(('/p/', '/reel/'))):
                raise Failure(f'post={post_id} published without provider ID and Instagram permalink')
            media = api('GET', f'/v1/accounts/{config.account}/instagram/media?limit=10')
            found = [item for item in media.get('media', []) if item.get('id') == result['external_id']]
            if found:
                permalink = urlsplit(found[0].get('permalink') or '')
                if (permalink.scheme != 'https' or permalink.hostname not in {'www.instagram.com', 'instagram.com'}
                        or not permalink.path.startswith(('/p/', '/reel/'))):
                    raise Failure(f'post={post_id} provider readback has no Instagram permalink')
                print(f'PASS provider delivery and readback: post={post_id}, external_id={result["external_id"]}, url={found[0]["permalink"]}', flush=True)
                return {'post_id': post_id, 'external_id': result['external_id'], 'url': found[0]['permalink']}
        if time.monotonic() >= deadline:
            raise Failure(f'post={post_id} delivery deadline exceeded; status={post.get("status")}; no automatic retry')
        sleep(10)


def oauth(config, api, profile_id, deadline_seconds=600, sleep=time.sleep):
    if not profile_id or not re.fullmatch(r'[A-Za-z0-9_-]+', profile_id):
        raise Failure('INSTAGRAM_PROFILE_ID is required for manual OAuth acceptance')
    session_id = os.getenv('INSTAGRAM_OAUTH_SESSION_ID', '')
    if not session_id:
        session = api('POST', '/v1/connect/sessions', {
            'platform': 'instagram', 'profile_id': profile_id,
            'external_user_id': 'ordinary-instagram-regression', 'allow_quickstart_creds': True})
        session_id = session.get('id', '')
        if session.get('platform') != 'instagram':
            raise Failure('Unexpected platform in created OAuth session')
        # The operator retrieves the hosted link privately via the existing
        # Railway read-only connection. Neither ID nor URL goes to public Actions.
        os.environ['INSTAGRAM_OAUTH_SESSION_ID'] = session_id
    if not re.fullmatch(r'[A-Za-z0-9_-]+', session_id):
        raise Failure('Invalid private hosted OAuth session ID')
    # Session IDs are hosted authorization capabilities. Never expose them in public logs/artifacts.
    print('Waiting for owner to finish private hosted Instagram authorization; creation alone is not a PASS.', flush=True)
    deadline = time.monotonic() + deadline_seconds
    while True:
        status = api('GET', f'/v1/connect/sessions/{session_id}')
        try:
            created = datetime.fromisoformat(status['created_at'].replace('Z', '+00:00'))
            age = (utc_now() - created).total_seconds()
        except (KeyError, TypeError, ValueError):
            raise Failure('OAuth must have a fresh valid created_at') from None
        if not -60 <= age <= 1800:
            raise Failure('OAuth session must be fresh (created within 30 minutes)')
        if status.get('status') == 'completed':
            completed_account = status.get('completed_social_account_id', '')
            if (not re.fullmatch(r'[A-Za-z0-9_-]+', completed_account)
                    or status.get('platform') != 'instagram' or status.get('allow_quickstart_creds') is not True):
                raise Failure('OAuth completed with wrong account/platform or without quickstart credentials')
            # BYO -> managed enrollment may allocate a new row. Pin the provider-verified
            # ordinary username and requested profile, not the obsolete BYO row ID.
            account = check_account(replace(config, account=completed_account, connection='managed'), api)
            if account.get('profile_id') != profile_id:
                raise Failure('OAuth completed in the wrong profile')
            print('PASS full managed OAuth', flush=True)
            return {'account_id': completed_account, 'connection_type': 'managed'}
        if status.get('status') not in {'pending', 'authorizing'}:
            raise Failure(f'OAuth status={status.get("status")}')
        if time.monotonic() >= deadline:
            raise Failure('OAuth incomplete at deadline; not accepted')
        sleep(5)


def github_api(path):
    result = subprocess.run(['gh', 'api', path], capture_output=True, timeout=45)
    if result.returncode:
        raise Failure('GitHub OAuth evidence lookup failed: ' + result.stderr.decode(errors='replace')[:1000])
    return result.stdout if path.endswith('/zip') else json.loads(result.stdout)


def fetch_oauth_receipt(fetch, repository, current_branch, bootstrap_sha=""):
    repo = fetch(f'repos/{repository}')
    workflow = fetch(f'repos/{repository}/actions/workflows/regression-monitor.yml')
    artifacts = fetch(f'repos/{repository}/actions/artifacts?name=instagram-ordinary-oauth-verified&per_page=100')
    for artifact in sorted(artifacts.get('artifacts', []), key=lambda a: a.get('created_at', ''), reverse=True):
        if artifact.get('expired') or artifact.get('name') != 'instagram-ordinary-oauth-verified':
            continue
        run_id = artifact.get('workflow_run', {}).get('id')
        if not isinstance(run_id, int):
            continue
        run = fetch(f'repos/{repository}/actions/runs/{run_id}')
        if (run.get('workflow_id') != workflow.get('id')
                or run.get('path') != '.github/workflows/regression-monitor.yml'
                or run.get('event') != 'workflow_dispatch'
                or run.get('head_repository', {}).get('id') != repo.get('id')
                or (run.get('head_branch') not in {'main', current_branch}
                    and (not bootstrap_sha or run.get('head_sha') != bootstrap_sha))
                or run.get('status') != 'completed' or run.get('conclusion') != 'success'):
            continue
        jobs = fetch(f'repos/{repository}/actions/runs/{run_id}/jobs?per_page=100')
        if not any(j.get('name') == 'Instagram ordinary-user live acceptance'
                   and j.get('conclusion') == 'success' and j.get('status') == 'completed'
                   for j in jobs.get('jobs', [])):
            continue
        archive = fetch(f"repos/{repository}/actions/artifacts/{artifact['id']}/zip")
        with zipfile.ZipFile(io.BytesIO(archive)) as zipped:
            info = zipped.getinfo('instagram-live.json')
            if info.file_size > 65536:
                raise Failure('OAuth receipt exceeds expected size')
            report = json.loads(zipped.read(info))
        if not isinstance(report, dict) or not run.get('head_sha') or report.get('sha') != run['head_sha']:
            raise Failure('OAuth receipt commit does not match its trusted successful run')
        return report
    raise Failure('No trusted successful ordinary-user managed OAuth receipt; complete manual OAuth acceptance')


def check_oauth_evidence(report, config, profile_id):
    if (not isinstance(report, dict) or report.get('mode') != 'oauth' or report.get('status') != 'passed'
            or report.get('connection_type') != 'managed' or report.get('username') != config.username
            or report.get('profile_id') != profile_id or not profile_id or not report.get('account_id')):
        raise Failure('Missing matching successful ordinary-user managed OAuth acceptance')
    try:
        completed = datetime.fromisoformat(report['finished_at'].replace('Z', '+00:00'))
        age = (utc_now() - completed).total_seconds()
    except (KeyError, TypeError, ValueError):
        raise Failure('Invalid OAuth acceptance evidence timestamp') from None
    if not -60 <= age <= 7 * 86400:
        raise Failure('Ordinary-user managed OAuth acceptance must be renewed within seven days')
    print('PASS recent full ordinary-user managed OAuth evidence', flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('mode', choices=['read', 'publish', 'oauth', 'oauth-evidence'])
    args = parser.parse_args()
    report = {'mode': args.mode, 'started_at': utc_now().isoformat(), 'status': 'failed',
              'sha': os.getenv('GITHUB_SHA', ''), 'run_url': os.getenv('GITHUB_SERVER_URL', 'https://github.com') + '/' +
              os.getenv('GITHUB_REPOSITORY', '') + '/actions/runs/' + os.getenv('GITHUB_RUN_ID', '')}
    try:
        config = Config.from_env(os.environ)
        report.update(account_id=config.account, username=config.username, connection_type=config.connection)
        api = API(config)
        if args.mode == 'read':
            check_account(config, api)
        elif args.mode == 'publish':
            report.update(publish(config, api, os.getenv('INSTAGRAM_CANARY_IMAGE_URL', '')))
        elif args.mode == 'oauth':
            report.update(oauth(config, api, os.getenv('INSTAGRAM_PROFILE_ID', '')))
            report['profile_id'] = os.getenv('INSTAGRAM_PROFILE_ID', '')
        else:
            receipt = fetch_oauth_receipt(github_api, os.getenv('GITHUB_REPOSITORY', ''), os.getenv('GITHUB_REF_NAME', 'main'),
                                         bootstrap_sha=os.getenv('INSTAGRAM_OAUTH_BOOTSTRAP_SHA', ''))
            check_oauth_evidence(receipt, config, os.getenv('INSTAGRAM_PROFILE_ID', ''))
        report['status'] = 'passed'
    except (Failure, ValueError, TypeError, KeyError, zipfile.BadZipFile, subprocess.TimeoutExpired) as error:
        report['error'] = redact(str(error), [os.getenv('UNIPOST_API_KEY', ''), os.getenv('INSTAGRAM_OAUTH_SESSION_ID', '')])
        print('FAIL ' + report['error'], file=sys.stderr, flush=True)
    report['finished_at'] = utc_now().isoformat()
    output_dir = Path(os.getenv('LOG_DIR', 'artifacts/regression'))
    output_dir.mkdir(parents=True, exist_ok=True)
    (output_dir / ('instagram-oauth-evidence.json' if args.mode == 'oauth-evidence' else 'instagram-live.json')).write_text(json.dumps(report, indent=2) + '\n')
    summary = os.getenv('GITHUB_STEP_SUMMARY')
    if summary:
        with open(summary, 'a') as output:
            output.write('\n### Instagram ordinary-user result\n```json\n' + json.dumps(report, indent=2) + '\n```\n')
    return 0 if report['status'] == 'passed' else 1


if __name__ == '__main__':
    sys.exit(main())

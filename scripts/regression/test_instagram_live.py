import importlib.util
import sys
import os
import io
from contextlib import redirect_stdout
import threading
import tempfile
import json
import zipfile
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.error import HTTPError
from unittest.mock import patch
import unittest
from datetime import date
from pathlib import Path

spec = importlib.util.spec_from_file_location('instagram_live', Path(__file__).with_name('instagram-live.py'))
ig = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = ig
spec.loader.exec_module(ig)

ENV = dict(UNIPOST_API_KEY='secret-key', BASE_URL='https://api.unipost.dev',
           INSTAGRAM_ACCOUNT_ID='ordinary', INSTAGRAM_USERNAME='magicprogram1234',
           INSTAGRAM_CONNECTION_TYPE='byo', INSTAGRAM_NON_ROLE_VERIFIED_AT=date.today().isoformat())


class FakeAPI:
    def __init__(self):
        self.calls = []
        self.profile_error = None
        self.account = dict(id='ordinary', platform='instagram', username='magicprogram1234',
                            status='active', connection_type='byo', profile_id='profile')
        self.post = dict(id='post', status='published', results=[dict(social_account_id='ordinary',
                        platform='instagram', status='published', external_id='ig-post',
                        url='https://www.instagram.com/p/abc/')])
        self.session = dict(id='session', platform='instagram', status='completed',
                            completed_social_account_id='ordinary', allow_quickstart_creds=True,
                            created_at=ig.utc_now().isoformat(), completed_at=ig.utc_now().isoformat())

    def __call__(self, method, path, body=None, headers=None):
        self.calls.append((method, path, body, headers))
        if path == '/v1/accounts':
            return [self.account.copy()]
        if path == '/v1/accounts/ordinary/health':
            return {'status': 'ok'}
        if path == '/v1/accounts/ordinary/instagram/profile':
            if self.profile_error:
                raise ig.Failure(self.profile_error)
            return dict(social_account_id='ordinary', platform='instagram', id='ig-user',
                        username='magicprogram1234', fetched_at=ig.utc_now().isoformat())
        if path == '/v1/accounts/ordinary/instagram/media?limit=10':
            return {'media': [{'id': 'ig-post', 'permalink': 'https://www.instagram.com/p/abc/'}]}
        if path == '/v1/posts' and method == 'POST':
            return {'id': 'post', 'status': 'processing'}
        if path == '/v1/posts/post':
            return self.post
        if path == '/v1/connect/sessions' and method == 'POST':
            return dict(id='session', url='https://app.unipost.dev/connect/session', platform='instagram')
        if path == '/v1/connect/sessions/session':
            return self.session
        raise AssertionError((method, path))


class RegressionTests(unittest.TestCase):
    def setUp(self):
        self.env_patch = patch.dict(os.environ, {'INSTAGRAM_OAUTH_SESSION_ID': 'session'})
        self.env_patch.start()
        self.addCleanup(self.env_patch.stop)
        self.config = ig.Config.from_env(ENV)
        self.api = FakeAPI()

    def test_missing_fixture_and_role_attestation_fail_closed(self):
        for key in ENV:
            if key == 'BASE_URL':
                continue
            with self.subTest(key=key), self.assertRaises(ig.Failure):
                ig.Config.from_env({k: v for k, v in ENV.items() if k != key})

    def test_stale_or_future_role_attestation_is_failure(self):
        for value in ['2020-01-01', '2999-01-01', 'not-a-date']:
            with self.subTest(value=value), self.assertRaises(ig.Failure):
                ig.Config.from_env({**ENV, 'INSTAGRAM_NON_ROLE_VERIFIED_AT': value})

    def test_known_meta_testers_are_rejected(self):
        for name in ['magicxiaobo416', '@MagicXiaobo416']:
            with self.subTest(name=name), self.assertRaises(ig.Failure):
                ig.Config.from_env({**ENV, 'INSTAGRAM_USERNAME': name})

    def test_removed_tester_can_be_pinned_after_fresh_role_audit(self):
        config = ig.Config.from_env({**ENV, 'INSTAGRAM_USERNAME': 'jackma9217'})
        self.assertEqual(config.username, 'jackma9217')

    def test_live_profile_is_called_even_if_local_health_ok(self):
        self.api.profile_error = 'IGApiException code 100 Unsupported request - method type: get'
        with self.assertRaisesRegex(ig.Failure, 'code 100'):
            ig.check_account(self.config, self.api)
        self.assertIn('/v1/accounts/ordinary/instagram/profile', [x[1] for x in self.api.calls])

    def test_wrong_or_unhealthy_account_cannot_pass(self):
        for field, value in [('id', 'other'), ('username', 'jackma9217'), ('platform', 'threads'),
                             ('status', 'disconnected'), ('connection_type', 'managed')]:
            self.api.account = {**FakeAPI().account, field: value}
            with self.subTest(field=field), self.assertRaises(ig.Failure):
                ig.check_account(self.config, self.api)

    def test_profile_identity_and_freshness_are_required(self):
        for override in [{'id': ''}, {'username': 'someone_else'}, {'fetched_at': '2000-01-01T00:00:00Z'},
                         {'social_account_id': 'other'}]:
            def api(method, path, body=None, headers=None):
                result = self.api(method, path, body, headers)
                return {**result, **override} if path.endswith('/instagram/profile') else result
            with self.subTest(override=override), self.assertRaises(ig.Failure):
                ig.check_account(self.config, api)

    def publish(self):
        return ig.publish(self.config, self.api, 'https://example.com/canary.jpg',
                          deadline_seconds=0, sleep=lambda _: None, claim=lambda _: None)

    def test_publish_waits_for_provider_id_and_permalink(self):
        result = self.publish()
        self.assertEqual(result['external_id'], 'ig-post')
        self.assertIn('/v1/posts/post', [x[1] for x in self.api.calls])
        self.assertIn('/v1/accounts/ordinary/instagram/media?limit=10', [x[1] for x in self.api.calls])

    def test_enqueue_success_does_not_mask_failure(self):
        self.api.post['status'] = 'failed'
        self.api.post['results'][0].update(status='failed', error_message='IGApiException code 100')
        with self.assertRaisesRegex(ig.Failure, 'code 100'):
            self.publish()

    def test_processing_times_out_and_missing_evidence_fails(self):
        for status, field in [('processing', None), ('published', 'external_id'), ('published', 'url')]:
            self.api.post = FakeAPI().post
            self.api.post['status'] = status
            self.api.post['results'][0]['status'] = status
            if field:
                self.api.post['results'][0].pop(field)
            with self.subTest(status=status, field=field), self.assertRaises(ig.Failure):
                self.publish()

    def test_wrong_or_multiple_result_is_failure(self):
        for results in [[], [{**self.api.post['results'][0], 'social_account_id': 'other'}],
                        self.api.post['results'] * 2]:
            self.api.post['results'] = results
            with self.subTest(results=results), self.assertRaises(ig.Failure):
                self.publish()

    def test_durable_daily_guard_blocks_duplicate_after_success_or_unknown_outcome(self):
        for unknown in [False, True]:
            with self.subTest(unknown=unknown), tempfile.TemporaryDirectory() as directory:
                path = Path(directory) / 'intent.json'
                path.write_text(json.dumps(dict(day=ig.utc_now().date().isoformat(), account_id='ordinary',
                                                run_id='run', run_attempt='1', sha='commit')))
                api = FakeAPI()
                def send(method, route, body=None, headers=None):
                    result = api(method, route, body, headers)
                    if unknown and method == 'POST':
                        raise ig.Failure('Network response lost after enqueue')
                    return result
                with patch.dict(os.environ, dict(INSTAGRAM_PUBLISH_INTENT=str(path), GITHUB_RUN_ID='run',
                                                GITHUB_RUN_ATTEMPT='1', GITHUB_SHA='commit')):
                    if unknown:
                        with self.assertRaisesRegex(ig.Failure, 'lost'):
                            ig.publish(self.config, send, 'https://example.com/canary.jpg', deadline_seconds=0)
                    else:
                        ig.publish(self.config, send, 'https://example.com/canary.jpg', deadline_seconds=0)
                    with self.assertRaisesRegex(ig.Failure, 'already consumed'):
                        ig.publish(self.config, send, 'https://example.com/canary.jpg', deadline_seconds=0)
                self.assertEqual(len([c for c in api.calls if c[0] == 'POST']), 1)

    def test_publish_without_durable_intent_fails_before_enqueue(self):
        with patch.dict(os.environ, {'INSTAGRAM_PUBLISH_INTENT': '/nonexistent/canary-intent'}):
            with self.assertRaisesRegex(ig.Failure, 'intent'):
                ig.publish(self.config, self.api, 'https://example.com/canary.jpg')
        self.assertFalse(any(c[0] == 'POST' for c in self.api.calls))

    def test_oauth_pending_expired_or_wrong_account_cannot_pass(self):
        for override in [{'status': 'pending'}, {'status': 'expired'},
                         {'completed_social_account_id': 'other'}, {'allow_quickstart_creds': False}]:
            self.api.session = {**FakeAPI().session, **override}
            with self.subTest(override=override), self.assertRaises(ig.Failure):
                ig.oauth(self.config, self.api, 'profile', deadline_seconds=0, sleep=lambda _: None)

    def test_oauth_requires_managed_connection_and_live_profile(self):
        with self.assertRaises(ig.Failure):
            ig.oauth(self.config, self.api, 'profile', deadline_seconds=0, sleep=lambda _: None)
        self.api.account['connection_type'] = 'managed'
        ig.oauth(self.config, self.api, 'profile', deadline_seconds=0, sleep=lambda _: None)
        self.api.profile_error = 'Meta rejected new token'
        with self.assertRaisesRegex(ig.Failure, 'new token'):
            ig.oauth(self.config, self.api, 'profile', deadline_seconds=0, sleep=lambda _: None)

    def test_missing_provider_readback_cannot_pass(self):
        def api(method, path, body=None, headers=None):
            if '/instagram/media?' in path:
                return {'media': []}
            return self.api(method, path, body, headers)
        with self.assertRaisesRegex(ig.Failure, 'deadline'):
            ig.publish(self.config, api, 'https://example.com/canary.jpg', deadline_seconds=0, claim=lambda _: None)

    def test_oauth_can_create_private_session_without_logging_its_capability(self):
        self.api.account['connection_type'] = 'managed'
        output = io.StringIO()
        with patch.dict(os.environ, {'INSTAGRAM_OAUTH_SESSION_ID': ''}), redirect_stdout(output):
            ig.oauth(self.config, self.api, 'profile', deadline_seconds=0)
        created = [c for c in self.api.calls if c[0] == 'POST' and c[1] == '/v1/connect/sessions']
        self.assertEqual(len(created), 1)
        self.assertEqual(created[0][2], dict(platform='instagram', profile_id='profile',
                         external_user_id='ordinary-instagram-regression', allow_quickstart_creds=True))
        self.assertNotIn('https://app.unipost.dev/connect/', output.getvalue())
        self.assertNotIn('session=session', output.getvalue())

    def test_oauth_accepts_new_managed_row_only_after_live_identity_verification(self):
        self.api.session['completed_social_account_id'] = 'new-managed-id'
        def api(method, path, body=None, headers=None):
            if path == '/v1/accounts':
                return [{**self.api.account, 'id': 'new-managed-id', 'connection_type': 'managed'}]
            if path == '/v1/accounts/new-managed-id/instagram/profile':
                return dict(social_account_id='new-managed-id', platform='instagram', id='provider-id',
                            username='magicprogram1234', fetched_at=ig.utc_now().isoformat())
            return self.api(method, path, body, headers)
        result = ig.oauth(self.config, api, 'profile', deadline_seconds=0)
        self.assertEqual(result, {'account_id': 'new-managed-id', 'connection_type': 'managed'})
        self.assertEqual(self.config.account, 'ordinary')  # recurring fixture is never silently changed

    def test_old_oauth_completion_cannot_be_reused(self):
        self.api.account['connection_type'] = 'managed'
        self.api.session['created_at'] = '2020-01-01T00:00:00Z'
        with self.assertRaisesRegex(ig.Failure, 'fresh'):
            ig.oauth(self.config, self.api, 'profile', deadline_seconds=0)

    def test_http_transport_rejects_upstream_error_and_redacts_secrets(self):
        api = ig.API(self.config)
        error = HTTPError('https://api.unipost.dev/test', 502, 'Bad Gateway', {},
                          io.BytesIO(b'{"error":{"message":"Meta code 100 access_token=secret-token secret-key"}}'))
        with patch.object(api.opener, 'open', side_effect=error):
            with self.assertRaisesRegex(ig.Failure, 'HTTP 502') as caught:
                api('GET', '/test')
        self.assertNotIn('secret-token', str(caught.exception))
        self.assertNotIn('secret-key', str(caught.exception))

    def test_http_transport_uses_public_api_and_does_not_follow_redirect(self):
        observations = []
        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                observations.append((self.path, self.headers.get('Authorization'), self.headers.get('User-Agent')))
                if self.path == '/redirect':
                    self.send_response(302)
                    self.send_header('Location', '/stolen')
                    self.end_headers()
                else:
                    self.send_response(200)
                    self.end_headers()
                    self.wfile.write(b'{"data":{"id":"real-response"}}')
            def log_message(self, *args):
                pass
        server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            api = ig.API(ig.replace(self.config, base=f'http://127.0.0.1:{server.server_port}'))
            self.assertEqual(api('GET', '/ok'), {'id': 'real-response'})
            with self.assertRaisesRegex(ig.Failure, '302'):
                api('GET', '/redirect')
            self.assertEqual(observations, [('/ok', 'Bearer secret-key', 'UniPost-Regression/1.0'),
                                            ('/redirect', 'Bearer secret-key', 'UniPost-Regression/1.0')])
        finally:
            server.shutdown()
            server.server_close()
            thread.join()

    def test_oauth_freshness_gate_requires_real_recent_managed_acceptance(self):
        receipt = dict(mode='oauth', status='passed', connection_type='managed', username='magicprogram1234',
                       profile_id='profile', account_id='new-managed', finished_at=ig.utc_now().isoformat())
        ig.check_oauth_evidence(receipt, self.config, 'profile')
        for override in [dict(mode='read'), dict(status='failed'), dict(username='jackma9217'),
                         dict(profile_id='other'), dict(connection_type='byo'),
                         dict(finished_at='2020-01-01T00:00:00Z')]:
            with self.subTest(override=override), self.assertRaises(ig.Failure):
                ig.check_oauth_evidence({**receipt, **override}, self.config, 'profile')

    def test_oauth_receipt_rejects_fork_wrong_workflow_event_ref_or_failed_job(self):
        artifact = dict(id=10, name='instagram-ordinary-oauth-verified', expired=False,
                        created_at='2026-11-29', workflow_run={'id': 20})
        run = dict(workflow_id=3, path='.github/workflows/regression-monitor.yml', event='workflow_dispatch',
                   head_repository={'id': 2}, head_branch='main', status='completed', conclusion='success', head_sha='abc')
        output = io.BytesIO()
        with zipfile.ZipFile(output, 'w') as archive:
            archive.writestr('instagram-live.json', json.dumps({'sha': 'abc'}))
        def make_fetch(current):
            def fetch(path):
                if path.endswith('/zip'):
                    return output.getvalue()
                if path.endswith('/jobs?per_page=100'):
                    return {'jobs': [dict(name='Instagram ordinary-user live acceptance', status='completed', conclusion='success')]}
                if path.endswith('/runs/20'):
                    return current
                if '/artifacts?' in path:
                    return {'artifacts': [artifact]}
                if path.endswith('regression-monitor.yml'):
                    return {'id': 3}
                return {'id': 2}
            return fetch
        self.assertEqual(ig.fetch_oauth_receipt(make_fetch(run), 'owner/repo', 'owned'), {'sha': 'abc'})
        self.assertEqual(ig.fetch_oauth_receipt(make_fetch({**run, 'head_branch': 'reviewed-bootstrap'}),
                         'owner/repo', 'main', bootstrap_sha='abc'), {'sha': 'abc'})
        with self.assertRaisesRegex(ig.Failure, 'trusted'):
            ig.fetch_oauth_receipt(make_fetch({**run, 'event': 'pull_request'}),
                                  'owner/repo', 'main', bootstrap_sha='abc')
        for override in [dict(event='pull_request'), dict(head_repository={'id': 99}),
                         dict(workflow_id=99), dict(head_branch='attacker'), dict(conclusion='failure'),
                         dict(path='.github/workflows/evil.yml')]:
            with self.subTest(override=override), self.assertRaisesRegex(ig.Failure, 'trusted'):
                ig.fetch_oauth_receipt(make_fetch({**run, **override}), 'owner/repo', 'owned')
        with self.assertRaisesRegex(ig.Failure, 'commit'):
            ig.fetch_oauth_receipt(make_fetch({**run, 'head_sha': 'different'}), 'owner/repo', 'owned')

    def test_secret_redaction(self):
        raw = 'secret-key https://x.test/p?access_token=token-secret&x=1 Authorization: Bearer bearer-secret'
        cleaned = ig.redact(raw, ['secret-key'])
        for value in ['secret-key', 'token-secret', 'bearer-secret']:
            self.assertNotIn(value, cleaned)


if __name__ == '__main__':
    unittest.main()

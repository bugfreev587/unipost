# Regression Monitoring

This repo now includes a scheduled regression monitor for the public UniPost API and the released UniPost SDK packages.

## What runs

The GitHub Actions workflow at `/Users/xiaoboyu/unipost/.github/workflows/regression-monitor.yml` runs every hour and on manual dispatch.

It executes six suites:

- `smoke`: `/Users/xiaoboyu/unipost/scripts/smoke-test.sh`
- `sdk-js`: published-package regression via `/Users/xiaoboyu/unipost/scripts/sdk-published-regression/run-suite.sh`
- `sdk-python`: published-package regression via `/Users/xiaoboyu/unipost/scripts/sdk-published-regression/run-suite.sh`
- `sdk-go`: published-package regression via `/Users/xiaoboyu/unipost/scripts/sdk-published-regression/run-suite.sh`
- `sdk-java`: published-package regression via `/Users/xiaoboyu/unipost/scripts/sdk-published-regression/run-suite.sh`
- `ai-provider`: TokenGate provider regression via `/Users/xiaoboyu/unipost/scripts/ai-provider-monitor.sh`

The source-SDK validation flow is separate and lives under `/Users/xiaoboyu/unipost/scripts/sdk-source-validation/run-suite.sh`. That flow validates unreleased SDK source from `/Users/xiaoboyu/unipost-dev` and should be used before tagging new SDK releases.

Each regression suite is wrapped by `/Users/xiaoboyu/unipost/scripts/regression/run-suite.sh`, which standardizes env vars and writes a dedicated log file into `artifacts/regression/`.

If any suite fails, the workflow sends a webhook alert through `/Users/xiaoboyu/unipost/scripts/regression/send-alert.sh`.

## Required GitHub configuration

Add these repository secrets:

- `UNIPOST_REGRESSION_API_KEY`
  - Required.
  - Use a real API key for a stable workspace dedicated to regression testing.
- `REGRESSION_TEST_ACCOUNT_ID`
  - Optional but strongly recommended.
  - Enables account-specific flows inside the smoke test and SDK suites.
- `REGRESSION_ALERT_WEBHOOK_URL`
  - Optional but strongly recommended.
  - Supports Slack incoming webhooks and Discord webhooks.
- `TOKENGATE_REGRESSION_API_KEY`
  - Required for the `ai-provider` suite.
  - Use a dedicated TokenGate key for synthetic monitoring.

Add these repository variables:

- `UNIPOST_API_BASE_URL`
  - Optional.
  - Defaults to `https://api.unipost.dev` when unset.
- `TOKENGATE_REGRESSION_BASE_URL`
  - Optional.
  - Defaults to `https://gateway.mytokengate.com/v1` when unset.
- `TOKENGATE_REGRESSION_EXPECTED_MODELS`
  - Optional but recommended.
  - Comma-separated model IDs that must be present in TokenGate `/models`.
- `TOKENGATE_REGRESSION_CHAT_MODEL`
  - Required when `AI_PROVIDER_MONITOR_CHAT` is unset or true.
  - The model used for the synthetic `/chat/completions` call.
- `AI_PROVIDER_MONITOR_CHAT`
  - Optional.
  - Defaults to `true`; set to `false` to check only TokenGate `/models`.

## Recommended test workspace setup

Use a dedicated workspace with:

- at least one healthy connected social account
- a stable API key that is not reused for customer traffic
- safe test media and draft content
- a known `social_account_id` stored in `REGRESSION_TEST_ACCOUNT_ID`

This keeps the hourly checks deterministic and makes failures easier to diagnose.

## Coverage and current limits

The hourly monitor currently verifies:

- public REST API smoke coverage
- released JavaScript, Python, Go, and Java SDK compatibility against the live API
- whether the packages customers actually install still work against production
- TokenGate API availability through `/models`
- TokenGate chat-completions availability when `TOKENGATE_REGRESSION_CHAT_MODEL` is configured

The AI provider monitor intentionally calls TokenGate directly instead of the super-admin UniPost AI provider endpoints. The UniPost admin provider test routes require a Clerk super-admin session, while the public regression monitor is designed to run from GitHub Actions with scoped synthetic secrets.

It does not yet synthetically verify:

- outbound webhook delivery to a real public receiver
- the dashboard `/admin/ai-keys` UI
- the super-admin `/v1/admin/ai-providers/{provider}/test` route
- that `/v1/ai/post-assist` is currently routed to TokenGate instead of falling back to OpenAI or deterministic stub output

Those remaining gaps are intentional for now. Webhook delivery validation needs a stable externally reachable endpoint. UniPost-routed AI validation needs either a safe service credential for super-admin API access or a dedicated backend health endpoint that does not expose provider secrets.


## Ordinary-user Instagram acceptance (November 2026)

The `instagram` job in `regression-monitor.yml` is mandatory and independent of the
API/SDK jobs. It calls the public production API with the existing regression key.
It never selects a replacement account when its pinned account is missing or broken.

- Hourly schedule: list accounts, require the pinned active identity and connection
  type, then call `/v1/accounts/{id}/instagram/profile`. This endpoint fetches Meta
  live; it does not accept cached account health as proof of provider access.
  Also require a successful ordinary-user **managed OAuth** receipt from the last
  seven days. An existing readable BYO token alone cannot make onboarding green.
  A missing/stale receipt fails and alerts; the owner must complete fresh OAuth.
  Receipts are uploaded only after the manual OAuth run succeeds, and are checked
  against the ordinary username, profile, managed connection and completion time.
- Daily at 16:30 UTC: also create one public image post using the repository-owned
  immutable JPEG fixture URL. Poll the post for up to ten minutes, require exactly
  one Instagram result in `published` state with an external ID and permalink,
  then read it back through the live Instagram media list. Enqueue success is not
  acceptance. Immediate UniPost posts are **not idempotent**. Before enqueue, the
  workflow checks for any same-day/account intent artifact and uploads a durable
  intent under a job-wide concurrency lock. A rerun after any attempt (including
  timeout, cancellation or lost response) fails closed without another POST.
  The local intent is also exclusively consumed before sending. Do not delete
  the daily artifact to force a retry. Investigate the original post instead.
  `INSTAGRAM_REGRESSION_IMAGE_URL` points to a fixed immutable JPEG fixture commit.
- Manual `instagram_mode=oauth`: validate a **fresh hosted quickstart session**
  completed by the ordinary account owner, then require a managed connection and
  successful live profile read. Pending/expired sessions fail. The session must
  be created within 30 minutes. This is interactive acceptance, not an automated
  login or a claim that creating a URL tests Meta's token exchange.

### Fixture and role audit

Repository variables:

| Variable | Initial value |
| --- | --- |
| `INSTAGRAM_REGRESSION_ACCOUNT_ID` | `ffd47098-db90-4ea0-9cfd-c807f8780c90` |
| `INSTAGRAM_REGRESSION_USERNAME` | `magicprogram1234` |
| `INSTAGRAM_REGRESSION_CONNECTION_TYPE` | `byo` |
| `INSTAGRAM_REGRESSION_PROFILE_ID` | `51d5697d-ff17-4e46-be30-b8704609977b` |
| `INSTAGRAM_NON_ROLE_VERIFIED_AT` | `2026-11-29` |
| `INSTAGRAM_REGRESSION_IMAGE_URL` | Public raw JPEG URL pinned to its initial fixture commit |

The owner authorized this dedicated account for public test posts. On November 29,
the Meta App Roles UI listed administrator Xiaobo YU and Instagram Testers
`jackma9217` and `magicxiaobo416`; it did not list `magicprogram1234`. Audit the
owner's admin/developer/tester associations in the parent Meta app and business
portfolio every 30 days and after any role change. The runner cannot query Meta's
role membership with a customer token; the dated audit is an administrator
attestation, not automatic proof of eligibility. It rejects known tester handles
and expired or future audit dates.

The existing fixture is BYO in the database. Its read/publish results must be
labelled BYO and do **not** certify managed quickstart onboarding. After a real
quickstart reconnect, review the returned account ID and update the pinned ID,
profile and connection type if necessary. Never repoint this fixture to a customer
account or add it as an app tester to make the monitor green.

### Interactive OAuth procedure

1. An active BYO account cannot be converted in place by Connect. The account
   owner must first disconnect the dedicated BYO fixture when ready to switch.
   Do not perform this on a customer account. Create a hosted Connect session privately using the normal API and the fixture
   profile, with `platform=instagram`, `allow_quickstart_creds=true` and a dedicated
   external user identifier. This uses the same customer authorization flow.
2. Save its ID with `gh secret set INSTAGRAM_REGRESSION_OAUTH_SESSION_ID` using
   stdin. Do not put the hosted URL or session ID in a public Actions input,
   issue, log, artifact or summary. Give the hosted link privately to the owner.
3. Dispatch Regression Monitor with `instagram_mode=oauth` and complete the
   Instagram login/consent as the ordinary user while the job polls the session.
4. Require successful callback, the same live provider-verified ordinary username
   and requested profile, `managed` connection and
   a live profile response. Remove the temporary secret after acceptance. Update
   `INSTAGRAM_REGRESSION_CONNECTION_TYPE` and pinned account ID after a permanent
   managed reconnect; Connect may allocate a new account row. OAuth acceptance
   verifies that returned row without silently switching the recurring fixture.

A missing credential, fixture, expired role audit, malformed response, plan gate,
Meta error, missing readback, timeout or skipped prerequisite must be a failure.
No provider token, app secret or database credential is used by this canary.

### Alerts and evidence

The job sends the existing regression webhook alert immediately on failure,
without waiting for SDK jobs. Missing alert configuration also fails. Its artifact
`regression-instagram-live` contains a sanitized JSON report and console log with
commit SHA, mode, fixture, timestamps and post ID/provider evidence when available.
Failed/unknown posts are retained for investigation and never automatically retried.
Successful test posts remain public on the owner-approved dedicated account;
UniPost soft deletion would not remove a post from Instagram.

GitHub cron only uses the default branch. A branch dispatch proves behavior, but
scheduled rollout is not active until this workflow reaches `main` through the
required staging/production gates. An independent Codex heartbeat should check
workflow `state`, latest run time and result, including Dashboard Regression,
so disabled or stalled schedules cannot stay silently green. The heartbeat needs
the Codex host online; a separately hosted dead-man monitor is needed for a
24/7 guarantee independent of both GitHub and the desktop host.

The continuing Meta incident may make live acceptance red even when behavioral
tests pass. Report that as a service failure and block promotion; never suppress
it or substitute a privileged tester.

Dashboard Regression uses Ubuntu 24.04 explicitly: Playwright Chromium installation fails on the Ubuntu 26.04 image currently selected by ubuntu-latest.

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
  Live read/publish checks do not require a recent interactive OAuth receipt:
  an expired human acceptance record is not a provider outage. Provider errors,
  wrong identity, inactive connections and stale role audits still fail and alert.
- Manual `oauth`: verify a fresh hosted connection through its completed callback
  and live ordinary-user identity. This is a separate onboarding acceptance test;
  hourly profile reads and daily publishing do not prove new onboarding works.
- Manual `oauth-evidence`: explicitly verify a successful trusted managed OAuth
  receipt from the last seven days. Missing, expired or untrusted receipts fail
  this mode only. The owner must run `oauth` and complete consent to renew it.
  Routine dashboard reconnects do not automatically create GitHub test receipts.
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
| `INSTAGRAM_REGRESSION_ACCOUNT_ID` | `b86cd1c1-5eac-4f7e-b6da-6313d45e92bb` (verified managed callback) |
| `INSTAGRAM_REGRESSION_USERNAME` | `jackma9217` |
| `INSTAGRAM_REGRESSION_CONNECTION_TYPE` | `managed` |
| `INSTAGRAM_REGRESSION_PROFILE_ID` | `51d5697d-ff17-4e46-be30-b8704609977b` |
| `INSTAGRAM_NON_ROLE_VERIFIED_AT` | `2026-11-29` |
| `INSTAGRAM_REGRESSION_IMAGE_URL` | Public raw JPEG URL pinned to its initial fixture commit |

The owner authorized `jackma9217` as the dedicated ordinary
regression account. On November 29 the owner completed the Meta administrator
password challenge and removed its Instagram Tester role. The agent verified the
App Roles list no longer contained it; `magicxiaobo416` remains a tester and is
rejected by the runner. The previous fixture was `magicprogram1234` (BYO).

Audit the owner's admin/developer/tester associations in the parent Meta app and
business portfolio every 30 days and after any role change. The runner cannot query
Meta role membership with a customer token; the dated audit is an administrator
attestation, not automatic proof of eligibility. It rejects known tester handles
and expired or future audit dates. Do not re-add the regression account as a tester.

On November 29 a real managed callback verified `jackma9217` in the dedicated
regression profile and assigned the pinned ID above. Enrollment uses a zero UUID
sentinel until such a callback is verified. Reads/publication fail
closed during enrollment. The OAuth mode validates the callback's actual managed
row by live provider username and requested profile; the operator then explicitly
updates the recurring ID from that row. Never select an unrelated customer's row.

### Interactive OAuth procedure

1. Dispatch Regression Monitor on the owned source branch with
   `instagram_mode=oauth`. Without a session secret, the runner uses the existing
   GitHub regression API key to create a hosted quickstart session in the pinned
   regression profile, with external user `ordinary-instagram-regression`.
2. The operator retrieves that new session's hosted link privately through the
   existing Railway read-only connection. Neither the URL, OAuth state nor session
   ID is printed in public Actions logs, summaries or artifacts. Give the hosted
   link privately to the account owner. An optional existing private session can
   instead be supplied with `gh secret set INSTAGRAM_REGRESSION_OAUTH_SESSION_ID`.
3. The owner logs in as `jackma9217` and completes Instagram consent while the job
   polls (up to ten minutes). Creation of a link or a pending callback is not a PASS.
4. Require the completed callback, the same live provider-verified ordinary
   username, requested profile and managed connection. Update the recurring
   `INSTAGRAM_REGRESSION_ACCOUNT_ID` from the successful callback. Remove any
   temporary session secret after acceptance. The successful run produces the
   trusted OAuth receipt for optional manual `oauth-evidence` verification.

An active BYO identity in the same workspace cannot be converted in place by
Connect. If enrollment reports this conflict, its owner must disconnect only that
dedicated BYO fixture before retrying. Existing `jackma9217` rows in other workspaces
are not regression fixtures and must not be changed by this process.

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

### Verified initial enrollment and rollout receipt

On November 29, the ordinary `jackma9217` managed OAuth flow and real Meta profile
read passed on commit `6cf48ad96f326d459adc55dd036b857e1956649a` in run
`46306362186`. A real image publish and live Instagram media readback passed in
run `46306821042`: UniPost post `adda799f-43a0-429d-801e-82a0bc6d451b`, Instagram
external ID `18139271047826478`, permalink `https://www.instagram.com/p/DgVsRXEAVzZ/`.

Repository variable `INSTAGRAM_OAUTH_BOOTSTRAP_SHA` pins that reviewed successful
OAuth commit so the same seven-day receipt can survive promotion to main without
another interactive login. It does not bypass workflow/event/repository/run/job,
identity or freshness checks. Other source SHAs remain rejected unless they are on
main or the currently reviewed branch. Clear the bootstrap variable after a
successful ordinary-user OAuth renewal on main; the receipt still expires after
seven days even while the variable exists. This expiry affects explicit
`oauth-evidence` checks only, not scheduled provider reads or publishing.

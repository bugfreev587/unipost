# Instagram ordinary-user regression implementation plan

**Goal:** Detect a customer-visible Meta access restriction using a dedicated Instagram account without app roles, through public UniPost APIs.

**Architecture:** Add a standard-library Python runner with read, publish and interactive OAuth modes. Pin the fixture ID, username, connection type and a dated administrator attestation that the account has no Meta app roles. Never auto-select accounts. Read mode must perform an uncached upstream Instagram profile read. Daily publishing sends a small repository-owned immutable JPEG URL through the normal posting API and waits for exactly one matching published result with an external ID and permalink. OAuth mode validates a fresh privately created quickstart hosted session and fails unless the owner completes authorization and the resulting ordinary account can be read live. A separate Codex heartbeat checks scheduled workflow freshness independently of GitHub schedules.

**Tech Stack:** Python 3 standard library, unittest HTTP fixtures, GitHub Actions, existing regression alert webhook.

## Tasks
- [x] Add failing behavioral tests for missing/expired attestation, wrong fixture identity, Meta code 100, unhealthy account, asynchronous publication failure/timeout/missing external ID, successful publication, durable publishing-attempt guards across reruns and incomplete OAuth.
- [x] Implement `scripts/regression/instagram-live.py` and deterministic fixture image. All HTTP calls are bounded; redact API keys, query credentials and signed URLs. Keep failed/unknown publishing evidence and never retry automatically.
- [x] Add independent hourly read and daily publish workflow plus manually dispatched OAuth. Add tests to CI; no successful skipped mandatory checks. Summaries distinguish production service failures from unit test success.
- [x] Document setup, dated role audit, BYO versus managed coverage, interactive OAuth, public test-post retention and recovery. Re-enable existing Dashboard Regression and configure the explicit ordinary fixture only after checking ownership and credentials.
- [ ] Run behavioral tests, inspect workflow YAML, request independent review, push owned branch and create staging PR. Monitor all triggered checks; never merge on failed live acceptance. A production red result under the ongoing Meta restriction is an expected service finding but still blocks promotion.

## Acceptance
A 200 from local health or post enqueue is insufficient. A real upstream code 100, account mismatch, skipped/missing configuration, terminal delivery failure or deadline must exit nonzero and alert. A successful daily run includes a provider external ID and permalink. The existing privileged tester is never a fallback. Fully automated browser OAuth is not claimed: the owner must complete Meta authentication in the manual run.

## Review corrections
Immediate publishing does not support idempotency. Persist a daily attempt artifact under a workflow concurrency lock before enqueue; any prior attempt blocks reruns, including unknown outcomes. BYO to managed OAuth may allocate a new ID: verify the callback account against the ordinary username and requested profile, then explicitly update the recurring pin after enrollment. Hosted session capabilities remain in secrets, never public logs.

## Production findings during validation
The initial Python urllib client was blocked by the gateway with HTTP403/error1010; an explicit UniPost-Regression/1.0 user agent passes the same public health request and the pinned ordinary account live profile read. Tests cover that header. Dashboard Regression had been disabled by inactivity, and its first restored run failed installing Chromium on Ubuntu26.04; pin its browser job to Ubuntu24.04. Require a matching managed OAuth acceptance receipt renewed every seven days so a surviving BYO token cannot hide broken onboarding. Until the owner completes real authorization, that prerequisite remains failed and promotion is blocked.

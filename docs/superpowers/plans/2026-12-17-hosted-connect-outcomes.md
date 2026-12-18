# Hosted Connect callback outcomes

Goal: make OAuth callback failures observable without changing account ownership or existing connections.

Design: add nullable error_code and failed_at to connect_sessions and permit failed status. Persist failures before sending the callback response, independently of integration-log retention. Atomically claim each OAuth callback before contacting its provider so concurrent replays cannot fail an in-flight success. Release the claim for retryable Facebook errors. Update only pending, unexpired sessions; completed/cancelled/expired sessions are immutable. Keep actionable Facebook Page-selection/permission failures retryable (pending with error details), preserving the existing original-link retry contract. Bluesky form validation/retry behavior stays unchanged. Successful completion clears prior error details.

Ownership conflicts use the existing return_url contract with reason=account_ownership_conflict. Without a return URL show privacy-safe guidance: existing connections are preserved; use a separate unassigned account or contact the workspace owner. Never expose another managed user's identifiers.

Plan:
- [ ] Add callback-to-poll regression tests for ownership failure, redirect, error fields and terminal-state replay protection; verify red.
- [ ] Add backward-compatible nullable migration 138, guarded failure update, generated sqlc models, and OAuth outcome persistence.
- [ ] Update session views, existing hosted error page, API types and customer documentation. Preserve Facebook retry behavior.
- [ ] Run Go suites, database migration/integration checks, dashboard build and regression. Review exact diff.
- [ ] Push owned hotfix branch; PR to staging. Skip Preview Acceptance per explicit user instruction, retain CI.
- [ ] Wait for staging deployments; validate real APIs and browser with isolated synthetic sessions only.
- [ ] Audit staging-to-main content; promote via PR only if scoped, wait for deployments and validate production.
- [ ] Draft customer reply using verified released behavior. No email is sent.

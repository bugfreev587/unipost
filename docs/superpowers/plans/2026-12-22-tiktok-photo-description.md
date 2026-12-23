# TikTok photo text implementation plan

Goal: Support independent photo title and description without changing successful caption-only or video requests.

Design approved in chat: photo platform_options.title maps to title (optional, 90 UTF-16 units); nonempty platform_options.description overrides caption as description (4,000 UTF-16 units). Caption remains the fallback and no title is invented. Empty descriptions fall back to caption. Video options retain existing behavior. Preserve text, newlines, hashtags, and whitespace exactly. Validate the actual outgoing text; no truncation.

- [x] Add adapter and validator table tests for legacy requests, overrides, newline/hashtags, 90/4000 boundaries, emoji, and unchanged videos. Run targeted tests and confirm expected failures.
- [x] Implement shared photo text resolution and validation, removing the stale caption-as-title rule and misleading error hint. Run platform tests, then full Go suite.
- [x] Document the new request contract and example. Review the diff and request independent review before merge.
- [ ] Push only this hotfix branch, create PR to staging, monitor CI. Preview Acceptance explicitly waived by user. Audit exact commits/files before merge.
- [ ] Verify staging deployment SHA and actual staging API/browser flow. Promote staging to main only after successful acceptance and source audit, then verify production.

Files: api/internal/platform/tiktok.go, validate.go and their tests; docs/tiktok-photo-publishing.md. No dashboard UI or database changes.

Validation commands: GOCACHE=/tmp/unipost-go-build go test ./internal/platform; GOCACHE=/tmp/unipost-go-build go test ./... (api directory). Docs changes additionally require dashboard npm run build per repository instructions.

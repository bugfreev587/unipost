package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/xiaoboyu/unipost-api/internal/auth"
	"github.com/xiaoboyu/unipost-api/internal/connect"
	"github.com/xiaoboyu/unipost-api/internal/connectownership"
	appcrypto "github.com/xiaoboyu/unipost-api/internal/crypto"
	"github.com/xiaoboyu/unipost-api/internal/db"
	"github.com/xiaoboyu/unipost-api/internal/events"
	"github.com/xiaoboyu/unipost-api/internal/integrationlogs"
	appmw "github.com/xiaoboyu/unipost-api/internal/middleware"
	"github.com/xiaoboyu/unipost-api/internal/quota"
	"github.com/xiaoboyu/unipost-api/internal/xinbox"
)

// TestValidateReturnURL — accept https/http with a host, reject everything else.
func TestValidateReturnURL(t *testing.T) {
	cases := []struct {
		in   string
		good bool
	}{
		{"https://app.example.com/done", true},
		{"http://localhost:3000/cb", true},
		{"javascript:alert(1)", false},
		{"data:text/html,<script>", false},
		{"file:///etc/passwd", false},
		{"https://", false},  // no host
		{"not a url", false}, // no scheme
		{"ftp://example.com", false},
	}
	for _, c := range cases {
		err := validateReturnURL(c.in)
		if (err == nil) != c.good {
			t.Errorf("validateReturnURL(%q): want good=%v, got err=%v", c.in, c.good, err)
		}
	}
}

func TestConnectRedirectFacebookPresentationDirectHTML(t *testing.T) {
	tests := []struct {
		reason string
		title  string
		body   string
	}{
		{
			reason: "facebook_page_not_available",
			title:  "Facebook Page unavailable",
			body:   "We couldn’t find a Facebook Page this account can manage or has allowed UniPost to access.",
		},
		{
			reason: "facebook_page_permission_required",
			title:  "Facebook Page permission required",
			body:   "Your Facebook account can access a Page, but it doesn’t have permission to publish content.",
		},
		{
			reason: "facebook_authorization_failed",
			title:  "Connection failed",
			body:   "Facebook authorization couldn’t be completed.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.reason, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/facebook", nil)
			(&ConnectCallbackHandler{}).redirectWithStatus(w, r, "", "error", tt.reason, false)

			body := w.Body.String()
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", w.Code, http.StatusBadRequest)
			}
			for _, want := range []string{tt.title, tt.body} {
				if !strings.Contains(body, want) {
					t.Fatalf("body missing %q: %s", want, body)
				}
			}
			for _, forbidden := range []string{tt.reason, "token_exchange_failed"} {
				if strings.Contains(body, forbidden) {
					t.Fatalf("body exposed reason %q: %s", forbidden, body)
				}
			}
		})
	}
}

func TestConnectRedirectFacebookPresentationReturnURL(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/facebook", nil)
	(&ConnectCallbackHandler{}).redirectWithStatus(
		w,
		r,
		"https://app.example.com/connect?source=test",
		"error",
		"facebook_page_not_available",
		false,
	)

	location := w.Header().Get("Location")
	if w.Code != http.StatusFound {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusFound)
	}
	if !strings.Contains(location, "reason=facebook_page_not_available") {
		t.Fatalf("redirect missing stable reason: %s", location)
	}
	for _, forbidden := range []string{"raw-provider-secret", "token_exchange_failed"} {
		if strings.Contains(location, forbidden) {
			t.Fatalf("redirect exposed %q: %s", forbidden, location)
		}
	}
}

func TestConnectCallback_FacebookFailures(t *testing.T) {
	tests := []struct {
		name        string
		failure     *connect.FacebookConnectFailure
		wantCode    string
		wantContent string
	}{
		{
			name: "no accessible Page",
			failure: &connect.FacebookConnectFailure{
				Code: connect.FacebookPageNotAvailable, Stage: "page_discovery",
				PageCount: 0, PublishablePageCount: 0,
			},
			wantCode:    "facebook_page_not_available",
			wantContent: "Facebook Page unavailable",
		},
		{
			name: "publishing permission missing",
			failure: &connect.FacebookConnectFailure{
				Code: connect.FacebookPagePermissionRequired, Stage: "page_permission",
				PageCount: 2, PublishablePageCount: 0,
			},
			wantCode:    "facebook_page_permission_required",
			wantContent: "Facebook Page permission required",
		},
		{
			name: "unexpected authorization failure",
			failure: &connect.FacebookConnectFailure{
				Code: connect.FacebookAuthorizationFailed, Stage: "short_token_response",
				RemoteStatusCode: http.StatusBadRequest, MetaCode: 190, MetaSubcode: 463,
			},
			wantCode:    "facebook_authorization_failed",
			wantContent: "Facebook authorization couldn’t be completed.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fdb := &connectSessionTestDB{platform: "facebook", allowQuickstart: true}
			writer := &recordingOutcomeWriter{}
			h := newOutcomeCallbackTestHandler(t, fdb, fakeOAuthConnector{
				platform: "facebook", exchangeErr: tt.failure,
			}, writer, defaultOutcomeOwnershipStore())

			rec := runOutcomeCallback(h, "facebook", "code=oauth-code-secret&state=state_1")

			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tt.wantContent) {
				t.Fatalf("response = (%d, %q)", rec.Code, rec.Body.String())
			}
			event := requireSingleOutcome(t, writer)
			if event.ErrorCode != tt.wantCode || event.RequestID == "" {
				t.Fatalf("event = %+v", event)
			}
			metadata := event.Metadata.(map[string]any)
			if metadata["connect_session_id"] != "cs_1" || metadata["external_user_id"] != "user_123" {
				t.Fatalf("metadata = %#v", metadata)
			}
			if tt.failure.Code != connect.FacebookAuthorizationFailed {
				if metadata["page_count"] != tt.failure.PageCount || metadata["publishable_page_count"] != tt.failure.PublishablePageCount {
					t.Fatalf("page metadata = %#v", metadata)
				}
				for _, forbiddenKey := range []string{"facebook_stage", "remote_status_code", "meta_error_code", "meta_error_subcode"} {
					if _, exists := metadata[forbiddenKey]; exists {
						t.Fatalf("actionable Page metadata must not contain %q: %#v", forbiddenKey, metadata)
					}
				}
			}
			encoded, _ := json.Marshal(event)
			for _, forbidden := range []string{"oauth-code-secret", "raw-provider-secret", "token_exchange_failed"} {
				if bytes.Contains(encoded, []byte(forbidden)) || strings.Contains(rec.Body.String(), forbidden) {
					t.Fatalf("outcome exposed %q", forbidden)
				}
			}
			if fdb.completionClaimCalls != 0 || fdb.completedAcctID != "" {
				t.Fatal("retryable Facebook failure must leave Session pending")
			}
		})
	}
}

func TestConnectCallback_OutcomeMatrix(t *testing.T) {
	platforms := []string{"twitter", "linkedin", "youtube", "tiktok", "instagram", "threads", "facebook", "pinterest"}
	for _, platformName := range platforms {
		t.Run(platformName+" success", func(t *testing.T) {
			fdb := &connectSessionTestDB{platform: platformName, allowQuickstart: true}
			writer := &recordingOutcomeWriter{}
			h := newOutcomeCallbackTestHandler(t, fdb, fakeOAuthConnector{platform: platformName}, writer, defaultOutcomeOwnershipStore())
			rec := runOutcomeCallback(h, platformName, "code=auth-code&state=state_1")
			if rec.Code != http.StatusOK {
				t.Fatalf("response = (%d, %q)", rec.Code, rec.Body.String())
			}
			event := requireSingleOutcome(t, writer)
			if event.Action != integrationlogs.ActionAccountConnectCallbackOK || event.Status != integrationlogs.StatusSuccess || event.Platform != platformName {
				t.Fatalf("event = %+v", event)
			}
		})

		t.Run(platformName+" exchange failure", func(t *testing.T) {
			fdb := &connectSessionTestDB{platform: platformName, allowQuickstart: true}
			writer := &recordingOutcomeWriter{}
			h := newOutcomeCallbackTestHandler(t, fdb, fakeOAuthConnector{
				platform: platformName, exchangeErr: errors.New("raw-provider-secret"),
			}, writer, defaultOutcomeOwnershipStore())
			rec := runOutcomeCallback(h, platformName, "code=auth-code&state=state_1")
			event := requireSingleOutcome(t, writer)
			wantCode := "token_exchange_failed"
			if platformName == "facebook" {
				wantCode = "facebook_authorization_failed"
			}
			if event.Action != integrationlogs.ActionAccountConnectCallbackFailed || event.ErrorCode != wantCode {
				t.Fatalf("event = %+v", event)
			}
			encoded, _ := json.Marshal(event)
			if bytes.Contains(encoded, []byte("raw-provider-secret")) || strings.Contains(rec.Body.String(), "raw-provider-secret") {
				t.Fatal("raw connector error escaped the callback boundary")
			}
		})
	}
}

func TestConnectCallback_OutcomeFailurePaths(t *testing.T) {
	t.Run("provider cancellation", func(t *testing.T) {
		fdb := &connectSessionTestDB{platform: "facebook", allowQuickstart: true}
		writer := &recordingOutcomeWriter{}
		h := newOutcomeCallbackTestHandler(t, fdb, fakeOAuthConnector{platform: "facebook"}, writer, defaultOutcomeOwnershipStore())
		rec := runOutcomeCallback(h, "facebook", "error=access_denied&error_description=raw-provider-secret&state=state_1")
		event := requireSingleOutcome(t, writer)
		if event.Action != integrationlogs.ActionAccountConnectCallbackCancelled || event.ErrorCode != "access_denied" {
			t.Fatalf("event = %+v", event)
		}
		encoded, _ := json.Marshal(event)
		if bytes.Contains(encoded, []byte("raw-provider-secret")) || strings.Contains(rec.Body.String(), "raw-provider-secret") {
			t.Fatal("provider description escaped the callback boundary")
		}
	})

	t.Run("invalid state is unattributable", func(t *testing.T) {
		fdb := &connectSessionTestDB{platform: "threads", allowQuickstart: true}
		writer := &recordingOutcomeWriter{}
		h := newOutcomeCallbackTestHandler(t, fdb, fakeOAuthConnector{platform: "threads"}, writer, defaultOutcomeOwnershipStore())
		rec := runOutcomeCallback(h, "threads", "code=auth-code")
		if rec.Code != http.StatusBadRequest || len(writer.events) != 0 {
			t.Fatalf("response/events = %d/%d", rec.Code, len(writer.events))
		}
	})

	for _, tc := range []struct {
		name          string
		contained     bool
		wantErrorCode string
	}{
		{"Instagram subscription failure", true, "webhook_subscription_failed"},
		{"Instagram containment failure", false, "webhook_subscription_containment_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fdb := &connectSessionTestDB{platform: "instagram", allowQuickstart: true}
			if !tc.contained {
				fdb.reconnectRequiredRowsSet = true
				fdb.reconnectRequiredRows = 0
			}
			writer := &recordingOutcomeWriter{}
			h := newOutcomeCallbackTestHandler(t, fdb, fakeOAuthConnector{platform: "instagram"}, writer, defaultOutcomeOwnershipStore())
			h.instagramWebhookSubscriber = &fakeInstagramWebhookSubscriber{err: errors.New("webhook secret")}
			runOutcomeCallback(h, "instagram", "code=auth-code&state=state_1")
			event := requireSingleOutcome(t, writer)
			if event.ErrorCode != tc.wantErrorCode {
				t.Fatalf("error code = %q, want %q", event.ErrorCode, tc.wantErrorCode)
			}
			encoded, _ := json.Marshal(event)
			if bytes.Contains(encoded, []byte("webhook secret")) {
				t.Fatal("webhook failure detail entered the result event")
			}
		})
	}

	tests := []struct {
		name      string
		platform  string
		configure func(*connectSessionTestDB, *fakeOAuthConnector, *fakeManagedOwnershipStore)
		wantCode  string
	}{
		{"connector unavailable", "threads", func(f *connectSessionTestDB, _ *fakeOAuthConnector, _ *fakeManagedOwnershipStore) {
			f.allowQuickstart = false
		}, "connector_resolution_failed"},
		{"profile failure", "threads", func(_ *connectSessionTestDB, c *fakeOAuthConnector, _ *fakeManagedOwnershipStore) {
			c.profileErr = errors.New("profile secret")
		}, "profile_fetch_failed"},
		{"identity missing", "threads", func(_ *connectSessionTestDB, c *fakeOAuthConnector, _ *fakeManagedOwnershipStore) {
			c.profile = &connect.Profile{Username: "No ID"}
		}, "provider_identity_missing"},
		{"ownership check failed", "threads", func(_ *connectSessionTestDB, _ *fakeOAuthConnector, s *fakeManagedOwnershipStore) {
			s.checkErr = errors.New("ownership secret")
		}, "account_ownership_failed"},
		{"ownership conflict", "threads", func(_ *connectSessionTestDB, _ *fakeOAuthConnector, s *fakeManagedOwnershipStore) {
			s.checkDecision = connectownership.Decision{Kind: connectownership.Conflict}
		}, "account_ownership_conflict"},
		{"managed account limit", "threads", func(f *connectSessionTestDB, _ *fakeOAuthConnector, _ *fakeManagedOwnershipStore) {
			f.activeManagedAccountCount = 2
		}, "managed_account_limit_reached"},
		{"account unavailable", "threads", func(f *connectSessionTestDB, _ *fakeOAuthConnector, _ *fakeManagedOwnershipStore) {
			f.managedSharingBlocked = true
		}, "account_unavailable"},
		{"save failure", "threads", func(_ *connectSessionTestDB, _ *fakeOAuthConnector, s *fakeManagedOwnershipStore) {
			s.saveErr = errors.New("save secret")
		}, "account_save_failed"},
		{"completion failure", "threads", func(f *connectSessionTestDB, _ *fakeOAuthConnector, _ *fakeManagedOwnershipStore) {
			f.completionClaimErr = errors.New("completion secret")
		}, "session_completion_failed"},
		{"repeat callback", "threads", func(f *connectSessionTestDB, _ *fakeOAuthConnector, _ *fakeManagedOwnershipStore) {
			f.status = "completed"
		}, "connect_session_not_pending"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fdb := &connectSessionTestDB{platform: tt.platform, allowQuickstart: true}
			connector := fakeOAuthConnector{platform: tt.platform}
			store := defaultOutcomeOwnershipStore()
			tt.configure(fdb, &connector, store)
			writer := &recordingOutcomeWriter{}
			h := newOutcomeCallbackTestHandler(t, fdb, connector, writer, store)
			runOutcomeCallback(h, tt.platform, "code=auth-code&state=state_1")
			event := requireSingleOutcome(t, writer)
			if event.ErrorCode != tt.wantCode {
				t.Fatalf("error code = %q, want %q; event=%+v", event.ErrorCode, tt.wantCode, event)
			}
		})
	}
}

func newOutcomeCallbackTestHandler(t *testing.T, fdb *connectSessionTestDB, connector fakeOAuthConnector, writer hostedConnectOutcomeWriter, store *fakeManagedOwnershipStore) *ConnectCallbackHandler {
	t.Helper()
	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatalf("encryptor: %v", err)
	}
	h := NewConnectCallbackHandler(
		db.New(fdb), encryptor, events.NoopBus{}, connect.NewRegistry(connector),
		"https://api.example.com", nil, store,
	).SetIntegrationLogger(writer)
	h.instagramWebhookSubscriber = &fakeInstagramWebhookSubscriber{}
	return h
}

func defaultOutcomeOwnershipStore() *fakeManagedOwnershipStore {
	return &fakeManagedOwnershipStore{
		checkDecision: connectownership.Decision{Kind: connectownership.Create},
		saveAccount:   db.SocialAccount{ID: "sa_outcome_1"},
	}
}

func runOutcomeCallback(h *ConnectCallbackHandler, platformName, rawQuery string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/"+platformName+"?"+rawQuery, nil)
	req = withChiParam(req, "platform", platformName)
	rec := httptest.NewRecorder()
	appmw.Logger(http.HandlerFunc(h.Callback)).ServeHTTP(rec, req)
	return rec
}

func requireSingleOutcome(t *testing.T, writer *recordingOutcomeWriter) integrationlogs.Event {
	t.Helper()
	if len(writer.events) != 1 {
		t.Fatalf("events = %d, want 1", len(writer.events))
	}
	return writer.events[0]
}

// TestRandomBase64URL — produces unique, URL-safe, padding-free strings
// of approximately the right length for the given byte count.
func TestRandomBase64URL(t *testing.T) {
	a, err := randomBase64URL(32)
	if err != nil {
		t.Fatalf("randomBase64URL err: %v", err)
	}
	b, _ := randomBase64URL(32)
	if a == b {
		t.Error("two calls returned the same string — entropy broken")
	}
	if strings.Contains(a, "=") || strings.Contains(a, "+") || strings.Contains(a, "/") {
		t.Errorf("expected URL-safe encoding without padding, got %q", a)
	}
	// 32 bytes → ceil(32*4/3) = 43 base64url chars (no padding).
	if len(a) != 43 {
		t.Errorf("32-byte input should yield 43 chars, got %d (%q)", len(a), a)
	}
	// 64 bytes → 86 chars.
	v, _ := randomBase64URL(64)
	if len(v) != 86 {
		t.Errorf("64-byte input should yield 86 chars, got %d", len(v))
	}
}

// TestBuildHostedURL — shape of the URL handed back to customers.
func TestBuildHostedURL(t *testing.T) {
	h := &ConnectSessionHandler{dashboardURL: "https://app.unipost.dev"}
	got := h.buildHostedURL("twitter", "sess_abc", "state-xyz")
	want := "https://app.unipost.dev/connect/twitter?session=sess_abc&state=state-xyz"
	if got != want {
		t.Errorf("buildHostedURL: got %q, want %q", got, want)
	}

	// Trailing slash on the dashboard URL must not produce a double slash.
	h2 := &ConnectSessionHandler{dashboardURL: "https://app.unipost.dev/"}
	got = h2.buildHostedURL("bluesky", "s", "state")
	if strings.Contains(got, "dev//connect") {
		t.Errorf("trailing slash produced double slash: %q", got)
	}
}

// TestNewConnectSessionHandler_NilQuotaOK — the constructor must
// accept a nil *quota.Checker without panic. This is the test path
// (and the legacy boot path before the plan-gate wiring) and the
// existing connect tests rely on this fall-open behavior. The Create
// handler explicitly checks h.quota != nil before invoking the gate,
// so a nil checker simply means "no plan restriction enforced here".
func TestNewConnectSessionHandler_NilQuotaOK(t *testing.T) {
	h := NewConnectSessionHandler(nil, "https://app.unipost.dev", nil)
	if h == nil {
		t.Fatal("expected non-nil handler")
	}
	if h.quota != nil {
		t.Errorf("expected nil quota, got %#v", h.quota)
	}
}

// TestConnectablePlatforms locks the currently supported platform allowlist.
func TestConnectablePlatforms(t *testing.T) {
	for _, p := range []string{"twitter", "linkedin", "bluesky", "youtube", "tiktok", "instagram", "threads", "facebook", "pinterest"} {
		if !connectablePlatforms[p] {
			t.Errorf("%s should be connectable", p)
		}
	}
	for _, p := range []string{"reddit"} {
		if connectablePlatforms[p] {
			t.Errorf("%s should NOT be connectable yet", p)
		}
	}
}

func TestConnectablePlatformListMatchesAllowlist(t *testing.T) {
	parts := strings.Split(connectablePlatformList, ", ")
	if len(parts) != len(connectablePlatforms) {
		t.Fatalf("list length %d != allowlist length %d (%q)", len(parts), len(connectablePlatforms), connectablePlatformList)
	}
	seen := map[string]bool{}
	for _, p := range parts {
		if !connectablePlatforms[p] {
			t.Fatalf("%q is in error message list but not allowlist", p)
		}
		if seen[p] {
			t.Fatalf("%q appears more than once in error message list", p)
		}
		seen[p] = true
	}
	for p := range connectablePlatforms {
		if !seen[p] {
			t.Fatalf("%q is allowlisted but missing from error message list", p)
		}
	}
}

func TestConnectSessionPlatformUsesOAuthApp(t *testing.T) {
	for _, p := range []string{"twitter", "linkedin", "youtube", "tiktok", "instagram", "threads", "facebook", "pinterest"} {
		if !connectSessionPlatformUsesOAuthApp(p) {
			t.Errorf("%s should use OAuth app credentials", p)
		}
	}
	if connectSessionPlatformUsesOAuthApp("bluesky") {
		t.Error("bluesky should not use OAuth app credentials")
	}
}

func TestCreateConnectSession_OAuthQuickstartPlatforms(t *testing.T) {
	t.Setenv("UNIPOST_ENV", "development")

	for _, platform := range []string{"tiktok", "instagram", "threads", "facebook", "pinterest"} {
		t.Run(platform, func(t *testing.T) {
			fdb := &connectSessionTestDB{platform: platform, allowQuickstart: true}
			h := NewConnectSessionHandler(db.New(fdb), "https://app.unipost.dev", nil)
			body := fmt.Sprintf(`{
				"platform": %q,
				"profile_id": "pr_1",
				"external_user_id": "user_123",
				"allow_quickstart_creds": true
			}`, platform)
			req := httptest.NewRequest(http.MethodPost, "/v1/connect/sessions", strings.NewReader(body))
			req = req.WithContext(auth.SetWorkspaceID(req.Context(), "ws_1"))
			rec := httptest.NewRecorder()

			h.Create(rec, req)

			if rec.Code != http.StatusCreated {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			var env struct {
				Data connectSessionResponse `json:"data"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if env.Data.Platform != platform || env.Data.ExternalUserID != "user_123" {
				t.Fatalf("data = %+v", env.Data)
			}
			if !strings.Contains(env.Data.URL, "/connect/"+platform) {
				t.Fatalf("hosted url = %q", env.Data.URL)
			}
			if fdb.platformCredentialLookups != 0 {
				t.Fatalf("quickstart create should not require white-label credential lookup, got %d", fdb.platformCredentialLookups)
			}
		})
	}
}

func TestCreateConnectSession_OAuthQuickstartPlatformsEnabledInProduction(t *testing.T) {
	t.Setenv("UNIPOST_ENV", "production")

	for _, platform := range []string{"twitter", "linkedin", "youtube", "tiktok", "instagram", "threads", "facebook", "pinterest"} {
		t.Run(platform, func(t *testing.T) {
			fdb := &connectSessionTestDB{platform: platform, allowQuickstart: true}
			h := NewConnectSessionHandler(db.New(fdb), "https://app.unipost.dev", nil)
			body := fmt.Sprintf(`{
				"platform": %q,
				"profile_id": "pr_1",
				"external_user_id": "user_123",
				"allow_quickstart_creds": true
			}`, platform)
			req := httptest.NewRequest(http.MethodPost, "/v1/connect/sessions", strings.NewReader(body))
			req = req.WithContext(auth.SetWorkspaceID(req.Context(), "ws_1"))
			rec := httptest.NewRecorder()

			h.Create(rec, req)

			if rec.Code != http.StatusCreated {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if platform == "twitter" && (!fdb.xAppMode.Valid || fdb.xAppMode.String != "unipost_managed_app") {
				t.Fatalf("stored X app mode = %+v, want unipost_managed_app", fdb.xAppMode)
			}
		})
	}
}

func TestCreateConnectSessionStoresWorkspaceXAppModeWhenCredentialExists(t *testing.T) {
	fdb := &connectSessionTestDB{
		platform:        "twitter",
		planID:          "growth",
		allowQuickstart: true,
	}
	h := NewConnectSessionHandler(db.New(fdb), "https://app.unipost.dev", nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/connect/sessions", strings.NewReader(`{
		"platform": "twitter",
		"profile_id": "pr_1",
		"external_user_id": "user_123",
		"allow_quickstart_creds": true
	}`))
	req = req.WithContext(auth.SetWorkspaceID(req.Context(), "ws_1"))
	rec := httptest.NewRecorder()

	h.Create(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !fdb.xAppMode.Valid || fdb.xAppMode.String != "workspace_x_app" {
		t.Fatalf("stored X app mode = %+v, want workspace_x_app", fdb.xAppMode)
	}
}

func TestResolveConnectorUsesStoredTwitterAppMode(t *testing.T) {
	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatal(err)
	}
	encryptedSecret, err := encryptor.Encrypt("workspace-secret")
	if err != nil {
		t.Fatal(err)
	}
	t.Run("managed mode stays registry even when workspace credentials exist", func(t *testing.T) {
		fdb := &connectSessionTestDB{
			platform:              "twitter",
			planID:                "growth",
			credentialSecretValue: encryptedSecret,
		}
		h := NewConnectCallbackHandler(
			db.New(fdb), encryptor, events.NoopBus{},
			connect.NewRegistry(fakeOAuthConnector{platform: "twitter"}),
			"https://api.example.com", nil, nil,
		)
		connector, ok, err := h.resolveConnector(
			context.Background(), "ws_1", "twitter", true,
			pgtype.Text{String: "unipost_managed_app", Valid: true},
		)
		if err != nil || !ok || connector == nil {
			t.Fatalf("connector=%v ok=%v err=%v", connector, ok, err)
		}
		if fdb.platformCredentialLookups != 0 {
			t.Fatalf("workspace credential lookups = %d, want 0", fdb.platformCredentialLookups)
		}
	})
	t.Run("workspace mode fails when credential was removed", func(t *testing.T) {
		fdb := &connectSessionTestDB{platform: "twitter", credentialErr: pgx.ErrNoRows}
		h := NewConnectCallbackHandler(
			db.New(fdb), encryptor, events.NoopBus{},
			connect.NewRegistry(fakeOAuthConnector{platform: "twitter"}),
			"https://api.example.com", nil, nil,
		)
		connector, ok, err := h.resolveConnector(
			context.Background(), "ws_1", "twitter", true,
			pgtype.Text{String: "workspace_x_app", Valid: true},
		)
		if err != nil {
			t.Fatal(err)
		}
		if ok || connector != nil {
			t.Fatalf("connector=%v ok=%v, want unavailable", connector, ok)
		}
	})
}

func TestResolveTwitterConnectorForRollingNullModeUsesLegacyPolicy(t *testing.T) {
	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatal(err)
	}
	encryptedSecret, err := encryptor.Encrypt("workspace-secret")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("workspace credentials remain eligible without quickstart", func(t *testing.T) {
		fdb := &connectSessionTestDB{
			platform:              "twitter",
			planID:                "growth",
			credentialSecretValue: encryptedSecret,
		}
		h := NewConnectCallbackHandler(
			db.New(fdb), encryptor, events.NoopBus{},
			connect.NewRegistry(fakeOAuthConnector{platform: "twitter"}),
			"https://api.example.com", nil, nil,
		)
		resolved, err := h.resolveConnectorForStoredMode(
			context.Background(), "ws_1", "twitter", false, pgtype.Text{},
		)
		if err != nil {
			t.Fatal(err)
		}
		if !resolved.ok || resolved.connector == nil {
			t.Fatal("workspace connector was not resolved")
		}
		if !resolved.xAppMode.Valid || resolved.xAppMode.String != string(xinbox.AppModeWorkspace) {
			t.Fatalf("resolved mode = %+v, want workspace", resolved.xAppMode)
		}
	})

	t.Run("quickstart falls back to UniPost managed", func(t *testing.T) {
		fdb := &connectSessionTestDB{platform: "twitter"}
		h := NewConnectCallbackHandler(
			db.New(fdb), encryptor, events.NoopBus{},
			connect.NewRegistry(fakeOAuthConnector{platform: "twitter"}),
			"https://api.example.com", nil, nil,
		)
		resolved, err := h.resolveConnectorForStoredMode(
			context.Background(), "ws_1", "twitter", true, pgtype.Text{},
		)
		if err != nil {
			t.Fatal(err)
		}
		if !resolved.ok || resolved.connector == nil {
			t.Fatal("UniPost managed connector was not resolved")
		}
		if !resolved.xAppMode.Valid || resolved.xAppMode.String != string(xinbox.AppModeUniPostManaged) {
			t.Fatalf("resolved mode = %+v, want UniPost managed", resolved.xAppMode)
		}
	})

	t.Run("API no-quickstart does not gain managed credentials", func(t *testing.T) {
		fdb := &connectSessionTestDB{platform: "twitter"}
		h := NewConnectCallbackHandler(
			db.New(fdb), encryptor, events.NoopBus{},
			connect.NewRegistry(fakeOAuthConnector{platform: "twitter"}),
			"https://api.example.com", nil, nil,
		)
		resolved, err := h.resolveConnectorForStoredMode(
			context.Background(), "ws_1", "twitter", false, pgtype.Text{},
		)
		if err != nil {
			t.Fatal(err)
		}
		if resolved.ok || resolved.connector != nil || resolved.xAppMode.Valid {
			t.Fatalf("resolved = %+v, want unavailable with no explicit mode", resolved)
		}
	})

	t.Run("non-null garbage is rejected", func(t *testing.T) {
		fdb := &connectSessionTestDB{platform: "twitter"}
		h := NewConnectCallbackHandler(
			db.New(fdb), encryptor, events.NoopBus{},
			connect.NewRegistry(fakeOAuthConnector{platform: "twitter"}),
			"https://api.example.com", nil, nil,
		)
		_, err := h.resolveConnectorForStoredMode(
			context.Background(), "ws_1", "twitter", true,
			pgtype.Text{String: "garbage", Valid: true},
		)
		if err == nil {
			t.Fatal("garbage stored mode error = nil, want rejection")
		}
		if fdb.platformCredentialLookups != 0 {
			t.Fatalf("credential lookups = %d, want 0 for rejected garbage", fdb.platformCredentialLookups)
		}
	})
}

func TestConnectCallbackPersistsResolvedModeForRollingNullTwitterSession(t *testing.T) {
	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatal(err)
	}
	fdb := &connectSessionTestDB{
		platform:               "twitter",
		allowQuickstart:        true,
		activeAccountLookupErr: pgx.ErrNoRows,
	}
	h := NewConnectCallbackHandler(
		db.New(fdb), encryptor, events.NoopBus{},
		connect.NewRegistry(fakeOAuthConnector{platform: "twitter"}),
		"https://api.example.com", nil, newConnectSessionOwnershipStore(fdb),
	)
	req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/twitter?code=auth-code&state=state_1", nil)
	req = withChiParam(req, "platform", "twitter")
	rec := httptest.NewRecorder()

	h.Callback(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !fdb.xAppMode.Valid || fdb.xAppMode.String != string(xinbox.AppModeUniPostManaged) {
		t.Fatalf("saved X app mode = %+v, want resolved UniPost managed mode", fdb.xAppMode)
	}
}

func TestConnectAuthorizePersistsResolvedModeForRollingNullTwitterSession(t *testing.T) {
	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatal(err)
	}
	fdb := &connectSessionTestDB{
		platform:        "twitter",
		allowQuickstart: true,
	}
	h := NewConnectCallbackHandler(
		db.New(fdb), encryptor, events.NoopBus{},
		connect.NewRegistry(fakeOAuthConnector{platform: "twitter"}),
		"https://api.example.com", nil, nil,
	)
	req := httptest.NewRequest(http.MethodGet, "/v1/public/connect/sessions/cs_1/authorize?state=state_1", nil)
	req = withChiParam(req, "id", "cs_1")
	rec := httptest.NewRecorder()

	h.Authorize(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if fdb.setSessionXAppModeCalls != 1 {
		t.Fatalf("SetConnectSessionXAppModeIfNull calls = %d, want 1", fdb.setSessionXAppModeCalls)
	}
	if !fdb.xAppMode.Valid || fdb.xAppMode.String != string(xinbox.AppModeUniPostManaged) {
		t.Fatalf("persisted session mode = %+v, want UniPost managed", fdb.xAppMode)
	}
}

func TestConnectCallbackUsesModePersistedByAuthorizeAfterWorkspacePolicyChanges(t *testing.T) {
	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatal(err)
	}
	encryptedSecret, err := encryptor.Encrypt("workspace-secret")
	if err != nil {
		t.Fatal(err)
	}
	fdb := &connectSessionTestDB{
		platform:               "twitter",
		allowQuickstart:        true,
		activeAccountLookupErr: pgx.ErrNoRows,
	}
	h := NewConnectCallbackHandler(
		db.New(fdb), encryptor, events.NoopBus{},
		connect.NewRegistry(fakeOAuthConnector{platform: "twitter"}),
		"https://api.example.com", nil, newConnectSessionOwnershipStore(fdb),
	)

	authorizeReq := httptest.NewRequest(http.MethodGet, "/v1/public/connect/sessions/cs_1/authorize?state=state_1", nil)
	authorizeReq = withChiParam(authorizeReq, "id", "cs_1")
	authorizeRec := httptest.NewRecorder()
	h.Authorize(authorizeRec, authorizeReq)
	if authorizeRec.Code != http.StatusFound {
		t.Fatalf("authorize status = %d, body = %s", authorizeRec.Code, authorizeRec.Body.String())
	}
	if fdb.setSessionXAppModeCalls != 1 {
		t.Fatalf("SetConnectSessionXAppModeIfNull calls = %d, want 1 before policy changes", fdb.setSessionXAppModeCalls)
	}

	fdb.planID = "growth"
	fdb.credentialSecretValue = encryptedSecret
	fdb.platformCredentialLookups = 0

	callbackReq := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/twitter?code=auth-code&state=state_1", nil)
	callbackReq = withChiParam(callbackReq, "platform", "twitter")
	callbackRec := httptest.NewRecorder()
	h.Callback(callbackRec, callbackReq)

	if callbackRec.Code != http.StatusOK {
		t.Fatalf("callback status = %d, body = %s", callbackRec.Code, callbackRec.Body.String())
	}
	if fdb.platformCredentialLookups != 0 {
		t.Fatalf("callback workspace credential lookups = %d, want 0 for persisted managed mode", fdb.platformCredentialLookups)
	}
	if !fdb.xAppMode.Valid || fdb.xAppMode.String != string(xinbox.AppModeUniPostManaged) {
		t.Fatalf("saved account mode = %+v, want persisted UniPost managed mode", fdb.xAppMode)
	}
}

func TestCreateConnectSession_FreePlanRejectsNewExternalUserAfterManagedUserCap(t *testing.T) {
	t.Setenv("UNIPOST_ENV", "development")

	fdb := &connectSessionTestDB{
		platform:                         "tiktok",
		allowQuickstart:                  true,
		managedUserCount:                 3,
		existingExternalUserAccountCount: 0,
	}
	queries := db.New(fdb)
	h := NewConnectSessionHandler(queries, "https://app.unipost.dev", quota.NewChecker(queries))
	req := httptest.NewRequest(http.MethodPost, "/v1/connect/sessions", strings.NewReader(`{
		"platform": "tiktok",
		"profile_id": "pr_1",
		"external_user_id": "user_new",
		"allow_quickstart_creds": true
	}`))
	req = req.WithContext(auth.SetWorkspaceID(req.Context(), "ws_1"))
	rec := httptest.NewRecorder()

	h.Create(rec, req)

	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if fdb.createConnectSessionCalls != 0 {
		t.Fatalf("CreateConnectSession calls = %d, want 0", fdb.createConnectSessionCalls)
	}
}

func TestCreateConnectSession_FreePlanAllowsExistingExternalUserAtManagedUserCap(t *testing.T) {
	t.Setenv("UNIPOST_ENV", "development")

	fdb := &connectSessionTestDB{
		platform:                         "tiktok",
		allowQuickstart:                  true,
		managedUserCount:                 3,
		existingExternalUserAccountCount: 1,
	}
	queries := db.New(fdb)
	h := NewConnectSessionHandler(queries, "https://app.unipost.dev", quota.NewChecker(queries))
	req := httptest.NewRequest(http.MethodPost, "/v1/connect/sessions", strings.NewReader(`{
		"platform": "tiktok",
		"profile_id": "pr_1",
		"external_user_id": "user_123",
		"allow_quickstart_creds": true
	}`))
	req = req.WithContext(auth.SetWorkspaceID(req.Context(), "ws_1"))
	rec := httptest.NewRecorder()

	h.Create(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if fdb.createConnectSessionCalls != 1 {
		t.Fatalf("CreateConnectSession calls = %d, want 1", fdb.createConnectSessionCalls)
	}
}

func TestCreateConnectSession_OAuthMissingWhiteLabelCreds(t *testing.T) {
	t.Setenv("UNIPOST_ENV", "development")

	for _, platform := range []string{"tiktok", "facebook", "pinterest"} {
		t.Run(platform, func(t *testing.T) {
			fdb := &connectSessionTestDB{platform: platform, planID: "basic", customPlatformSlot: platform, credentialErr: pgx.ErrNoRows}
			h := NewConnectSessionHandler(db.New(fdb), "https://app.unipost.dev", nil)
			body := fmt.Sprintf(`{
				"platform": %q,
				"profile_id": "pr_1",
				"external_user_id": "user_123",
				"allow_quickstart_creds": false
			}`, platform)
			req := httptest.NewRequest(http.MethodPost, "/v1/connect/sessions", strings.NewReader(body))
			req = req.WithContext(auth.SetWorkspaceID(req.Context(), "ws_1"))
			rec := httptest.NewRecorder()

			h.Create(rec, req)

			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "workspace is missing "+platform+" platform credentials") {
				t.Fatalf("unexpected body: %s", rec.Body.String())
			}
		})
	}
}

func TestConnectAuthorize_ResolvesOAuthConnectors(t *testing.T) {
	t.Setenv("UNIPOST_ENV", "development")

	cases := []struct {
		platform string
		registry *connect.Registry
		wantURL  string
		wantPart string
	}{
		{
			platform: "tiktok",
			registry: connect.NewRegistry(
				connect.NewTikTokConnector("client-key", "secretXYZ", "https://api.example.com"),
			),
			wantURL:  "https://www.tiktok.com/v2/auth/authorize/",
			wantPart: "client_key=client-key",
		},
		{
			platform: "threads",
			registry: connect.NewRegistry(
				connect.NewThreadsConnector("threads-client", "secretXYZ", "https://api.example.com"),
			),
			wantURL:  "https://threads.net/oauth/authorize",
			wantPart: "client_id=threads-client",
		},
		{
			platform: "facebook",
			registry: connect.NewRegistry(
				connect.NewFacebookConnector("facebook-client", "secretXYZ", "https://api.example.com"),
			),
			wantURL:  "https://www.facebook.com/v22.0/dialog/oauth",
			wantPart: "client_id=facebook-client",
		},
		{
			platform: "pinterest",
			registry: connect.NewRegistry(
				connect.NewPinterestConnector("pinterest-client", "secretXYZ", "https://api.example.com"),
			),
			wantURL:  "https://www.pinterest.com/oauth/",
			wantPart: "client_id=pinterest-client",
		},
	}
	for _, tc := range cases {
		t.Run(tc.platform, func(t *testing.T) {
			fdb := &connectSessionTestDB{platform: tc.platform, allowQuickstart: true, credentialErr: pgx.ErrNoRows}
			h := &ConnectCallbackHandler{
				queries:  db.New(fdb),
				registry: tc.registry,
			}
			req := httptest.NewRequest(http.MethodGet, "/v1/public/connect/sessions/cs_1/authorize?state=state_1", nil)
			req = withChiParam(req, "id", "cs_1")
			rec := httptest.NewRecorder()

			h.Authorize(rec, req)

			if rec.Code != http.StatusFound {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			location := rec.Header().Get("Location")
			if !strings.Contains(location, tc.wantURL) {
				t.Fatalf("location = %q", location)
			}
			if !strings.Contains(location, tc.wantPart) {
				t.Fatalf("location missing connector credentials: %q", location)
			}
		})
	}
}

func TestResolveConnector_BasicIgnoresCredentialsOutsideCustomPlatformSlot(t *testing.T) {
	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatalf("encryptor: %v", err)
	}
	encryptedSecret, err := encryptor.Encrypt("linkedin-secret")
	if err != nil {
		t.Fatalf("encrypt secret: %v", err)
	}
	fdb := &connectSessionTestDB{
		platform:              "linkedin",
		planID:                "basic",
		customPlatformSlot:    "tiktok",
		credentialSecretValue: encryptedSecret,
	}
	h := NewConnectCallbackHandler(
		db.New(fdb),
		encryptor,
		events.NoopBus{},
		connect.NewRegistry(fakeOAuthConnector{platform: "linkedin"}),
		"https://api.example.com",
		nil,
		nil,
	)

	connector, ok, err := h.resolveConnector(context.Background(), "ws_1", "linkedin", true)

	if err != nil {
		t.Fatalf("resolveConnector: %v", err)
	}
	if !ok {
		t.Fatal("expected fallback connector")
	}
	if connector == nil {
		t.Fatal("expected fallback connector")
	}
	if fdb.platformCredentialLookups != 0 {
		t.Fatalf("credential lookups = %d, want 0", fdb.platformCredentialLookups)
	}
}

func TestResolveConnector_NoSubscriptionDoesNotUseWorkspaceCredentials(t *testing.T) {
	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatalf("encryptor: %v", err)
	}
	fdb := &connectSessionTestDB{
		platform:        "linkedin",
		subscriptionErr: pgx.ErrNoRows,
	}
	h := NewConnectCallbackHandler(
		db.New(fdb),
		encryptor,
		events.NoopBus{},
		connect.NewRegistry(fakeOAuthConnector{platform: "linkedin"}),
		"https://api.example.com",
		nil,
		nil,
	)

	connector, ok, err := h.resolveConnector(context.Background(), "ws_1", "linkedin", true)

	if err != nil {
		t.Fatalf("resolveConnector: %v", err)
	}
	if !ok || connector == nil {
		t.Fatal("expected fallback connector")
	}
	if fdb.platformCredentialLookups != 0 {
		t.Fatalf("credential lookups = %d, want 0", fdb.platformCredentialLookups)
	}
}

func TestOAuthCallbackRedirectsConnectSessionState(t *testing.T) {
	fdb := &connectSessionTestDB{platform: "tiktok", allowQuickstart: true}
	h := &OAuthHandler{queries: db.New(fdb)}
	req := httptest.NewRequest(http.MethodGet, "/v1/oauth/callback/tiktok?code=auth-code-1&state=state_1", nil)
	req = withChiParam(req, "platform", "tiktok")
	rec := httptest.NewRecorder()

	h.Callback(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	location := rec.Header().Get("Location")
	if location != "/v1/connect/callback/tiktok?code=auth-code-1&state=state_1" {
		t.Fatalf("location = %q", location)
	}
}

func TestGetConnectSession_CompletedReturnsManagedAccountID(t *testing.T) {
	fdb := &connectSessionTestDB{
		platform:        "instagram",
		status:          "completed",
		completedAcctID: "sa_instagram_123",
		allowQuickstart: true,
	}
	h := NewConnectSessionHandler(db.New(fdb), "https://app.unipost.dev", nil)
	req := httptest.NewRequest(http.MethodGet, "/v1/connect/sessions/cs_1", nil)
	req = req.WithContext(auth.SetWorkspaceID(req.Context(), "ws_1"))
	req = withChiParam(req, "id", "cs_1")
	rec := httptest.NewRecorder()

	h.Get(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Data connectSessionResponse `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if env.Data.Status != "completed" {
		t.Fatalf("status = %q", env.Data.Status)
	}
	if env.Data.ManagedAccountID != "sa_instagram_123" {
		t.Fatalf("managed_account_id = %q", env.Data.ManagedAccountID)
	}
	if env.Data.CompletedSocialAccountID != "sa_instagram_123" {
		t.Fatalf("completed_social_account_id = %q", env.Data.CompletedSocialAccountID)
	}
}

func TestPublicGet_BasicBrandingRequiresMatchingCustomPlatformSlot(t *testing.T) {
	fdb := &connectSessionTestDB{
		platform:           "linkedin",
		planID:             "basic",
		customPlatformSlot: "tiktok",
		profileBranding:    true,
	}
	h := NewConnectSessionHandler(db.New(fdb), "https://app.unipost.dev", nil)
	req := httptest.NewRequest(http.MethodGet, "/v1/public/connect/sessions/cs_1?state=state_1", nil)
	req = withChiParam(req, "id", "cs_1")
	rec := httptest.NewRecorder()

	h.PublicGet(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Data publicConnectSessionResponse `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if env.Data.Branding != nil {
		t.Fatalf("basic branding should be hidden for non-slot platform, got %+v", env.Data.Branding)
	}
}

func TestPublicGet_BasicBrandingShowsOnMatchingCustomPlatformSlot(t *testing.T) {
	fdb := &connectSessionTestDB{
		platform:           "tiktok",
		planID:             "basic",
		customPlatformSlot: "tiktok",
		profileBranding:    true,
	}
	h := NewConnectSessionHandler(db.New(fdb), "https://app.unipost.dev", nil)
	req := httptest.NewRequest(http.MethodGet, "/v1/public/connect/sessions/cs_1?state=state_1", nil)
	req = withChiParam(req, "id", "cs_1")
	rec := httptest.NewRecorder()

	h.PublicGet(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Data publicConnectSessionResponse `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if env.Data.Branding == nil {
		t.Fatal("basic branding should show on the selected custom platform")
	}
	if env.Data.Branding.DisplayName != "TailTales Custom" {
		t.Fatalf("display name = %q", env.Data.Branding.DisplayName)
	}
}

func TestConnectCallbackReusesDisconnectedManagedAccountForExternalUser(t *testing.T) {
	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatalf("encryptor: %v", err)
	}
	fdb := &connectSessionTestDB{
		platform:               "tiktok",
		allowQuickstart:        true,
		credentialErr:          pgx.ErrNoRows,
		activeAccountLookupErr: pgx.ErrNoRows,
		createManagedErr:       fmt.Errorf("duplicate key value violates unique constraint \"social_accounts_managed_unique_idx\""),
		reusedManagedID:        "sa_disconnected_1",
	}
	h := NewConnectCallbackHandler(
		db.New(fdb),
		encryptor,
		events.NoopBus{},
		connect.NewRegistry(fakeOAuthConnector{platform: "tiktok"}),
		"https://api.example.com",
		nil,
		newConnectSessionOwnershipStore(fdb),
	)
	req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/tiktok?code=auth-code&state=state_1", nil)
	req = withChiParam(req, "platform", "tiktok")
	rec := httptest.NewRecorder()

	h.Callback(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if fdb.createManagedCalls != 0 {
		t.Fatalf("CreateManagedSocialAccount calls = %d, want 0", fdb.createManagedCalls)
	}
	if fdb.upsertManagedCalls != 1 {
		t.Fatalf("UpsertManagedSocialAccount calls = %d, want 1", fdb.upsertManagedCalls)
	}
	if fdb.completedAcctID != "sa_disconnected_1" {
		t.Fatalf("completed social account = %q", fdb.completedAcctID)
	}
}

func TestConnectCallback_InstagramSubscribesWithWebhookAccountIDAfterPersistence(t *testing.T) {
	for _, tc := range []struct {
		name          string
		lookupErr     error
		wantSaveOp    string
		wantSavedID   string
		wantUpserts   int
		wantRefreshes int
	}{
		{name: "upsert", lookupErr: pgx.ErrNoRows, wantSaveOp: "upsert", wantSavedID: "sa_upserted_1", wantUpserts: 1},
		{name: "refresh", wantSaveOp: "refresh", wantSavedID: "sa_active_1", wantRefreshes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
			if err != nil {
				t.Fatalf("encryptor: %v", err)
			}
			operations := []string{}
			fdb := &connectSessionTestDB{
				platform:               "instagram",
				allowQuickstart:        true,
				activeAccountLookupErr: tc.lookupErr,
				operationLog:           &operations,
			}
			subscriber := &fakeInstagramWebhookSubscriber{operationLog: &operations}
			h := NewConnectCallbackHandler(
				db.New(fdb),
				encryptor,
				events.NoopBus{},
				connect.NewRegistry(fakeOAuthConnector{platform: "instagram"}),
				"https://api.example.com",
				nil,
				newConnectSessionOwnershipStore(fdb),
			)
			h.instagramWebhookSubscriber = subscriber
			req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/instagram?code=auth-code&state=state_1", nil)
			req = withChiParam(req, "platform", "instagram")
			rec := httptest.NewRecorder()

			h.Callback(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if subscriber.calls != 1 {
				t.Fatalf("subscriber calls = %d, want 1", subscriber.calls)
			}
			if subscriber.accountID != "instagram-professional-user-new" {
				t.Fatalf("subscriber account id = %q", subscriber.accountID)
			}
			if subscriber.accessToken != "access-token" {
				t.Fatalf("subscriber access token = %q", subscriber.accessToken)
			}
			if fdb.completedAcctID != tc.wantSavedID {
				t.Fatalf("completed social account = %q, want %q", fdb.completedAcctID, tc.wantSavedID)
			}
			if fdb.upsertManagedCalls != tc.wantUpserts || fdb.refreshManagedCalls != tc.wantRefreshes {
				t.Fatalf("save calls: upsert=%d refresh=%d, want upsert=%d refresh=%d", fdb.upsertManagedCalls, fdb.refreshManagedCalls, tc.wantUpserts, tc.wantRefreshes)
			}
			var metadata map[string]any
			if err := json.Unmarshal(fdb.savedMetadata, &metadata); err != nil {
				t.Fatalf("decode saved metadata: %v", err)
			}
			if got := metadata["instagram_webhook_user_id"]; got != "instagram-professional-user-new" {
				t.Fatalf("saved instagram_webhook_user_id = %#v", got)
			}
			if got := metadata["username"]; got != "Robyn" {
				t.Fatalf("saved username = %#v", got)
			}
			if want := []string{tc.wantSaveOp, "subscribe"}; !reflect.DeepEqual(operations, want) {
				t.Fatalf("operation order = %v, want %v", operations, want)
			}
		})
	}
}

func TestConnectCallback_InstagramMissingWebhookAccountIDFailsBeforePersistence(t *testing.T) {
	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatalf("encryptor: %v", err)
	}
	fdb := &connectSessionTestDB{
		platform:               "instagram",
		allowQuickstart:        true,
		activeAccountLookupErr: pgx.ErrNoRows,
	}
	subscriber := &fakeInstagramWebhookSubscriber{}
	h := NewConnectCallbackHandler(
		db.New(fdb),
		encryptor,
		events.NoopBus{},
		connect.NewRegistry(fakeOAuthConnector{
			platform: "instagram",
			profile: &connect.Profile{
				ExternalAccountID: "platform-account-new",
				Username:          "Robyn",
				DisplayName:       "Robyn",
			},
		}),
		"https://api.example.com",
		nil,
		nil,
	)
	h.instagramWebhookSubscriber = subscriber
	req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/instagram?code=auth-code&state=state_1", nil)
	req = withChiParam(req, "platform", "instagram")
	rec := httptest.NewRecorder()

	h.Callback(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if fdb.upsertManagedCalls != 0 || fdb.refreshManagedCalls != 0 {
		t.Fatalf("save calls: upsert=%d refresh=%d, want none", fdb.upsertManagedCalls, fdb.refreshManagedCalls)
	}
	if subscriber.calls != 0 {
		t.Fatalf("subscriber calls = %d, want 0", subscriber.calls)
	}
}

func TestConnectCallback_InstagramSubscriptionFailureRequiresReconnect(t *testing.T) {
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatalf("encryptor: %v", err)
	}
	fdb := &connectSessionTestDB{
		platform:               "instagram",
		allowQuickstart:        true,
		activeAccountLookupErr: pgx.ErrNoRows,
	}
	subscriber := &fakeInstagramWebhookSubscriber{err: fmt.Errorf("meta subscription denied access_token=access-token")}
	h := NewConnectCallbackHandler(
		db.New(fdb),
		encryptor,
		events.NoopBus{},
		connect.NewRegistry(fakeOAuthConnector{platform: "instagram"}),
		"https://api.example.com",
		nil,
		newConnectSessionOwnershipStore(fdb),
	)
	h.instagramWebhookSubscriber = subscriber
	req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/instagram?code=auth-code&state=state_1", nil)
	req = withChiParam(req, "platform", "instagram")
	rec := httptest.NewRecorder()

	h.Callback(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if fdb.completedAcctID != "" {
		t.Fatalf("completed social account = %q, want empty", fdb.completedAcctID)
	}
	if fdb.reconnectRequiredCalls != 1 {
		t.Fatalf("reconnect required calls = %d, want 1", fdb.reconnectRequiredCalls)
	}
	if !strings.Contains(rec.Body.String(), "webhook_subscription_failed") {
		t.Fatalf("body = %q, want webhook subscription failure", rec.Body.String())
	}
	for outputName, output := range map[string]string{"response": rec.Body.String(), "logs": logs.String()} {
		if strings.Contains(output, "access-token") || strings.Contains(strings.ToLower(output), "access_token=") {
			t.Fatalf("%s leaked access token: %q", outputName, output)
		}
	}
}

func TestConnectCallback_InstagramWebhookSubscriptionContainmentFailure(t *testing.T) {
	for _, tc := range []struct {
		name             string
		reconnectErr     error
		reconnectRows    int64
		reconnectRowsSet bool
	}{
		{name: "database error", reconnectErr: fmt.Errorf("database echoed access_token=access-token")},
		{name: "zero rows", reconnectRowsSet: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previousLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previousLogger) })

			encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
			if err != nil {
				t.Fatalf("encryptor: %v", err)
			}
			fdb := &connectSessionTestDB{
				platform:                 "instagram",
				allowQuickstart:          true,
				activeAccountLookupErr:   pgx.ErrNoRows,
				reconnectRequiredErr:     tc.reconnectErr,
				reconnectRequiredRows:    tc.reconnectRows,
				reconnectRequiredRowsSet: tc.reconnectRowsSet,
			}
			subscriber := &fakeInstagramWebhookSubscriber{err: fmt.Errorf("meta subscription denied")}
			h := NewConnectCallbackHandler(
				db.New(fdb),
				encryptor,
				events.NoopBus{},
				connect.NewRegistry(fakeOAuthConnector{platform: "instagram"}),
				"https://api.example.com",
				nil,
				newConnectSessionOwnershipStore(fdb),
			)
			h.instagramWebhookSubscriber = subscriber
			req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/instagram?code=auth-code&state=state_1", nil)
			req = withChiParam(req, "platform", "instagram")
			rec := httptest.NewRecorder()

			h.Callback(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "webhook_subscription_containment_failed") {
				t.Fatalf("body = %q, want containment failure", rec.Body.String())
			}
			if fdb.completedAcctID != "" {
				t.Fatalf("completed social account = %q, want empty", fdb.completedAcctID)
			}
			if fdb.reconnectRequiredCalls != 1 {
				t.Fatalf("reconnect required calls = %d, want 1", fdb.reconnectRequiredCalls)
			}
			for outputName, output := range map[string]string{"response": rec.Body.String(), "logs": logs.String()} {
				if strings.Contains(output, "access-token") || strings.Contains(strings.ToLower(output), "access_token=") {
					t.Fatalf("%s leaked access token: %q", outputName, output)
				}
			}
		})
	}
}

func TestConnectCallback_FreePlanRejectsNewManagedUserAfterCap(t *testing.T) {
	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatalf("encryptor: %v", err)
	}
	fdb := &connectSessionTestDB{
		platform:                         "tiktok",
		allowQuickstart:                  true,
		activeAccountLookupErr:           pgx.ErrNoRows,
		managedUserCount:                 3,
		existingExternalUserAccountCount: 0,
		activeManagedAccountCount:        1,
	}
	h := NewConnectCallbackHandler(
		db.New(fdb),
		encryptor,
		events.NoopBus{},
		connect.NewRegistry(fakeOAuthConnector{platform: "tiktok"}),
		"https://api.example.com",
		nil,
		newConnectSessionOwnershipStore(fdb),
	)
	req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/tiktok?code=auth-code&state=state_1", nil)
	req = withChiParam(req, "platform", "tiktok")
	rec := httptest.NewRecorder()

	h.Callback(rec, req)

	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if fdb.upsertManagedCalls != 0 {
		t.Fatalf("UpsertManagedSocialAccount calls = %d, want 0", fdb.upsertManagedCalls)
	}
	if fdb.completedAcctID != "" {
		t.Fatalf("completed social account = %q, want empty", fdb.completedAcctID)
	}
}

func TestConnectCallback_FreePlanRejectsNewManagedAccountAfterCap(t *testing.T) {
	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatalf("encryptor: %v", err)
	}
	fdb := &connectSessionTestDB{
		platform:                                 "tiktok",
		allowQuickstart:                          true,
		activeAccountLookupErr:                   pgx.ErrNoRows,
		managedUserCount:                         1,
		existingExternalUserAccountCount:         1,
		activeManagedAccountCount:                2,
		existingExternalUserPlatformAccountCount: 0,
	}
	h := NewConnectCallbackHandler(
		db.New(fdb),
		encryptor,
		events.NoopBus{},
		connect.NewRegistry(fakeOAuthConnector{platform: "tiktok"}),
		"https://api.example.com",
		nil,
		newConnectSessionOwnershipStore(fdb),
	)
	req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/tiktok?code=auth-code&state=state_1", nil)
	req = withChiParam(req, "platform", "tiktok")
	rec := httptest.NewRecorder()

	h.Callback(rec, req)

	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if fdb.upsertManagedCalls != 0 {
		t.Fatalf("UpsertManagedSocialAccount calls = %d, want 0", fdb.upsertManagedCalls)
	}
	if fdb.completedAcctID != "" {
		t.Fatalf("completed social account = %q, want empty", fdb.completedAcctID)
	}
}

func TestConnectCallbackUsesVerifiedProviderIdentityForEveryOAuthPlatform(t *testing.T) {
	platforms := []string{"twitter", "linkedin", "youtube", "tiktok", "instagram", "threads", "facebook", "pinterest"}
	for _, platformName := range platforms {
		t.Run(platformName, func(t *testing.T) {
			encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
			if err != nil {
				t.Fatal(err)
			}
			profile := &connect.Profile{
				ExternalAccountID: "verified-provider-id",
				WebhookAccountID:  "  verified-instagram-webhook-id  ",
				Username:          "Robyn",
			}
			fdb := &connectSessionTestDB{platform: platformName, allowQuickstart: true}
			store := &fakeManagedOwnershipStore{
				checkDecision: connectownership.Decision{Kind: connectownership.Create},
				saveAccount:   db.SocialAccount{ID: "sa_owned_1"},
			}
			bus := &recordingConnectBus{}
			h := NewConnectCallbackHandler(
				db.New(fdb), encryptor, bus,
				connect.NewRegistry(fakeOAuthConnector{platform: platformName, profile: profile}),
				"https://api.example.com", nil, store,
			)
			subscriber := &fakeInstagramWebhookSubscriber{}
			h.instagramWebhookSubscriber = subscriber
			req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/"+platformName+"?code=auth-code&state=state_1", nil)
			req = withChiParam(req, "platform", platformName)
			rec := httptest.NewRecorder()

			h.Callback(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if store.checkCalls != 1 || store.saveCalls != 1 {
				t.Fatalf("ownership check/save calls = %d/%d, want 1/1", store.checkCalls, store.saveCalls)
			}
			wantProviderIdentity := "verified-provider-id"
			if platformName == "instagram" {
				wantProviderIdentity = "verified-instagram-webhook-id"
			}
			if store.checkKey.WorkspaceID != "ws_1" || store.checkKey.ProfileID != "pr_1" ||
				store.checkKey.Platform != platformName || store.checkKey.ProviderIdentity != wantProviderIdentity ||
				store.checkKey.ExternalUserID != "user_123" {
				t.Fatalf("ownership check key = %+v", store.checkKey)
			}
			if store.saveRequest.WorkspaceID != "ws_1" || store.saveRequest.ProfileID != "pr_1" ||
				store.saveRequest.Platform != platformName || store.saveRequest.ProviderIdentity != wantProviderIdentity ||
				store.saveRequest.ExternalUserID != "user_123" {
				t.Fatalf("ownership save request = %+v", store.saveRequest)
			}
			if fdb.refreshManagedCalls != 0 || fdb.upsertManagedCalls != 0 || fdb.createManagedCalls != 0 {
				t.Fatalf("legacy save calls = refresh %d/upsert %d/create %d", fdb.refreshManagedCalls, fdb.upsertManagedCalls, fdb.createManagedCalls)
			}
			if fdb.completedAcctID != "sa_owned_1" || bus.calls != 1 {
				t.Fatalf("completed account/bus calls = %q/%d", fdb.completedAcctID, bus.calls)
			}
			if platformName == "instagram" {
				if subscriber.calls != 1 || subscriber.accountID != wantProviderIdentity {
					t.Fatalf("Instagram subscriber = calls %d/account %q", subscriber.calls, subscriber.accountID)
				}
			} else if subscriber.calls != 0 {
				t.Fatalf("non-Instagram subscriber calls = %d", subscriber.calls)
			}
		})
	}
}

func TestConnectCallbackRejectsEveryOwnershipConflictWithoutSideEffects(t *testing.T) {
	conflicts := []connectownership.Decision{
		{Kind: connectownership.Conflict, ConflictClass: connectownership.ConflictOwnerBYO, MatchCount: 1},
		{Kind: connectownership.Conflict, ConflictClass: connectownership.ConflictManagedUserMismatch, MatchCount: 1},
		{Kind: connectownership.Conflict, ConflictClass: connectownership.ConflictProfileMismatch, MatchCount: 1},
		{Kind: connectownership.Conflict, ConflictClass: connectownership.ConflictAmbiguousMatches, MatchCount: 2},
	}
	for _, conflict := range conflicts {
		t.Run(string(conflict.ConflictClass), func(t *testing.T) {
			var logs bytes.Buffer
			previousLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previousLogger) })

			encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
			if err != nil {
				t.Fatal(err)
			}
			fdb := &connectSessionTestDB{platform: "instagram", allowQuickstart: true}
			store := &fakeManagedOwnershipStore{checkDecision: conflict}
			bus := &recordingConnectBus{}
			h := NewConnectCallbackHandler(
				db.New(fdb), encryptor, bus,
				connect.NewRegistry(fakeOAuthConnector{platform: "instagram", profile: &connect.Profile{
					ExternalAccountID: "provider-secret",
					WebhookAccountID:  "webhook-secret",
					Username:          "Robyn",
				}}),
				"https://api.example.com", nil, store,
			)
			subscriber := &fakeInstagramWebhookSubscriber{}
			h.instagramWebhookSubscriber = subscriber
			req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/instagram?code=auth-code&state=state_1", nil)
			req = withChiParam(req, "platform", "instagram")
			rec := httptest.NewRecorder()

			h.Callback(rec, req)

			if rec.Code != http.StatusConflict {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if store.saveCalls != 0 || subscriber.calls != 0 || bus.calls != 0 || fdb.completedAcctID != "" {
				t.Fatalf("save/subscribe/publish/completed = %d/%d/%d/%q", store.saveCalls, subscriber.calls, bus.calls, fdb.completedAcctID)
			}
			output := logs.String() + rec.Body.String()
			for _, forbidden := range []string{"provider-secret", "webhook-secret", "user_123", "access-token", "refresh-token"} {
				if strings.Contains(output, forbidden) {
					t.Fatalf("ownership conflict output leaked %q: %s", forbidden, output)
				}
			}
			for _, required := range []string{"workspace_id=ws_1", "platform=instagram", "conflict_class=" + string(conflict.ConflictClass), fmt.Sprintf("match_count=%d", conflict.MatchCount)} {
				if !strings.Contains(logs.String(), required) {
					t.Fatalf("ownership conflict log missing %q: %s", required, logs.String())
				}
			}
		})
	}
}

func TestConnectCallbackLateOwnershipConflictHasZeroDownstreamSideEffects(t *testing.T) {
	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatal(err)
	}
	fdb := &connectSessionTestDB{platform: "instagram", allowQuickstart: true}
	store := &fakeManagedOwnershipStore{
		checkDecision: connectownership.Decision{Kind: connectownership.Create},
		saveErr:       connectownership.ErrOwnershipConflict,
	}
	bus := &recordingConnectBus{}
	h := NewConnectCallbackHandler(
		db.New(fdb), encryptor, bus,
		connect.NewRegistry(fakeOAuthConnector{platform: "instagram"}),
		"https://api.example.com", nil, store,
	)
	subscriber := &fakeInstagramWebhookSubscriber{}
	h.instagramWebhookSubscriber = subscriber
	req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/instagram?code=auth-code&state=state_1", nil)
	req = withChiParam(req, "platform", "instagram")
	rec := httptest.NewRecorder()

	h.Callback(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if store.saveCalls != 1 || subscriber.calls != 0 || bus.calls != 0 || fdb.completedAcctID != "" {
		t.Fatalf("save/subscribe/publish/completed = %d/%d/%d/%q", store.saveCalls, subscriber.calls, bus.calls, fdb.completedAcctID)
	}
}

func TestConnectCallbackRejectsMissingVerifiedProviderIdentity(t *testing.T) {
	for _, tc := range []struct {
		name     string
		platform string
		profile  *connect.Profile
	}{
		{name: "Instagram webhook identity", platform: "instagram", profile: &connect.Profile{ExternalAccountID: "provider-a"}},
		{name: "non-Instagram external account identity", platform: "threads", profile: &connect.Profile{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
			if err != nil {
				t.Fatal(err)
			}
			fdb := &connectSessionTestDB{platform: tc.platform, allowQuickstart: true}
			store := &fakeManagedOwnershipStore{}
			bus := &recordingConnectBus{}
			h := NewConnectCallbackHandler(
				db.New(fdb), encryptor, bus,
				connect.NewRegistry(fakeOAuthConnector{platform: tc.platform, profile: tc.profile}),
				"https://api.example.com", nil, store,
			)
			req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/"+tc.platform+"?code=auth-code&state=state_1", nil)
			req = withChiParam(req, "platform", tc.platform)
			rec := httptest.NewRecorder()

			h.Callback(rec, req)

			if rec.Code != http.StatusBadGateway {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if store.checkCalls != 0 || store.saveCalls != 0 || bus.calls != 0 || fdb.completedAcctID != "" {
				t.Fatalf("check/save/publish/completed = %d/%d/%d/%q", store.checkCalls, store.saveCalls, bus.calls, fdb.completedAcctID)
			}
		})
	}
}

func TestConnectCallbackAllowsExactSameOwnerReconnect(t *testing.T) {
	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatal(err)
	}
	fdb := &connectSessionTestDB{platform: "threads", allowQuickstart: true}
	store := &fakeManagedOwnershipStore{
		checkDecision: connectownership.Decision{Kind: connectownership.Reconnect, AccountID: "sa_existing"},
		saveAccount:   db.SocialAccount{ID: "sa_existing"},
	}
	h := NewConnectCallbackHandler(
		db.New(fdb), encryptor, events.NoopBus{},
		connect.NewRegistry(fakeOAuthConnector{platform: "threads"}),
		"https://api.example.com", nil, store,
	)
	req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/threads?code=auth-code&state=state_1", nil)
	req = withChiParam(req, "platform", "threads")
	rec := httptest.NewRecorder()

	h.Callback(rec, req)

	if rec.Code != http.StatusOK || store.saveCalls != 1 || fdb.completedAcctID != "sa_existing" {
		t.Fatalf("status/save/completed = %d/%d/%q body=%s", rec.Code, store.saveCalls, fdb.completedAcctID, rec.Body.String())
	}
}

func TestConnectCallbackUsesSingleAuthoritativeWorkspaceResolution(t *testing.T) {
	t.Run("transient redundant lookup cannot bypass managed user quota", func(t *testing.T) {
		encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
		if err != nil {
			t.Fatal(err)
		}
		fdb := &connectSessionTestDB{
			platform:                         "threads",
			allowQuickstart:                  true,
			profileLookupErrAfterFirst:       true,
			managedUserCount:                 3,
			existingExternalUserAccountCount: 0,
		}
		store := &fakeManagedOwnershipStore{
			checkDecision: connectownership.Decision{Kind: connectownership.Create},
			saveAccount:   db.SocialAccount{ID: "sa_must_not_save"},
		}
		bus := &recordingConnectBus{}
		h := NewConnectCallbackHandler(
			db.New(fdb), encryptor, bus,
			connect.NewRegistry(fakeOAuthConnector{platform: "threads"}),
			"https://api.example.com", nil, store,
		)
		req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/threads?code=auth-code&state=state_1", nil)
		req = withChiParam(req, "platform", "threads")
		rec := httptest.NewRecorder()

		h.Callback(rec, req)

		if rec.Code != http.StatusPaymentRequired {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		if fdb.profileLookupCalls != 1 {
			t.Fatalf("GetProfile calls = %d, want one authoritative resolution", fdb.profileLookupCalls)
		}
		if store.saveCalls != 0 || bus.calls != 0 || fdb.completedAcctID != "" {
			t.Fatalf("save/publish/completed = %d/%d/%q", store.saveCalls, bus.calls, fdb.completedAcctID)
		}
	})

	t.Run("account connected event always uses resolved workspace", func(t *testing.T) {
		encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
		if err != nil {
			t.Fatal(err)
		}
		fdb := &connectSessionTestDB{
			platform:                   "threads",
			allowQuickstart:            true,
			profileLookupErrAfterFirst: true,
		}
		store := &fakeManagedOwnershipStore{
			checkDecision: connectownership.Decision{Kind: connectownership.Create},
			saveAccount:   db.SocialAccount{ID: "sa_owned_1"},
		}
		bus := &recordingConnectBus{}
		h := NewConnectCallbackHandler(
			db.New(fdb), encryptor, bus,
			connect.NewRegistry(fakeOAuthConnector{platform: "threads"}),
			"https://api.example.com", nil, store,
		)
		req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/threads?code=auth-code&state=state_1", nil)
		req = withChiParam(req, "platform", "threads")
		rec := httptest.NewRecorder()

		h.Callback(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		if fdb.profileLookupCalls != 1 {
			t.Fatalf("GetProfile calls = %d, want one authoritative resolution", fdb.profileLookupCalls)
		}
		if bus.calls != 1 || bus.workspaceID != "ws_1" || bus.workspaceID == "pr_1" {
			t.Fatalf("event calls/workspace = %d/%q, want 1/ws_1", bus.calls, bus.workspaceID)
		}
	})
}

func TestConnectCallbackManagedSharingUsesCanonicalIdentityAndFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		platformName         string
		profile              *connect.Profile
		sharingBlocked       bool
		sharingErr           error
		wantStatus           int
		wantProviderIdentity string
	}{
		{
			name:         "Instagram violation uses verified webhook identity",
			platformName: "instagram",
			profile: &connect.Profile{
				ExternalAccountID: "instagram-business-secret",
				WebhookAccountID:  "  instagram-webhook-secret  ",
			},
			sharingBlocked:       true,
			wantStatus:           http.StatusConflict,
			wantProviderIdentity: "instagram-webhook-secret",
		},
		{
			name:                 "non-Instagram lookup outage fails closed",
			platformName:         "threads",
			profile:              &connect.Profile{ExternalAccountID: "provider-secret"},
			sharingErr:           fmt.Errorf("database outage containing provider-secret user_123 access-token"),
			wantStatus:           http.StatusInternalServerError,
			wantProviderIdentity: "provider-secret",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previousLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previousLogger) })

			encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
			if err != nil {
				t.Fatal(err)
			}
			fdb := &connectSessionTestDB{
				platform:              tc.platformName,
				allowQuickstart:       true,
				managedSharingBlocked: tc.sharingBlocked,
				managedSharingErr:     tc.sharingErr,
			}
			store := &fakeManagedOwnershipStore{
				checkDecision: connectownership.Decision{Kind: connectownership.Create},
				saveAccount:   db.SocialAccount{ID: "sa_must_not_save"},
			}
			bus := &recordingConnectBus{}
			h := NewConnectCallbackHandler(
				db.New(fdb), encryptor, bus,
				connect.NewRegistry(fakeOAuthConnector{platform: tc.platformName, profile: tc.profile}),
				"https://api.example.com", nil, store,
			)
			subscriber := &fakeInstagramWebhookSubscriber{}
			h.instagramWebhookSubscriber = subscriber
			req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/"+tc.platformName+"?code=auth-code&state=state_1", nil)
			req = withChiParam(req, "platform", tc.platformName)
			rec := httptest.NewRecorder()

			h.Callback(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d, body = %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.sharingBlocked && !strings.Contains(rec.Body.String(), accountNotAvailableOnFreePlanMessage) {
				t.Fatalf("sharing violation body = %q", rec.Body.String())
			}
			if fdb.managedSharingCalls != 1 || fdb.managedSharingWorkspaceID != "ws_1" ||
				fdb.managedSharingPlatform != tc.platformName || fdb.managedSharingProviderIdentity != tc.wantProviderIdentity {
				t.Fatalf("sharing calls/scope = %d/%q/%q/%q", fdb.managedSharingCalls, fdb.managedSharingWorkspaceID, fdb.managedSharingPlatform, fdb.managedSharingProviderIdentity)
			}
			if store.saveCalls != 0 || subscriber.calls != 0 || bus.calls != 0 || fdb.completedAcctID != "" {
				t.Fatalf("save/subscribe/publish/completed = %d/%d/%d/%q", store.saveCalls, subscriber.calls, bus.calls, fdb.completedAcctID)
			}
			output := logs.String() + rec.Body.String()
			for _, forbidden := range []string{"instagram-business-secret", "instagram-webhook-secret", "provider-secret", "user_123", "access-token"} {
				if strings.Contains(output, forbidden) {
					t.Fatalf("sharing failure leaked %q: %s", forbidden, output)
				}
			}
		})
	}
}

func TestConnectCallbackCompletionClaimFailureHasNoSuccessSideEffects(t *testing.T) {
	for _, tc := range []struct {
		name       string
		claimErr   error
		wantStatus int
	}{
		{
			name:       "database error",
			claimErr:   fmt.Errorf("completion failed containing provider-secret user_123 access-token"),
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "concurrent loser",
			claimErr:   pgx.ErrNoRows,
			wantStatus: http.StatusConflict,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previousLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previousLogger) })

			encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
			if err != nil {
				t.Fatal(err)
			}
			fdb := &connectSessionTestDB{
				platform:           "threads",
				allowQuickstart:    true,
				completionClaimErr: tc.claimErr,
			}
			store := &fakeManagedOwnershipStore{
				checkDecision: connectownership.Decision{Kind: connectownership.Create},
				saveAccount:   db.SocialAccount{ID: "sa_saved_before_claim"},
			}
			bus := &recordingConnectBus{}
			h := NewConnectCallbackHandler(
				db.New(fdb), encryptor, bus,
				connect.NewRegistry(fakeOAuthConnector{platform: "threads", profile: &connect.Profile{ExternalAccountID: "provider-secret"}}),
				"https://api.example.com", nil, store,
			)
			req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/threads?code=auth-code&state=state_1", nil)
			req = withChiParam(req, "platform", "threads")
			rec := httptest.NewRecorder()

			h.Callback(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d, body = %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if store.saveCalls != 1 || fdb.completionClaimCalls != 1 {
				t.Fatalf("save/completion calls = %d/%d, want 1/1", store.saveCalls, fdb.completionClaimCalls)
			}
			if bus.calls != 0 || fdb.completedAcctID != "" {
				t.Fatalf("publish/completed = %d/%q, want zero/empty", bus.calls, fdb.completedAcctID)
			}
			output := logs.String() + rec.Body.String()
			for _, forbidden := range []string{"provider-secret", "user_123", "access-token"} {
				if strings.Contains(output, forbidden) {
					t.Fatalf("completion failure leaked %q: %s", forbidden, output)
				}
			}
		})
	}
}

func TestConnectCallbackConcurrentCompletionPublishesOnlyWinner(t *testing.T) {
	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatal(err)
	}
	fdb := &connectSessionTestDB{
		platform:        "threads",
		allowQuickstart: true,
	}
	bus := &recordingConnectBus{}
	recorders := []*httptest.ResponseRecorder{httptest.NewRecorder(), httptest.NewRecorder()}
	stores := []*fakeManagedOwnershipStore{
		{checkDecision: connectownership.Decision{Kind: connectownership.Create}, saveAccount: db.SocialAccount{ID: "sa_concurrent"}},
		{checkDecision: connectownership.Decision{Kind: connectownership.Reconnect, AccountID: "sa_concurrent"}, saveAccount: db.SocialAccount{ID: "sa_concurrent"}},
	}

	var wait sync.WaitGroup
	for index := range recorders {
		index := index
		wait.Add(1)
		go func() {
			defer wait.Done()
			h := NewConnectCallbackHandler(
				db.New(fdb), encryptor, bus,
				connect.NewRegistry(fakeOAuthConnector{platform: "threads", profile: &connect.Profile{ExternalAccountID: "provider-concurrent"}}),
				"https://api.example.com", nil, stores[index],
			)
			req := httptest.NewRequest(http.MethodGet, "/v1/connect/callback/threads?code=auth-code&state=state_1", nil)
			req = withChiParam(req, "platform", "threads")
			h.Callback(recorders[index], req)
		}()
	}
	wait.Wait()

	statusCounts := map[int]int{}
	for _, recorder := range recorders {
		statusCounts[recorder.Code]++
	}
	if statusCounts[http.StatusOK] != 1 || statusCounts[http.StatusConflict] != 1 {
		t.Fatalf("status counts = %#v, want one 200 and one 409", statusCounts)
	}
	if bus.calls != 1 || bus.workspaceID != "ws_1" {
		t.Fatalf("event calls/workspace = %d/%q, want 1/ws_1", bus.calls, bus.workspaceID)
	}
	if fdb.completionClaimCalls != 1 || fdb.completedAcctID != "sa_concurrent" {
		t.Fatalf("completion calls/account = %d/%q", fdb.completionClaimCalls, fdb.completedAcctID)
	}
	if stores[0].saveCalls+stores[1].saveCalls != 1 {
		t.Fatal("duplicate callback saved account")
	}
}

type fakeManagedOwnershipStore struct {
	checkDecision connectownership.Decision
	checkErr      error
	saveAccount   db.SocialAccount
	saveErr       error
	checkCalls    int
	saveCalls     int
	checkKey      connectownership.OwnershipKey
	saveRequest   connectownership.SaveRequest
}

type connectSessionOwnershipStore struct {
	database *connectSessionTestDB
}

func newConnectSessionOwnershipStore(database *connectSessionTestDB) *connectSessionOwnershipStore {
	return &connectSessionOwnershipStore{database: database}
}

func (s *connectSessionOwnershipStore) Check(context.Context, connectownership.OwnershipKey) (connectownership.Decision, error) {
	switch s.database.activeAccountLookupErr {
	case nil:
		return connectownership.Decision{Kind: connectownership.Reconnect, AccountID: "sa_active_1"}, nil
	case pgx.ErrNoRows:
		return connectownership.Decision{Kind: connectownership.Create}, nil
	default:
		return connectownership.Decision{}, s.database.activeAccountLookupErr
	}
}

func (s *connectSessionOwnershipStore) Save(ctx context.Context, request connectownership.SaveRequest) (db.SocialAccount, error) {
	queries := db.New(s.database)
	if s.database.activeAccountLookupErr == nil {
		request.Refresh.ID = "sa_active_1"
		return queries.RefreshConnectedSocialAccount(ctx, request.Refresh)
	}
	return queries.UpsertManagedSocialAccount(ctx, request.Upsert)
}

func (f *fakeManagedOwnershipStore) Check(_ context.Context, key connectownership.OwnershipKey) (connectownership.Decision, error) {
	f.checkCalls++
	f.checkKey = key
	return f.checkDecision, f.checkErr
}

func (f *fakeManagedOwnershipStore) Save(_ context.Context, request connectownership.SaveRequest) (db.SocialAccount, error) {
	f.saveCalls++
	f.saveRequest = request
	return f.saveAccount, f.saveErr
}

type recordingConnectBus struct {
	mu          sync.Mutex
	calls       int
	workspaceID string
	event       string
}

func (b *recordingConnectBus) Publish(_ context.Context, workspaceID, event string, _ any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls++
	b.workspaceID = workspaceID
	b.event = event
}

type connectSessionTestDB struct {
	mu                             sync.Mutex
	platform                       string
	status                         string
	completedAcctID                string
	allowQuickstart                bool
	planID                         string
	subscriptionErr                error
	customPlatformSlot             string
	profileBranding                bool
	credentialSecretValue          string
	credentialErr                  error
	platformCredentialLookups      int
	activeAccountLookupErr         error
	createManagedErr               error
	reusedManagedID                string
	createManagedCalls             int
	upsertManagedCalls             int
	refreshManagedCalls            int
	createConnectSessionCalls      int
	setSessionXAppModeCalls        int
	reconnectRequiredCalls         int
	reconnectRequiredErr           error
	reconnectRequiredRows          int64
	reconnectRequiredRowsSet       bool
	xAppMode                       pgtype.Text
	savedMetadata                  []byte
	operationLog                   *[]string
	profileLookupCalls             int
	profileLookupErrAfterFirst     bool
	managedSharingCalls            int
	managedSharingWorkspaceID      string
	managedSharingPlatform         string
	managedSharingProviderIdentity string
	managedSharingBlocked          bool
	managedSharingErr              error
	callbackClaimed                bool
	cancelOnClaim                  context.CancelFunc
	cancellationErr                error
	failureCode                    string
	failureTime                    pgtype.Timestamptz
	returnURL                      pgtype.Text
	completionClaimCalls           int
	completionClaimErr             error
	completionClaimed              bool
	completionRaceParticipants     int
	completionRaceArrived          int
	completionRaceRelease          chan struct{}

	managedUserCount                         int32
	existingExternalUserAccountCount         int32
	activeManagedAccountCount                int32
	existingExternalUserPlatformAccountCount int32
}

func (f *connectSessionTestDB) Exec(_ context.Context, query string, args ...interface{}) (pgconn.CommandTag, error) {
	if strings.Contains(query, "-- name: ClaimConnectSessionCallback") {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.callbackClaimed || f.completionClaimed || f.statusOrDefault() != "pending" {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		f.callbackClaimed = true
		if f.cancelOnClaim != nil {
			f.cancelOnClaim()
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	if strings.Contains(query, "-- name: RecordConnectSessionFailure") {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.statusOrDefault() != "pending" || f.completionClaimed {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		terminal, _ := args[0].(bool)
		if terminal {
			f.status = "failed"
		} else {
			f.callbackClaimed = false
		}
		f.failureCode, _ = args[1].(string)
		f.failureTime = pgtype.Timestamptz{Time: time.Now(), Valid: true}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	if strings.Contains(query, "-- name: MarkSocialAccountReconnectRequired") {
		f.reconnectRequiredCalls++
		if f.reconnectRequiredErr != nil {
			return pgconn.CommandTag{}, f.reconnectRequiredErr
		}
		rows := int64(1)
		if f.reconnectRequiredRowsSet {
			rows = f.reconnectRequiredRows
		}
		return pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", rows)), nil
	}
	return pgconn.CommandTag{}, nil
}

func (f *connectSessionTestDB) Query(context.Context, string, ...interface{}) (pgx.Rows, error) {
	return nil, fmt.Errorf("unexpected Query")
}

func (f *connectSessionTestDB) QueryRow(ctx context.Context, query string, args ...interface{}) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: GetProfile"):
		f.mu.Lock()
		f.profileLookupCalls++
		profileLookupFailed := f.profileLookupErrAfterFirst && f.profileLookupCalls > 1
		f.mu.Unlock()
		if profileLookupFailed {
			return scanRow{err: fmt.Errorf("transient profile lookup failure")}
		}
		now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
		logoURL := pgtype.Text{}
		displayName := pgtype.Text{}
		primaryColor := pgtype.Text{}
		if f.profileBranding {
			logoURL = pgtype.Text{String: "https://cdn.example.com/logo.png", Valid: true}
			displayName = pgtype.Text{String: "TailTales Custom", Valid: true}
			primaryColor = pgtype.Text{String: "#10b981", Valid: true}
		}
		return scanRow{values: []any{
			"pr_1", "TailTales", now, now, logoURL, displayName, primaryColor, "ws_1", false, pgtype.Text{},
		}}
	case strings.Contains(query, "-- name: GetSubscriptionByWorkspace"):
		if f.subscriptionErr != nil {
			return scanRow{err: f.subscriptionErr}
		}
		planID := f.planID
		if planID == "" {
			planID = "free"
		}
		return scanRow{values: []any{
			"sub_1",
			planID,
			pgtype.Text{},
			pgtype.Text{},
			"active",
			pgtype.Timestamptz{},
			pgtype.Timestamptz{},
			pgtype.Bool{},
			pgtype.Timestamptz{},
			pgtype.Timestamptz{},
			false,
			"ws_1",
		}}
	case strings.Contains(query, "-- name: ExistsActiveAccountInOtherWorkspaceByProviderIdentity"):
		f.mu.Lock()
		f.managedSharingCalls++
		f.managedSharingWorkspaceID = stringArg(args, 0)
		f.managedSharingPlatform = stringArg(args, 1)
		f.managedSharingProviderIdentity = stringArg(args, 2)
		sharingErr := f.managedSharingErr
		sharingBlocked := f.managedSharingBlocked
		f.mu.Unlock()
		if sharingErr != nil {
			return scanRow{err: sharingErr}
		}
		return scanRow{values: []any{sharingBlocked}}
	case strings.Contains(query, "-- name: GetWorkspace"):
		now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
		customPlatformSlot := pgtype.Text{}
		if f.customPlatformSlot != "" {
			customPlatformSlot = pgtype.Text{String: f.customPlatformSlot, Valid: true}
		}
		return scanRow{values: []any{
			"ws_1",
			"user_1",
			"Workspace",
			pgtype.Int4{},
			now,
			now,
			[]string{"publishing"},
			customPlatformSlot,
		}}
	case strings.Contains(query, "-- name: GetPlatformCredential"):
		f.platformCredentialLookups++
		if f.credentialErr != nil {
			return scanRow{err: f.credentialErr}
		}
		secret := f.credentialSecretValue
		if secret == "" {
			secret = "encrypted-secret"
		}
		now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
		return scanRow{values: []any{
			"pc_1", f.platform, "client-id", secret, now, "ws_1",
			pgtype.Text{}, pgtype.Text{}, pgtype.Text{},
		}}
	case strings.Contains(query, "-- name: CreateConnectSession"):
		f.createConnectSessionCalls++
		platform, _ := args[1].(string)
		externalUserID, _ := args[2].(string)
		externalEmail, _ := args[3].(pgtype.Text)
		returnURL, _ := args[4].(pgtype.Text)
		oauthState, _ := args[5].(string)
		pkceVerifier, _ := args[6].(pgtype.Text)
		expiresAt, _ := args[7].(pgtype.Timestamptz)
		allowQuickstart, _ := args[8].(bool)
		if len(args) > 9 {
			f.xAppMode, _ = args[9].(pgtype.Text)
		}
		return f.connectSessionRow(platform, "pending", "", externalUserID, externalEmail, returnURL, oauthState, pkceVerifier, expiresAt, allowQuickstart)
	case strings.Contains(query, "-- name: GetConnectSessionByIDOnly"):
		return f.connectSessionRow(f.platform, f.statusOrDefault(), f.completedAcctID, "user_123", pgtype.Text{}, f.returnURL, "state_1", pgtype.Text{}, futureTimestamptz(), f.allowQuickstart)
	case strings.Contains(query, "-- name: GetConnectSessionByOAuthState"):
		f.mu.Lock()
		completedAcctID := f.completedAcctID
		status := f.statusOrDefault()
		f.mu.Unlock()
		return f.connectSessionRow(f.platform, status, completedAcctID, "user_123", pgtype.Text{}, f.returnURL, "state_1", pgtype.Text{}, futureTimestamptz(), f.allowQuickstart)
	case strings.Contains(query, "-- name: SetConnectSessionXAppModeIfNull"):
		f.setSessionXAppModeCalls++
		if f.xAppMode.Valid {
			return scanRow{err: pgx.ErrNoRows}
		}
		f.xAppMode, _ = args[1].(pgtype.Text)
		return f.connectSessionRow(f.platform, f.statusOrDefault(), f.completedAcctID, "user_123", pgtype.Text{}, f.returnURL, "state_1", pgtype.Text{}, futureTimestamptz(), f.allowQuickstart)
	case strings.Contains(query, "-- name: FindActiveManagedSocialAccountByExternalAccount"):
		if f.activeAccountLookupErr != nil {
			return scanRow{err: f.activeAccountLookupErr}
		}
		return f.socialAccountRow("sa_active_1", f.platform, "platform-account-old", "user_123", "active")
	case strings.Contains(query, "-- name: CountManagedUsersByWorkspace"):
		return scanRow{values: []any{f.managedUserCount}}
	case strings.Contains(query, "-- name: CountManagedAccountsByWorkspaceAndExternalUser"):
		return scanRow{values: []any{f.existingExternalUserAccountCount}}
	case strings.Contains(query, "-- name: CountActiveManagedAccountsByWorkspace"):
		return scanRow{values: []any{f.activeManagedAccountCount}}
	case strings.Contains(query, "-- name: CountManagedAccountsByWorkspaceExternalUserAndPlatform"):
		return scanRow{values: []any{f.existingExternalUserPlatformAccountCount}}
	case strings.Contains(query, "-- name: CreateManagedSocialAccount"):
		f.createManagedCalls++
		if f.createManagedErr != nil {
			return scanRow{err: f.createManagedErr}
		}
		return f.socialAccountRow("sa_created_1", f.platform, stringArg(args, 5), pgTextString(args, 11), "active")
	case strings.Contains(query, "-- name: RefreshConnectedSocialAccount"):
		f.refreshManagedCalls++
		f.captureSavedMetadata(args, 6)
		f.appendOperation("refresh")
		return f.socialAccountRow(stringArg(args, 13), f.platform, stringArg(args, 3), pgTextString(args, 10), "active")
	case strings.Contains(query, "-- name: UpsertManagedSocialAccount"):
		f.upsertManagedCalls++
		f.captureSavedMetadata(args, 8)
		f.appendOperation("upsert")
		if len(args) > 13 {
			f.xAppMode, _ = args[13].(pgtype.Text)
		}
		id := f.reusedManagedID
		if id == "" {
			id = "sa_upserted_1"
		}
		return f.socialAccountRow(id, f.platform, stringArg(args, 5), pgTextString(args, 11), "active")
	case strings.Contains(query, "-- name: MarkConnectSessionCancelled"):
		if ctx.Err() != nil {
			return scanRow{err: ctx.Err()}
		}
		if f.cancellationErr != nil {
			return scanRow{err: f.cancellationErr}
		}
		f.status = "cancelled"
		return f.connectSessionRow(f.platform, "cancelled", "", "user_123", pgtype.Text{}, f.returnURL, "state_1", pgtype.Text{}, futureTimestamptz(), f.allowQuickstart)
	case strings.Contains(query, "-- name: MarkConnectSessionCompleted"):
		return f.completeConnectSessionRow(args)
	default:
		return scanRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

func (f *connectSessionTestDB) completeConnectSessionRow(args []interface{}) pgx.Row {
	f.mu.Lock()
	f.completionClaimCalls++
	release := f.completionRaceRelease
	if f.completionRaceParticipants > 0 {
		f.completionRaceArrived++
		if f.completionRaceArrived == f.completionRaceParticipants {
			close(release)
		}
	}
	f.mu.Unlock()

	if release != nil {
		<-release
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.completionClaimErr != nil {
		return scanRow{err: f.completionClaimErr}
	}
	if f.completionClaimed {
		return scanRow{err: pgx.ErrNoRows}
	}
	f.completionClaimed = true
	if len(args) > 1 {
		if completedID, ok := args[1].(pgtype.Text); ok && completedID.Valid {
			f.completedAcctID = completedID.String
		}
	}
	return f.connectSessionRow(f.platform, "completed", f.completedAcctID, "user_123", pgtype.Text{}, f.returnURL, "state_1", pgtype.Text{}, futureTimestamptz(), f.allowQuickstart)
}

func (f *connectSessionTestDB) captureSavedMetadata(args []interface{}, index int) {
	if index >= len(args) {
		return
	}
	metadata, _ := args[index].([]byte)
	f.savedMetadata = append(f.savedMetadata[:0], metadata...)
}

func (f *connectSessionTestDB) appendOperation(operation string) {
	if f.operationLog != nil {
		*f.operationLog = append(*f.operationLog, operation)
	}
}

func (f *connectSessionTestDB) statusOrDefault() string {
	if f.status != "" {
		return f.status
	}
	return "pending"
}

func (f *connectSessionTestDB) connectSessionRow(platform, status, completedAcctID, externalUserID string, externalEmail, returnURL pgtype.Text, oauthState string, pkceVerifier pgtype.Text, expiresAt pgtype.Timestamptz, allowQuickstart bool) scanRow {
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	completedID := pgtype.Text{}
	completedAt := pgtype.Timestamptz{}
	if completedAcctID != "" {
		completedID = pgtype.Text{String: completedAcctID, Valid: true}
		completedAt = now
	}
	return scanRow{values: []any{
		"cs_1",
		"pr_1",
		platform,
		externalUserID,
		externalEmail,
		returnURL,
		status,
		completedID,
		oauthState,
		pkceVerifier,
		expiresAt,
		now,
		completedAt,
		allowQuickstart,
		f.xAppMode,
		pgtype.Timestamptz{},
		pgtype.Text{String: f.failureCode, Valid: f.failureCode != ""},
		f.failureTime,
	}}
}

func (f *connectSessionTestDB) socialAccountRow(id, platform, externalAccountID, externalUserID, status string) scanRow {
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	accountName := pgtype.Text{String: "Robyn", Valid: true}
	externalUser := pgtype.Text{String: externalUserID, Valid: externalUserID != ""}
	sessionID := pgtype.Text{String: "cs_1", Valid: true}
	return scanRow{values: []any{
		id,
		"pr_1",
		platform,
		"encrypted-access",
		pgtype.Text{String: "encrypted-refresh", Valid: true},
		futureTimestamptz(),
		externalAccountID,
		accountName,
		pgtype.Text{},
		now,
		pgtype.Timestamptz{},
		[]byte(`{"username":"Robyn"}`),
		[]string{"user.info.basic"},
		status,
		"managed",
		sessionID,
		externalUser,
		pgtype.Text{},
		now,
		f.xAppMode,
		now, // last_connected_at: a connect save stamps the authorized time
	}}
}

type scanRow struct {
	values []any
	err    error
}

func (r scanRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) < len(r.values) || len(dest)-len(r.values) > 2 {
		return fmt.Errorf("scan destination count %d != values count %d", len(dest), len(r.values))
	}
	for _, trailing := range dest[len(r.values):] {
		target := reflect.ValueOf(trailing)
		if target.Kind() != reflect.Ptr || target.IsNil() {
			return fmt.Errorf("unexpected trailing scan destination %T", trailing)
		}
		// Trailing destinations cover columns newer than a fake's value list:
		// x_app_mode (pgtype.Text) and last_connected_at (pgtype.Timestamptz,
		// migration 137). They scan as NULL/zero values.
		switch target.Elem().Type() {
		case reflect.TypeOf(pgtype.Text{}), reflect.TypeOf(pgtype.Timestamptz{}):
		default:
			return fmt.Errorf("unexpected trailing scan destination %T", trailing)
		}
	}
	for i, value := range r.values {
		if value == nil {
			continue
		}
		target := reflect.ValueOf(dest[i])
		if target.Kind() != reflect.Ptr || target.IsNil() {
			return fmt.Errorf("scan destination %d is not a pointer", i)
		}
		source := reflect.ValueOf(value)
		if source.Type().AssignableTo(target.Elem().Type()) {
			target.Elem().Set(source)
			continue
		}
		if source.Type().ConvertibleTo(target.Elem().Type()) {
			target.Elem().Set(source.Convert(target.Elem().Type()))
			continue
		}
		return fmt.Errorf("cannot scan %T into %T", value, dest[i])
	}
	return nil
}

func withChiParam(req *http.Request, key, value string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add(key, value)
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
}

func futureTimestamptz() pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: time.Now().Add(30 * time.Minute), Valid: true}
}

func stringArg(args []interface{}, index int) string {
	if index >= len(args) {
		return ""
	}
	value, _ := args[index].(string)
	return value
}

func pgTextString(args []interface{}, index int) string {
	if index >= len(args) {
		return ""
	}
	value, _ := args[index].(pgtype.Text)
	if !value.Valid {
		return ""
	}
	return value.String
}

type fakeOAuthConnector struct {
	platform    string
	profile     *connect.Profile
	exchangeErr error
	profileErr  error
}

type fakeInstagramWebhookSubscriber struct {
	calls        int
	accountID    string
	accessToken  string
	err          error
	operationLog *[]string
}

func (f *fakeInstagramWebhookSubscriber) Subscribe(_ context.Context, accountID, accessToken string) error {
	f.calls++
	f.accountID = accountID
	f.accessToken = accessToken
	if f.operationLog != nil {
		*f.operationLog = append(*f.operationLog, "subscribe")
	}
	return f.err
}

func (f fakeOAuthConnector) Platform() string {
	return f.platform
}

func (f fakeOAuthConnector) AuthorizeURL(connect.SessionView) (string, error) {
	return "https://auth.example.com", nil
}

func (f fakeOAuthConnector) ExchangeCode(context.Context, connect.SessionView, string) (*connect.TokenSet, error) {
	if f.exchangeErr != nil {
		return nil, f.exchangeErr
	}
	return &connect.TokenSet{
		AccessToken:  "access-token",
		RefreshToken: "refresh-token",
		ExpiresAt:    time.Now().Add(time.Hour),
		Scopes:       []string{"user.info.basic"},
	}, nil
}

func (f fakeOAuthConnector) FetchProfile(context.Context, string) (*connect.Profile, error) {
	if f.profileErr != nil {
		return nil, f.profileErr
	}
	if f.profile != nil {
		return f.profile, nil
	}
	profile := &connect.Profile{
		ExternalAccountID: "platform-account-new",
		Username:          "Robyn",
		DisplayName:       "Robyn",
	}
	if f.platform == "instagram" {
		profile.WebhookAccountID = "instagram-professional-user-new"
	}
	return profile, nil
}

func (f fakeOAuthConnector) Refresh(context.Context, string) (*connect.TokenSet, error) {
	return nil, fmt.Errorf("unexpected refresh")
}

func TestConnectOwnershipFailureIsVisibleWhilePolling(t *testing.T) {
	fdb := &connectSessionTestDB{platform: "youtube", allowQuickstart: true}
	writer := &recordingOutcomeWriter{}
	store := &fakeManagedOwnershipStore{checkDecision: connectownership.Decision{Kind: connectownership.Conflict, ConflictClass: connectownership.ConflictOwnerBYO, MatchCount: 1}}
	h := newOutcomeCallbackTestHandler(t, fdb, fakeOAuthConnector{platform: "youtube"}, writer, store)
	rec := runOutcomeCallback(h, "youtube", "code=auth-code&state=state_1")
	if rec.Code != http.StatusConflict {
		t.Fatalf("callback status=%d", rec.Code)
	}
	poll := httptest.NewRecorder()
	req := withChiParam(httptest.NewRequest(http.MethodGet, "/v1/connect/sessions/cs_1", nil), "id", "cs_1")
	req = req.WithContext(auth.SetWorkspaceID(req.Context(), "ws_1"))
	NewConnectSessionHandler(db.New(fdb), "https://app.example.com", nil).Get(poll, req)
	var body struct {
		Data struct {
			Status    string     `json:"status"`
			ErrorCode string     `json:"error_code"`
			FailedAt  *time.Time `json:"failed_at"`
		} `json:"data"`
	}
	if err := json.Unmarshal(poll.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if poll.Code != 200 || body.Data.Status != "failed" || body.Data.ErrorCode != "account_ownership_conflict" || body.Data.FailedAt == nil {
		t.Fatalf("poll=%d %s", poll.Code, poll.Body.String())
	}
	if store.saveCalls != 0 || fdb.completedAcctID != "" {
		t.Fatal("ownership failure changed account")
	}
}

func TestConnectOwnershipConflictRedirectAndPublicFailure(t *testing.T) {
	fdb := &connectSessionTestDB{platform: "youtube", allowQuickstart: true, returnURL: pgtype.Text{String: "https://customer.example/return?source=pilot", Valid: true}}
	writer := &recordingOutcomeWriter{}
	store := &fakeManagedOwnershipStore{checkDecision: connectownership.Decision{Kind: connectownership.Conflict, ConflictClass: connectownership.ConflictOwnerBYO, MatchCount: 1}}
	h := newOutcomeCallbackTestHandler(t, fdb, fakeOAuthConnector{platform: "youtube"}, writer, store)
	rec := runOutcomeCallback(h, "youtube", "code=auth-code&state=state_1")
	if rec.Code != 302 || !strings.Contains(rec.Header().Get("Location"), "connect_status=error") || !strings.Contains(rec.Header().Get("Location"), "reason=account_ownership_conflict") || !strings.Contains(rec.Header().Get("Location"), "source=pilot") {
		t.Fatalf("redirect=%d %s", rec.Code, rec.Header().Get("Location"))
	}
	poll := httptest.NewRecorder()
	req := withChiParam(httptest.NewRequest(http.MethodGet, "/v1/public/connect/sessions/cs_1?state=state_1", nil), "id", "cs_1")
	NewConnectSessionHandler(db.New(fdb), "https://app.example.com", nil).PublicGet(poll, req)
	if poll.Code != 200 || !strings.Contains(poll.Body.String(), `"status":"failed"`) || !strings.Contains(poll.Body.String(), `"error_code":"account_ownership_conflict"`) {
		t.Fatalf("public poll=%d %s", poll.Code, poll.Body.String())
	}
	for _, secret := range []string{"user_123", "ws_1", "pr_1", "state_1"} {
		if strings.Contains(poll.Body.String(), secret) {
			t.Fatalf("public view leaked %s", secret)
		}
	}
}

func TestConnectFailureDoesNotRewriteTerminalSession(t *testing.T) {
	for _, status := range []string{"completed", "cancelled", "expired", "failed"} {
		t.Run(status, func(t *testing.T) {
			fdb := &connectSessionTestDB{platform: "youtube", status: status, allowQuickstart: true}
			writer := &recordingOutcomeWriter{}
			h := newOutcomeCallbackTestHandler(t, fdb, fakeOAuthConnector{platform: "youtube"}, writer, defaultOutcomeOwnershipStore())
			runOutcomeCallback(h, "youtube", "error=server_error&state=state_1")
			if fdb.status != status || fdb.failureCode != "" {
				t.Fatalf("terminal session changed: %+v", fdb)
			}
			runOutcomeCallback(h, "youtube", "code=auth-code&state=state_1")
			if fdb.status != status || fdb.failureCode != "" {
				t.Fatal("replay changed terminal outcome")
			}
		})
	}
}

func TestConnectOAuthProviderFailureIsPersistedWithoutLogWriter(t *testing.T) {
	fdb := &connectSessionTestDB{platform: "youtube", allowQuickstart: true}
	h := newOutcomeCallbackTestHandler(t, fdb, fakeOAuthConnector{platform: "youtube"}, nil, defaultOutcomeOwnershipStore())
	runOutcomeCallback(h, "youtube", "error=server_error&error_description=provider-secret&state=state_1")
	if fdb.status != "failed" || fdb.failureCode != "server_error" || !fdb.failureTime.Valid {
		t.Fatalf("session not failed: status=%s error=%s", fdb.status, fdb.failureCode)
	}
}

type blockedConnectExchange struct {
	fakeOAuthConnector
	entered chan struct{}
	release chan struct{}
}

func (c blockedConnectExchange) ExchangeCode(ctx context.Context, view connect.SessionView, code string) (*connect.TokenSet, error) {
	close(c.entered)
	<-c.release
	return c.fakeOAuthConnector.ExchangeCode(ctx, view, code)
}
func TestConnectCallbackReplayCannotFailInFlightSuccess(t *testing.T) {
	fdb := &connectSessionTestDB{platform: "youtube", allowQuickstart: true}
	encryptor, err := appcrypto.NewAESEncryptor(strings.Repeat("01", 32))
	if err != nil {
		t.Fatal(err)
	}
	c := blockedConnectExchange{fakeOAuthConnector: fakeOAuthConnector{platform: "youtube"}, entered: make(chan struct{}), release: make(chan struct{})}
	h := NewConnectCallbackHandler(db.New(fdb), encryptor, &recordingConnectBus{}, connect.NewRegistry(c), "https://api.example.com", nil, defaultOutcomeOwnershipStore())
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- runOutcomeCallback(h, "youtube", "code=auth-code&state=state_1") }()
	<-c.entered
	replay := newOutcomeCallbackTestHandler(t, fdb, fakeOAuthConnector{platform: "youtube", exchangeErr: errors.New("already redeemed")}, nil, defaultOutcomeOwnershipStore())
	rec := runOutcomeCallback(replay, "youtube", "code=auth-code&state=state_1")
	close(c.release)
	winner := <-done
	if rec.Code != http.StatusConflict || winner.Code != http.StatusOK || fdb.completedAcctID == "" || fdb.failureCode != "" {
		t.Fatalf("replay=%d winner=%d account=%s failure=%s", rec.Code, winner.Code, fdb.completedAcctID, fdb.failureCode)
	}
}

func TestConnectCancellationSurvivesClientDisconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fdb := &connectSessionTestDB{platform: "youtube", allowQuickstart: true, cancelOnClaim: cancel}
	h := newOutcomeCallbackTestHandler(t, fdb, fakeOAuthConnector{platform: "youtube"}, nil, defaultOutcomeOwnershipStore())
	req := withChiParam(httptest.NewRequest(http.MethodGet, "/v1/connect/callback/youtube?error=access_denied&state=state_1", nil).WithContext(ctx), "platform", "youtube")
	rec := httptest.NewRecorder()
	h.Callback(rec, req)
	if fdb.status != "cancelled" || rec.Code != http.StatusOK {
		t.Fatalf("status=%s response=%d", fdb.status, rec.Code)
	}
}
func TestConnectCancellationStorageFailureDoesNotReportCancelled(t *testing.T) {
	fdb := &connectSessionTestDB{platform: "youtube", allowQuickstart: true, cancellationErr: errors.New("database failure")}
	h := newOutcomeCallbackTestHandler(t, fdb, fakeOAuthConnector{platform: "youtube"}, nil, defaultOutcomeOwnershipStore())
	rec := runOutcomeCallback(h, "youtube", "error=access_denied&state=state_1")
	if rec.Code != http.StatusServiceUnavailable || fdb.failureCode != "session_cancellation_failed" || fdb.status != "failed" {
		t.Fatalf("response=%d status=%s error=%s", rec.Code, fdb.status, fdb.failureCode)
	}
}

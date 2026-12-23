package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestBuildTikTokPostInfoIncludesRequiredToggles(t *testing.T) {
	info := buildTikTokPostInfo("hello", "PUBLIC_TO_EVERYONE", nil, "video")

	if got := info["privacy_level"]; got != "PUBLIC_TO_EVERYONE" {
		t.Fatalf("privacy_level = %v, want PUBLIC_TO_EVERYONE", got)
	}
	if got := info["disable_comment"]; got != false {
		t.Fatalf("disable_comment = %v, want false", got)
	}
	if got := info["auto_add_music"]; got != true {
		t.Fatalf("auto_add_music = %v, want true", got)
	}
	if got := info["brand_content_toggle"]; got != false {
		t.Fatalf("brand_content_toggle = %v, want false", got)
	}
	if got := info["brand_organic_toggle"]; got != false {
		t.Fatalf("brand_organic_toggle = %v, want false", got)
	}
	if got := info["disable_duet"]; got != false {
		t.Fatalf("disable_duet = %v, want false", got)
	}
	if got := info["disable_stitch"]; got != false {
		t.Fatalf("disable_stitch = %v, want false", got)
	}
}

func TestTikTokOAuthScopesIncludeAnalyticsScopes(t *testing.T) {
	t.Setenv("UNIPOST_ENV", "development")

	adapter := NewTikTokAdapter()
	config := adapter.DefaultOAuthConfig("https://dev-api.unipost.dev")
	got := adapter.GetAuthURL(config, "state-1")
	u, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	want := "video.publish,video.upload,user.info.basic,user.info.profile,user.info.stats,video.list"
	if q := u.Query().Get("scope"); q != want {
		t.Fatalf("scope = %q, want %q", q, want)
	}
}

func TestTikTokBasicUserInfoFieldsStayWithinBasicScope(t *testing.T) {
	disallowed := map[string]bool{
		"username":         true,
		"profile_web_link": true,
		"is_verified":      true,
		"follower_count":   true,
		"following_count":  true,
		"likes_count":      true,
		"video_count":      true,
	}
	for _, field := range tiktokBasicUserInfoFields {
		if disallowed[field] {
			t.Fatalf("basic user-info fields include %q, which requires non-basic TikTok scopes", field)
		}
	}
}

func TestBuildTikTokPostInfoPhotoOmitsDuetStitch(t *testing.T) {
	info := buildTikTokPostInfo("hello", "PUBLIC_TO_EVERYONE", nil, "photo")

	if _, ok := info["disable_duet"]; ok {
		t.Fatal("photo post_info must not include disable_duet (TikTok rejects it)")
	}
	if _, ok := info["disable_stitch"]; ok {
		t.Fatal("photo post_info must not include disable_stitch (TikTok rejects it)")
	}
}

func TestBuildTikTokPostInfoPhotoUsesDescriptionOnly(t *testing.T) {
	caption := "Automation, but make it useful. Robyn's new auto publish feature sends your posts out on its own so you can spend less time clicking and more time creating."
	info := buildTikTokPostInfo(caption, "PUBLIC_TO_EVERYONE", nil, "photo")

	if _, ok := info["title"]; ok {
		t.Fatal("photo post_info must not include title; TikTok caps photo titles at 90 UTF-16 code units")
	}
	if got := info["description"]; got != caption {
		t.Fatalf("description = %v, want full caption", got)
	}
}

func TestBuildTikTokPostInfoVideoKeepsCaptionAsTitle(t *testing.T) {
	caption := "A normal TikTok video caption"
	info := buildTikTokPostInfo(caption, "PUBLIC_TO_EVERYONE", nil, "video")

	if got := info["title"]; got != caption {
		t.Fatalf("title = %v, want video caption", got)
	}
}

func TestBuildTikTokPhotoTextOptions(t *testing.T) {
	description := "Full description\n\n" + strings.Repeat("x", 100) + " #Ennigerloh"
	for _, tc := range []struct {
		name, kind         string
		opts               map[string]any
		title, description string
	}{
		{"legacy photo", "photo", nil, "", "legacy caption"},
		{"title and description", "photo", map[string]any{"title": "Photo title", "description": description}, "Photo title", description},
		{"title only", "photo", map[string]any{"title": "Photo title"}, "Photo title", "legacy caption"},
		{"description only", "photo", map[string]any{"description": description}, "", description},
		{"empty description fallback", "photo", map[string]any{"description": ""}, "", "legacy caption"},
		{"video unchanged", "video", map[string]any{"title": "ignored", "description": description}, "legacy caption", "legacy caption"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := buildTikTokPostInfo("legacy caption", "SELF_ONLY", tc.opts, tc.kind)
			title, _ := info["title"].(string)
			if title != tc.title || info["description"] != tc.description {
				t.Fatalf("post_info = %#v, want title %q description %q", info, tc.title, tc.description)
			}
			if tc.title == "" {
				if _, ok := info["title"]; ok {
					t.Fatal("empty photo title must be omitted")
				}
			}
		})
	}
}

func TestShouldRetryTikTokWithSelfOnly(t *testing.T) {
	body := []byte(`{"error":{"code":"invalid_params","message":"Invalid authorization header. Please check the format."}}`)

	if !shouldRetryTikTokWithSelfOnly(400, body, "PUBLIC_TO_EVERYONE") {
		t.Fatal("expected retry for invalid_params with non-SELF_ONLY privacy")
	}
	if shouldRetryTikTokWithSelfOnly(400, body, "SELF_ONLY") {
		t.Fatal("did not expect retry when already using SELF_ONLY")
	}
	if shouldRetryTikTokWithSelfOnly(500, body, "PUBLIC_TO_EVERYONE") {
		t.Fatal("did not expect retry for non-400 responses")
	}
}

func TestWrapTikTokInitErrorIncludesSandboxGuidance(t *testing.T) {
	body := []byte(`{"error":{"code":"invalid_params","message":"Invalid authorization header. Please check the format."}}`)

	err := wrapTikTokInitError("tiktok photo init failed", http.StatusBadRequest, body, "PUBLIC_TO_EVERYONE")
	if err == nil {
		t.Fatal("expected wrapped error")
	}
	got := err.Error()
	for _, want := range []string{
		"TikTok rejected the photo publish request",
		"provider_error=invalid_params",
		"sandbox/unaudited mode",
		"SELF_ONLY",
		"90 UTF-16 code units",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("error = %q, want to contain %q", got, want)
		}
	}
	carrier, ok := err.(interface{ ProviderErrorFields() map[string]any })
	if !ok {
		t.Fatalf("error %T does not carry provider fields", err)
	}
	fields := carrier.ProviderErrorFields()
	if fields["provider"] != "tiktok" || fields["http_status"] != http.StatusBadRequest || fields["code"] != "invalid_params" {
		t.Fatalf("provider fields = %#v", fields)
	}
}

func TestWrapTikTokInitErrorIncludesPhotoTitleGuidance(t *testing.T) {
	body := []byte(`{"error":{"code":"invalid_params","message":"The request post info is empty or incorrect"}}`)

	err := wrapTikTokInitError("tiktok photo init failed", http.StatusBadRequest, body, "SELF_ONLY")
	if err == nil {
		t.Fatal("expected wrapped error")
	}
	if got := err.Error(); !strings.Contains(got, "descriptions to 4,000 UTF-16 code units") || !strings.Contains(got, "90 UTF-16 code units") {
		t.Fatalf("error = %q, want photo title limit guidance", got)
	}
}

func TestTikTokPhotoInitRetriesInvalidParamsWithSelfOnly(t *testing.T) {
	withTikTokPublishPollConfig(t, 1, 0)
	transport := &tiktokPhotoInitRetryTransport{}
	adapter := NewTikTokAdapter()
	adapter.client = &http.Client{Transport: transport}
	adapter.mediaProxy = fakeTikTokMediaProxy{}

	result, err := adapter.postPhoto(
		context.Background(),
		"tiktok-token",
		"caption",
		[]MediaItem{{URL: "https://source.example/photo.jpg", Kind: MediaKindImage}},
		map[string]any{"privacy_level": "PUBLIC_TO_EVERYONE", "title": "Photo title", "description": "Full description\n\n" + strings.Repeat("x", 100) + " #Ennigerloh"},
	)
	if err != nil {
		t.Fatalf("postPhoto: %v", err)
	}
	if result == nil || result.ExternalID != "publish_123" {
		t.Fatalf("result = %#v, want publish_123", result)
	}
	for _, info := range transport.postInfos {
		if info["title"] != "Photo title" || info["description"] != "Full description\n\n"+strings.Repeat("x", 100)+" #Ennigerloh" {
			t.Fatalf("outbound photo text was changed: %#v", info)
		}
	}
	want := []string{"PUBLIC_TO_EVERYONE", "SELF_ONLY"}
	if len(transport.privacyLevels) != len(want) {
		t.Fatalf("privacy retries = %v, want %v", transport.privacyLevels, want)
	}
	for i := range want {
		if transport.privacyLevels[i] != want[i] {
			t.Fatalf("privacy retry %d = %q, want %q", i, transport.privacyLevels[i], want[i])
		}
	}
}

func TestTikTokFileUploadChunksVideosLargerThan64MB(t *testing.T) {
	withTikTokPublishPollConfig(t, 1, 0)
	const videoSize = 67_800_000

	transport := &tiktokChunkedUploadTransport{videoSize: videoSize}
	adapter := NewTikTokAdapter()
	adapter.client = &http.Client{Transport: transport}

	result, err := adapter.Post(
		context.Background(),
		"tiktok-token",
		"caption",
		[]MediaItem{{URL: "https://video.example/large.mp4", Kind: MediaKindVideo}},
		map[string]any{"privacy_level": "SELF_ONLY", "upload_mode": "file_upload"},
	)
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	if result == nil || result.ExternalID != "publish_123" {
		t.Fatalf("result = %#v, want publish_123", result)
	}

	if transport.initSource.VideoSize != videoSize {
		t.Fatalf("video_size = %d, want %d", transport.initSource.VideoSize, videoSize)
	}
	if transport.initSource.ChunkSize != 30_000_000 {
		t.Fatalf("chunk_size = %d, want 30000000", transport.initSource.ChunkSize)
	}
	if transport.initSource.TotalChunkCount != 2 {
		t.Fatalf("total_chunk_count = %d, want 2", transport.initSource.TotalChunkCount)
	}

	wantRanges := []string{
		fmt.Sprintf("bytes 0-29999999/%d", videoSize),
		fmt.Sprintf("bytes 30000000-%d/%d", videoSize-1, videoSize),
	}
	if len(transport.uploadRanges) != len(wantRanges) {
		t.Fatalf("upload ranges = %v, want %v", transport.uploadRanges, wantRanges)
	}
	for i := range wantRanges {
		if transport.uploadRanges[i] != wantRanges[i] {
			t.Fatalf("upload range %d = %q, want %q", i, transport.uploadRanges[i], wantRanges[i])
		}
	}

	wantLengths := []int64{30_000_000, 37_800_000}
	if len(transport.uploadLengths) != len(wantLengths) {
		t.Fatalf("upload lengths = %v, want %v", transport.uploadLengths, wantLengths)
	}
	for i := range wantLengths {
		if transport.uploadLengths[i] != wantLengths[i] {
			t.Fatalf("upload length %d = %d, want %d", i, transport.uploadLengths[i], wantLengths[i])
		}
	}
}

func withTikTokPublishPollConfig(t *testing.T, attempts int, intervalDuration time.Duration) {
	t.Helper()
	oldAttempts := tiktokPublishPollAttempts
	oldInterval := tiktokPublishPollInterval
	tiktokPublishPollAttempts = attempts
	tiktokPublishPollInterval = intervalDuration
	t.Cleanup(func() {
		tiktokPublishPollAttempts = oldAttempts
		tiktokPublishPollInterval = oldInterval
	})
}

type fakeTikTokMediaProxy struct{}

func (fakeTikTokMediaProxy) UploadFromURL(_ context.Context, rawURL string) (string, error) {
	return "https://media.unipost.test/proxy/" + strings.TrimPrefix(rawURL, "https://source.example/"), nil
}

type tiktokPhotoInitRetryTransport struct {
	privacyLevels []string
	postInfos     []map[string]any
}

type tiktokChunkedUploadTransport struct {
	videoSize      int64
	emptyPublishID bool
	initSource     tiktokChunkedUploadSource
	uploadRanges   []string
	uploadLengths  []int64
	statusCalls    int
}

type tiktokResumeTransport struct {
	sourceReads int
	initCalls   int
	uploadCalls int
	statusCalls int
}

type tiktokChunkedUploadSource struct {
	Source          string `json:"source"`
	VideoSize       int64  `json:"video_size"`
	ChunkSize       int64  `json:"chunk_size"`
	TotalChunkCount int64  `json:"total_chunk_count"`
}

func (t *tiktokPhotoInitRetryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	switch {
	case strings.Contains(req.URL.Path, "/content/init/"):
		body, _ := io.ReadAll(req.Body)
		var payload struct {
			PostInfo map[string]any `json:"post_info"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, err
		}
		t.postInfos = append(t.postInfos, payload.PostInfo)
		privacy, _ := payload.PostInfo["privacy_level"].(string)
		t.privacyLevels = append(t.privacyLevels, privacy)

		if len(t.privacyLevels) == 1 {
			return tiktokHTTPResponse(http.StatusBadRequest, `{"error":{"code":"invalid_params","message":"Invalid authorization header. Please check the format."}}`, req), nil
		}
		return tiktokHTTPResponse(http.StatusOK, `{"data":{"publish_id":"publish_123"},"error":{"code":"ok"}}`, req), nil
	case strings.Contains(req.URL.Path, "/status/fetch/"):
		return tiktokHTTPResponse(http.StatusOK, `{"data":{"status":"PUBLISH_COMPLETE","publicaly_available_post_id":["7350123456789012345"]},"error":{"code":"ok"}}`, req), nil
	default:
		return tiktokHTTPResponse(http.StatusNotFound, `{}`, req), nil
	}
}

func (t *tiktokChunkedUploadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	switch {
	case req.Method == http.MethodGet && req.URL.Host == "video.example":
		return tiktokHTTPResponseWithBody(http.StatusOK, io.LimitReader(zeroReader{}, t.videoSize), req), nil
	case req.Method == http.MethodPost && strings.Contains(req.URL.Path, "/video/init/"):
		body, _ := io.ReadAll(req.Body)
		var payload struct {
			SourceInfo tiktokChunkedUploadSource `json:"source_info"`
		}
		_ = json.Unmarshal(body, &payload)
		t.initSource = payload.SourceInfo
		if t.emptyPublishID {
			return tiktokHTTPResponse(http.StatusOK, `{"data":{"publish_id":"","upload_url":"https://upload.example/video"},"error":{"code":"ok"}}`, req), nil
		}
		return tiktokHTTPResponse(http.StatusOK, `{"data":{"publish_id":"publish_123","upload_url":"https://upload.example/video"},"error":{"code":"ok"}}`, req), nil
	case req.Method == http.MethodPut && req.URL.Host == "upload.example":
		body, _ := io.ReadAll(req.Body)
		t.uploadRanges = append(t.uploadRanges, req.Header.Get("Content-Range"))
		t.uploadLengths = append(t.uploadLengths, int64(len(body)))
		if strings.Contains(req.Header.Get("Content-Range"), fmt.Sprintf("-%d/", t.videoSize-1)) {
			return tiktokHTTPResponse(http.StatusCreated, `{}`, req), nil
		}
		return tiktokHTTPResponse(http.StatusPartialContent, `{}`, req), nil
	case req.Method == http.MethodPost && strings.Contains(req.URL.Path, "/status/fetch/"):
		t.statusCalls++
		return tiktokHTTPResponse(http.StatusOK, `{"data":{"status":"PUBLISH_COMPLETE","publicaly_available_post_id":["7350123456789012345"]},"error":{"code":"ok"}}`, req), nil
	default:
		return tiktokHTTPResponse(http.StatusNotFound, `{}`, req), nil
	}
}

func TestTikTokAbortsBeforePollingWhenPublishTokenPersistenceFails(t *testing.T) {
	withTikTokPublishPollConfig(t, 1, 0)
	transport := &tiktokChunkedUploadTransport{videoSize: 1_000_000}
	adapter := NewTikTokAdapter()
	adapter.client = &http.Client{Transport: transport}
	want := errors.New("publish token lease was lost")

	result, err := adapter.Post(
		context.Background(),
		"tiktok-token",
		"caption",
		[]MediaItem{{URL: "https://video.example/persist-failure.mp4", Kind: MediaKindVideo}},
		map[string]any{
			"privacy_level":   "SELF_ONLY",
			"upload_mode":     "file_upload",
			OptOnPublishToken: func(string) error { return want },
		},
	)
	if !errors.Is(err, want) {
		t.Fatalf("Post error = %v, want %v", err, want)
	}
	if result != nil {
		t.Fatalf("result = %#v, want nil", result)
	}
	if len(transport.uploadRanges) != 0 {
		t.Fatalf("upload PUT calls = %d, want zero after persistence failure", len(transport.uploadRanges))
	}
	if transport.statusCalls != 0 {
		t.Fatalf("status calls = %d, want zero after persistence failure", transport.statusCalls)
	}
}

func TestTikTokFileUploadRejectsEmptyPublishIDBeforeUpload(t *testing.T) {
	withTikTokPublishPollConfig(t, 1, 0)
	transport := &tiktokChunkedUploadTransport{videoSize: 1_000_000, emptyPublishID: true}
	adapter := NewTikTokAdapter()
	adapter.client = &http.Client{Transport: transport}

	result, err := adapter.Post(
		context.Background(),
		"tiktok-token",
		"caption",
		[]MediaItem{{URL: "https://video.example/empty-publish-id.mp4", Kind: MediaKindVideo}},
		map[string]any{"privacy_level": "SELF_ONLY", "upload_mode": "file_upload"},
	)
	if err == nil || !strings.Contains(err.Error(), "empty publish_id") {
		t.Fatalf("Post error = %v, want empty publish_id", err)
	}
	if result != nil {
		t.Fatalf("result = %#v, want nil", result)
	}
	if len(transport.uploadRanges) != 0 {
		t.Fatalf("upload PUT calls = %d, want zero for empty publish_id", len(transport.uploadRanges))
	}
	if transport.statusCalls != 0 {
		t.Fatalf("status calls = %d, want zero for empty publish_id", transport.statusCalls)
	}
}

func (t *tiktokResumeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	switch {
	case req.Method == http.MethodPost && strings.Contains(req.URL.Path, "/status/fetch/"):
		t.statusCalls++
		body, _ := io.ReadAll(req.Body)
		if !strings.Contains(string(body), `"publish_id":"publish_123"`) {
			return tiktokHTTPResponse(http.StatusBadRequest, `{"error":{"code":"wrong_publish_id"}}`, req), nil
		}
		return tiktokHTTPResponse(http.StatusOK, `{"data":{"status":"PUBLISH_COMPLETE","publicaly_available_post_id":["7350123456789012345"]},"error":{"code":"ok"}}`, req), nil
	case req.Method == http.MethodGet:
		t.sourceReads++
	case strings.Contains(req.URL.Path, "/video/init/"):
		t.initCalls++
	case req.Method == http.MethodPut:
		t.uploadCalls++
	}
	return tiktokHTTPResponse(http.StatusInternalServerError, `{"error":{"code":"duplicate_upload"}}`, req), nil
}

func TestTikTokResumeFromPersistedPublishTokenOnlyChecksStatus(t *testing.T) {
	withTikTokPublishPollConfig(t, 1, 0)
	transport := &tiktokResumeTransport{}
	adapter := NewTikTokAdapter()
	adapter.client = &http.Client{Transport: transport}

	result, err := adapter.Post(
		context.Background(),
		"tiktok-token",
		"caption",
		[]MediaItem{{URL: "https://video.example/already-uploaded.mp4", Kind: MediaKindVideo}},
		map[string]any{
			"privacy_level":       "SELF_ONLY",
			"upload_mode":         "file_upload",
			OptResumePublishToken: "publish_123",
		},
	)
	if err != nil {
		t.Fatalf("resume Post: %v", err)
	}
	if result == nil || result.ExternalID != "publish_123" {
		t.Fatalf("result = %#v, want existing publish_123", result)
	}
	if transport.statusCalls != 1 || transport.sourceReads != 0 || transport.initCalls != 0 || transport.uploadCalls != 0 {
		t.Fatalf(
			"resume calls status=%d source=%d init=%d upload=%d; want status only",
			transport.statusCalls, transport.sourceReads, transport.initCalls, transport.uploadCalls,
		)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func tiktokHTTPResponse(status int, body string, req *http.Request) *http.Response {
	return tiktokHTTPResponseWithBody(status, strings.NewReader(body), req)
}

func tiktokHTTPResponseWithBody(status int, body io.Reader, req *http.Request) *http.Response {
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(body),
		Header:     make(http.Header),
		Request:    req,
	}
}

func TestTikTokPublicPostURLFromStatusData(t *testing.T) {
	data := map[string]any{
		"status":                      "PUBLISH_COMPLETE",
		"publicaly_available_post_id": []any{"7350123456789012345"},
	}
	got := TikTokPublicPostURLFromStatusData(data)
	want := "https://www.tiktok.com/player/v1/7350123456789012345"
	if got != want {
		t.Fatalf("url = %q, want %q", got, want)
	}
}

func TestTikTokPublicPostURLFromStatusDataMissingID(t *testing.T) {
	data := map[string]any{
		"status":                      "PUBLISH_COMPLETE",
		"publicaly_available_post_id": []any{},
	}
	if got := TikTokPublicPostURLFromStatusData(data); got != "" {
		t.Fatalf("url = %q, want empty", got)
	}
}

func TestTikTokGetAnalyticsPreservesNumericPublicVideoID(t *testing.T) {
	const exactID = "7663542984343883021"
	transport := &tiktokAnalyticsTransport{
		statusBody: `{"data":{"status":"PUBLISH_COMPLETE","publicaly_available_post_id":[7663542984343883021]},"error":{"code":"ok"}}`,
		videoBody:  `{"data":{"videos":[{"id":"7663542984343883021","view_count":283,"like_count":6,"comment_count":2,"share_count":1}]},"error":{"code":"ok"}}`,
	}
	adapter := NewTikTokAdapter()
	adapter.client = &http.Client{Transport: transport}

	got, err := adapter.GetAnalytics(context.Background(), "token", "publish_1")
	if err != nil {
		t.Fatalf("GetAnalytics: %v", err)
	}
	if transport.queriedVideoID != exactID {
		t.Fatalf("queried video id = %q, want %q", transport.queriedVideoID, exactID)
	}
	if got.VideoViews != 283 || got.Views != 283 || got.Likes != 6 || got.Comments != 2 || got.Shares != 1 {
		t.Fatalf("metrics = %#v", got)
	}
	if got.PlatformSpecific["tiktok_video_id"] != exactID {
		t.Fatalf("platform_specific = %#v, want exact video id", got.PlatformSpecific)
	}
}

func TestTikTokExtractPublicPostID(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		key   string
		value any
		want  string
	}{
		{name: "string", key: "publicaly_available_post_id", value: "7663542984343883021", want: "7663542984343883021"},
		{name: "json number", key: "publicaly_available_post_id", value: json.Number("7663542984343883021"), want: "7663542984343883021"},
		{name: "alternate spelling", key: "publically_available_post_id", value: "7663542984343883022", want: "7663542984343883022"},
		{name: "correct spelling", key: "publicly_available_post_id", value: "7663542984343883023", want: "7663542984343883023"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tiktokExtractPublicPostID(map[string]any{tc.key: []any{tc.value}})
			if err != nil {
				t.Fatalf("tiktokExtractPublicPostID: %v", err)
			}
			if got != tc.want {
				t.Fatalf("id = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTikTokExtractPublicPostIDRejectsInexactOrMalformedValues(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		data map[string]any
	}{
		{name: "float64", data: map[string]any{"publicaly_available_post_id": []any{float64(7663542984343883021)}}},
		{name: "signed", data: map[string]any{"publicaly_available_post_id": []any{json.Number("-7663542984343883021")}}},
		{name: "decimal", data: map[string]any{"publicaly_available_post_id": []any{json.Number("7663542984343883021.0")}}},
		{name: "empty string", data: map[string]any{"publicaly_available_post_id": []any{""}}},
		{name: "empty array", data: map[string]any{"publicaly_available_post_id": []any{}}},
		{name: "missing field", data: map[string]any{"status": "PUBLISH_COMPLETE"}},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, err := tiktokExtractPublicPostID(tc.data); err == nil {
				t.Fatalf("id = %q, want error", got)
			}
		})
	}
}

func TestTikTokCheckPublishStatusRejectsInvalidResponses(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		statusCode int
		body       string
	}{
		{name: "malformed json", statusCode: http.StatusOK, body: `{"data":`},
		{name: "non 200", statusCode: http.StatusBadGateway, body: `{"error":{"code":"server_error"}}`},
		{name: "provider envelope", statusCode: http.StatusOK, body: `{"error":{"code":"access_token_invalid","message":"expired"}}`},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			adapter := NewTikTokAdapter()
			adapter.client = &http.Client{Transport: &tiktokAnalyticsTransport{
				statusStatus: tc.statusCode,
				statusBody:   tc.body,
			}}
			if _, err := adapter.CheckPublishStatus(context.Background(), "token", "publish_1"); err == nil {
				t.Fatal("CheckPublishStatus error = nil, want error")
			}
		})
	}
}

func TestTikTokAnalyticsErrorReasonSurvivesWrapping(t *testing.T) {
	err := fmt.Errorf("outer: %w", NewTikTokAnalyticsError(
		TikTokAnalyticsScopeRequired,
		"video.query",
		http.StatusForbidden,
		"scope_not_authorized",
		errors.New("denied"),
	))
	if got, ok := TikTokAnalyticsErrorReasonOf(err); !ok || got != TikTokAnalyticsScopeRequired {
		t.Fatalf("reason = %q, ok=%v", got, ok)
	}
}

func TestTikTokAnalyticsProviderErrorClassification(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   TikTokAnalyticsReason
	}{
		{name: "invalid token code", status: http.StatusBadRequest, body: `{"error":{"code":"access_token_invalid","message":"expired"}}`, want: TikTokAccountTokenInvalid},
		{name: "unauthorized", status: http.StatusUnauthorized, body: `{}`, want: TikTokAccountTokenInvalid},
		{name: "scope code", status: http.StatusBadRequest, body: `{"error":{"code":"scope_not_authorized","message":"missing"}}`, want: TikTokAnalyticsScopeRequired},
		{name: "forbidden", status: http.StatusForbidden, body: `{}`, want: TikTokAnalyticsScopeRequired},
		{name: "rate limited", status: http.StatusTooManyRequests, body: `{}`, want: TikTokProviderRateLimited},
		{name: "server error", status: http.StatusBadGateway, body: `{}`, want: TikTokProviderTemporaryError},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := newTikTokAnalyticsResponseError("video.query", tc.status, []byte(tc.body))
			if got, ok := TikTokAnalyticsErrorReasonOf(err); !ok || got != tc.want {
				t.Fatalf("reason = %q, ok=%v, want %q (err=%v)", got, ok, tc.want, err)
			}
		})
	}
}

func TestTikTokAnalyticsPendingAndUnavailableAreErrors(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		statusBody string
		videoBody  string
		want       TikTokAnalyticsReason
	}{
		{
			name:       "publish not ready",
			statusBody: `{"data":{"status":"PROCESSING_UPLOAD"},"error":{"code":"ok"}}`,
			want:       TikTokVideoNotReady,
		},
		{
			name:       "video not found",
			statusBody: `{"data":{"status":"PUBLISH_COMPLETE","publicaly_available_post_id":["7663542984343883021"]},"error":{"code":"ok"}}`,
			videoBody:  `{"data":{"videos":[]},"error":{"code":"ok"}}`,
			want:       TikTokVideoNotFound,
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			adapter := NewTikTokAdapter()
			adapter.client = &http.Client{Transport: &tiktokAnalyticsTransport{
				statusBody: tc.statusBody,
				videoBody:  tc.videoBody,
			}}
			_, err := adapter.GetAnalytics(context.Background(), "token", "publish_1")
			if got, ok := TikTokAnalyticsErrorReasonOf(err); !ok || got != tc.want {
				t.Fatalf("reason = %q, ok=%v, want %q (err=%v)", got, ok, tc.want, err)
			}
		})
	}
}

func TestTikTokAnalyticsMatchedZeroRowIsSuccessful(t *testing.T) {
	const exactID = "7663542984343883021"
	adapter := NewTikTokAdapter()
	adapter.client = &http.Client{Transport: &tiktokAnalyticsTransport{
		statusBody: `{"data":{"status":"PUBLISH_COMPLETE","publicaly_available_post_id":[7663542984343883021]},"error":{"code":"ok"}}`,
		videoBody:  `{"data":{"videos":[{"id":"7663542984343883021","view_count":0,"like_count":0,"comment_count":0,"share_count":0}]},"error":{"code":"ok"}}`,
	}}
	got, err := adapter.GetAnalytics(context.Background(), "token", "publish_1")
	if err != nil {
		t.Fatalf("GetAnalytics: %v", err)
	}
	if got.VideoViews != 0 || got.Likes != 0 || got.PlatformSpecific["tiktok_video_id"] != exactID {
		t.Fatalf("metrics = %#v", got)
	}
}

type tiktokAnalyticsTransport struct {
	statusStatus   int
	statusBody     string
	videoStatus    int
	videoBody      string
	queriedVideoID string
}

func (t *tiktokAnalyticsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	switch {
	case strings.Contains(req.URL.Path, "/status/fetch/"):
		status := t.statusStatus
		if status == 0 {
			status = http.StatusOK
		}
		return tiktokHTTPResponse(status, t.statusBody, req), nil
	case strings.Contains(req.URL.Path, "/video/query/"):
		body, _ := io.ReadAll(req.Body)
		var payload struct {
			Filters struct {
				VideoIDs []string `json:"video_ids"`
			} `json:"filters"`
		}
		_ = json.Unmarshal(body, &payload)
		if len(payload.Filters.VideoIDs) > 0 {
			t.queriedVideoID = payload.Filters.VideoIDs[0]
		}
		status := t.videoStatus
		if status == 0 {
			status = http.StatusOK
		}
		return tiktokHTTPResponse(status, t.videoBody, req), nil
	default:
		return tiktokHTTPResponse(http.StatusNotFound, `{}`, req), nil
	}
}

func TestTikTokProfileURL(t *testing.T) {
	got := TikTokProfileURL("@magicxiaobo")
	want := "https://www.tiktok.com/@magicxiaobo"
	if got != want {
		t.Fatalf("url = %q, want %q", got, want)
	}
}

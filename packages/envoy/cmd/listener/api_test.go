package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func requireNewAdmissionToken(t *testing.T, sessionID, before, after, what string) {
	t.Helper()
	parts := strings.Split(after, ":")
	if len(parts) != 4 || parts[0] != "a1" || len(parts[1]) != 32 || strings.Trim(parts[1], "0123456789abcdef") != "" {
		t.Fatalf("after %s the entry of %s holds admission token %q: want an authority-bound token with a 128-bit lower-hex nonce", what, sessionID, after)
	}
	for _, digest := range parts[2:] {
		if len(digest) != 64 || strings.Trim(digest, "0123456789abcdef") != "" {
			t.Fatalf("after %s the entry of %s holds malformed admission authority %q", what, sessionID, digest)
		}
	}
	beforeNonce := before
	if prior := strings.Split(before, ":"); len(prior) == 4 && prior[0] == "a1" {
		beforeNonce = prior[1]
	}
	if parts[1] == beforeNonce {
		t.Errorf("after %s the entry of %s reused its admission nonce", what, sessionID)
	}
}

type fakeStreamInfo struct {
	info           *nats.StreamInfo
	err            error
	stream         string
	subjectsFilter string
	calls          atomic.Int64
}

func (f *fakeStreamInfo) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	f.calls.Add(1)
	f.stream = stream
	if len(opts) > 0 {
		if request, ok := opts[0].(*nats.StreamInfoRequest); ok {
			f.subjectsFilter = request.SubjectsFilter
		}
	}
	return f.info, f.err
}

type stalledStreamInfo struct {
	issued  chan context.Context
	release chan struct{}
}

func (f stalledStreamInfo) StreamInfo(_ string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	var issued context.Context
	for _, opt := range opts {
		if ctx, ok := opt.(nats.ContextOpt); ok {
			issued = ctx.Context
		}
	}
	f.issued <- issued
	<-f.release
	return &nats.StreamInfo{}, nil
}

func TestSendHandler_StampsSenderAndReturnsRecipient(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, map[string][]string{
		"ses_source": nil,
	}, []string{"ses_source", "ses_target"})
	claimRoles(t, registry, "ses_source", "reviewer", "maintainer")
	if err := sessions.Put("ses_source", session.SessionEntry{
		SelfSubscribed: true,
		MachineID:      "test-machine",
		Dir:            "/test/ses_source",
		Title:          "Release sender",
	}); err != nil {
		t.Fatalf("register source session: %v", err)
	}

	state := &listenerDeps{client: client, registry: registry, sessions: sessions, privateProjects: listedCopy()}
	message := strings.Repeat("a", 161) + "\n\nsecond paragraph\n\nthird paragraph"
	requestBody, err := json.Marshal(map[string]interface{}{
		"source_session": "ses_source",
		"target_session": "ses_target",
		"message":        message,
		"in_reply_to":    "evt-parent",
		"supersedes":     "evt-old",
		"urgency":        "high",
		"expects_reply":  "required",
		"expires_at":     1757221200000,
	})
	if err != nil {
		t.Fatalf("marshal send request: %v", err)
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(string(requestBody)))

	sendHandler(state, logging.New("test")).ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("send status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	t.Logf("send success: %s", recorder.Body.String())
	responseBody := recorder.Body.Bytes()
	var response contracts.Envelope
	if err := json.Unmarshal(responseBody, &response); err != nil {
		t.Fatalf("decode send envelope: %v", err)
	}
	var metadata struct {
		Recipient string `json:"recipient"`
	}
	if err := json.Unmarshal(responseBody, &metadata); err != nil {
		t.Fatalf("decode send recipient: %v", err)
	}
	if metadata.Recipient != "ses_target" {
		t.Fatalf("recipient = %q, want ses_target", metadata.Recipient)
	}
	if response.PayloadSummary != strings.Repeat("a", 159)+"…" {
		t.Fatalf("payload_summary = %q, want 160-rune summary with ellipsis", response.PayloadSummary)
	}
	if response.Payload != message {
		t.Fatalf("payload = %q, want original message", response.Payload)
	}
	if response.InReplyTo != "evt-parent" || response.Supersedes != "evt-old" || response.Urgency != "high" || response.ExpectsReply != "required" {
		t.Fatalf("correlation fields = %+v", response)
	}
	if response.ExpiresAt == nil || *response.ExpiresAt != 1757221200000 {
		t.Fatalf("expires_at = %v, want 1757221200000", response.ExpiresAt)
	}
	if response.Sender == nil {
		t.Fatal("sender stamp is missing")
	}
	if response.Sender.SessionID != "ses_source" || response.Sender.Machine != "test-machine" || response.Sender.Cwd != "/test/ses_source" || response.Sender.Title != "Release sender" {
		t.Fatalf("sender = %+v", response.Sender)
	}
	if got := strings.Join(response.Sender.Roles, ","); got != "maintainer,reviewer" {
		t.Fatalf("sender roles = %q, want maintainer,reviewer", got)
	}
}

func TestSendHandlerRefusesTargetThatDoesNotAdvertiseFrameMode(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	if err := sessions.Put("ses_target", session.SessionEntry{
		SelfSubscribed: true,
		MachineID:      "test-machine",
		Dir:            "/test/ses_target",
		Title:          "planner",
		Capabilities:   []string{"aside", "btw"},
	}); err != nil {
		t.Fatalf("register target session: %v", err)
	}
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	handler := sendHandler(state, logging.New("test"))
	steerFrame := `{"event":{"id":0,"issue_key":"CORE-1"},"delivery":{"attempt":1,"mode":"steer"}}`

	for name, requestJSON := range map[string]string{
		"no top-level delivery field on the wire at all": fmt.Sprintf(
			`{"target_session":"ses_target","message":"Can this ship?","payload":%s}`, mustJSONString(t, steerFrame),
		),
		"a stray unrelated field cannot override the frame": fmt.Sprintf(
			`{"target_session":"ses_target","message":"Can this ship?","payload":%s,"urgency":"high"}`, mustJSONString(t, steerFrame),
		),
	} {
		t.Run(name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(requestJSON))
			handler.ServeHTTP(rr, req)
			if rr.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403 (body: %s)", rr.Code, rr.Body.String())
			}
			var response struct {
				Error string `json:"error"`
			}
			if err := json.NewDecoder(rr.Body).Decode(&response); err != nil {
				t.Fatalf("decode error response: %v", err)
			}
			if response.Error != "session ses_target does not advertise steer" {
				t.Fatalf("error = %q, want the standard does-not-advertise shape", response.Error)
			}
		})
	}
}

func TestSendHandlerAllowsAdvertisedFrameModeAndUntaggedSends(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	if err := sessions.Put("ses_target", session.SessionEntry{
		SelfSubscribed: true,
		MachineID:      "test-machine",
		Dir:            "/test/ses_target",
		Title:          "planner",
		Capabilities:   []string{"aside", "btw"},
	}); err != nil {
		t.Fatalf("register target session: %v", err)
	}
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	handler := sendHandler(state, logging.New("test"))
	btwFrame := `{"event":{"id":0,"issue_key":"CORE-1"},"delivery":{"attempt":1,"mode":"btw"}}`

	for name, requestJSON := range map[string]string{
		"advertised frame mode": fmt.Sprintf(
			`{"target_session":"ses_target","message":"Can this ship?","payload":%s}`, mustJSONString(t, btwFrame),
		),
		"no payload at all": `{"target_session":"ses_target","message":"Can this ship?"}`,
		"delivery key entirely absent from a valid JSON payload": fmt.Sprintf(
			`{"target_session":"ses_target","message":"Can this ship?","payload":%s}`, mustJSONString(t, `{"note":"plain interest notification"}`),
		),
		"payload is not valid JSON at all, so it has no delivery key either": fmt.Sprintf(
			`{"target_session":"ses_target","message":"Can this ship?","payload":%s}`, mustJSONString(t, "not json at all"),
		),
	} {
		t.Run(name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(requestJSON))
			handler.ServeHTTP(rr, req)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body: %s)", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestSendHandlerRefusesUnreadableOrAmbiguousDeliveryFrames(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	if err := sessions.Put("ses_target", session.SessionEntry{
		SelfSubscribed: true,
		MachineID:      "test-machine",
		Dir:            "/test/ses_target",
		Title:          "planner",
		Capabilities:   []string{"aside"},
	}); err != nil {
		t.Fatalf("register target session: %v", err)
	}
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	handler := sendHandler(state, logging.New("test"))

	for name, payload := range map[string]string{
		"delivery present with no mode key at all":  `{"delivery":{}}`,
		"delivery.mode is not a JSON string":        `{"delivery":{"mode":123}}`,
		"delivery.mode is an empty string":          `{"delivery":{"mode":""}}`,
		"delivery is present but not a JSON object": `{"delivery":"btw"}`,
		"case-variant duplicate delivery key hides an unadvertised real mode behind an advertised decoy (the second reviewer's reproducer)": `{"event":{"id":0,"issue_key":"CORE-1"},"delivery":{"attempt":1,"mode":"btw"},"Delivery":{"mode":"aside"}}`,
		"case-variant duplicate mode key inside an otherwise well-formed delivery object":                                                   `{"delivery":{"mode":"btw","Mode":"aside"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			requestJSON := fmt.Sprintf(
				`{"target_session":"ses_target","message":"Can this ship?","payload":%s}`, mustJSONString(t, payload),
			)
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(requestJSON))
			handler.ServeHTTP(rr, req)
			if rr.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403 (body: %s)", rr.Code, rr.Body.String())
			}
			var response struct {
				Error string `json:"error"`
			}
			if err := json.NewDecoder(rr.Body).Decode(&response); err != nil {
				t.Fatalf("decode error response: %v", err)
			}
			if response.Error != "session ses_target sent a delivery mode that cannot be read unambiguously" {
				t.Fatalf("error = %q, want the unreadable-delivery refusal shape", response.Error)
			}
		})
	}
}

func TestSendHandlerRefusesAModeThatIsNotADeliveryMode(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	if err := sessions.Put("ses_target", session.SessionEntry{
		SelfSubscribed: true,
		MachineID:      "test-machine",
		Dir:            "/test/ses_target",
		Title:          "planner",
		Capabilities:   []string{"aside", "btw", "steer", "agentstream"},
	}); err != nil {
		t.Fatalf("register target session: %v", err)
	}
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}

	rr := httptest.NewRecorder()
	requestJSON := fmt.Sprintf(
		`{"target_session":"ses_target","message":"Can this ship?","payload":%s}`,
		mustJSONString(t, `{"delivery":{"attempt":1,"mode":"agentstream"}}`),
	)
	sendHandler(state, logging.New("test")).ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(requestJSON)))

	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (body: %s)", rr.Code, rr.Body.String())
	}
	var response struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&response); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	if response.Error != "session ses_target sent a delivery mode that cannot be read unambiguously" {
		t.Fatalf("error = %q, want the unreadable-delivery refusal shape", response.Error)
	}
}

func TestSendHandlerRefusesUnadvertisedModeFromDerivedPayload(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	if err := sessions.Put("ses_target", session.SessionEntry{
		SelfSubscribed: true, MachineID: "test-machine", Dir: "/test/ses_target", Title: "planner",
	}); err != nil {
		t.Fatalf("register target session: %v", err)
	}
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	frame, err := os.ReadFile("../../../contracts/fixtures/dispatch-targeted-delivery.json")
	if err != nil {
		t.Fatalf("read targeted delivery fixture: %v", err)
	}
	if string(frame) == contracts.OneLineSummary(string(frame)) {
		t.Fatal("targeted delivery fixture must derive an effective payload from message")
	}

	rr := httptest.NewRecorder()
	request := fmt.Sprintf(
		`{"target_session":"ses_target","source":"agent","message":%s}`,
		mustJSONString(t, string(frame)),
	)
	sendHandler(state, logging.New("test")).ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(request)))

	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (body: %s)", rr.Code, rr.Body.String())
	}
	var response struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&response); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	if response.Error != "session ses_target does not advertise btw" {
		t.Fatalf("error = %q, want derived-payload capability refusal", response.Error)
	}
}

func mustJSONString(t *testing.T, value string) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode JSON string literal: %v", err)
	}
	return string(encoded)
}

func TestMessageHandlersRejectInvalidEnums(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, []string{"ses_target"})
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}

	cases := []struct {
		name  string
		path  string
		body  string
		want  string
		field string
	}{
		{
			name:  "send urgency",
			path:  "/v1/messages/send",
			body:  `{"target_session":"ses_target","message":"hello","urgency":"critical"}`,
			want:  "urgency must be one of low, med, high, blocking",
			field: "urgency",
		},
		{
			name:  "publish expects reply",
			path:  "/v1/messages/publish",
			body:  `{"topic":"notifications.team.example-team","message":"hello","expects_reply":"soon"}`,
			want:  "expects_reply must be one of false, optional, required",
			field: "expects_reply",
		},
		{
			name:  "send expects reply",
			path:  "/v1/messages/send",
			body:  `{"target_session":"ses_target","message":"hello","expects_reply":"later"}`,
			want:  "expects_reply must be one of false, optional, required",
			field: "expects_reply",
		},
		{
			name:  "send expects reply true",
			path:  "/v1/messages/send",
			body:  `{"target_session":"ses_target","message":"hello","expects_reply":true}`,
			want:  "expects_reply must be one of false, optional, required",
			field: "expects_reply",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			if tc.path == "/v1/messages/send" {
				sendHandler(state, logging.New("test")).ServeHTTP(recorder, request)
			} else {
				publishHandler(state, logging.New("test")).ServeHTTP(recorder, request)
			}
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body = %s", recorder.Code, recorder.Body.String())
			}
			var response struct {
				Error    string   `json:"error"`
				Expected []string `json:"expected"`
			}
			if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
				t.Fatalf("decode error body: %v", err)
			}
			if response.Error != tc.want || len(response.Expected) != 1 || response.Expected[0] != tc.field {
				t.Fatalf("error response = %+v, want field %q", response, tc.field)
			}
		})
	}
}

func TestMessageHandlersRefuseAFieldNoReaderTakes(t *testing.T) {
	t.Parallel()
	const caller = "ses_caller"
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, []string{"ses_target"})
	stored := func() uint64 {
		t.Helper()
		info, err := client.JS().StreamInfo(bus.Stream)
		if err != nil {
			t.Fatalf("read the stream's last sequence: %v", err)
		}
		return info.State.LastSeq
	}
	for _, route := range []struct {
		path    string
		target  string
		handler func(*listenerDeps, *logging.Logger) http.HandlerFunc
	}{
		{"/v1/messages/send", `"target_session":"ses_target"`, sendHandler},
		{"/v1/messages/publish", `"topic":"notifications.team.example-team"`, publishHandler},
	} {
		for _, tc := range []struct {
			field, value string
			taken        bool
		}{
			{"expires_at", "9007199254740991", true},
			{"expires_at", "9007199254740992", false},
			{"source_session", `""`, true},
			{"source_session", `"` + caller + `"`, true},
			{"source_session", `" \t"`, false},
		} {
			limit := newSenderLimit(60, 1, func() time.Time { return senderLimitStart })
			state := &listenerDeps{client: client, registry: registry, sessions: sessions, senderLimit: limit}
			body := fmt.Sprintf(`{%s,"message":"hello","source":"agent","%s":%s}`, route.target, tc.field, tc.value)
			request := httptest.NewRequest(http.MethodPost, route.path, strings.NewReader(body))
			request = request.WithContext(withBrokerCaller(request.Context(), ciphertoken.Caller{Session: caller}))
			before, recorder := stored(), httptest.NewRecorder()
			route.handler(state, logging.New("test")).ServeHTTP(recorder, request)
			want := http.StatusBadRequest
			if tc.taken {
				want = http.StatusOK
			}
			if recorder.Code != want {
				t.Errorf("%s with %s %s answers %d, want %d: %s", route.path, tc.field, tc.value, recorder.Code, want, recorder.Body.String())
			}
			if !tc.taken && !strings.Contains(recorder.Body.String(), tc.field) {
				t.Errorf("%s refuses %s %s with %s, want the field named", route.path, tc.field, tc.value, recorder.Body.String())
			}
			if published := stored() > before; published != tc.taken {
				t.Errorf("%s with %s %s published %v, want %v", route.path, tc.field, tc.value, published, tc.taken)
			}
			if charged := limit.counts.WaitAt(caller, senderLimitStart) > 0; charged != tc.taken {
				t.Errorf("%s with %s %s charged %v, want %v", route.path, tc.field, tc.value, charged, tc.taken)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestMessageHandlersRejectBlankMessage(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, []string{"ses_target"})
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}

	cases := []struct {
		name string
		path string
		body string
	}{
		{
			name: "send",
			path: "/v1/messages/send",
			body: `{"target_session":"ses_target","message":"   "}`,
		},
		{
			name: "publish",
			path: "/v1/messages/publish",
			body: `{"topic":"notifications.team.example-team","message":"   "}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			if tc.path == "/v1/messages/send" {
				sendHandler(state, logging.New("test")).ServeHTTP(recorder, request)
			} else {
				publishHandler(state, logging.New("test")).ServeHTTP(recorder, request)
			}

			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body = %s", recorder.Code, recorder.Body.String())
			}
			t.Logf("%s blank message: %s", tc.name, recorder.Body.String())
			if body := recorder.Body.String(); body != "{\"error\":\"message is required\",\"expected\":[\"message\"]}\n" {
				t.Fatalf("body = %q", body)
			}
		})
	}
}

func TestRoleHolderStateIsNamedByEachRoutesAnswer(t *testing.T) {
	t.Parallel()
	type roleError struct {
		Error         string `json:"error"`
		Reason        string `json:"reason"`
		Holder        string `json:"holder"`
		HolderState   string `json:"holder_state"`
		LastSeen      int64  `json:"last_seen"`
		ClaimReleased bool   `json:"claim_released"`
	}
	assertKept := func(t *testing.T, client *bus.Client, recorder *httptest.ResponseRecorder, reason, holder, holderState string, lastSeen int64) {
		t.Helper()
		if recorder.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 for a message the listener kept; body = %s", recorder.Code, recorder.Body.String())
		}
		t.Logf("kept role response: %s", recorder.Body.String())
		var kept struct {
			EventID     string `json:"event_id"`
			Kept        bool   `json:"kept"`
			KeptReason  string `json:"kept_reason"`
			KeptUntil   int64  `json:"kept_until"`
			Holder      string `json:"holder"`
			HolderState string `json:"holder_state"`
			LastSeen    int64  `json:"last_seen"`
			Topic       string `json:"topic"`
		}
		if err := json.NewDecoder(recorder.Body).Decode(&kept); err != nil {
			t.Fatalf("decode kept response: %v", err)
		}
		if !kept.Kept || kept.KeptReason != reason || kept.Holder != holder || kept.HolderState != holderState ||
			kept.LastSeen != lastSeen || kept.Topic != "notifications.role.reviewer" {
			t.Fatalf("kept response = %+v, want kept with reason %s, holder %q as %q last seen %d, on the role topic", kept, reason, holder, holderState, lastSeen)
		}
		item, stored, held := readKeptRoleCopy(t, client, "reviewer")
		if !held || item.EventID != kept.EventID {
			t.Fatalf("role reviewer's kept lane holds event %q (any copy: %t), want the copy of event %s the answer kept", item.EventID, held, kept.EventID)
		}
		if want := stored.Add(roleKeepWindow).UnixMilli(); kept.KeptUntil != want {
			t.Fatalf("kept response names kept_until %d, want %d: the end of the hour of the copy the stream stored at %s", kept.KeptUntil, want, stored)
		}
	}
	tests := []struct {
		name    string
		kept    bool
		request func() *http.Request
		handler func(*listenerDeps) http.Handler
	}{
		{
			name: "publish",
			kept: true,
			request: func() *http.Request {
				return httptest.NewRequest(
					http.MethodPost,
					"/v1/messages/publish",
					strings.NewReader(`{"topic":"notifications.role.reviewer","source_session":"ses_role_state_sender","message":"please review"}`),
				)
			},
			handler: func(d *listenerDeps) http.Handler {
				return publishHandler(d, logging.New("test"))
			},
		},
		{
			name: "role lookup",
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodGet, "/v1/roles/reviewer", nil)
			},
			handler: func(d *listenerDeps) http.Handler {
				return roleGetHandler(d, logging.New("test"))
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := setupPublishTestClient(t)
			registry, sessions := setupSessionsTest(t, nil, nil)
			deps := withPublishRoute(t, &listenerDeps{client: client, registry: registry, sessions: sessions})
			handler := tc.handler(deps)
			release, held := deps.delivery.roleKeepDrains.hold(context.Background(), "reviewer")
			if !held {
				t.Fatalf("take the reviewer role's handover guard")
			}
			defer release()

			unclaimedRecorder := httptest.NewRecorder()
			handler.ServeHTTP(unclaimedRecorder, tc.request())
			if tc.kept {
				assertKept(t, client, unclaimedRecorder, "unclaimed", "", "", 0)
			} else {
				if unclaimedRecorder.Code != http.StatusNotFound {
					t.Fatalf("unclaimed status = %d, want 404; body = %s", unclaimedRecorder.Code, unclaimedRecorder.Body.String())
				}
				t.Logf("unclaimed role response: %s", unclaimedRecorder.Body.String())
				var unclaimed roleError
				if err := json.NewDecoder(unclaimedRecorder.Body).Decode(&unclaimed); err != nil {
					t.Fatalf("decode unclaimed response: %v", err)
				}
				if unclaimed.Error != "no holder for role reviewer" || unclaimed.Reason != "unclaimed" ||
					unclaimed.Holder != "" || unclaimed.LastSeen != 0 || unclaimed.ClaimReleased {
					t.Fatalf("unclaimed response = %+v", unclaimed)
				}
			}

			if err := sessions.Put("ses_holder", session.SessionEntry{
				MachineID:      "test-machine",
				SelfSubscribed: true,
			}); err != nil {
				t.Fatalf("register holder: %v", err)
			}
			entry, err := sessions.Get("ses_holder")
			if err != nil {
				t.Fatalf("read holder last seen: %v", err)
			}
			if _, _, err := registry.SetRole("ses_holder", "test-machine", "reviewer", false); err != nil {
				t.Fatalf("set holder: %v", err)
			}
			if err := sessions.Delete(context.Background(), "ses_holder"); err != nil {
				t.Fatalf("expire holder session: %v", err)
			}

			lapsedRecorder := httptest.NewRecorder()
			handler.ServeHTTP(lapsedRecorder, tc.request())
			if tc.kept {
				assertKept(t, client, lapsedRecorder, "holder_lapsed", "ses_holder", "gone", entry.UpdatedAt)
			} else {
				if lapsedRecorder.Code != http.StatusNotFound {
					t.Fatalf("lapsed status = %d, want 404; body = %s", lapsedRecorder.Code, lapsedRecorder.Body.String())
				}
				t.Logf("lapsed role response: %s", lapsedRecorder.Body.String())
				var lapsed roleError
				if err := json.NewDecoder(lapsedRecorder.Body).Decode(&lapsed); err != nil {
					t.Fatalf("decode lapsed response: %v", err)
				}
				if lapsed.Error != fmt.Sprintf(
					"role reviewer holder ses_holder lapsed; claim retained (last seen %d)",
					entry.UpdatedAt,
				) || lapsed.Reason != "holder_lapsed" || lapsed.Holder != "ses_holder" ||
					lapsed.HolderState != "gone" ||
					lapsed.LastSeen != entry.UpdatedAt || lapsed.ClaimReleased {
					t.Fatalf("lapsed response = %+v", lapsed)
				}
			}
			holder, err := registry.RoleHolder("reviewer")
			if err != nil {
				t.Fatalf("read the retained claim: %v", err)
			}
			if holder != "ses_holder" {
				t.Fatalf("claim holder after the lapsed answer = %q, want ses_holder's, untouched", holder)
			}
		})
	}
}

func TestRoleHolderLapsedResponseDoesNotInventLastSeen(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	if _, _, err := registry.SetRole("ses_lapsed", "test-machine", "reviewer", false); err != nil {
		t.Fatalf("set lapsed holder: %v", err)
	}
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}

	recorder := httptest.NewRecorder()
	roleGetHandler(state, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/roles/reviewer", nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body = %s", recorder.Code, recorder.Body.String())
	}
	var response struct {
		LastSeen *int64 `json:"last_seen"`
	}
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatalf("decode lapsed response: %v", err)
	}
	if response.LastSeen != nil {
		t.Fatalf("last_seen = %d, want omitted when no session heartbeat is available", *response.LastSeen)
	}
}

func trailingListeners(t *testing.T, stores ...store.OpenOption) (claimant, observer *listenerDeps) {
	t.Helper()
	return trailingListenersOn(t, clocktest.New(time.Now()), nil, stores...)
}

func trailingListenersOn(t *testing.T, sessionClock *clocktest.Fake, clientOptions []bus.ConnectOption, stores ...store.OpenOption) (claimant, observer *listenerDeps) {
	t.Helper()
	client := setupPublishTestClient(t, clientOptions...)
	deliveryClock := clocktest.New(time.Now())
	open := func(name string) *listenerDeps {
		t.Helper()
		registry, err := store.Open(t.Context(), client.Conn, append([]store.OpenOption{store.WithReplicas(1), store.WithClock(sessionClock.Now)}, stores...)...)
		if err != nil {
			t.Fatalf("open the %s's interest registry: %v", name, err)
		}
		t.Cleanup(registry.StopWatch)
		waitForRegistry(t, registry)
		sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1), session.WithSessionClock(sessionClock.Now))
		if err != nil {
			t.Fatalf("open the %s's session registry: %v", name, err)
		}
		t.Cleanup(sessions.StopWatch)
		waitForSessions(t, sessions)
		agents, err := legionagents.Open(t.Context(), client.Conn, legionagents.WithReplicas(1))
		if err != nil {
			t.Fatalf("open the %s's legion agent registry: %v", name, err)
		}
		d := withRoleClaimDrain(t, &listenerDeps{client: client, registry: registry, sessions: sessions, legionAgents: newLegionAgentRegistry(agents)})
		d.delivery.clock = deliveryClock
		return d
	}
	claimant, observer = open("claimant"), open("observer")
	observer.sessions.StopWatch()
	return claimant, observer
}

func claimRole(t *testing.T, d *listenerDeps, sessionID, role string) {
	t.Helper()
	if err := d.sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	recorder := httptest.NewRecorder()
	roleSetHandler(d, "test-machine", logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/roles/set",
		strings.NewReader(fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role))))
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status %d %s", sessionID, role, recorder.Code, recorder.Body.String())
	}
}

func roleClaimLiveWindow(d *listenerDeps) time.Duration {
	live, _ := d.sessions.Windows()
	return live
}

const registrationStampLead = time.Second

func ageRoleClaim(t *testing.T, d *listenerDeps, role string, age time.Duration) {
	t.Helper()
	roles, err := d.client.JS().KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	entry, err := roles.Get(role)
	if err != nil {
		t.Fatalf("read %s's claim: %v", role, err)
	}
	claim, err := store.DecodeRoleClaim(entry.Value())
	if err != nil {
		t.Fatalf("decode %s's claim: %v", role, err)
	}
	aged := min(time.Now().UnixMilli(), claim.LastAnsweredAt()) - (age + registrationStampLead).Milliseconds()
	claim.ClaimedAt, claim.RenewedAt = aged, aged
	if d.registry.ClaimRenewedWithin(claim, age) {
		t.Fatalf("%s's claim, aged to %d, still reads renewed within %s on its registry's clock: it was stamped ahead of that clock", role, aged, age)
	}
	record, err := json.Marshal(claim)
	if err != nil {
		t.Fatalf("encode %s's aged claim: %v", role, err)
	}
	if _, err := roles.Update(role, record, entry.Revision()); err != nil {
		t.Fatalf("store %s's aged claim: %v", role, err)
	}
}

func TestARoleClaimWritesTheServingPortOutOfTheClaimantsEntry(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_ported_claimant"
	registry, sessions := setupSessionsTest(t, nil, nil)
	if err := sessions.Put(sessionID, session.SessionEntry{Port: 8080, MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("store the entry an earlier listener wrote: %v", err)
	}

	recorder := httptest.NewRecorder()
	deps := withRoleClaimDrain(t, &listenerDeps{client: setupPublishTestClient(t), registry: registry, sessions: sessions})
	roleSetHandler(deps, "test-machine", logging.New("test")).ServeHTTP(recorder,
		httptest.NewRequest(http.MethodPost, "/v1/roles/set", strings.NewReader(`{"session_id":"`+sessionID+`","role":"ported-claimant"}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s claims ported-claimant: status %d %s", sessionID, recorder.Code, recorder.Body.String())
	}

	entry, err := sessions.Get(sessionID)
	if err != nil {
		t.Fatalf("read the claimant's entry back: %v", err)
	}
	if entry.Port != 0 {
		t.Fatalf("the refreshed entry names port %d, want none: this listener delivers nothing to a port, and a renewed entry that names one is a session reported as receiving messages nobody hands it", entry.Port)
	}
	if !entry.SelfSubscribed || entry.MachineID != "test-machine" {
		t.Fatalf("the refreshed entry %+v, want it still self-subscribed on test-machine", entry)
	}
}

func TestARoleLookupWhoseSessionCacheTrailsTheBucketKeepsAFreshClaim(t *testing.T) {
	t.Parallel()
	claimant, observer := trailingListeners(t)
	lookup := func(role string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		roleGetHandler(observer, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/roles/"+role, nil))
		return recorder
	}

	claimRole(t, claimant, "ses_fresh_holder", "fresh-claim")
	if answer := lookup("fresh-claim"); answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), `"holder":"ses_fresh_holder"`) {
		t.Fatalf("GET /v1/roles/fresh-claim on a listener whose session cache trails the bucket: status %d %s, want 200 naming ses_fresh_holder", answer.Code, answer.Body.String())
	}
	if holder, err := claimant.registry.RoleHolder("fresh-claim"); err != nil || holder != "ses_fresh_holder" {
		t.Fatalf("the fresh claim after the lookup = %q, %v; want ses_fresh_holder's", holder, err)
	}

	claimRole(t, claimant, "ses_gone_holder", "lapsed-claim")
	if err := claimant.sessions.Delete(context.Background(), "ses_gone_holder"); err != nil {
		t.Fatalf("end ses_gone_holder's session: %v", err)
	}
	if answer := lookup("lapsed-claim"); answer.Code != http.StatusNotFound || !strings.Contains(answer.Body.String(), `"claim_released":false`) {
		t.Fatalf("GET /v1/roles/lapsed-claim for a holder gone from the bucket: status %d %s, want 404 retaining the claim", answer.Code, answer.Body.String())
	}
	if holder, err := claimant.registry.RoleHolder("lapsed-claim"); err != nil || holder != "ses_gone_holder" {
		t.Fatalf("the lapsed claim after the lookup = %q, %v; want it left for the reaper", holder, err)
	}

	roles, err := claimant.client.JS().KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	stored, err := json.Marshal(store.RoleClaim{HolderSessionID: "ses:bad", ClaimedAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatalf("encode the ses:bad claim: %v", err)
	}
	if _, err := roles.Put("invalid-holder", stored); err != nil {
		t.Fatalf("store the ses:bad claim: %v", err)
	}
	if answer := lookup("invalid-holder"); answer.Code != http.StatusNotFound || !strings.Contains(answer.Body.String(), `"holder_state":"gone"`) {
		t.Fatalf("GET /v1/roles/invalid-holder for holder ses:bad, which no session can register as: status %d %s, want 404 naming it gone", answer.Code, answer.Body.String())
	}
	if holder, err := claimant.registry.RoleHolder("invalid-holder"); err != nil || holder != "ses:bad" {
		t.Fatalf("the ses:bad claim after the lookup = %q, %v; want it left for the reaper", holder, err)
	}
}

func TestASoftClaimWhoseSessionCacheTrailsTheBucketLeavesALiveHolderItsRole(t *testing.T) {
	t.Parallel()
	claimant, observer := trailingListeners(t)
	claimRole(t, claimant, "ses_live_holder", "contested")
	if err := observer.sessions.Put("ses_resumer", session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register ses_resumer: %v", err)
	}
	recorder := httptest.NewRecorder()
	roleSetHandler(observer, "test-machine", logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/roles/set",
		strings.NewReader(`{"session_id":"ses_resumer","role":"contested","soft":true}`)))
	if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), `"holder":"ses_live_holder"`) {
		t.Fatalf("soft claim of a live holder's role on a listener whose session cache trails the bucket: status %d %s, want 409 naming ses_live_holder", recorder.Code, recorder.Body.String())
	}
	if holder, err := claimant.registry.RoleHolder("contested"); err != nil || holder != "ses_live_holder" {
		t.Fatalf("the contested claim after the soft claim = %q, %v; want ses_live_holder's", holder, err)
	}
}

func TestTheRoleReaperWhoseSessionCacheTrailsTheBucketKeepsAFreshClaim(t *testing.T) {
	t.Parallel()
	claimant, observer := trailingListeners(t)
	claimRole(t, claimant, "ses_fresh_holder", "fresh-claim")
	claimRole(t, claimant, "ses_gone_holder", "lapsed-claim")
	if err := claimant.sessions.Delete(context.Background(), "ses_gone_holder"); err != nil {
		t.Fatalf("end ses_gone_holder's session: %v", err)
	}
	ageRoleClaim(t, claimant, "lapsed-claim", 2*observer.sessions.TTL())
	live := func(sessionID string) bool {
		return roleHolderMayBeLive(logging.New("test"), clock.Real(), observer.sessions, sessionID)
	}
	if sweep, err := observer.registry.ReapRoleClaims(context.Background(), live, observer.sessions.TTL(), observer.sessions.TTL()); err != nil || sweep.Reaped != 1 {
		t.Fatalf("reap role claims = %+v, %v; want the one claim whose holder left the bucket", sweep, err)
	}
	for role, want := range map[string]string{"fresh-claim": "ses_fresh_holder", "lapsed-claim": ""} {
		if holder, err := claimant.registry.RoleHolder(role); err != nil || holder != want {
			t.Fatalf("%s after the reaper = %q, %v; want %q", role, holder, err, want)
		}
	}
}

func TestTheInterestReaperWhoseSessionCacheTrailsTheBucketKeepsALiveSessionsInterest(t *testing.T) {
	t.Parallel()
	judged := time.Now()
	claimant, observer := trailingListeners(t, store.WithClock(func() time.Time { return judged }))
	interests, err := claimant.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	stale := judged.Add(-20 * time.Minute).UnixMilli()
	for _, sessionID := range []string{"ses_fresh", "ses_gone"} {
		if err := claimant.sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
		stored, err := json.Marshal(store.Interest{SessionID: sessionID, MachineID: "test-machine", Topics: []string{"notifications.agent." + sessionID}, UpdatedAt: stale})
		if err != nil {
			t.Fatalf("encode %s's interest: %v", sessionID, err)
		}
		if _, err := interests.Put(sessionID, stored); err != nil {
			t.Fatalf("store %s's interest: %v", sessionID, err)
		}
	}
	if err := claimant.sessions.Delete(context.Background(), "ses_gone"); err != nil {
		t.Fatalf("end ses_gone's session: %v", err)
	}
	testwait.Until(t, "the observer's interest cache to hold the interests of ses_fresh and ses_gone", func() (string, bool) {
		_, fresh := observer.registry.Cached("ses_fresh")
		_, gone := observer.registry.Cached("ses_gone")
		return fmt.Sprintf("holds ses_fresh's %t, ses_gone's %t", fresh, gone), fresh && gone
	})
	if _, err := observer.sessions.Get("ses_fresh"); err == nil {
		t.Fatal("the observer's session cache already holds ses_fresh, so the reaper's bucket read is not under test")
	}

	sweep, err := observer.registry.Reap(t.Context(), func(sessionID string) (bool, error) {
		return sessionMayBeLive(clock.Real(), observer.sessions, sessionID)
	}, interestLastWrite(observer.registry), 10*time.Minute)
	if err != nil || sweep != (store.InterestSweep{Reaped: 1}) {
		t.Fatalf("Reap = %+v, %v; want only the interest whose session left the bucket deleted", sweep, err)
	}
	if _, err := interests.Get("ses_fresh"); err != nil {
		t.Fatalf("ses_fresh's interest after the reaper: %v, want it kept", err)
	}
	if _, err := interests.Get("ses_gone"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("ses_gone's interest after the reaper: %v, want it deleted", err)
	}
}

type stalledReadKV struct {
	nats.KeyValue
	leader   bus.KeyValue
	stalls   func(stalledRead) bool
	began    *testwait.Stream[stalledRead]
	released <-chan struct{}
}

type stalledRead struct {
	key string
	ctx context.Context
}

func (kv stalledReadKV) Get(key string) (nats.KeyValueEntry, error) {
	read := stalledRead{key: key}
	if !kv.stalls(read) {
		return kv.KeyValue.Get(key)
	}
	kv.began.Add(read)
	<-kv.released
	return nil, errors.New("the session bucket's read never answered")
}

func (kv stalledReadKV) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	read := stalledRead{key: key, ctx: ctx}
	if !kv.stalls(read) {
		return kv.leader.NewestFromLeader(ctx, key)
	}
	kv.began.Add(read)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-kv.released:
		return nil, errors.New("the session bucket's leader read never answered")
	}
}

func swapSessionBucket(t *testing.T, delivery *sessionDelivery, sessions *session.SessionRegistry, wrap func(nats.KeyValue) nats.KeyValue) {
	t.Helper()
	swapSessionHandle(t, delivery, sessions, func(old bus.KeyValue) bus.KeyValue {
		wrapped := wrap(old.Legacy())
		return bus.NewKeyValue(wrapped, watchHandleFor(wrapped, old.WatchHandle()), old.Streams())
	})
}

func swapSessionHandle(t *testing.T, delivery *sessionDelivery, sessions *session.SessionRegistry, swap func(bus.KeyValue) bus.KeyValue) {
	t.Helper()
	awaitConsumerDeletes(t, delivery, "the session registry's bucket handle is swapped")
	registry := reflect.ValueOf(sessions).Elem()
	field := registry.FieldByName("watcher")
	watcher := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
	swapped := swap(watcher.Interface().(*kvwatch.Watcher).KV())
	replacement := reflect.ValueOf(kvwatch.New("session registry", swapped, discardingCache{}))
	muField := registry.FieldByName("mu")
	if muField.Type() != reflect.TypeOf(sync.RWMutex{}) {
		t.Fatalf("session.SessionRegistry.mu is %s, want sync.RWMutex: swapSessionBucket locks it as one", muField.Type())
	}
	mu := (*sync.RWMutex)(unsafe.Pointer(muField.UnsafeAddr()))
	mu.Lock()
	watcher.Set(replacement)
	mu.Unlock()
}

func stallSessionReads(t *testing.T, delivery *sessionDelivery, sessions *session.SessionRegistry, keys ...string) *testwait.Stream[stalledRead] {
	t.Helper()
	return stallSessionReadsWhen(t, delivery, sessions, func(read stalledRead) bool { return len(keys) == 0 || slices.Contains(keys, read.key) })
}

func stallSessionReadsWhen(t *testing.T, delivery *sessionDelivery, sessions *session.SessionRegistry, stalls func(stalledRead) bool) *testwait.Stream[stalledRead] {
	t.Helper()
	released := make(chan struct{})
	t.Cleanup(func() { close(released) })
	began := &testwait.Stream[stalledRead]{}
	swapSessionHandle(t, delivery, sessions, func(old bus.KeyValue) bus.KeyValue {
		stalled := stalledReadKV{KeyValue: old.Legacy(), leader: old, stalls: stalls, began: began, released: released}
		return bus.NewKeyValue(stalled, old.WatchHandle(), old.Streams())
	})
	return began
}

func serveOnItsOwn(handler http.Handler, request *http.Request) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		answered <- recorder
	}()
	return answered
}

type sessionRead int

const (
	directGet sessionRead = iota
	leaderRead
	backgroundLeaderRead
)

func (r sessionRead) String() string {
	switch r {
	case directGet:
		return "direct get"
	case leaderRead:
		return "leader read"
	default:
		return "leader read under no deadline"
	}
}

func pastStalledRead[T any](t *testing.T, fake *clocktest.Fake, began *testwait.Stream[stalledRead], sessionID string, read sessionRead, answered <-chan T, what string) T {
	t.Helper()
	start := fake.Now()
	stalled := testwait.Next(t, "the read of "+sessionID+"'s session to reach the stalled bucket", began, func(r stalledRead) bool { return r.key == sessionID })
	if leader := stalled.ctx != nil; leader != (read != directGet) {
		t.Fatalf("the read of %s's session reached the stalled bucket as a leader read: %t, want a %s", sessionID, leader, read)
	}
	fake.AwaitArmedAt(t, "the bound of the read of "+sessionID+"'s session, roleHolderReadTimeout on its caller's clock", start.Add(roleHolderReadTimeout))
	select {
	case <-answered:
		t.Fatalf("%s answered while the read of %s's session was still held, before its bound passed", what, sessionID)
	default:
	}
	fake.Advance(roleHolderReadTimeout)
	if read == leaderRead && stalled.ctx.Err() == nil {
		t.Fatalf("the leader read of %s's session was still under way once the fake passed its bound: its context had not ended, so a bound other than roleHolderReadTimeout on its caller's clock holds it", sessionID)
	}
	return testwait.Receive(t, what+" to answer once the bound of the read of "+sessionID+"'s session passed", answered)
}

type discardingCache struct{}

func (discardingCache) Apply(kvwatch.Entry, kvwatch.Read) {}
func (discardingCache) BeginRead(kvwatch.Read)            {}
func (discardingCache) CompleteRead(kvwatch.Read)         {}

func TestARoleHolderWhoseSessionCannotBeReadKeepsItsClaim(t *testing.T) {
	t.Parallel()
	holderOf := func(t *testing.T, d *listenerDeps, role string) string {
		t.Helper()
		holder, err := d.registry.RoleHolder(role)
		if err != nil {
			t.Fatalf("read the %s claim: %v", role, err)
		}
		return holder
	}
	t.Run("lookup", func(t *testing.T) {
		t.Parallel()
		claimant, observer := trailingListeners(t)
		claimRole(t, claimant, "ses_holder", "unread")
		began := stallSessionReads(t, observer.consumers, observer.sessions, "ses_holder")
		fake := clocktest.New(time.Now())
		observer.clock = fake
		answered := serveOnItsOwn(roleGetHandler(observer, logging.New("test")), httptest.NewRequest(http.MethodGet, "/v1/roles/unread", nil))
		recorder := pastStalledRead(t, fake, began, "ses_holder", directGet, answered, "GET /v1/roles/unread")
		const read = "read the holder session of role unread"
		if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), read) {
			t.Fatalf("GET /v1/roles/unread while the holder's session cannot be read: status %d %s, want 503 naming %q", recorder.Code, recorder.Body.String(), read)
		}
		if holder := holderOf(t, claimant, "unread"); holder != "ses_holder" {
			t.Fatalf("the claim after the lookup is held by %q, want ses_holder", holder)
		}
	})
	t.Run("soft claim", func(t *testing.T) {
		t.Parallel()
		claimant, observer := trailingListeners(t)
		claimRole(t, claimant, "ses_holder", "unread")
		if err := observer.sessions.Put("ses_resumer", session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
			t.Fatalf("register ses_resumer: %v", err)
		}
		began := stallSessionReads(t, observer.consumers, observer.sessions, "ses_holder")
		fake := clocktest.New(time.Now())
		observer.clock = fake
		answered := serveOnItsOwn(roleSetHandler(observer, "test-machine", logging.New("test")), httptest.NewRequest(http.MethodPost, "/v1/roles/set",
			strings.NewReader(`{"session_id":"ses_resumer","role":"unread","soft":true}`)))
		recorder := pastStalledRead(t, fake, began, "ses_holder", leaderRead, answered, "the soft claim of role unread")
		const read = "read the holder session of role unread"
		if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), read) {
			t.Fatalf("soft claim while the holder's session cannot be read: status %d %s, want 503 naming %q", recorder.Code, recorder.Body.String(), read)
		}
		if holder := holderOf(t, claimant, "unread"); holder != "ses_holder" {
			t.Fatalf("the claim after the soft claim is held by %q, want ses_holder", holder)
		}
	})
	t.Run("role delivery", func(t *testing.T) {
		t.Parallel()
		harness := newListenerDeliveryHarness(t)
		claimant := &listenerDeps{client: harness.client, registry: harness.registry, delivery: &harness.config}
		var err error
		if claimant.sessions, err = session.OpenSessionRegistry(t.Context(), harness.client.Conn, session.WithSessionReplicas(1), session.WithSessionClock(harness.sessionClock.Now)); err != nil {
			t.Fatalf("open the claimant's session registry: %v", err)
		}
		t.Cleanup(claimant.sessions.StopWatch)
		harness.sessions.StopWatch()
		claimRole(t, claimant, "ses_holder", "unread")
		awaitKeptHandoversIdle(t, &harness.config, "unread")
		began := stallSessionReads(t, nil, harness.sessions, "ses_holder")
		fake := clocktest.New(time.Now())
		var forwards atomic.Int32
		cfg := harness.config
		cfg.clock = fake
		cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
			forwards.Add(1)
			return nil
		})
		cfg = wireTestRoleForwarder(t, cfg)
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+"unread", "unread-holder-delivery")
		probe, err := harness.client.Conn.SubscribeSync("notifications.envoy.exceptions." + item.Topic)
		if err != nil {
			t.Fatalf("subscribe exception probe: %v", err)
		}
		t.Cleanup(func() { _ = probe.Unsubscribe() })
		if err := harness.client.Conn.Flush(); err != nil {
			t.Fatalf("flush exception probe: %v", err)
		}
		data := marshalListenerEnvelope(t, item)
		delivered := make(chan struct{})
		go func() {
			defer close(delivered)
			coreNATSDeliveryHandler(cfg)(&nats.Msg{Subject: item.Topic, Data: data})
		}()
		pastStalledRead(t, fake, began, "ses_holder", directGet, delivered, "the role lane's delivery to role unread")
		cfg.roleForwards.settled(t)
		if forwards.Load() != 0 {
			t.Fatalf("role delivery while the holder's session cannot be read forwarded %d times, want none", forwards.Load())
		}
		assertDeliveryException(t, probe, item, "delivery_failed")
		if holder := holderOf(t, claimant, "unread"); holder != "ses_holder" {
			t.Fatalf("the claim after the delivery is held by %q, want ses_holder", holder)
		}
	})
	t.Run("reaper", func(t *testing.T) {
		t.Parallel()
		claimant, observer := trailingListeners(t)
		claimRole(t, claimant, "ses_holder", "unread")
		began := stallSessionReads(t, observer.consumers, observer.sessions, "ses_holder")
		fake := clocktest.New(time.Now())
		live := func(sessionID string) bool {
			return roleHolderMayBeLive(logging.New("test"), fake, observer.sessions, sessionID)
		}
		type sweepAnswer struct {
			sweep store.RoleClaimSweep
			err   error
		}
		swept := make(chan sweepAnswer, 1)
		go func() {
			sweep, err := observer.registry.ReapRoleClaims(context.Background(), live, observer.sessions.TTL(), 0)
			swept <- sweepAnswer{sweep: sweep, err: err}
		}()
		answer := pastStalledRead(t, fake, began, "ses_holder", backgroundLeaderRead, swept, "the role reaper's sweep")
		if answer.err != nil || answer.sweep.Reaped != 0 {
			t.Fatalf("reap role claims while the holder's session cannot be read = %+v, %v; want none", answer.sweep, answer.err)
		}
		if holder := holderOf(t, claimant, "unread"); holder != "ses_holder" {
			t.Fatalf("the claim after the reaper is held by %q, want ses_holder", holder)
		}
	})
	t.Run("a resolution's read of its holder", func(t *testing.T) {
		t.Parallel()
		_, sessions := setupSessionsTest(t, nil, nil)
		fake := clocktest.New(time.Now())
		ctx, cancel := clock.WithShownTimeout(fake, t.Context(), time.Hour)
		defer cancel()
		began := &testwait.Stream[stalledRead]{}
		read := func(readCtx context.Context, sessionID string) (session.SessionEntry, error) {
			began.Add(stalledRead{key: "ses_holder", ctx: readCtx})
			<-readCtx.Done()
			return session.SessionEntry{}, fmt.Errorf("read session %s from the bucket: %w", sessionID, readCtx.Err())
		}
		type holderAnswer struct {
			entry session.SessionEntry
			err   error
		}
		answered := make(chan holderAnswer, 1)
		go func() {
			entry, err := holderRecord(ctx, fake, sessions, "ses_holder", read)
			answered <- holderAnswer{entry: entry, err: err}
		}()
		answer := pastStalledRead(t, fake, began, "ses_holder", leaderRead, answered, "holderRecord")
		if !errors.Is(answer.err, context.DeadlineExceeded) {
			t.Fatalf("holderRecord once the bound of its read passed = %+v, %v; want the read's context.DeadlineExceeded", answer.entry, answer.err)
		}
	})
}

func TestPublishHandler_ReportsRoleHolderOnlyWhenLive(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	state := withPublishRoute(t, &listenerDeps{client: client, registry: registry, sessions: sessions})
	handler := publishHandler(state, logging.New("test"))

	t.Run("unheld role is kept and answered 202 without publishing on the role topic", func(t *testing.T) {
		roleProbe, err := client.Conn.SubscribeSync("notifications.role.unheld")
		if err != nil {
			t.Fatalf("subscribe to unheld role: %v", err)
		}
		t.Cleanup(func() { _ = roleProbe.Unsubscribe() })
		exceptionProbe, err := client.Conn.SubscribeSync("notifications.envoy.exceptions.notifications.role.unheld")
		if err != nil {
			t.Fatalf("subscribe to unheld-role exception lane: %v", err)
		}
		t.Cleanup(func() { _ = exceptionProbe.Unsubscribe() })
		if err := client.Conn.Flush(); err != nil {
			t.Fatalf("flush unheld-role subscriptions: %v", err)
		}

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(`{"topic":"notifications.role.unheld","source_session":"ses_holder_only_sender","message":"please review"}`))
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202 for a kept message; body = %s", recorder.Code, recorder.Body.String())
		}
		t.Logf("publish unheld role: %s", recorder.Body.String())
		var kept struct {
			Kept       bool   `json:"kept"`
			KeptReason string `json:"kept_reason"`
			Holder     string `json:"holder"`
		}
		if err := json.NewDecoder(recorder.Body).Decode(&kept); err != nil {
			t.Fatalf("decode the kept answer: %v", err)
		}
		if !kept.Kept || kept.KeptReason != "unclaimed" || kept.Holder != "" {
			t.Fatalf("kept answer = %+v, want kept with reason unclaimed and no holder", kept)
		}
		awaitKeptHandoversIdle(t, state.delivery, "unheld")
		nothingHeardBefore(t, roleProbe, "an unheld role message on the role topic")
		nothingHeardBefore(t, exceptionProbe, "an unheld-role exception")
	})

}

func TestRoleGetHandlerReturnsLiveHolder(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	if err := sessions.Put("ses_holder", session.SessionEntry{MachineID: "test-machine", Host: "example-host-a", SelfSubscribed: true}); err != nil {
		t.Fatalf("register holder: %v", err)
	}
	if _, _, err := registry.SetRole("ses_holder", "test-machine", "reviewer", false); err != nil {
		t.Fatalf("set holder: %v", err)
	}
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	mux := http.NewServeMux()
	registerV1Routes(mux, state, "test-machine", logging.New("test"))

	t.Run("live", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/roles/reviewer", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
		}
		var response struct {
			Role      string `json:"role"`
			Holder    string `json:"holder"`
			MachineID string `json:"machine_id"`
			Host      string `json:"host"`
			LastSeen  int64  `json:"last_seen"`
		}
		if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
			t.Fatalf("decode role response: %v", err)
		}
		if response.Role != "reviewer" || response.Holder != "ses_holder" || response.LastSeen == 0 {
			t.Fatalf("role response = %+v", response)
		}
		if response.MachineID != "test-machine" {
			t.Fatalf("machine_id = %q, want the routing listener's own machine unchanged", response.MachineID)
		}
		if response.Host != "example-host-a" {
			t.Fatalf("host = %q, want the holder's reported host", response.Host)
		}
	})

	t.Run("unheld", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/roles/unheld", nil))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404; body = %s", recorder.Code, recorder.Body.String())
		}
		if body := recorder.Body.String(); body != "{\"error\":\"no holder for role unheld\",\"reason\":\"unclaimed\",\"claim_revision\":0}\n" {
			t.Fatalf("body = %q", body)
		}
	})
}

func TestRoleClaimRestoresWhileHolderIsLiveAndDropsAfterTTL(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	const (
		sessionID  = "ses_role_restart"
		role       = "restart-survivor"
		sessionTTL = stagedAhead
	)
	sessionClock := clocktest.New(time.Now())
	firstRegistry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open first role registry: %v", err)
	}
	t.Cleanup(firstRegistry.StopWatch)
	firstSessions, err := session.OpenSessionRegistry(t.Context(), client.Conn,
		session.WithSessionReplicas(1),
		session.WithSessionTTL(sessionTTL),
		session.WithSessionClock(sessionClock.Now))
	if err != nil {
		t.Fatalf("open first session registry: %v", err)
	}
	t.Cleanup(firstSessions.StopWatch)
	if err := firstSessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register role holder: %v", err)
	}
	firstState := withRoleClaimDrain(t, &listenerDeps{client: client, registry: firstRegistry, sessions: firstSessions})
	claim := httptest.NewRecorder()
	roleSetHandler(firstState, "test-machine", logging.New("test")).ServeHTTP(
		claim,
		httptest.NewRequest(
			http.MethodPost,
			"/v1/roles/set",
			strings.NewReader(`{"session_id":"ses_role_restart","role":"restart-survivor","soft":true,"previous_session_id":"ses_previous"}`),
		),
	)
	if claim.Code != http.StatusOK {
		t.Fatalf("claim role: status = %d, body = %s", claim.Code, claim.Body.String())
	}
	persisted, err := firstRegistry.RoleClaim(context.Background(), role)
	if err != nil {
		t.Fatalf("read persisted role claim: %v", err)
	}
	if persisted.HolderSessionID != sessionID || persisted.ClaimedAt <= 0 ||
		persisted.PreviousSessionID != "ses_previous" {
		t.Fatalf("persisted claim = %+v", persisted)
	}

	var elapsed atomic.Int64
	opened := time.Now()
	clock := func() time.Time { return opened.Add(time.Duration(elapsed.Load())) }
	restoredRegistry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1), store.WithClock(clock))
	if err != nil {
		t.Fatalf("restore role registry: %v", err)
	}
	t.Cleanup(restoredRegistry.StopWatch)
	restoredSessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1), session.WithSessionClock(sessionClock.Now))
	if err != nil {
		t.Fatalf("restore session registry: %v", err)
	}
	t.Cleanup(restoredSessions.StopWatch)
	waitForSessions(t, restoredSessions)
	restoredState := &listenerDeps{client: client, registry: restoredRegistry, sessions: restoredSessions}
	get := func() *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		roleGetHandler(restoredState, logging.New("test")).ServeHTTP(
			recorder,
			httptest.NewRequest(http.MethodGet, "/v1/roles/"+role, nil),
		)
		return recorder
	}

	if response := get(); response.Code != http.StatusOK {
		t.Fatalf("restored live role: status = %d, body = %s", response.Code, response.Body.String())
	}

	if err := restoredSessions.Delete(context.Background(), sessionID); err != nil {
		t.Fatalf("expire restored holder: %v", err)
	}
	if response := get(); response.Code != http.StatusNotFound {
		t.Fatalf("unregistered restored role: status = %d, want 404; body = %s", response.Code, response.Body.String())
	}
	if holder, err := restoredRegistry.RoleHolder(role); err != nil || holder != sessionID {
		t.Fatalf("restored grace claim = %q, %v; want %q", holder, err, sessionID)
	}

	if ttl := restoredSessions.TTL(); ttl != sessionTTL {
		t.Fatalf("restored session TTL = %s, want the bucket's %s", ttl, sessionTTL)
	}
	live, _ := restoredSessions.Windows()
	elapsed.Store(int64(live))
	if response := get(); response.Code != http.StatusNotFound {
		t.Fatalf("expired role status = %d, want 404; body = %s", response.Code, response.Body.String())
	}
	if holder, err := restoredRegistry.RoleHolder(role); err != nil || holder != sessionID {
		t.Fatalf("the claim after the grace and a lookup = %q, %v; want %q, since a lookup releases nothing", holder, err, sessionID)
	}
	sweep, err := restoredRegistry.ReapRoleClaims(context.Background(), func(id string) bool {
		return roleHolderMayBeLive(logging.New("test"), restoredState.clk(), restoredSessions, id)
	}, live, live)
	if err != nil || sweep.Reaped != 1 {
		t.Fatalf("the role reaper released %+v, %v; want the one claim whose holder is gone", sweep, err)
	}
	if holder, err := restoredRegistry.RoleHolder(role); err != nil || holder != "" {
		t.Fatalf("expired role claim = %q, %v; want removed", holder, err)
	}
}

func TestRoleSetHandlerSoftClaim(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	for _, id := range []string{"ses_live", "ses_resumer", "ses_heir"} {
		if err := sessions.Put(id, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	state := withRoleClaimDrain(t, &listenerDeps{client: client, registry: registry, sessions: sessions})
	mux := http.NewServeMux()
	registerV1Routes(mux, state, "test-machine", logging.New("test"))
	post := func(body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/roles/set", strings.NewReader(body)))
		return recorder
	}

	t.Run("live holder is refused with 409 naming the holder", func(t *testing.T) {
		if rec := post(`{"session_id":"ses_live","role":"sre"}`); rec.Code != http.StatusOK {
			t.Fatalf("seed hard claim: status = %d, body = %s", rec.Code, rec.Body.String())
		}
		rec := post(`{"session_id":"ses_resumer","role":"sre","soft":true}`)
		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409; body = %s", rec.Code, rec.Body.String())
		}
		var response struct {
			Error  string `json:"error"`
			Role   string `json:"role"`
			Holder string `json:"holder"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
			t.Fatalf("decode 409 body: %v", err)
		}
		if response.Role != "sre" || response.Holder != "ses_live" || response.Error == "" {
			t.Fatalf("409 body = %+v", response)
		}
		holder, err := registry.RoleHolder("sre")
		if err != nil || holder != "ses_live" {
			t.Fatalf("holder after refused soft claim = %q, %v; want ses_live", holder, err)
		}
	})

	t.Run("dead holder is superseded", func(t *testing.T) {
		if err := sessions.Delete(context.Background(), "ses_live"); err != nil {
			t.Fatalf("expire holder session: %v", err)
		}
		rec := post(`{"session_id":"ses_heir","role":"sre","soft":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		holder, err := registry.RoleHolder("sre")
		if err != nil || holder != "ses_heir" {
			t.Fatalf("holder after soft claim over dead holder = %q, %v; want ses_heir", holder, err)
		}
	})

	t.Run("hard claim still takes a live holder's role", func(t *testing.T) {
		rec := post(`{"session_id":"ses_resumer","role":"sre"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		holder, err := registry.RoleHolder("sre")
		if err != nil || holder != "ses_resumer" {
			t.Fatalf("holder after hard claim = %q, %v; want ses_resumer", holder, err)
		}
	})

	t.Run("a live predecessor of the claimant's own client instance gives up the role", func(t *testing.T) {
		const instance = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
		for _, id := range []string{"ses_resumer", "ses_fork_child"} {
			if err := sessions.Put(id, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, ClientInstanceID: instance}); err != nil {
				t.Fatalf("register %s in the forking client instance: %v", id, err)
			}
		}
		rec := post(`{"session_id":"ses_fork_child","role":"sre","soft":true,"previous_session_id":"ses_resumer"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		holder, err := registry.RoleHolder("sre")
		if err != nil || holder != "ses_fork_child" {
			t.Fatalf("holder after child's soft claim = %q, %v; want ses_fork_child", holder, err)
		}
	})

	t.Run("a live holder that is not the declared predecessor is still refused", func(t *testing.T) {
		rec := post(`{"session_id":"ses_resumer","role":"sre","soft":true,"previous_session_id":"ses_heir"}`)
		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409; body = %s", rec.Code, rec.Body.String())
		}
		holder, err := registry.RoleHolder("sre")
		if err != nil || holder != "ses_fork_child" {
			t.Fatalf("holder after refused claim = %q, %v; want ses_fork_child", holder, err)
		}
	})

	t.Run("a holder no session can register as is superseded", func(t *testing.T) {
		roles, err := client.JS().KeyValue(bus.RoleClaimBucket)
		if err != nil {
			t.Fatalf("open the role bucket: %v", err)
		}
		if _, err := roles.Put("legacy", []byte("ses:bad")); err != nil {
			t.Fatalf("store the bare-string ses:bad claim: %v", err)
		}
		rec := post(`{"session_id":"ses_heir","role":"legacy","soft":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		holder, err := registry.RoleHolder("legacy")
		if err != nil || holder != "ses_heir" {
			t.Fatalf("holder after soft claim over ses:bad = %q, %v; want ses_heir", holder, err)
		}
	})
}

func registerInstance(t *testing.T, sessions *session.SessionRegistry, sessionID, instanceID string) {
	t.Helper()
	if err := sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, ClientInstanceID: instanceID}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
}

func TestRoleSetHandlerSoftClaimPredecessorInstance(t *testing.T) {
	t.Parallel()
	const (
		claimantInstance = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
		otherInstance    = "9b8a7c6d5e4f3a2b9b8a7c6d5e4f3a2b"
	)
	claimant, observer := trailingListeners(t)
	route := func(d *listenerDeps) (*logtest.Buffer, func(body string) *httptest.ResponseRecorder) {
		logs := &logtest.Buffer{}
		handler := roleSetHandler(d, "test-machine", logging.NewWithWriter("test", logs))
		return logs, func(body string) *httptest.ResponseRecorder {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/roles/set", strings.NewReader(body)))
			return recorder
		}
	}
	claim := func(t *testing.T, post func(string) *httptest.ResponseRecorder, body string) {
		t.Helper()
		if rec := post(body); rec.Code != http.StatusOK {
			t.Fatalf("seed claim %s: status = %d, body = %s", body, rec.Code, rec.Body.String())
		}
	}
	holderOf := func(t *testing.T, registry *store.Registry, role string) string {
		t.Helper()
		holder, err := registry.RoleHolder(role)
		if err != nil {
			t.Fatalf("read the %s claim: %v", role, err)
		}
		return holder
	}

	t.Run("a live predecessor of another client instance keeps the role", func(t *testing.T) {
		t.Parallel()
		const pred, claimer, role = "ses_pred_live_elsewhere", "ses_claimant_live_elsewhere", "sre-live-elsewhere"
		_, post := route(claimant)
		registerInstance(t, claimant.sessions, pred, otherInstance)
		claim(t, post, fmt.Sprintf(`{"session_id":%q,"role":%q}`, pred, role))
		registerInstance(t, claimant.sessions, claimer, claimantInstance)
		rec := post(fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true,"previous_session_id":%q}`, claimer, role, pred))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), fmt.Sprintf(`"holder":%q`, pred)) {
			t.Fatalf("soft claim naming a predecessor live in another client instance: status %d %s, want 409 naming %s", rec.Code, rec.Body.String(), pred)
		}
		if holder := holderOf(t, claimant.registry, role); holder != pred {
			t.Fatalf("holder after the refused claim = %q, want %s", holder, pred)
		}
	})

	t.Run("a predecessor with no registry entry gives up the role", func(t *testing.T) {
		t.Parallel()
		const pred, claimer, role = "ses_pred_gone", "ses_claimant_after_gone", "sre-gone"
		_, post := route(claimant)
		registerInstance(t, claimant.sessions, pred, otherInstance)
		claim(t, post, fmt.Sprintf(`{"session_id":%q,"role":%q}`, pred, role))
		if err := claimant.sessions.Delete(context.Background(), pred); err != nil {
			t.Fatalf("end the predecessor's session: %v", err)
		}
		registerInstance(t, claimant.sessions, claimer, claimantInstance)
		rec := post(fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true,"previous_session_id":%q}`, claimer, role, pred))
		if rec.Code != http.StatusOK {
			t.Fatalf("soft claim naming a predecessor the bucket has lost: status %d %s, want 200", rec.Code, rec.Body.String())
		}
		if holder := holderOf(t, claimant.registry, role); holder != claimer {
			t.Fatalf("holder after the claim = %q, want %s", holder, claimer)
		}
	})

	t.Run("a claim from the process that holds the role keeps it", func(t *testing.T) {
		t.Parallel()
		const holder, other, role = "ses_holder_own_process", "ses_other_own_process", "sre-own-process"
		_, post := route(claimant)
		registerInstance(t, claimant.sessions, holder, claimantInstance)
		claim(t, post, fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, holder, role, claimantInstance))
		registerInstance(t, claimant.sessions, other, otherInstance)
		rec := post(fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true,"previous_session_id":%q,"client_instance_id":%q}`, holder, role, other, claimantInstance))
		if rec.Code != http.StatusOK {
			t.Fatalf("the holder's own soft claim: status %d %s, want 200", rec.Code, rec.Body.String())
		}
		if got := holderOf(t, claimant.registry, role); got != holder {
			t.Fatalf("holder after its own claim = %q, want %s", got, holder)
		}
	})

	t.Run("a live predecessor gives the role up to the process the request states", func(t *testing.T) {
		t.Parallel()
		const pred, claimer, role = "ses_pred_stated_process", "ses_claimant_stated_process", "sre-stated-process"
		logs, post := route(claimant)
		registerInstance(t, claimant.sessions, pred, claimantInstance)
		claim(t, post, fmt.Sprintf(`{"session_id":%q,"role":%q}`, pred, role))
		registerInstance(t, claimant.sessions, claimer, "")
		rec := post(fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true,"previous_session_id":%q,"client_instance_id":%q}`, claimer, role, pred, claimantInstance))
		if rec.Code != http.StatusOK {
			t.Fatalf("soft claim stating the predecessor's own client instance: status %d %s, want 200", rec.Code, rec.Body.String())
		}
		if holder := holderOf(t, claimant.registry, role); holder != claimer {
			t.Fatalf("holder after the claim = %q, want %s", holder, claimer)
		}
		if logged := logs.String(); strings.Contains(logged, "carries no client instance id") {
			t.Fatalf("takeover log = %q, want none: the request named the instance both sides share", logged)
		}
	})

	for _, tc := range []struct {
		name                string
		claimantInstance    string
		predecessorInstance string
		pred, claimer, role string
	}{
		{
			name:             "a claimant with no client instance id takes the role",
			claimantInstance: "", predecessorInstance: otherInstance,
			pred: "ses_pred_of_unidentified_claimant", claimer: "ses_unidentified_claimant", role: "sre-unidentified-claimant",
		},
		{
			name:             "a predecessor with no client instance id gives up the role",
			claimantInstance: claimantInstance, predecessorInstance: "",
			pred: "ses_unidentified_pred", claimer: "ses_claimant_of_unidentified_pred", role: "sre-unidentified-pred",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs, post := route(claimant)
			registerInstance(t, claimant.sessions, tc.pred, tc.predecessorInstance)
			claim(t, post, fmt.Sprintf(`{"session_id":%q,"role":%q}`, tc.pred, tc.role))
			registerInstance(t, claimant.sessions, tc.claimer, tc.claimantInstance)
			rec := post(fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true,"previous_session_id":%q}`, tc.claimer, tc.role, tc.pred))
			if rec.Code != http.StatusOK {
				t.Fatalf("soft claim with a missing client instance id: status %d %s, want 200", rec.Code, rec.Body.String())
			}
			if holder := holderOf(t, claimant.registry, tc.role); holder != tc.claimer {
				t.Fatalf("holder after the claim = %q, want %s", holder, tc.claimer)
			}
			logged := logs.String()
			if !strings.Contains(logged, fmt.Sprintf(`"session_id":%q`, tc.claimer)) || !strings.Contains(logged, fmt.Sprintf(`"previous_session_id":%q`, tc.pred)) {
				t.Fatalf("takeover log = %q, want a line naming both session ids", logged)
			}
		})
	}

	t.Run("a claim leaves the claimant's stored client instance id as it found it", func(t *testing.T) {
		t.Parallel()
		const claimer, role = "ses_claimant_keeps_instance", "sre-keeps-instance"
		_, post := route(claimant)
		registerInstance(t, claimant.sessions, claimer, claimantInstance)
		claim(t, post, fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true,"client_instance_id":%q}`, claimer, role, otherInstance))
		stored, err := claimant.sessions.Refresh(testwait.Context(t), claimer)
		if err != nil {
			t.Fatalf("read the claimant's entry back from the bucket: %v", err)
		}
		if stored.ClientInstanceID != claimantInstance {
			t.Fatalf("stored client instance id after the claim = %q, want %q", stored.ClientInstanceID, claimantInstance)
		}
	})

	t.Run("a predecessor whose entry cannot be read keeps the role", func(t *testing.T) {
		t.Parallel()
		claimant, observer := trailingListeners(t)
		claimRole(t, claimant, "ses_pred", "unread-predecessor")
		registerInstance(t, observer.sessions, "ses_claimant", claimantInstance)
		began := stallSessionReads(t, observer.consumers, observer.sessions, "ses_pred")
		fake := clocktest.New(time.Now())
		observer.clock = fake
		answered := serveOnItsOwn(roleSetHandler(observer, "test-machine", logging.New("test")), httptest.NewRequest(http.MethodPost, "/v1/roles/set",
			strings.NewReader(`{"session_id":"ses_claimant","role":"unread-predecessor","soft":true,"previous_session_id":"ses_pred"}`)))
		recorder := pastStalledRead(t, fake, began, "ses_pred", leaderRead, answered, "the soft claim naming ses_pred")
		const read = "read the holder session of role unread-predecessor"
		if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), read) {
			t.Fatalf("soft claim whose predecessor cannot be read: status %d %s, want 503 naming %q", recorder.Code, recorder.Body.String(), read)
		}
		if holder := holderOf(t, claimant.registry, "unread-predecessor"); holder != "ses_pred" {
			t.Fatalf("holder after the unanswered read = %q, want ses_pred", holder)
		}
	})

	t.Run("a cached predecessor entry the bucket has replaced does not decide", func(t *testing.T) {
		t.Parallel()
		const pred, claimer, role = "ses_pred_replaced", "ses_claimant_of_replaced", "contested-instance"
		claimRole(t, claimant, pred, role)
		registerInstance(t, observer.sessions, pred, claimantInstance)
		registerInstance(t, claimant.sessions, pred, otherInstance)
		registerInstance(t, observer.sessions, claimer, claimantInstance)
		if cached, err := observer.sessions.Get(pred); err != nil || cached.ClientInstanceID != claimantInstance {
			t.Fatalf("the observer's cached predecessor = %+v, %v; want the claimant's instance %q", cached, err, claimantInstance)
		}
		if current, err := claimant.sessions.Refresh(testwait.Context(t), pred); err != nil || current.ClientInstanceID != otherInstance {
			t.Fatalf("the bucket's predecessor = %+v, %v; want instance %q", current, err, otherInstance)
		}
		_, post := route(observer)
		rec := post(fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true,"previous_session_id":%q}`, claimer, role, pred))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), fmt.Sprintf(`"holder":%q`, pred)) {
			t.Fatalf("soft claim decided on a trailing cache: status %d %s, want 409 naming %s", rec.Code, rec.Body.String(), pred)
		}
		if holder := holderOf(t, claimant.registry, role); holder != pred {
			t.Fatalf("holder after the refused claim = %q, want %s", holder, pred)
		}
	})
}

func TestASoftClaimFallsBackToTheClaimantsInstanceTheRefreshReadNotATrailingCache(t *testing.T) {
	t.Parallel()
	const (
		cachedInstance = "1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
		bucketInstance = "2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
	)
	claimant, observer := trailingListeners(t)
	claimRole(t, claimant, "ses_pred", "trailing-claimant")
	registerInstance(t, claimant.sessions, "ses_pred", bucketInstance)
	registerInstance(t, observer.sessions, "ses_claimant", cachedInstance)
	registerInstance(t, claimant.sessions, "ses_claimant", bucketInstance)
	if cached, _ := observer.sessions.Lookup("ses_claimant"); cached.ClientInstanceID != cachedInstance {
		t.Fatalf("the observer's cached claimant carries instance %q, want %q: its cache does not trail the bucket, so this test proves nothing", cached.ClientInstanceID, cachedInstance)
	}
	recorder := httptest.NewRecorder()
	roleSetHandler(observer, "test-machine", logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/roles/set",
		strings.NewReader(`{"session_id":"ses_claimant","role":"trailing-claimant","soft":true,"previous_session_id":"ses_pred"}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("soft claim naming a predecessor live in the instance the claimant's registration carries, through a listener whose cache holds the claimant's earlier instance: status %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	if holder, err := claimant.registry.RoleHolder("trailing-claimant"); err != nil || holder != "ses_claimant" {
		t.Fatalf("holder after the claim = %q, %v; want ses_claimant", holder, err)
	}
}

func TestSubscribeHandlerWarnsWhenGitHubRepositoryIsUnwired(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	inspector := &fakeStreamInfo{info: &nats.StreamInfo{}}
	state := onStillClock(&listenerDeps{
		client:     client,
		registry:   registry,
		sessions:   sessions,
		consumers:  setupSessionConsumers(t, client),
		streamName: "notifications",
		streamInfo: inspector,
	}, clocktest.New(time.Now()))

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(`{
		"session_id":"ses_subscriber",
		"self_subscribed":true,
		"delivery":{"consumer":true,"epoch":"e"},
		"topics":["notifications.github.example-org.example-repo.pr","notifications.github.example-org.example-repo.pr.>"]
	}`))
	subscribeHandler(state, "test-machine", logging.New("test")).ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
	t.Logf("subscribe unwired repository: %s", recorder.Body.String())
	var response struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatalf("decode subscribe response: %v", err)
	}
	const want = "no GitHub event for example-org/example-repo in the stream's retention window; is the App installed there?"
	if len(response.Warnings) != 1 || response.Warnings[0] != want {
		t.Fatalf("warnings = %#v, want [%q]", response.Warnings, want)
	}
	if inspector.stream != "notifications" || inspector.subjectsFilter != "notifications.github.example-org.example-repo.>" {
		t.Fatalf("stream inspection = stream %q subjects_filter %q", inspector.stream, inspector.subjectsFilter)
	}
	if inspector.calls.Load() != 1 {
		t.Fatalf("stream inspector calls = %d, want one per repository", inspector.calls.Load())
	}
}

func TestSubscribeHandlerWarnsWhenGitHubWiringLookupFails(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	inspector := &fakeStreamInfo{err: errors.New("nats unavailable")}
	state := onStillClock(&listenerDeps{
		client:     client,
		registry:   registry,
		sessions:   sessions,
		consumers:  setupSessionConsumers(t, client),
		streamName: "notifications",
		streamInfo: inspector,
	}, clocktest.New(time.Now()))

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(`{
		"session_id":"ses_subscriber",
		"self_subscribed":true,
		"delivery":{"consumer":true,"epoch":"e"},
		"topics":["notifications.github.example-org.example-repo.pr.>"]
	}`))
	subscribeHandler(state, "test-machine", logging.New("test")).ServeHTTP(recorder, request)

	var response struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatalf("decode subscribe response: %v", err)
	}
	const want = "could not verify GitHub wiring for example-org/example-repo: nats unavailable"
	if len(response.Warnings) != 1 || response.Warnings[0] != want {
		t.Fatalf("warnings = %#v, want [%q]", response.Warnings, want)
	}
}

func TestSubscribeHandlerWritesAnUnchangedInterestOnce(t *testing.T) {
	t.Parallel()
	const calls = 5
	registry, sessions := setupSessionsTest(t, nil, nil)
	state := onStillClock(&listenerDeps{registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, nil)}, clocktest.New(time.Now()))
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	interests, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("interest bucket: %v", err)
	}
	sessionRows, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("session bucket: %v", err)
	}
	revision := func(kv nats.KeyValue) uint64 {
		t.Helper()
		entry, err := kv.Get("ses_steady")
		if err != nil {
			t.Fatalf("get ses_steady from %s: %v", kv.Bucket(), err)
		}
		return entry.Revision()
	}

	var first store.Interest
	var interestRevision, sessionRevision uint64
	seenAdmissions := make(map[string]bool)
	for call := range calls {
		recorder := httptest.NewRecorder()
		subscribeHandler(state, "test-machine", logging.NewWithWriter("test", io.Discard)).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(`{
			"session_id":"ses_steady",
			"dir":"/work/steady",
			"self_subscribed":true,
			"delivery":{"consumer":true,"epoch":"e"},
			"topics":["notifications.team.steady"]
		}`)))
		if recorder.Code != http.StatusOK {
			t.Fatalf("subscribe %d: status %d, body %s", call, recorder.Code, recorder.Body.String())
		}
		var got store.Interest
		if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode subscribe %d: %v", call, err)
		}
		stored, err := sessionRows.Get("ses_steady")
		if err != nil {
			t.Fatalf("read the admitted registration: %v", err)
		}
		var admitted struct {
			Token string `json:"admission_token"`
		}
		if err := json.Unmarshal(stored.Value(), &admitted); err != nil {
			t.Fatalf("decode the admitted registration: %v", err)
		}
		requireNewAdmissionToken(t, "ses_steady", "", admitted.Token, "registration")
		if seenAdmissions[admitted.Token] {
			t.Fatal("a heartbeat reused an earlier admission's activity token")
		}
		seenAdmissions[admitted.Token] = true
		if call == 0 {
			first, interestRevision, sessionRevision = got, revision(interests), revision(sessionRows)
			continue
		}
		if !reflect.DeepEqual(got, first) {
			t.Fatalf("subscribe %d answered %+v, want the stored row %+v", call, got, first)
		}
		if got := revision(interests); got != interestRevision {
			t.Fatalf("subscribe %d moved the interest row from revision %d to %d", call, interestRevision, got)
		}
		if got := revision(sessionRows); got <= sessionRevision {
			t.Fatalf("subscribe %d left the session row at revision %d, want a write past %d", call, got, sessionRevision)
		}
		sessionRevision = revision(sessionRows)
	}
	if want := []string{contracts.LegacyAgentSubject("ses_steady"), "notifications.team.steady"}; !reflect.DeepEqual(first.Topics, want) || first.MachineID != "test-machine" || first.Dir != "/work/steady" {
		t.Fatalf("stored interest = %+v, want topics %v on test-machine in /work/steady", first, want)
	}
}

func openLastSeenBucket(t *testing.T, url string) (bus.KeyValue, nats.KeyValue) {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	seen, err := bus.EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bus.LastSeenBucket, History: 1, Replicas: 1, Storage: nats.FileStorage, TTL: session.DefaultLastSeenWindow})
	if err != nil {
		t.Fatalf("open the last-seen bucket: %v", err)
	}
	sessionRows, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("session bucket: %v", err)
	}
	return seen, sessionRows
}

// A last-seen bucket that does not answer costs a registration the record's own bound, not the
// request's budget: the route keeps budget for its read of the interest row after the entry's
// write (rowKeeps), answers 200 and leaves the entry written.
func TestARegistrationBesideAHangingLastSeenBucketAnswersWithinItsBudget(t *testing.T) {
	t.Parallel()
	const sessionID, budget = "ses_seen_hanging", 20 * time.Second
	registry, sessions := setupSessionsTest(t, nil, nil)
	seen, _ := openLastSeenBucket(t, testnats.URL(t))
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	sessions.SetLastSeenBucket(bus.NewKeyValue(hangingSeenKV{KeyValue: seen.Legacy(), released: release}, seen.WatchHandle(), seen.Streams()))
	state := &listenerDeps{registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, nil), registrationBudget: budget}
	recorder := httptest.NewRecorder()
	started := time.Now()
	subscribeHandler(state, "test-machine", logging.NewWithWriter("test", io.Discard)).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(`{
		"session_id":"ses_seen_hanging",
		"dir":"/work/seen",
		"self_subscribed":true,
		"delivery":{"consumer":true,"epoch":"e"},
		"topics":["notifications.team.seen"]
	}`)))
	elapsed := time.Since(started)
	t.Logf("the registration beside a hanging last-seen bucket answered %d after %s of its %s budget", recorder.Code, elapsed, budget)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration beside a hanging last-seen bucket answered %d %s after %s, want 200: the last-seen record spent the request's %s budget",
			recorder.Code, recorder.Body.String(), elapsed, budget)
	}
	if _, err := sessions.Get(sessionID); err != nil {
		t.Fatalf("the registration of %s answered 200 and left no entry: %v", sessionID, err)
	}
}

// With the last-seen bucket, a request that the private-project rule let past on a public record,
// and whose session then stopped under PRIV, answers 404 naming the session's last-seen time from
// the bucket's record (lastSeenOf, through LastSeenEntry). That record holds no projects, so the rule
// hides the time from a caller whose token does not name PRIV, as it hides the registration the time
// is of, and shows it to a caller whose token names PRIV.
func TestALastSeenTimeFromTheBucketIsHiddenFromACallerWhoMayNotSeeTheSessionsProject(t *testing.T) {
	t.Parallel()
	const target = "ses_bucket_heartbeat"
	for _, namesPRIV := range []bool{false, true} {
		reader := "token_without_PRIV"
		if namesPRIV {
			reader = "control_token_names_PRIV"
		}
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			rig, token := newSnapshotRig(t, namesPRIV)
			seen, _ := openLastSeenBucket(t, testnats.URL(t))
			rig.deps.sessions.SetLastSeenBucket(seen)
			path := "/v1/registry/" + target + "?include=unresponsive"
			probing, release := holdSnapshotProbe(t, rig)
			putSnapshotRecord(t, rig, publicSnapshot(target, rig.harness.sessionClock.Now().Add(-10*time.Minute).UnixMilli()))
			answers := serveInBackground(rig.handler, brokerTokenRequest(t, rig.caller, http.MethodGet, path, token, ""))
			testwait.Receive(t, "the route to probe "+target+" once it authorized the public record", probing)
			privToken := rig.namedToken(target, "PRIV")
			requireStatus(t, rig.subscribe(t, privToken, target), http.StatusOK, "the registration of "+target+" under PRIV")
			requireStatus(t, rig.call(t, http.MethodDelete, privToken, "/v1/sessions/"+target, ""), http.StatusOK, "the clean stop of "+target)
			testwait.Eventually(t, "the registry to hold no entry of the stopped "+target, func() bool {
				_, err := rig.deps.sessions.Get(target)
				return errors.Is(err, nats.ErrKeyNotFound)
			})
			testwait.Eventually(t, "the known-session copy to hold the scope the clean stop recorded", func() bool {
				record, found := rig.deps.known.Get(target)
				return found && slices.Equal(record.ScopeProjects(), []string{"PRIV"})
			})
			held, err := seen.Get(bus.LastSeenKey(target))
			if err != nil {
				t.Fatalf("UNKNOWN: read the last-seen record of %s, which its registration under PRIV wrote: %v", target, err)
			}
			var record struct {
				At int64 `json:"at"`
			}
			if err := json.Unmarshal(held.Value(), &record); err != nil || record.At == 0 {
				t.Fatalf("UNKNOWN: the last-seen record of %s names no time (%v): %s", target, err, held.Value())
			}
			if at := rig.deps.sessions.LastSeenEntry(t.Context(), target).UpdatedAt; at != record.At {
				t.Fatalf("UNKNOWN: the registry answers last seen %d for the stopped %s, not its record's %d, so the route reads no record", at, target, record.At)
			}
			release()
			got := testwait.Receive(t, "the route to answer once its probe did", answers)
			requireStatus(t, got, http.StatusNotFound, "GET "+path)
			var refusal listenerwire.NoLiveSessionRefusal
			if err := json.Unmarshal(got.Body.Bytes(), &refusal); err != nil {
				t.Fatal(err)
			}
			want := int64(0)
			if namesPRIV {
				want = record.At
			}
			if refusal.State != session.Gone || refusal.LastSeen != want {
				t.Errorf("GET %s answered state %q, last_seen %d; want state %q and last_seen %d (the bucket's record of the stopped registration under PRIV: %d): %s",
					path, refusal.State, refusal.LastSeen, session.Gone, want, record.At, got.Body.String())
			}
		})
	}
}

func TestUnwiredRepositoryWarningSkipsWildcardRepositorySegment(t *testing.T) {
	t.Parallel()
	inspector := &fakeStreamInfo{info: &nats.StreamInfo{}}
	deps := &listenerDeps{streamName: "notifications", streamInfo: inspector}
	if warning := unwiredRepositoryWarning(context.Background(), deps, "notifications.github.*.example-repo.pr.>", logging.New("test")); warning != "" {
		t.Fatalf("warning = %q, want no warning for invalid repository segment", warning)
	}
	if inspector.calls.Load() != 0 {
		t.Fatalf("stream inspector calls = %d, want zero for invalid repository segment", inspector.calls.Load())
	}
}

func subscribeWarnings(t *testing.T, state *listenerDeps, topics ...string) []string {
	t.Helper()
	body := consumerRegistration("ses_subscriber", "e", topics...)
	recorder := httptest.NewRecorder()
	subscribeHandler(state, "test-machine", logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
	return decodeSubscribeWarnings(t, recorder, fmt.Sprintf("subscribe %v", topics))
}

func decodeSubscribeWarnings(t *testing.T, recorder *httptest.ResponseRecorder, label string) []string {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s: status %d, body %s", label, recorder.Code, recorder.Body.String())
	}
	var response struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	return response.Warnings
}

func TestSubscribeHandlerWarnsWhenAPullRequestSubscriptionCarriesOnlyItsLifecycle(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	inspector := &fakeStreamInfo{info: &nats.StreamInfo{State: nats.StreamState{Subjects: map[string]uint64{"notifications.github.example-org.example-repo.pr.1": 1}}}}
	state := onStillClock(&listenerDeps{client: client, registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, client), streamName: "notifications", streamInfo: inspector}, clocktest.New(time.Now()))
	const bare = "notifications.github.example-org.example-repo.pr.7"
	want := bare + " carries only the pull request's own events (opened, synchronize, closed and its other actions): subscribe to " + bare + ".> for its reviews, comments, mentions and checks as well"
	for _, others := range [][]string{
		nil,
		{"notifications.github.example-org.example-repo.pr.8.>"},
		{"notifications.github.example-org.example-repo.pr.70.>"},
		{"notifications.github.example-org.example-repo.pr.7.checks"},
	} {
		if got := subscribeWarnings(t, state, append([]string{bare}, others...)...); len(got) != 1 || got[0] != want {
			t.Errorf("subscribe %s beside %v: warnings %q, want [%q]", bare, others, got, want)
		}
	}
	for _, covering := range []string{
		bare + ".>",
		bare + ".review",
		"notifications.github.example-org.example-repo.pr.>",
		"notifications.github.example-org.example-repo.>",
		"notifications.github.example-org.example-repo.pr.*.review",
	} {
		if got := subscribeWarnings(t, state, bare, covering); len(got) != 0 {
			t.Errorf("subscribe %s beside %s: warnings %q, want none", bare, covering, got)
		}
	}
	for _, family := range []string{bare + ".comment", "notifications.github.example-org.example-repo.issue.7"} {
		if got := subscribeWarnings(t, state, family); len(got) != 0 {
			t.Errorf("subscribe %s: warnings %q, want none", family, got)
		}
	}
}

func TestSubscribeHandlerWarnsWhenAGitHubTopicSpellsARepositoryWithADot(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	inspector := &fakeStreamInfo{info: &nats.StreamInfo{State: nats.StreamState{Subjects: map[string]uint64{"notifications.github.example-org.example-repo.pr.1": 1}}}}
	state := onStillClock(&listenerDeps{client: client, registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, client), streamName: "notifications", streamInfo: inspector}, clocktest.New(time.Now()))
	warnings := func(t *testing.T, topic string) []string {
		t.Helper()
		return subscribeWarnings(t, state, topic)
	}
	for _, kind := range append(append([]string{}, contracts.GithubTopicKinds...), "*", ">") {
		topic := "notifications.github.example-org.example-repo." + kind
		if kind != ">" && kind != contracts.GithubReadinessKind && kind != contracts.GithubBodyKind {
			topic += ".>"
		}
		if got := warnings(t, topic); len(got) != 0 {
			t.Errorf("subscribe %s: warnings %q, want none", topic, got)
		}
	}
	for _, tc := range []struct{ topic, spelled string }{
		{"notifications.github.acme.site.io.pr.7.>", "notifications.github.acme.site_io.pr.7.>"},
		{"notifications.github.acme.a.b.c.pr.>", "notifications.github.acme.a_b_c.pr.>"},
		{"notifications.github.sjawhar..github.>", "notifications.github.sjawhar._github.>"},
		{"notifications.github.acme.docs.body.pr.42", "notifications.github.acme.docs_body.pr.42"},
		{"notifications.github.acme.docs.readiness.pr.>", "notifications.github.acme.docs_readiness.pr.>"},
	} {
		want := tc.topic + ` spells a repository name with a dot, and GitHub topics write each dot in a name as "_": subscribe to ` + tc.spelled
		if got := warnings(t, tc.topic); len(got) != 1 || got[0] != want {
			t.Errorf("subscribe %s: warnings %q, want [%q]", tc.topic, got, want)
		}
	}
	kinds := strings.Join(contracts.GithubTopicKinds, ", ")
	for _, tc := range []struct{ topic, token, repository string }{
		{"notifications.github.acme.widgets.checks.>", "checks", "acme/widgets"},
		{"notifications.github.acme.widgets.pull_request.>", "pull_request", "acme/widgets"},
		{"notifications.github.acme.widgets.release.>", "release", "acme/widgets"},
		{"notifications.github.acme.a.b.c.>", "b", "acme/a"},
	} {
		want := tc.topic + `: "` + tc.token + `" after ` + tc.repository + ` is not a GitHub topic kind (` + kinds + `), and a dot in a repository name is written "_"`
		if got := warnings(t, tc.topic); len(got) != 1 || got[0] != want {
			t.Errorf("subscribe %s: warnings %q, want [%q]", tc.topic, got, want)
		}
	}
	for _, tc := range []struct{ topic, kind, named string }{
		{"notifications.github.acme.widgets.body.>", "body", "notifications.github.acme.widgets.body"},
		{"notifications.github.acme.widgets.readiness.*", "readiness", "notifications.github.acme.widgets.readiness"},
	} {
		want := tc.topic + `: "` + tc.kind + `" is a kind only as a topic's last token, as in ` + tc.named + `, and a dot in a repository name is written "_"`
		if got := warnings(t, tc.topic); len(got) != 1 || got[0] != want {
			t.Errorf("subscribe %s: warnings %q, want [%q]", tc.topic, got, want)
		}
	}
}

func TestSubscribeHandlerReadsADefaultBranchWorkflowTopicsRepositoryWithoutWarning(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	inspector := &fakeStreamInfo{info: &nats.StreamInfo{State: nats.StreamState{Subjects: map[string]uint64{"notifications.github.example-org.example-repo.workflow.nightly_yaml.completed": 1}}}}
	state := onStillClock(&listenerDeps{client: client, registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, client), streamName: "notifications", streamInfo: inspector}, clocktest.New(time.Now()))
	for _, tc := range []struct{ topic, filter string }{
		{
			topic:  contracts.GithubDefaultBranchWorkflowSubject("example-org", "example-repo", "nightly.yaml", "completed", "schedule"),
			filter: "notifications.github.example-org.example-repo.>",
		},
		{
			topic:  contracts.GithubDefaultBranchWorkflowSubject("example-org", "site.io", "nightly.yaml", "completed", "workflow_dispatch"),
			filter: "notifications.github.example-org.site_io.>",
		},
	} {
		calls := inspector.calls.Load()
		if got := subscribeWarnings(t, state, tc.topic); len(got) != 0 {
			t.Errorf("subscribe %s: warnings %q, want none", tc.topic, got)
		}
		if inspector.calls.Load() != calls+1 || inspector.subjectsFilter != tc.filter {
			t.Errorf("subscribe %s read the stream %d times, the last for %q; want once, for %q", tc.topic, inspector.calls.Load()-calls, inspector.subjectsFilter, tc.filter)
		}
	}
}

func TestSubscribeHandlerDoesNotBlockOnUnwiredRepositoryCheck(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	lookup := stalledStreamInfo{issued: make(chan context.Context, 1), release: make(chan struct{})}
	t.Cleanup(func() { close(lookup.release) })
	start := time.Now()
	fake := clocktest.New(start)
	state := &listenerDeps{
		client:             client,
		registry:           registry,
		sessions:           sessions,
		clock:              fake,
		consumers:          setupSessionConsumers(t, client),
		streamName:         "notifications",
		streamInfo:         lookup,
		repositoryWarnings: &repositoryWarningCache{},
	}

	answered := serveOnItsOwn(subscribeHandler(state, "test-machine", logging.New("test")), httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(`{
		"session_id":"ses_subscriber",
		"self_subscribed":true,
		"delivery":{"consumer":true,"epoch":"e"},
		"topics":["notifications.github.example-org.example-repo.pr.>"]
	}`)))
	lookupCtx := testwait.Receive(t, "subscribe's stream-info lookup of example-org/example-repo to be issued", lookup.issued)
	if lookupCtx == nil {
		t.Fatal("the stream-info lookup was issued with no context, which nats.go waits out on a bound of its own")
	}
	if _, shown := lookupCtx.Deadline(); !shown {
		t.Fatal("the stream-info lookup was issued on a context that reports no deadline, which nats.go waits out on a bound of its own")
	}
	fake.AwaitArmedAt(t, "the unwired-repository check's bound, unwiredRepositoryWarningTimeout on the subscribe route's clock", start.Add(unwiredRepositoryWarningTimeout))
	select {
	case recorder := <-answered:
		t.Fatalf("subscribe answered %d %s while its stream-info lookup was held, before the check's bound passed", recorder.Code, recorder.Body.String())
	default:
	}
	fake.Advance(unwiredRepositoryWarningTimeout)
	recorder := testwait.Receive(t, "subscribe to answer once its unwired-repository check's bound passed", answered)
	if lookupCtx.Err() == nil {
		t.Fatal("subscribe answered once its check's bound passed while the context of its stream-info lookup had not ended: the lookup outlives the check, under a bound other than unwiredRepositoryWarningTimeout on the route's clock")
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
	var response struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatalf("decode subscribe response: %v", err)
	}
	const want = "could not verify GitHub wiring for example-org/example-repo: context deadline exceeded"
	if len(response.Warnings) != 1 || response.Warnings[0] != want {
		t.Fatalf("warnings = %#v, want [%q]", response.Warnings, want)
	}
}

func TestSubscribeHandlerFailsWhenSessionRegistryPutFails(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	routeClient, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("open session registry connection: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, routeClient) })
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(routeClient.Conn), session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	routeClient.Close()

	state := onStillClock(&listenerDeps{client: client, registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, client)}, clocktest.New(time.Now()))

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(`{
		"session_id":"ses_unroutable",
		"self_subscribed":true,
		"delivery":{"consumer":true,"epoch":"e"},
		"topics":["notifications.github.example-org.example-repo.pr.>"]
	}`))
	subscribeHandler(state, "test-machine", logging.New("test")).ServeHTTP(recorder, request)

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body = %s", recorder.Code, recorder.Body.String())
	}
	var refusal listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the refusal %s: %v", recorder.Body.String(), err)
	}
	if want := busUnansweredPrefix + ": session registry unavailable: "; !strings.HasPrefix(refusal.Error, want) {
		t.Fatalf("body = %q, want it to begin %q", refusal.Error, want)
	}
	if got := recorder.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want 1", got)
	}
}

func TestAnInterestWriteThatGivesUpIsRetryable(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	status := writeNATSError(recorder, fmt.Errorf("merge topics into %s's interest record: %w after %d attempts",
		"ses_raced", store.ErrInterestTopicsNotMerged, 3), http.StatusInternalServerError, "write the interest record", "")
	if status != http.StatusServiceUnavailable || recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("writeNATSError answered %d (recorder %d), want 503: a write that gave up is retryable",
			status, recorder.Code)
	}
	if got := recorder.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q, want 1", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestUnsubscribeRequiresSessionIDAndReturnsRemovedTopics(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, map[string][]string{
		"ses_subscriber": {"notifications.github.example-org.example-repo.pr.>"},
	}, nil)
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	mux := http.NewServeMux()
	registerV1Routes(mux, state, "test-machine", logging.New("test"))

	t.Run("missing session id", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/unsubscribe", strings.NewReader(`{"topics":["notifications.github.example-org.example-repo.pr.>"]}`)))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body = %s", recorder.Code, recorder.Body.String())
		}
		t.Logf("unsubscribe missing session_id: %s", recorder.Body.String())
		if body := recorder.Body.String(); body != "{\"error\":\"session_id is required\",\"expected\":[\"session_id\"]}\n" {
			t.Fatalf("body = %q", body)
		}
	})

	t.Run("success reports removed topics", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/unsubscribe", strings.NewReader(`{"session_id":"ses_subscriber","topics":["notifications.github.example-org.example-repo.pr.>"]}`)))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
		}
		if body := recorder.Body.String(); body != "{\"removed\":[\"notifications.github.example-org.example-repo.pr.\\u003e\"]}\n" {
			t.Fatalf("body = %q", body)
		}
	})
}

func TestUnsubscribeAllReleasesTheRoleClaimsOfTheProcessThatAsked(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	const (
		sessionID = "ses_unsubscribe_role"
		role      = "legion-controller"
	)
	claimRequest := store.RoleClaimRequest{SessionID: sessionID, MachineID: "test-machine", ClientInstanceID: holdingProcess, Role: role}
	if _, _, err := registry.SetRoleWithPrevious(testwait.Context(t), claimRequest); err != nil {
		t.Fatalf("claim %s for %s: %v", role, sessionID, err)
	}

	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client, registry: registry, sessions: sessions}, "test-machine", logging.New("test"))

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(
		http.MethodPost,
		"/v1/interests/unsubscribe",
		strings.NewReader(`{"session_id":"ses_unsubscribe_role","topics":[],"client_instance_id":"`+holdingProcess+`"}`),
	))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
	holder, err := registry.RoleHolder(role)
	if err != nil {
		t.Fatalf("RoleHolder: %v", err)
	}
	if holder != "" {
		t.Fatalf("role holder = %q, want removed session", holder)
	}
}

func TestSessionsHandlerFiltersAndReportsRoles(t *testing.T) {
	t.Parallel()
	registry, sessions := setupSessionsTest(t, map[string][]string{
		"ses_match": nil,
		"ses_other": nil,
	}, []string{"ses_match", "ses_other"})
	claimRoles(t, registry, "ses_match", "reviewer", "maintainer")
	claimRoles(t, registry, "ses_other", "observer")
	if err := sessions.Put("ses_match", session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Dir: "/work/example", Title: "Release work"}); err != nil {
		t.Fatalf("set matching session: %v", err)
	}
	if err := sessions.Put("ses_other", session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Dir: "/work/other", Title: "Other work"}); err != nil {
		t.Fatalf("set nonmatching session: %v", err)
	}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/v1/sessions?dir=example&title=Release", nil)
	sessionsHandler(&listenerDeps{registry: registry, sessions: sessions}).ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
	var response []struct {
		SessionID string   `json:"session_id"`
		Roles     []string `json:"roles"`
		LastSeen  int64    `json:"last_seen"`
		UpdatedAt int64    `json:"updated_at"`
	}
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatalf("decode sessions response: %v", err)
	}
	if len(response) != 1 || response[0].SessionID != "ses_match" {
		t.Fatalf("sessions = %+v", response)
	}
	if got := strings.Join(response[0].Roles, ","); got != "maintainer,reviewer" {
		t.Fatalf("roles = %q, want maintainer,reviewer", got)
	}
	if response[0].LastSeen == 0 || response[0].LastSeen != response[0].UpdatedAt {
		t.Fatalf("last_seen = %d, updated_at = %d", response[0].LastSeen, response[0].UpdatedAt)
	}
}

func TestSessionsHandlerReportsHostWithFallbackToMachineID(t *testing.T) {
	t.Parallel()
	registry, sessions := setupSessionsTest(t, nil, nil)
	if err := sessions.Put("ses_reported", session.SessionEntry{SelfSubscribed: true, MachineID: "example-listener", Host: "example-host-a"}); err != nil {
		t.Fatalf("put reported-host session: %v", err)
	}
	if err := sessions.Put("ses_legacy", session.SessionEntry{SelfSubscribed: true, MachineID: "example-listener"}); err != nil {
		t.Fatalf("put legacy session: %v", err)
	}

	recorder := httptest.NewRecorder()
	sessionsHandler(&listenerDeps{registry: registry, sessions: sessions}).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
	var response []struct {
		SessionID string `json:"session_id"`
		MachineID string `json:"machine_id"`
		Host      string `json:"host"`
	}
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatalf("decode sessions response: %v", err)
	}
	byID := make(map[string]string, len(response))
	for _, row := range response {
		if row.MachineID != "example-listener" {
			t.Fatalf("machine_id = %q, want the routing listener's own machine unchanged", row.MachineID)
		}
		byID[row.SessionID] = row.Host
	}
	if byID["ses_reported"] != "example-host-a" {
		t.Fatalf("host for ses_reported = %q, want example-host-a", byID["ses_reported"])
	}
	if byID["ses_legacy"] != "example-listener" {
		t.Fatalf("host for ses_legacy = %q, want the machine_id fallback", byID["ses_legacy"])
	}
}

func TestSessionsHandlerReportsTheMachineLabelWhereARegistrationNamedOne(t *testing.T) {
	t.Parallel()
	registry, sessions := setupSessionsTest(t, nil, nil)
	if err := sessions.Put("ses_pod", session.SessionEntry{SelfSubscribed: true, MachineID: "example-listener", Host: "example-pod-a", MachineLabel: "example-devpods"}); err != nil {
		t.Fatalf("put labelled session: %v", err)
	}
	if err := sessions.Put("ses_box", session.SessionEntry{SelfSubscribed: true, MachineID: "example-hub", Host: "example-box"}); err != nil {
		t.Fatalf("put unlabelled session: %v", err)
	}

	recorder := httptest.NewRecorder()
	sessionsHandler(&listenerDeps{registry: registry, sessions: sessions}).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
	var response []map[string]any
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatalf("decode sessions response: %v", err)
	}
	byID := make(map[string]map[string]any, len(response))
	for _, row := range response {
		byID[row["session_id"].(string)] = row
	}
	if pod := byID["ses_pod"]; pod["machine_label"] != "example-devpods" || pod["host"] != "example-pod-a" || pod["machine_id"] != "example-listener" {
		t.Fatalf("labelled row = %v, want machine_label example-devpods beside host example-pod-a and machine_id example-listener", pod)
	}
	box, listed := byID["ses_box"]
	if !listed {
		t.Fatalf("rows = %v, want the unlabelled session ses_box listed", response)
	}
	if label, named := box["machine_label"]; named {
		t.Fatalf("unlabelled row carries machine_label %v, want the key left out", label)
	}
}

func exampleTmuxPlace() *session.TmuxPlace {
	return &session.TmuxPlace{
		Socket:      "/tmp/tmux-1000/default",
		ServerPID:   "4242",
		SessionName: "legion",
		WindowID:    "@7",
		WindowIndex: 3,
		WindowName:  "infra-883",
		PaneID:      "%12",
		PaneIndex:   1,
		Layout:      "a1b2,180x44,0,0,7",
		Zoomed:      true,
	}
}

func TestSessionsHandlerAnswersTheTmuxPlaceAndOmitsItForASessionOutsideTmux(t *testing.T) {
	t.Parallel()
	registry, sessions := setupSessionsTest(t, nil, nil)
	if err := sessions.Put("ses_paned", session.SessionEntry{SelfSubscribed: true, MachineID: "example-listener", TmuxPlace: exampleTmuxPlace()}); err != nil {
		t.Fatalf("put the session sitting in a pane: %v", err)
	}
	if err := sessions.Put("ses_outside", session.SessionEntry{SelfSubscribed: true, MachineID: "example-listener"}); err != nil {
		t.Fatalf("put the session outside tmux: %v", err)
	}

	recorder := httptest.NewRecorder()
	sessionsHandler(&listenerDeps{registry: registry, sessions: sessions}).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
	var rows []map[string]json.RawMessage
	if err := json.NewDecoder(recorder.Body).Decode(&rows); err != nil {
		t.Fatalf("decode sessions response: %v", err)
	}
	byID := make(map[string]map[string]json.RawMessage, len(rows))
	for _, row := range rows {
		var sessionID string
		if err := json.Unmarshal(row["session_id"], &sessionID); err != nil {
			t.Fatalf("decode a row's session id: %v", err)
		}
		byID[sessionID] = row
	}
	raw, named := byID["ses_paned"]["tmux_place"]
	if !named {
		t.Fatalf("row for ses_paned = %v, want a tmux_place", byID["ses_paned"])
	}
	var answered session.TmuxPlace
	if err := json.Unmarshal(raw, &answered); err != nil {
		t.Fatalf("decode the answered place: %v", err)
	}
	if answered != *exampleTmuxPlace() {
		t.Fatalf("answered place = %+v, want %+v", answered, *exampleTmuxPlace())
	}
	if _, named := byID["ses_outside"]["tmux_place"]; named {
		t.Fatalf("row for ses_outside = %v, want no tmux_place key at all", byID["ses_outside"])
	}
}

func TestASecondRegistrationWithoutATmuxPlaceClearsTheStoredTmuxPlace(t *testing.T) {
	t.Parallel()
	_, sessions := setupSessionsTest(t, nil, nil)
	var placed listenerwire.SubscribeRequest
	if err := json.Unmarshal([]byte(`{
		"session_id":"ses_moved",
		"tmux_place":{
			"socket":"/tmp/tmux-1000/default","server_pid":"4242","session_name":"legion",
			"window_id":"@7","window_index":3,"window_name":"infra-883",
			"pane_id":"%12","pane_index":1,"layout":"a1b2,180x44,0,0,7","zoomed":true
		}
	}`), &placed); err != nil {
		t.Fatalf("decode the registration that names a pane: %v", err)
	}
	if err := sessions.Put("ses_moved", sessionEntryFromSubscribe(placed, "example-listener", sessionDeliveryOutcome{}, session.TokenProjects{}, false, session.SessionEntry{})); err != nil {
		t.Fatalf("store the registration that names a pane: %v", err)
	}

	var left listenerwire.SubscribeRequest
	if err := json.Unmarshal([]byte(`{"session_id":"ses_moved"}`), &left); err != nil {
		t.Fatalf("decode the registration that names none: %v", err)
	}
	if err := sessions.Put("ses_moved", sessionEntryFromSubscribe(left, "example-listener", sessionDeliveryOutcome{}, session.TokenProjects{}, false, session.SessionEntry{})); err != nil {
		t.Fatalf("store the registration that names none: %v", err)
	}

	stored, err := sessions.Get("ses_moved")
	if err != nil {
		t.Fatalf("read the session back: %v", err)
	}
	if stored.TmuxPlace != nil {
		t.Fatalf("stored place = %+v, want nil once the session registered with none", stored.TmuxPlace)
	}
}

func TestSendHandler_StampsInterestSenderWithoutSessionEntry(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, map[string][]string{
		"ses_source": nil,
	}, []string{"ses_target"})
	claimRoles(t, registry, "ses_source", "reviewer", "maintainer")
	state := &listenerDeps{client: client, registry: registry, sessions: sessions, privateProjects: listedCopy()}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(`{
		"source_session":"ses_source",
		"target_session":"ses_target",
		"message":"review this"
	}`))
	sendHandler(state, logging.New("test")).ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
	var response contracts.Envelope
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatalf("decode send response: %v", err)
	}
	if response.Sender == nil || response.Sender.Title != "" {
		t.Fatalf("sender = %+v, want stamp without title", response.Sender)
	}
	if response.Sender.Machine != "test-machine" || response.Sender.Cwd != "/test/ses_source" {
		t.Fatalf("sender = %+v", response.Sender)
	}
	if got := strings.Join(response.Sender.Roles, ","); got != "maintainer,reviewer" {
		t.Fatalf("roles = %q, want maintainer,reviewer", got)
	}
}

func TestTheSenderStampReadsAnInterestTheCacheMissedThroughToTheBucket(t *testing.T) {
	t.Parallel()
	const (
		target = "ses_stamp_target"
		sender = "ses_stamp_sender_the_cache_missed"
	)
	for _, route := range []struct {
		name    string
		handler func(*listenerDeps) http.HandlerFunc
		path    string
		body    map[string]any
	}{
		{
			name:    "send",
			handler: func(d *listenerDeps) http.HandlerFunc { return sendHandler(d, logging.New("test")) },
			path:    "/v1/messages/send",
			body:    map[string]any{"target_session": target, "source": "agent", "source_session": sender, "message": "who sent this?"},
		},
		{
			name:    "publish",
			handler: func(d *listenerDeps) http.HandlerFunc { return publishHandler(d, logging.New("test")) },
			path:    "/v1/messages/publish",
			body:    map[string]any{"topic": "notifications.team.example-team", "source": "agent", "source_session": sender, "message": "who sent this?"},
		},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			client := setupPublishTestClient(t)
			registry, sessions := setupSessionsTest(t, nil, []string{target})
			registry.EndWatch(testwait.Context(t))
			writer, err := store.Open(t.Context(), setupPublishTestClient(t).Conn, store.WithReplicas(1))
			if err != nil {
				t.Fatalf("open the writing listener's registry: %v", err)
			}
			t.Cleanup(writer.StopWatch)
			if _, err := writer.Upsert(store.Interest{
				SessionID: sender, MachineID: "test-machine", Dir: "/test/" + sender,
			}, []string{contracts.LegacyAgentSubject(sender)}); err != nil {
				t.Fatalf("write %s's interest record: %v", sender, err)
			}
			listed, err := registry.List()
			if err != nil {
				t.Fatalf("list the interest cache: %v", err)
			}
			for _, cached := range listed {
				if cached.SessionID == sender {
					t.Fatalf("the listener's interest cache holds %s: the stamp could be read from the cache", sender)
				}
			}
			state := &listenerDeps{client: client, registry: registry, sessions: sessions, privateProjects: listedCopy()}

			recorder := httptest.NewRecorder()
			route.handler(state).ServeHTTP(recorder, postJSON(route.path, sendBody(route.body)))
			if recorder.Code != http.StatusOK {
				t.Fatalf("%s: status %d, body %s; want 200", route.name, recorder.Code, recorder.Body.String())
			}
			var response contracts.Envelope
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatalf("decode the %s response %s: %v", route.name, recorder.Body.String(), err)
			}
			if response.Sender == nil || response.Sender.SessionID != sender || response.Sender.Machine != "test-machine" || response.Sender.Cwd != "/test/"+sender {
				t.Fatalf("sender = %+v, want %s on test-machine in /test/%s", response.Sender, sender, sender)
			}
		})
	}
}

func TestTheSenderStampReadsATitleTheCacheMissedThroughToTheBucket(t *testing.T) {
	t.Parallel()
	const (
		target   = "ses_title_stamp_target"
		sender   = "ses_title_stamp_sender_the_cache_missed"
		untitled = "ses_title_stamp_sender_that_registered_no_title"
		title    = "the sender's title"
	)
	for _, route := range []struct {
		name    string
		handler func(*listenerDeps) http.HandlerFunc
		path    string
		body    func(source string) map[string]any
	}{
		{
			name:    "send",
			handler: func(d *listenerDeps) http.HandlerFunc { return sendHandler(d, logging.New("test")) },
			path:    "/v1/messages/send",
			body: func(source string) map[string]any {
				return map[string]any{"target_session": target, "source": "agent", "source_session": source, "message": "who sent this?"}
			},
		},
		{
			name:    "publish",
			handler: func(d *listenerDeps) http.HandlerFunc { return publishHandler(d, logging.New("test")) },
			path:    "/v1/messages/publish",
			body: func(source string) map[string]any {
				return map[string]any{"topic": "notifications.team.example-team", "source": "agent", "source_session": source, "message": "who sent this?"}
			},
		},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			client := setupPublishTestClient(t)
			sessionClock := clocktest.New(time.Now())
			registry, sessions := setupSessionsTestAt(t, testnats.URL(t), sessionClock, nil, []string{target})
			sessions.EndWatch(testwait.Context(t))
			writer, err := session.OpenSessionRegistry(t.Context(), setupPublishTestClient(t).Conn, session.WithSessionReplicas(1), session.WithSessionClock(sessionClock.Now))
			if err != nil {
				t.Fatalf("open the writing listener's session registry: %v", err)
			}
			t.Cleanup(writer.StopWatch)
			for _, registration := range []struct {
				sessionID string
				title     string
			}{{sessionID: sender, title: title}, {sessionID: untitled}} {
				if err := writer.Put(registration.sessionID, session.SessionEntry{
					SelfSubscribed: true,
					MachineID:      "test-machine",
					Dir:            "/test/" + registration.sessionID,
					Title:          registration.title,
				}); err != nil {
					t.Fatalf("register %s through the writing listener: %v", registration.sessionID, err)
				}
				if _, err := sessions.Get(registration.sessionID); !errors.Is(err, nats.ErrKeyNotFound) {
					t.Fatalf("the listener's session cache answers %s with %v: the title could be read from the cache", registration.sessionID, err)
				}
			}
			state := &listenerDeps{client: client, registry: registry, sessions: sessions, privateProjects: listedCopy()}

			for _, want := range []struct {
				sender string
				title  string
			}{{sender: sender, title: title}, {sender: untitled}} {
				recorder := httptest.NewRecorder()
				route.handler(state).ServeHTTP(recorder, postJSON(route.path, sendBody(route.body(want.sender))))
				if recorder.Code != http.StatusOK {
					t.Fatalf("%s from %s: status %d, body %s; want 200", route.name, want.sender, recorder.Code, recorder.Body.String())
				}
				var response contracts.Envelope
				if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
					t.Fatalf("decode the %s response %s: %v", route.name, recorder.Body.String(), err)
				}
				if response.Sender == nil || response.Sender.SessionID != want.sender || response.Sender.Title != want.title {
					t.Fatalf("sender = %+v, want %s carrying the title %q the bucket holds", response.Sender, want.sender, want.title)
				}
			}
		})
	}
}

func TestPublishHandler_SuppliedPayloadWins(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	state := &listenerDeps{client: client}
	payload := `{"kind":"structured"}`
	requestBody, err := json.Marshal(map[string]string{
		"topic":   "notifications.team.example-team",
		"message": "first line\nsecond line",
		"payload": payload,
	})
	if err != nil {
		t.Fatalf("marshal publish request: %v", err)
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(string(requestBody)))
	publishHandler(state, logging.New("test")).ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
	var response contracts.Envelope
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatalf("decode publish response: %v", err)
	}
	if response.PayloadSummary != "first line" || response.Payload != payload {
		t.Fatalf("published payload = summary %q, payload %q", response.PayloadSummary, response.Payload)
	}
}

func TestPublishHandlerPreservesAllOptionalMessageFields(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	state := &listenerDeps{client: client}
	recorder := httptest.NewRecorder()
	publishHandler(state, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(
		http.MethodPost,
		"/v1/messages/publish",
		strings.NewReader(`{
			"topic":"notifications.team.example-team",
			"message":"first paragraph\n\nsecond paragraph",
			"in_reply_to":"evt_parent",
			"supersedes":"evt_old",
			"urgency":"blocking",
			"expects_reply":"required"
		}`),
	))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
	var response contracts.Envelope
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatalf("decode publish response: %v", err)
	}
	if response.InReplyTo != "evt_parent" ||
		response.Supersedes != "evt_old" ||
		response.Urgency != "blocking" ||
		response.ExpectsReply != "required" {
		t.Fatalf("optional fields = %+v", response)
	}
}

func TestTheMessageRoutesAnswerExpectsReplyInTheRequestsOwnDialect(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, []string{"ses_target"})
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	const topic = "notifications.team.example-team.expects-reply-dialect"
	for _, tc := range []struct {
		name, path, body, subject, wantAnswer, wantBus string
	}{
		{
			name:       "a send writing the literal false",
			path:       "/v1/messages/send",
			body:       `{"target_session":"ses_target","message":"hello","expects_reply":false,"idempotency_key":"dialect-send-false"}`,
			subject:    contracts.LegacyAgentSubject("ses_target"),
			wantAnswer: `false`,
			wantBus:    `false`,
		},
		{
			name:       "a send writing the old none",
			path:       "/v1/messages/send",
			body:       `{"target_session":"ses_target","message":"hello","expects_reply":"none","idempotency_key":"dialect-send-none"}`,
			subject:    contracts.LegacyAgentSubject("ses_target"),
			wantAnswer: `"none"`,
			wantBus:    `false`,
		},
		{
			name:       "a send writing required",
			path:       "/v1/messages/send",
			body:       `{"target_session":"ses_target","message":"hello","expects_reply":"required","idempotency_key":"dialect-send-required"}`,
			subject:    contracts.LegacyAgentSubject("ses_target"),
			wantAnswer: `"required"`,
			wantBus:    `"required"`,
		},
		{
			name:       "a publish writing the literal false",
			path:       "/v1/messages/publish",
			body:       `{"topic":"` + topic + `","message":"hello","expects_reply":false}`,
			subject:    topic,
			wantAnswer: `false`,
			wantBus:    `false`,
		},
		{
			name:       "a publish writing the old none",
			path:       "/v1/messages/publish",
			body:       `{"topic":"` + topic + `","message":"hello","expects_reply":"none"}`,
			subject:    topic,
			wantAnswer: `"none"`,
			wantBus:    `false`,
		},
		{
			name:       "a publish writing optional",
			path:       "/v1/messages/publish",
			body:       `{"topic":"` + topic + `","message":"hello","expects_reply":"optional"}`,
			subject:    topic,
			wantAnswer: `"optional"`,
			wantBus:    `"optional"`,
		},
		{
			name:       "a publish writing the escaped spelling of the old none",
			path:       "/v1/messages/publish",
			body:       `{"topic":"` + topic + `","message":"hello","expects_reply":"\u006eone"}`,
			subject:    topic,
			wantAnswer: `"\u006eone"`,
			wantBus:    `false`,
		},
		{
			name:       "a publish writing null",
			path:       "/v1/messages/publish",
			body:       `{"topic":"` + topic + `","message":"hello","expects_reply":null}`,
			subject:    topic,
			wantAnswer: ``,
			wantBus:    ``,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe, err := client.Conn.SubscribeSync(tc.subject)
			if err != nil {
				t.Fatalf("subscribe %s: %v", tc.subject, err)
			}
			t.Cleanup(func() { _ = probe.Unsubscribe() })
			if err := client.Conn.Flush(); err != nil {
				t.Fatalf("flush the probe on %s: %v", tc.subject, err)
			}
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			if tc.path == "/v1/messages/send" {
				sendHandler(state, logging.New("test")).ServeHTTP(recorder, request)
			} else {
				publishHandler(state, logging.New("test")).ServeHTTP(recorder, request)
			}
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
			}
			if answered := rawJSONField(t, recorder.Body.Bytes(), "expects_reply"); answered != tc.wantAnswer {
				t.Fatalf("answered expects_reply = %s, want %s; body = %s", quotedOrAbsent(answered), quotedOrAbsent(tc.wantAnswer), recorder.Body.String())
			}
			message, err := probe.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatalf("read the envelope on %s: %v", tc.subject, err)
			}
			if wire := rawJSONField(t, message.Data, "expects_reply"); wire != tc.wantBus {
				t.Fatalf("the envelope on %s carries expects_reply %s, want %s: %s", tc.subject, quotedOrAbsent(wire), quotedOrAbsent(tc.wantBus), message.Data)
			}
		})
	}
}

func rawJSONField(t *testing.T, document []byte, name string) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(document, &fields); err != nil {
		t.Fatalf("decode %s: %v", document, err)
	}
	return string(fields[name])
}

func quotedOrAbsent(raw string) string {
	if raw == "" {
		return "no expects_reply key"
	}
	return raw
}

func TestAMessageNATSCannotTakeWholeIs413BeforeTheBusIsAskedWhateverIsLeftOfTheDeadline(t *testing.T) {
	t.Parallel()
	rig := newQuietKnownSessionRig(t)
	const live, stopped = "ses_413_live", "ses_413_stopped"
	rig.register(t, live, deliveryModes(nil))
	rig.register(t, stopped, deliveryModes(nil))
	rig.stop(t, stopped)
	rig.awaitNoConsumer(t, stopped)
	rows := []struct {
		name string
		path string
		body map[string]string
	}{
		{"a topic publish", "/v1/messages/publish", map[string]string{"topic": "notifications.team.too-large"}},
		{"a send to a live session", "/v1/messages/send", map[string]string{"target_session": live}},
		{"a send to a stopped session", "/v1/messages/send", map[string]string{"target_session": stopped}},
	}
	conn := rig.harness.client.Conn
	request := func(ctx context.Context, path string, fields map[string]string, message string) (*httptest.ResponseRecorder, uint64) {
		body := map[string]string{"source": "agent", "message": message}
		maps.Copy(body, fields)
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
		recorder := httptest.NewRecorder()
		sentBefore := conn.Stats().OutMsgs
		rig.mux.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(encoded)))
		return recorder, conn.Stats().OutMsgs - sentBefore
	}

	spent, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	oversized := strings.Repeat("m", 2<<20)
	for _, row := range rows {
		for _, deadline := range []struct {
			name string
			ctx  context.Context
		}{{"its deadline spent", spent}, {"its deadline live", context.Background()}} {
			recorder, sent := request(deadline.ctx, row.path, row.body, oversized)
			if recorder.Code != http.StatusRequestEntityTooLarge || !strings.Contains(recorder.Body.String(), "max payload of 1048576 bytes") {
				t.Errorf("%s of a message past the max payload, %s: status = %d, want 413 naming the server's max payload; body = %.300s",
					row.name, deadline.name, recorder.Code, recorder.Body.String())
			}
			if retry := recorder.Header().Get("Retry-After"); retry != "" {
				t.Errorf("%s, %s, carries Retry-After %q: the same message is refused however often it is sent", row.name, deadline.name, retry)
			}
			if sent != 0 {
				t.Errorf("%s of a message past the max payload, %s, sent %d messages on the listener's connection, want none", row.name, deadline.name, sent)
			}
		}
	}

	for _, row := range rows {
		recorder, sent := request(context.Background(), row.path, row.body, "a message within the max payload")
		if recorder.Code != http.StatusOK {
			t.Errorf("control: %s of a message within the max payload: status = %d, want 200; body = %.300s", row.name, recorder.Code, recorder.Body.String())
		}
		if sent == 0 {
			t.Errorf("control: %s was answered %d and the listener's connection counted no message sent, so the count sees nothing", row.name, recorder.Code)
		}
	}
}

func TestV1RoutesAnswerAKeyNATSWouldRefuseWith4xx(t *testing.T) {
	t.Parallel()
	client, err := bus.Connect([]string{testnats.URL(t)}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(func() { bustest.Close(t, client) })
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1), session.WithSessionClock(clocktest.New(time.Now()).Now))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := sessions.Put("ses_live", session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine"}); err != nil {
		t.Fatalf("register ses_live: %v", err)
	}
	legionAgents, err := legionagents.Open(t.Context(), client.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open legion agent registry: %v", err)
	}
	var logged logtest.Buffer
	mux := http.NewServeMux()
	registerV1Routes(mux, withPublishRoute(t, &listenerDeps{client: client, registry: registry, sessions: sessions, legionAgents: newLegionAgentRegistry(legionAgents)}), "test-machine", logging.NewWithWriter("test", &logged))

	long := strings.Repeat("s", 5000)
	longRole := strings.Repeat("r", 4100)
	longest := strings.Repeat("s", 3<<20)
	for _, tc := range []struct {
		name, method, path, body string
		want                     int
	}{
		{"subscribe a long session id", http.MethodPost, "/v1/interests/subscribe", `{"session_id":"` + long + `","self_subscribed":true}`, http.StatusRequestEntityTooLarge},
		{"subscribe a session id holding an empty token", http.MethodPost, "/v1/interests/subscribe", `{"session_id":"sess..x","self_subscribed":true}`, http.StatusBadRequest},
		{"unsubscribe a long session id", http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"` + long + `","topics":["notifications.agent.x"]}`, http.StatusRequestEntityTooLarge},
		{"subscribe a session id that fills the body", http.MethodPost, "/v1/interests/subscribe", `{"session_id":"` + longest + `","self_subscribed":true}`, http.StatusRequestEntityTooLarge},
		{"unsubscribe a session id that fills the body", http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"` + longest + `","topics":["notifications.agent.x"]}`, http.StatusRequestEntityTooLarge},
		{"unsubscribe a topic that fills the body", http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"` + long + `","topics":["` + longest + `"]}`, http.StatusRequestEntityTooLarge},
		{"unsubscribe topics that fill the body", http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"` + long + `","topics":["x"` + strings.Repeat(`,"x"`, 1<<19) + `]}`, http.StatusRequestEntityTooLarge},
		{"read a long session id's interests", http.MethodGet, "/v1/interests/" + long, "", http.StatusRequestEntityTooLarge},
		{"remove a long session id's interests", http.MethodDelete, "/v1/interests/" + long, "", http.StatusRequestEntityTooLarge},
		{"remove a long session id", http.MethodDelete, "/v1/sessions/" + long, "", http.StatusRequestEntityTooLarge},
		{"read a long session id's entry", http.MethodGet, "/v1/registry/" + long, "", http.StatusRequestEntityTooLarge},
		{"read a long role", http.MethodGet, "/v1/roles/" + long, "", http.StatusRequestEntityTooLarge},
		{"claim a long role", http.MethodPost, "/v1/roles/set", `{"session_id":"ses_live","role":"` + longRole + `"}`, http.StatusBadRequest},
		{"publish to a long role", http.MethodPost, "/v1/messages/publish", `{"topic":"notifications.role.` + longRole + `","message":"hi"}`, http.StatusRequestEntityTooLarge},
		{"subscribe a session id outside the key alphabet", http.MethodPost, "/v1/interests/subscribe", `{"session_id":"ses:bad","self_subscribed":true}`, http.StatusBadRequest},
		{"unsubscribe a session id outside the key alphabet", http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"ses:bad","topics":["notifications.agent.x"]}`, http.StatusBadRequest},
		{"read the interests of a session id outside the key alphabet", http.MethodGet, "/v1/interests/ses:bad", "", http.StatusBadRequest},
		{"remove the interests of a session id outside the key alphabet", http.MethodDelete, "/v1/interests/ses:bad", "", http.StatusBadRequest},
		{"remove a session id outside the key alphabet", http.MethodDelete, "/v1/sessions/ses:bad", "", http.StatusBadRequest},
		{"read the entry of a session id outside the key alphabet", http.MethodGet, "/v1/registry/ses:bad", "", http.StatusBadRequest},
		{"read a role outside the key alphabet", http.MethodGet, "/v1/roles/bad:role", "", http.StatusBadRequest},
		{"publish to a role outside the key alphabet", http.MethodPost, "/v1/messages/publish", `{"topic":"notifications.role.bad:role","message":"hi"}`, http.StatusBadRequest},
		{"read a long legion agent's entry", http.MethodGet, "/v1/legion/agents/sessions/" + long, "", http.StatusBadRequest},
		{"record a long legion agent", http.MethodPut, "/v1/legion/agents/sessions/" + long, legionEntry(long, "INFRA-1", "tester", "2026-10-26T03:15:00Z"), http.StatusBadRequest},
		{"record a batch holding a long legion agent", http.MethodPut, "/v1/legion/agents", `{"entries":[` + legionEntry(long, "INFRA-1", "tester", "2026-10-26T03:15:00Z") + `]}`, http.StatusBadRequest},
		{"read a long role token's legion agents", http.MethodGet, "/v1/legion/agents/roles/legion-" + long + "-infra-1-tester", "", http.StatusBadRequest},
		{"read a long issue's legion agents", http.MethodGet, "/v1/legion/agents?issue=INFRA-" + strings.Repeat("1", 5000), "", http.StatusBadRequest},
		{"read the legion agent entry of a session id outside the key alphabet", http.MethodGet, "/v1/legion/agents/sessions/ses:bad", "", http.StatusBadRequest},
		{"record a legion agent outside the key alphabet", http.MethodPut, "/v1/legion/agents/sessions/ses:bad", legionEntry("ses:bad", "INFRA-1", "tester", "2026-10-26T03:15:00Z"), http.StatusBadRequest},
		{"read the legion agent entry of a session id holding an empty token", http.MethodGet, "/v1/legion/agents/sessions/ses..x", "", http.StatusBadRequest},
		{"read the legion agents of a role token holding an empty token", http.MethodGet, "/v1/legion/agents/roles/legion..infra-1-tester", "", http.StatusBadRequest},
		{"read the legion agents of an issue outside the key alphabet", http.MethodGet, "/v1/legion/agents?issue=INFRA:1", "", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
			if recorder.Code != tc.want {
				t.Fatalf("status = %d, want %d; body = %.300s", recorder.Code, tc.want, recorder.Body.String())
			}
			if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil || !client.Conn.IsConnected() {
				t.Fatalf("the refusal left the connection %v (its round trip after the request: %v), want it connected", client.Conn.Status(), err)
			}
		})
	}
	lines := strings.Split(logged.String(), "\n")
	for _, line := range lines {
		if len(line) > 32<<10 {
			t.Errorf("the log holds a line of %d bytes: %.200s", len(line), line)
		}
	}
	if !slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, "… (3145728 bytes)") }) {
		t.Error("no line of the log says that it left out most of a text of 3 MiB")
	}
}

func TestPublishHandler_DedupeKeySelection(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	state := &listenerDeps{client: client}
	const topic = "notifications.team.example-team.dedupe-key"
	probe, err := client.Conn.SubscribeSync(topic)
	if err != nil {
		t.Fatalf("subscribe topic probe: %v", err)
	}
	t.Cleanup(func() { _ = probe.Unsubscribe() })
	if err := client.Conn.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	minted := func(key string) bool { return strings.HasPrefix(key, "publish.") && len(key) > len("publish.") }
	cases := []struct {
		name string
		body string
		want func(key string) bool
	}{
		{"explicit dedupe_key is used verbatim", `{"topic":"` + topic + `","message":"hello","dedupe_key":"publish.abc"}`, func(key string) bool { return key == "publish.abc" }},
		{"empty dedupe_key is absent", `{"topic":"` + topic + `","message":"hello","dedupe_key":""}`, minted},
		{"idempotency_key keeps the publish prefix", `{"topic":"` + topic + `","message":"hello","idempotency_key":"k1"}`, func(key string) bool { return key == "publish.k1" }},
		{"neither mints a key", `{"topic":"` + topic + `","message":"hello"}`, minted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			publishHandler(state, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(tc.body)))
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
			}
			var response contracts.Envelope
			if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if !tc.want(response.DedupeKey) {
				t.Fatalf("response dedupe_key = %q", response.DedupeKey)
			}
			message, err := probe.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatalf("read published envelope: %v", err)
			}
			var wire contracts.Envelope
			if err := json.Unmarshal(message.Data, &wire); err != nil {
				t.Fatalf("decode wire envelope: %v", err)
			}
			if wire.DedupeKey != response.DedupeKey || wire.EventID != response.EventID {
				t.Fatalf("wire envelope dedupe_key %q event %q; response %q %q", wire.DedupeKey, wire.EventID, response.DedupeKey, response.EventID)
			}
		})
	}
}

func TestPublishHandler_RejectsDedupeKeyWithIdempotencyKey(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	state := &listenerDeps{client: client}
	const topic = "notifications.team.example-team.dedupe-key-conflict"
	probe, err := client.Conn.SubscribeSync(topic)
	if err != nil {
		t.Fatalf("subscribe topic probe: %v", err)
	}
	t.Cleanup(func() { _ = probe.Unsubscribe() })
	if err := client.Conn.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	recorder := httptest.NewRecorder()
	publishHandler(state, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(`{"topic":"`+topic+`","message":"hello","dedupe_key":"publish.abc","idempotency_key":"k1"}`)))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", recorder.Code, recorder.Body.String())
	}
	var response listenerwire.APIError
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatalf("decode 400 body: %v", err)
	}
	if response.Error == "" || len(response.Expected) != 2 || response.Expected[0] != "dedupe_key" || response.Expected[1] != "idempotency_key" {
		t.Fatalf("400 body = %+v, want expected [dedupe_key idempotency_key]", response)
	}
	nothingHeardBefore(t, probe, "the rejected publish")
}

func TestPublishHandler_RejectsReservedDedupeKeyPrefix(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	for _, prefix := range []string{roleForwardDedupePrefix} {
		for _, topic := range []string{
			"notifications.team.example-team.reserved-prefix",
			contracts.RoleTopicPrefix + "reserved-prefix-unheld",
		} {
			t.Run(prefix+topic, func(t *testing.T) {
				probe, err := client.Conn.SubscribeSync(topic)
				if err != nil {
					t.Fatalf("subscribe topic probe: %v", err)
				}
				t.Cleanup(func() { _ = probe.Unsubscribe() })
				if err := client.Conn.Flush(); err != nil {
					t.Fatalf("flush: %v", err)
				}
				recorder := httptest.NewRecorder()
				publishHandler(state, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(`{"topic":"`+topic+`","message":"hello","dedupe_key":"`+prefix+`publish.abc"}`)))
				if recorder.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, want 400; body = %s", recorder.Code, recorder.Body.String())
				}
				var response listenerwire.APIError
				if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
					t.Fatalf("decode 400 body: %v", err)
				}
				if response.Error != "dedupe_key must not begin with the reserved prefix "+prefix || len(response.Expected) != 1 || response.Expected[0] != "dedupe_key" {
					t.Fatalf("400 body = %+v", response)
				}
				nothingHeardBefore(t, probe, "the rejected publish")
			})
		}
	}
}

func TestPublishHandlerTakesACallersKeyThatBeginsWithTheRelayPrefix(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	const topic = "notifications.team.example-team.relay-prefix"
	probe, err := client.Conn.SubscribeSync(topic)
	if err != nil {
		t.Fatalf("subscribe topic probe: %v", err)
	}
	t.Cleanup(func() { _ = probe.Unsubscribe() })
	if err := client.Conn.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	recorder := httptest.NewRecorder()
	publishHandler(state, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(`{"topic":"`+topic+`","message":"hello","dedupe_key":"`+contracts.RelayAnswerKeyPrefix+`publish.abc"}`)))
	if recorder.Code/100 != 2 {
		t.Fatalf("status = %d, want the publish taken: the ledger keys a caller's message under %s, so a key of %s cannot name a relay's answer; body = %s",
			recorder.Code, contracts.CallerKeyPrefix, contracts.RelayAnswerKeyPrefix, recorder.Body.String())
	}
	if _, err := probe.NextMsg(5 * time.Second); err != nil {
		t.Fatalf("the taken publish did not reach %s: %v", topic, err)
	}
}

func TestOnlyAKeyTheLedgerKeepsAsItIsMayNotBeginWithTheRelayPrefix(t *testing.T) {
	t.Parallel()
	key := contracts.RelayAnswerKeyPrefix + "stream.1.2"
	for _, row := range []struct {
		item    contracts.Envelope
		refused bool
	}{
		{contracts.Envelope{Source: "agent", Topic: "notifications.team.example", DedupeKey: key}, false},
		{contracts.Envelope{Topic: "notifications.team.example", DedupeKey: key}, false},
		{contracts.Envelope{Source: contracts.ProgramSource, Topic: "notifications.team.example", DedupeKey: key}, false},
		{contracts.Envelope{Source: "github", Topic: "notifications.team.example", DedupeKey: key}, true},
		{contracts.Envelope{Source: "dispatch", Topic: "notifications.team.example", DedupeKey: key}, true},
	} {
		if got := takesRelayAnswerKey(row.item); got != row.refused {
			t.Errorf("source %q with dedupe_key %q: refused %t, want %t: the ledger keys it as %q", row.item.Source, key, got, row.refused, bus.MsgIDKey(row.item).String())
		}
	}
}

func TestAHandOverOfDispatchsUnderARelayKeyIsRefusedNamingItsDedupeKey(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	event := passEvent(passRole)
	event.DedupeKey = contracts.RelayAnswerKeyPrefix + "stream.1.2"
	answer := rig.send(t, passOf(t, passDispatch(), event)).require(t, "Dispatch's event under a relay answer's key", http.StatusBadRequest)
	var named struct {
		Error    string   `json:"error"`
		Expected []string `json:"expected"`
	}
	if err := json.Unmarshal([]byte(answer.body), &named); err != nil || named.Error != "dedupe_key must not begin with the reserved prefix "+contracts.RelayAnswerKeyPrefix || !slices.Equal(named.Expected, []string{"dedupe_key"}) {
		t.Fatalf("the hand-over was answered %s (%v), want the refusal of the reserved prefix %s naming dedupe_key: the ledger keeps Dispatch's key as it is", answer.body, err, contracts.RelayAnswerKeyPrefix)
	}
	if kept := rig.keptCopies(t, passRole); len(kept) != 0 {
		t.Fatalf("the role's kept lane holds %+v, want nothing", kept)
	}
}

func TestPublishHandlerRefusesAnUncapturedNotificationTopicByName(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	publish := func(topic string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		publishHandler(state, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(`{"topic":"`+topic+`","message":"hello"}`)))
		return recorder
	}
	for _, topic := range []string{"notifications.lxspec.probe.all", "notifications.teamx.deploy"} {
		t.Run(topic, func(t *testing.T) {
			probe, err := client.Conn.SubscribeSync(topic)
			if err != nil {
				t.Fatalf("subscribe topic probe: %v", err)
			}
			t.Cleanup(func() { _ = probe.Unsubscribe() })
			if err := client.Conn.Flush(); err != nil {
				t.Fatalf("flush: %v", err)
			}
			recorder := publish(topic)
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body = %s", recorder.Code, recorder.Body.String())
			}
			var response listenerwire.APIError
			if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
				t.Fatalf("decode 400 body: %v", err)
			}
			if !strings.Contains(response.Error, topic) || !strings.Contains(response.Error, "no stream subject captures") ||
				!reflect.DeepEqual(response.Expected, []string{"topic"}) {
				t.Fatalf("400 body = %+v, want it to name %s and the topic field", response, topic)
			}
			nothingHeardBefore(t, probe, "the refused publish")
		})
	}
	if recorder := publish("notifications.team.captured"); recorder.Code != http.StatusOK {
		t.Fatalf("a team topic: status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestPublishHandler_RefusesAChosenKeyOnADispatchEnvelope(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	useDispatchPrincipal(d, rigDispatchPrincipal)
	withLegionAgent(t, d, legionAgentEntry("ses_squat_other_role", "INFRA-320", "reviewer"))
	const topic = "notifications.team.squat-1"
	probe, err := client.Conn.SubscribeSync(topic)
	if err != nil {
		t.Fatalf("subscribe topic probe: %v", err)
	}
	t.Cleanup(func() { _ = probe.Unsubscribe() })
	if err := client.Conn.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	publish := func(asDispatch bool, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(body))
		if asDispatch {
			request = request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal))
		}
		recorder := httptest.NewRecorder()
		publishHandler(d, logging.New("test")).ServeHTTP(recorder, request)
		return recorder
	}
	marshal := func(request listenerwire.PublishRequest) string {
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}

	refused := publish(false, `{"topic":"`+topic+`","source":"dispatch","message":"squat","dedupe_key":"dispatch-1000"}`)
	requireRefusalNaming(t, "a publish as source dispatch with no post under a chosen key", refused.Code, refused.Body.String(), http.StatusBadRequest, "source")

	role := legionclaim.RoleToken("infra", "INFRA-321", "planner")
	chosen := dispatchRolePublish(role)
	chosen.IdempotencyKey, chosen.DedupeKey = "", "dispatch-1000"
	refused = publish(true, marshal(chosen))
	response := requireRefusalNaming(t, "Dispatch's delivery of a post under a chosen key", refused.Code, refused.Body.String(), http.StatusBadRequest, "dedupe_key")
	if response.Error != "dedupe_key cannot be chosen for a dispatch envelope" {
		t.Fatalf("400 body = %+v", response)
	}
	assertNothingKept(t, client, role)

	timedRole := legionclaim.RoleToken("infra", "INFRA-323", "planner")
	timed := dispatchRolePublish(timedRole)
	timed.DispatchPost, timed.KeepFor = nil, "3h"
	timed.IdempotencyKey, timed.DedupeKey = "", "dispatch-1000"
	refused = publish(true, marshal(timed))
	response = requireRefusalNaming(t, "Dispatch's role publish with a keep time under a chosen key", refused.Code, refused.Body.String(), http.StatusBadRequest, "dedupe_key")
	if response.Error != "dedupe_key cannot be chosen for a dispatch envelope" {
		t.Fatalf("keep-time 400 body = %+v", response)
	}
	assertNothingKept(t, client, timedRole)
	if _, err := client.LastStoredMessage(testwait.Context(t), bus.KeptRoleForSubject(3*time.Hour, timedRole)); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("Dispatch's role publish with a keep time under a chosen key: read of its keep-time lane = %v, want nothing stored", err)
	}

	control := legionclaim.RoleToken("infra", "INFRA-322", "planner")
	kept := publish(true, marshal(dispatchRolePublish(control)))
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(kept.Body.Bytes(), &answer); kept.Code != http.StatusAccepted || err != nil || !answer.Kept {
		t.Fatalf("control: Dispatch's delivery of a post under the key the route mints: status %d body %s (%v); want 202 kept", kept.Code, kept.Body.String(), err)
	}
	waitForKeptRoleMessage(t, client, control, answer.EventID)

	const resend = `{"topic":"` + topic + `","source":"agent","message":"a re-send","dedupe_key":"dispatch-1000"}`
	recorder := publish(false, resend)
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s: status = %d, want 200; body = %s", resend, recorder.Code, recorder.Body.String())
	}
	var answered contracts.Envelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &answered); err != nil {
		t.Fatalf("%s: decode the answer %s: %v", resend, recorder.Body.String(), err)
	}
	message, err := probe.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("%s: read published envelope: %v", resend, err)
	}
	var wire contracts.Envelope
	if err := json.Unmarshal(message.Data, &wire); err != nil {
		t.Fatalf("%s: decode the published envelope %s: %v", resend, message.Data, err)
	}
	if wire.EventID != answered.EventID {
		t.Fatalf("%s: the probe heard event %s (%s) where the publish answered event %s: a message was published before it, a refused publish's among them", resend, wire.EventID, message.Data, answered.EventID)
	}
}

func TestSendHandler_IgnoresDedupeKeyBesideIdempotencyKey(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, []string{"ses_target"})
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	recorder := httptest.NewRecorder()
	sendHandler(state, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(`{"target_session":"ses_target","message":"hello","dedupe_key":"publish.abc","idempotency_key":"k1"}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
	var response contracts.Envelope
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if response.DedupeKey != "agent.ses_target.k1" {
		t.Fatalf("send dedupe_key = %q, want agent.ses_target.k1", response.DedupeKey)
	}
}

// If this test fails because it is brittle, delete it.
func TestSendHandler_KeysASendByAgentSendDedupeKey(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, []string{"ses_target"})
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	useDispatchPrincipal(state, rigDispatchPrincipal)
	const idempotencyKey = "00000000-0000-0000-0000-000000000001:role:reviewer:steer"
	request := httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(
		`{"target_session":"ses_target","source":"dispatch","message":"ship it","idempotency_key":"`+idempotencyKey+`"}`,
	))
	recorder := httptest.NewRecorder()
	sendHandler(state, logging.New("test")).ServeHTTP(recorder, request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
	var response contracts.Envelope
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if want := contracts.AgentSendDedupeKey("ses_target", idempotencyKey); response.DedupeKey != want {
		t.Fatalf("send dedupe_key = %q, want %q", response.DedupeKey, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestRegisterV1Routes_UnknownRouteReturnsJSONError(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{}, "test-machine", logging.New("test"))

	for _, path := range []string{"/v1", "/v1/not-a-route"} {
		t.Run(path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))

			if recorder.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404; body = %s", recorder.Code, recorder.Body.String())
			}
			if got := recorder.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("content type = %q, want application/json", got)
			}
			if body := recorder.Body.String(); body != "{\"error\":\"not found\"}\n" {
				t.Fatalf("body = %q", body)
			}
		})
	}
}

func TestSendHandler_ReportsAJetStreamDuplicate(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, []string{"ses_target"})
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	useDispatchPrincipal(state, rigDispatchPrincipal)

	sendAs := func(t *testing.T, principal, body string) listenerwire.SendResponse {
		t.Helper()
		request := readingKeyTaken(httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(body)))
		if principal != "" {
			request = request.WithContext(withVerifiedPrincipal(request.Context(), principal))
		}
		recorder := httptest.NewRecorder()
		sendHandler(state, logging.New("test")).ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
		}
		var response listenerwire.SendResponse
		if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
			t.Fatalf("decode send response: %v", err)
		}
		return response
	}
	send := func(t *testing.T, body string) listenerwire.SendResponse {
		t.Helper()
		return sendAs(t, "", body)
	}
	dispatchSends := func(t *testing.T, body string) listenerwire.SendResponse {
		t.Helper()
		return sendAs(t, rigDispatchPrincipal, body)
	}

	const dispatchSend = `{"target_session":"ses_target","source":"dispatch","message":"ship it","idempotency_key":"message-dup:steer"}`
	first := dispatchSends(t, dispatchSend)
	if first.Duplicate {
		t.Fatalf("first send reported a duplicate; the stream held nothing")
	}
	second := dispatchSends(t, dispatchSend)
	if !second.Duplicate {
		t.Fatalf("a repeat of a landed idempotency key must answer duplicate: %+v", second)
	}
	if second.EventID != first.EventID {
		t.Fatalf("a duplicate names event %s, want the copy the stream holds, the first send's %s: %+v", second.EventID, first.EventID, second)
	}

	fresh := dispatchSends(t, `{"target_session":"ses_target","source":"dispatch","message":"ship it","idempotency_key":"message-dup:btw"}`)
	if fresh.Duplicate {
		t.Fatalf("a different idempotency key must not answer duplicate: %+v", fresh)
	}

	const agentSend = `{"target_session":"ses_target","source":"agent","message":"ship it","idempotency_key":"agent-dup:steer"}`
	agentFirst := send(t, agentSend)
	if agentFirst.Duplicate {
		t.Fatalf("the first agent-sourced send under its caller's own key reported a duplicate; the stream held nothing")
	}
	if repeated := send(t, agentSend); !repeated.Duplicate || repeated.EventID != agentFirst.EventID {
		t.Fatalf("a repeat of an agent-sourced send under its caller's own key must answer duplicate with the first send's event %s: %+v", agentFirst.EventID, repeated)
	}

	const transportSend = `{"target_session":"ses_target","source":"agent","message":"ship it","idempotency_key":"3f2a9c1e-5b7d-4e8f-9a0b-1c2d3e4f5a6b"}`
	if first := send(t, transportSend); first.Duplicate {
		t.Fatalf("first transport send reported a duplicate; the stream held nothing")
	}
	if repeated := send(t, transportSend); !repeated.Duplicate {
		t.Fatalf("the transport's re-send under its minted key must answer duplicate: %+v", repeated)
	}
}
func TestMessageHandlersRejectPresentEmptyOptionalFields(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, []string{"ses_target"})
	deps := &listenerDeps{client: client, registry: registry, sessions: sessions}
	for _, tc := range []struct {
		path, body, field string
	}{
		{"/v1/messages/send", `{"target_session":"ses_target","message":"hello","in_reply_to":""}`, "in_reply_to"},
		{"/v1/messages/send", `{"target_session":"ses_target","message":"hello","supersedes":""}`, "supersedes"},
		{"/v1/messages/publish", `{"topic":"notifications.team.example-team","message":"hello","urgency":""}`, "urgency"},
		{"/v1/messages/publish", `{"topic":"notifications.team.example-team","message":"hello","expects_reply":""}`, "expects_reply"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			if tc.path == "/v1/messages/send" {
				sendHandler(deps, logging.New("test")).ServeHTTP(rr, req)
			} else {
				publishHandler(deps, logging.New("test")).ServeHTTP(rr, req)
			}
			var response listenerwire.APIError
			_ = json.NewDecoder(rr.Body).Decode(&response)
			if rr.Code != http.StatusBadRequest || len(response.Expected) != 1 || response.Expected[0] != tc.field {
				t.Fatalf("status=%d response=%+v, want expected %q", rr.Code, response, tc.field)
			}
		})
	}
}

func TestMessageHandlersUseFirstNonEmptyLine(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, []string{"ses_target"})
	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	for _, tc := range []struct{ path, body string }{
		{"/v1/messages/send", `{"target_session":"ses_target","message":"\n  \nFirst paragraph.\n\nSecond paragraph."}`},
		{"/v1/messages/publish", `{"topic":"notifications.team.example-team","message":"\n  \nFirst paragraph.\n\nSecond paragraph."}`},
	} {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		if tc.path == "/v1/messages/send" {
			sendHandler(state, logging.New("test")).ServeHTTP(rr, req)
		} else {
			publishHandler(state, logging.New("test")).ServeHTTP(rr, req)
		}
		var envelope contracts.Envelope
		_ = json.NewDecoder(rr.Body).Decode(&envelope)
		if rr.Code != http.StatusOK || envelope.PayloadSummary != "First paragraph." || envelope.Payload == "" {
			t.Fatalf("%s response = %d %+v", tc.path, rr.Code, envelope)
		}
	}
}
func TestSubscribeHandlerStoresAndListsCapabilities(t *testing.T) {
	t.Parallel()
	registry, sessions := setupSessionsTest(t, nil, nil)
	state := onStillClock(&listenerDeps{registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, nil)}, clocktest.New(time.Now()))
	handler := subscribeHandler(state, "test-machine", logging.New("test"))

	for _, body := range []string{
		`{"session_id":"ses_capable","topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"e"},"capabilities":["aside","btw"]}`,
		`{"session_id":"ses_legacy","topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"e"}}`,
	} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(
			recorder,
			httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)),
		)
		if recorder.Code != http.StatusOK {
			t.Fatalf("subscribe: status=%d body=%s", recorder.Code, recorder.Body.String())
		}
	}

	list := httptest.NewRecorder()
	sessionsHandler(state).ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
	if list.Code != http.StatusOK {
		t.Fatalf("list sessions: status=%d body=%s", list.Code, list.Body.String())
	}
	var payload []struct {
		SessionID    string   `json:"session_id"`
		Capabilities []string `json:"capabilities"`
	}
	if err := json.NewDecoder(list.Body).Decode(&payload); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	if len(payload) != 2 {
		t.Fatalf("sessions = %#v, want two", payload)
	}
	if payload[0].SessionID != "ses_capable" || strings.Join(payload[0].Capabilities, ",") != "aside,btw" {
		t.Fatalf("capable session = %#v, want advertised capabilities", payload[0])
	}
	if payload[1].SessionID != "ses_legacy" || len(payload[1].Capabilities) != 0 {
		t.Fatalf("legacy session = %#v, want empty capabilities", payload[1])
	}
}

func TestSubscribeHandlerStoresAndListsThePluginAndItsVersion(t *testing.T) {
	t.Parallel()
	registry, sessions := setupSessionsTest(t, nil, nil)
	state := onStillClock(&listenerDeps{registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, nil)}, clocktest.New(time.Now()))
	handler := subscribeHandler(state, "test-machine", logging.New("test"))
	for _, body := range []string{
		`{"session_id":"ses_versioned","topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"e"},"plugin":" @sjawhar/pi-envoy ","plugin_version":" 11.0.0 "}`,
		`{"session_id":"ses_unversioned","topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"e"}}`,
	} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		if recorder.Code != http.StatusOK {
			t.Fatalf("subscribe: status=%d body=%s", recorder.Code, recorder.Body.String())
		}
	}

	list := httptest.NewRecorder()
	sessionsHandler(state).ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
	if list.Code != http.StatusOK {
		t.Fatalf("list sessions: status=%d body=%s", list.Code, list.Body.String())
	}
	var rows []map[string]any
	if err := json.NewDecoder(list.Body).Decode(&rows); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	byID := map[string]map[string]any{}
	for _, row := range rows {
		byID[row["session_id"].(string)] = row
	}
	versioned, unversioned := byID["ses_versioned"], byID["ses_unversioned"]
	if versioned["plugin"] != "@sjawhar/pi-envoy" || versioned["plugin_version"] != "11.0.0" {
		t.Fatalf("versioned row = %#v, want plugin @sjawhar/pi-envoy at 11.0.0", versioned)
	}
	if _, ok := unversioned["plugin"]; ok {
		t.Fatalf("unversioned row = %#v, want no plugin key", unversioned)
	}
	if _, ok := unversioned["plugin_version"]; ok {
		t.Fatalf("unversioned row = %#v, want no plugin_version key", unversioned)
	}

	answer := sessionEntryRoute(t, state, "ses_versioned")
	if answer.Code != http.StatusOK {
		t.Fatalf("GET /v1/registry/ses_versioned: status %d %s, want 200", answer.Code, answer.Body.String())
	}
	if got := decodeSessionInfo(t, answer); got.Plugin != "@sjawhar/pi-envoy" || got.PluginVersion != "11.0.0" {
		t.Fatalf("the route answered %#v, want plugin @sjawhar/pi-envoy at 11.0.0", got)
	}
}

func TestSubscribeHandlerLogsTheRegistrationsHostAndClientInstance(t *testing.T) {
	t.Parallel()
	registry, sessions := setupSessionsTest(t, nil, nil)
	state := onStillClock(&listenerDeps{registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, nil)}, clocktest.New(time.Now()))
	logs := &logtest.Buffer{}
	handler := subscribeHandler(state, "test-machine", logging.NewWithWriter("test", logs))
	register := func(port string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(
			`{"session_id":"ses_placed",`+port+`"topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"e"},"host":"box-a.example","client_instance_id":"0123456789abcdef0123456789abcdef"}`)))
		return recorder
	}
	placed := func(record map[string]any) bool { return record["session_id"] == "ses_placed" }
	if refused := register(`"port":1,`); refused.Code != http.StatusBadRequest {
		t.Fatalf("a registration naming port 1 answered %d %s, want its 400", refused.Code, refused.Body.String())
	}
	if lines := logRecords(logs.String(), "listener subscribe", placed); lines != 0 {
		t.Errorf("the registration refused for its serving port logged %d \"listener subscribe\" lines, want none:\n%s", lines, logs.String())
	}
	if accepted := register(""); accepted.Code != http.StatusOK {
		t.Fatalf("a registration naming no port answered %d %s, want 200", accepted.Code, accepted.Body.String())
	}
	wantRecord(t, logs.String(), "listener subscribe", map[string]any{
		"session_id":         "ses_placed",
		"port":               float64(0),
		"host":               "box-a.example",
		"client_instance_id": "0123456789abcdef0123456789abcdef",
	})
}

func TestSubscribeHandlerLogsNoLineForARegistrationTheEdgeRefuses(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const sessionID = "ses_edge_refused_line"
	token := rig.personToken(sessionID, "PRIV")
	requireTopicRefusal(t, rig.subscribe(t, token, sessionID, "notifications.slack.>"), "topic_not_in_project", "notifications.slack.>")
	logs := rig.harness.logs.String()
	refused := func(record map[string]any) bool { return record["session_id"] == sessionID }
	if warnings := logRecords(logs, "edge listener refused a registration", refused); warnings != 1 {
		t.Fatalf("the edge logged %d \"edge listener refused a registration\" lines for %s, want one:\n%s", warnings, sessionID, logs)
	}
	if lines := logRecords(logs, "listener subscribe", refused); lines != 0 {
		t.Errorf("the registration the edge refused logged %d \"listener subscribe\" lines, want none:\n%s", lines, logs)
	}
}

func TestSessionRoutesReportEachSessionsDeliveryMode(t *testing.T) {
	t.Parallel()
	registry, sessions := setupSessionsTest(t, nil, nil)
	state := &listenerDeps{registry: registry, sessions: sessions}
	for id, entry := range map[string]session.SessionEntry{
		"ses_relayed": {
			Port:      4242,
			MachineID: "test-machine",
			Dir:       "/test/ses_relayed",
			Delivery:  session.DeliveryConsumer,
			Epoch:     "epoch-1",
		},
		"ses_core": {Port: 4243, MachineID: "test-machine", Dir: "/test/ses_core"},
	} {
		if err := sessions.Put(id, entry); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}

	list := httptest.NewRecorder()
	sessionsHandler(state).ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
	if list.Code != http.StatusOK {
		t.Fatalf("GET /v1/sessions: status %d %s, want 200", list.Code, list.Body.String())
	}
	var rows []map[string]any
	if err := json.NewDecoder(list.Body).Decode(&rows); err != nil {
		t.Fatalf("decode GET /v1/sessions: %v", err)
	}
	byID := map[string]map[string]any{}
	for _, row := range rows {
		byID[row["session_id"].(string)] = row
	}
	for id, want := range map[string]string{"ses_relayed": session.DeliveryConsumer, "ses_core": ""} {
		row, listed := byID[id]
		if !listed {
			t.Fatalf("GET /v1/sessions did not list %s: %v", id, rows)
		}
		got, present := row["delivery"]
		if !present || got != want {
			t.Fatalf("the row of %s reports delivery %#v (key present %v), want %q under a key that is always there",
				id, got, present, want)
		}

		answer := sessionEntryRoute(t, state, id)
		if answer.Code != http.StatusOK {
			t.Fatalf("GET /v1/registry/%s: status %d %s, want 200", id, answer.Code, answer.Body.String())
		}
		var single map[string]any
		if err := json.Unmarshal(answer.Body.Bytes(), &single); err != nil {
			t.Fatalf("decode GET /v1/registry/%s: %v", id, err)
		}
		if got, present := single["delivery"]; !present || got != want {
			t.Fatalf("GET /v1/registry/%s reports delivery %#v (key present %v), want %q under a key that is always there",
				id, got, present, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestSubscribeHandlerKeepsAnUncapturedNotificationTopicAndWarns(t *testing.T) {
	t.Parallel()
	registry, sessions := setupSessionsTest(t, nil, nil)
	deps := withRoleClaimDrain(t, onStillClock(&listenerDeps{client: setupPublishTestClient(t), registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, nil)}, clocktest.New(time.Now())))
	handler := subscribeHandler(deps, "test-machine", logging.New("test"))
	subscribe := func(t *testing.T, sessionID string, topics ...string) *httptest.ResponseRecorder {
		t.Helper()
		encoded, err := json.Marshal(map[string]any{"session_id": sessionID, "topics": topics, "self_subscribed": true, "delivery": map[string]any{"consumer": true, "epoch": "e"}})
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(string(encoded))))
		return recorder
	}
	for index, topic := range []string{"notifications.lxspec.probe.all", "notifications.teamx.deploy", bus.DeliverSubject("ses_other")} {
		t.Run(topic, func(t *testing.T) {
			sessionID := fmt.Sprintf("ses_uncaptured_%d", index)
			recorder := subscribe(t, sessionID, "notifications.team.kept", topic)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
			}
			var answer interestSubscribeAnswer
			if err := json.NewDecoder(recorder.Body).Decode(&answer); err != nil {
				t.Fatalf("decode the answer: %v", err)
			}
			want := slices.Sorted(slices.Values([]string{contracts.LegacyAgentSubject(sessionID), "notifications.team.kept", topic}))
			if !slices.Equal(answer.Topics, want) {
				t.Fatalf("answered topics = %v, want %v: the topic no stream subject captures is kept", answer.Topics, want)
			}
			if len(answer.Warnings) != 1 || answer.Warnings[0] != listenerwire.UncapturedTopicWarning(topic, sessionID) {
				t.Fatalf("warnings = %q, want only %q", answer.Warnings, listenerwire.UncapturedTopicWarning(topic, sessionID))
			}
			stored, err := registry.Get(context.Background(), sessionID)
			if err != nil {
				t.Fatalf("read the stored interest: %v", err)
			}
			if !slices.Equal(stored.Topics, want) {
				t.Fatalf("stored topics = %v, want %v", stored.Topics, want)
			}
			if _, err := sessions.Get(sessionID); err != nil {
				t.Fatalf("the registration wrote no session entry: %v", err)
			}
		})
	}

	recorder := subscribe(t, "ses_captured", "notifications.team.kept", contracts.RoleTopicPrefix+"reviewer", "team.bridge.>")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
	stored, err := registry.Get(context.Background(), "ses_captured")
	if err != nil {
		t.Fatalf("read the stored interest: %v", err)
	}
	want := []string{contracts.LegacyAgentSubject("ses_captured"), contracts.RoleTopicPrefix + "reviewer", "notifications.team.kept"}
	if !slices.Equal(stored.Topics, want) {
		t.Fatalf("stored topics = %v, want %v", stored.Topics, want)
	}
	var answer interestSubscribeAnswer
	if err := json.NewDecoder(recorder.Body).Decode(&answer); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	var named []string
	for _, warning := range answer.Warnings {
		if strings.HasPrefix(warning, "team.bridge.> ") {
			named = append(named, warning)
		}
	}
	if want := (filterLeftOut{topic: "team.bridge.>"}).warning("ses_captured"); !slices.Equal(named, []string{want}) {
		t.Fatalf("warnings = %q, want one naming team.bridge.>: %q", answer.Warnings, want)
	}
}

func TestSubscribeHandlerNamesThePrivateRuleBeforeTheUncapturedOne(t *testing.T) {
	t.Parallel()
	registry, sessions := setupSessionsTest(t, nil, nil)
	handler := subscribeHandler(onStillClock(&listenerDeps{registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, nil)}, clocktest.New(time.Now())), "test-machine", logging.New("test"))
	private := func(topic, sessionID string) string {
		return fmt.Sprintf("%s was not registered: it reaches a private stream subject (another session's inbox, a failed-delivery lane, a session's list, the record of a refused message, or a Legion controller notice lane), and of those a session registers only its own agent subject, %s, and the notice lane of a project whose controller role it holds",
			topic, contracts.LegacyAgentSubject(sessionID))
	}
	for index, topic := range []string{
		"notifications.>",
		"notifications.*.x",
		"notifications.agent.ses_other",
	} {
		t.Run(topic, func(t *testing.T) {
			sessionID := fmt.Sprintf("ses_warned_%d", index)
			encoded, err := json.Marshal(map[string]any{
				"session_id": sessionID, "topics": []string{"notifications.team.kept", topic},
				"self_subscribed": true, "delivery": map[string]any{"consumer": true, "epoch": "e"},
			})
			if err != nil {
				t.Fatal(err)
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(string(encoded))))
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
			}
			var answer interestSubscribeAnswer
			if err := json.NewDecoder(recorder.Body).Decode(&answer); err != nil {
				t.Fatalf("decode the answer: %v", err)
			}
			want := private(topic, sessionID)
			if len(answer.Warnings) != 1 || answer.Warnings[0] != want {
				t.Fatalf("warnings = %q, want only %q", answer.Warnings, want)
			}
		})
	}
}

const (
	interestSession    = "ses_interests"
	interestIssueTopic = "notifications.dispatch.issue.KEY-1.>"
)

type interestRig struct {
	deps *listenerDeps
	mux  *http.ServeMux
}

func newInterestRig(t *testing.T, topics ...string) *interestRig {
	t.Helper()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, map[string][]string{interestSession: topics}, nil)
	deps := withRoleClaimDrain(t, onStillClock(&listenerDeps{client: client, registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, client)}, clocktest.New(time.Now())))
	mux := http.NewServeMux()
	registerV1Routes(mux, deps, "test-machine", logging.New("test"))
	return &interestRig{deps: deps, mux: mux}
}

type interestSubscribeAnswer struct {
	Topics   []string `json:"topics"`
	Warnings []string `json:"warnings"`
}

func subscribeInterest(t *testing.T, mux *http.ServeMux, topics []string) interestSubscribeAnswer {
	t.Helper()
	body, err := json.Marshal(listenerwire.SubscribeRequest{SessionID: interestSession, Topics: topics, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "e"}})
	if err != nil {
		t.Fatalf("marshal subscribe: %v", err)
	}
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(string(body))))
	if recorder.Code != http.StatusOK {
		t.Fatalf("subscribe status = %d, want 200; body = %s", recorder.Code, recorder.Body.String())
	}
	var answer interestSubscribeAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode subscribe answer %s: %v", recorder.Body.String(), err)
	}
	return answer
}

func TestInterestSubscribeStoresOnlyTopicsThatCannotReachAnotherSessionsInbox(t *testing.T) {
	t.Parallel()
	rig := newInterestRig(t)
	own, other := contracts.LegacyAgentSubject(interestSession), contracts.LegacyAgentSubject("ses_other")
	refused := []string{"notifications.agent.>", "notifications.agent.*", other, "notifications.>"}
	answer := subscribeInterest(t, rig.mux, append([]string{own, interestIssueTopic}, refused...))
	if want := []string{own, interestIssueTopic}; !slices.Equal(answer.Topics, want) {
		t.Fatalf("answered topics = %v, want %v", answer.Topics, want)
	}
	if len(answer.Warnings) != len(refused)+1 {
		t.Fatalf("warnings = %q, want one naming each of %v and one naming %s's new form", answer.Warnings, refused, interestIssueTopic)
	}
	for index, topic := range refused {
		if !strings.HasPrefix(answer.Warnings[index], topic+" was not registered") {
			t.Fatalf("warning %d = %q, want it to name %s as not registered", index, answer.Warnings[index], topic)
		}
	}
	if last := answer.Warnings[len(refused)]; !strings.HasPrefix(last, interestIssueTopic+" is the old form of notifications.dispatch.issue.KEY.KEY-1.>") {
		t.Fatalf("warning %d = %q, want it to name %s's new form", len(refused), last, interestIssueTopic)
	}
	stored, err := rig.deps.registry.Get(context.Background(), interestSession)
	if err != nil {
		t.Fatalf("read the stored interest: %v", err)
	}
	if want := []string{own, interestIssueTopic}; !slices.Equal(stored.Topics, want) {
		t.Fatalf("stored topics = %v, want %v", stored.Topics, want)
	}
}

func TestInterestSubscribeLeavesOutEveryPrivateStreamSubject(t *testing.T) {
	t.Parallel()
	rig := newInterestRig(t)
	own := contracts.LegacyAgentSubject(interestSession)
	githubTopic, teamTopic := "notifications.github.acme.widgets.pr.7.>", "notifications.team.x.>"
	refused := []string{
		bus.ExceptionTopicPrefix + contracts.AgentTopicPrefix + ">",
		bus.ExceptionTopicPrefix + own,
		"notifications.legion.ACME.controller",
		"notifications.envoy.>",
		native.SessionListPrefix + interestSession,
		native.SessionListPrefix + "*",
		native.SessionListPrefix + ">",
		native.DeadLetterPrefix + interestSession + ".context",
		native.DeadLetterPrefix + "*.*",
		native.RoleDeadLetterPrefix + "ACME.reviewer",
	}
	answer := subscribeInterest(t, rig.mux, append([]string{githubTopic, teamTopic, own}, refused...))

	want := []string{own, githubTopic, teamTopic}
	if !slices.Equal(answer.Topics, want) {
		t.Fatalf("answered topics = %v, want %v", answer.Topics, want)
	}
	stored, err := rig.deps.registry.Get(context.Background(), interestSession)
	if err != nil {
		t.Fatalf("read the stored interest: %v", err)
	}
	if !slices.Equal(stored.Topics, want) {
		t.Fatalf("stored topics = %v, want %v", stored.Topics, want)
	}
	notRegistered := make([]string, 0, len(refused))
	for _, warning := range answer.Warnings {
		if topic, _, found := strings.Cut(warning, " was not registered"); found {
			notRegistered = append(notRegistered, topic)
		}
	}
	if !slices.Equal(notRegistered, refused) {
		t.Fatalf("warnings = %q, want exactly %v named as not registered", answer.Warnings, refused)
	}
}

// If this test fails because it is brittle, delete it.
func TestInterestSubscribeWarnsAboutAnUncapturedTopicAndAPrivateOneTogether(t *testing.T) {
	t.Parallel()
	rig := newInterestRig(t)
	own, other := contracts.LegacyAgentSubject(interestSession), contracts.LegacyAgentSubject("ses_other")
	const stale, team = "notifications.team", "notifications.team.deploy-squad"

	answer := subscribeInterest(t, rig.mux, []string{stale, other, team})

	want := []string{own, stale, team}
	if !slices.Equal(answer.Topics, want) {
		t.Fatalf("answered topics = %v, want %v", answer.Topics, want)
	}
	if len(answer.Warnings) != 2 {
		t.Fatalf("warnings = %q, want one for %s and one for %s", answer.Warnings, stale, other)
	}
	if answer.Warnings[0] != listenerwire.UncapturedTopicWarning(stale, interestSession) {
		t.Fatalf("warning for %s = %q, want %q", stale, answer.Warnings[0], listenerwire.UncapturedTopicWarning(stale, interestSession))
	}
	if !strings.HasPrefix(answer.Warnings[1], other+" was not registered: it reaches a private stream subject") {
		t.Fatalf("warning for %s = %q, want it named as reaching a private stream subject", other, answer.Warnings[1])
	}
	stored, err := rig.deps.registry.Get(context.Background(), interestSession)
	if err != nil {
		t.Fatalf("read the stored interest: %v", err)
	}
	if !slices.Equal(stored.Topics, want) {
		t.Fatalf("stored topics = %v, want %v", stored.Topics, want)
	}
	if _, err := rig.deps.sessions.Get(interestSession); err != nil {
		t.Fatalf("the registration wrote no session entry: %v", err)
	}
}

func TestInterestSubscribeStoresTheControllerLaneOfTheRoleTheSessionHolds(t *testing.T) {
	t.Parallel()
	rig := newInterestRig(t)
	own := contracts.LegacyAgentSubject(interestSession)
	const (
		role = "legion-ACME-controller"
		lane = "notifications.legion.ACME.controller"
	)
	claimRoles(t, rig.deps.registry, interestSession, role)

	answer := subscribeInterest(t, rig.mux, []string{lane, interestIssueTopic})

	want := []string{own, interestIssueTopic, lane, contracts.RoleTopicPrefix + role}
	if !slices.Equal(answer.Topics, want) {
		t.Fatalf("answered topics = %v, want %v", answer.Topics, want)
	}
	for _, warning := range answer.Warnings {
		if strings.HasPrefix(warning, lane+" was not registered") {
			t.Fatalf("warnings = %q, want the lane of the role the session holds registered", answer.Warnings)
		}
	}
	stored, err := rig.deps.registry.Get(context.Background(), interestSession)
	if err != nil {
		t.Fatalf("read the stored interest: %v", err)
	}
	if !slices.Equal(stored.Topics, want) {
		t.Fatalf("stored topics = %v, want %v", stored.Topics, want)
	}
	if !slices.ContainsFunc(rig.deps.registry.Match("test-machine", lane), func(item store.Interest) bool { return item.SessionID == interestSession }) {
		t.Fatalf("Match(%s) misses %s: the stored lane must reach its controller", lane, interestSession)
	}
}

func TestInterestSubscribeLeavesAControllerEveryPrivateSubjectButItsOwnLane(t *testing.T) {
	t.Parallel()
	rig := newInterestRig(t)
	own, other := contracts.LegacyAgentSubject(interestSession), contracts.LegacyAgentSubject("ses_other")
	const (
		role = "legion-ACME-controller"
		lane = "notifications.legion.ACME.controller"
	)
	claimRoles(t, rig.deps.registry, interestSession, role)
	refused := []string{
		"notifications.legion.OTHER.controller",
		"notifications.legion.>",
		"notifications.legion.*.controller",
		other,
		bus.ExceptionTopicPrefix + own,
	}

	answer := subscribeInterest(t, rig.mux, append([]string{lane}, refused...))

	want := []string{own, lane, contracts.RoleTopicPrefix + role}
	if !slices.Equal(answer.Topics, want) {
		t.Fatalf("answered topics = %v, want %v", answer.Topics, want)
	}
	notRegistered := make([]string, 0, len(refused))
	for _, warning := range answer.Warnings {
		if topic, _, found := strings.Cut(warning, " was not registered"); found {
			notRegistered = append(notRegistered, topic)
		}
	}
	if !slices.Equal(notRegistered, refused) {
		t.Fatalf("warnings = %q, want exactly %v named as not registered", answer.Warnings, refused)
	}
	stored, err := rig.deps.registry.Get(context.Background(), interestSession)
	if err != nil {
		t.Fatalf("read the stored interest: %v", err)
	}
	if !slices.Equal(stored.Topics, want) {
		t.Fatalf("stored topics = %v, want %v", stored.Topics, want)
	}
	for _, subject := range []string{"notifications.legion.OTHER.controller", other, bus.ExceptionTopicPrefix + own} {
		if matched := rig.deps.registry.Match("test-machine", subject); len(matched) != 0 {
			t.Fatalf("Match(%s) = %v, want no session", subject, matched)
		}
	}
}

func TestInterestSubscribeCleansAStoredRowOfTopicsReachingPrivateStreamSubjects(t *testing.T) {
	t.Parallel()
	const githubTopic = "notifications.github.acme.widgets.pr.7.>"
	own, other := contracts.LegacyAgentSubject(interestSession), contracts.LegacyAgentSubject("ses_other")
	lane := bus.ExceptionTopicPrefix + other
	controller := "notifications.legion.ACME.controller"
	rig := newInterestRig(t, bus.ExceptionTopicPrefix+">", controller, other, interestIssueTopic)
	for _, subject := range []string{lane, controller, other} {
		if !slices.ContainsFunc(rig.deps.registry.Match("test-machine", subject), func(item store.Interest) bool { return item.SessionID == interestSession }) {
			t.Fatalf("Match(%s) before the heartbeat misses %s: the seeded row must reach it", subject, interestSession)
		}
	}

	answer := subscribeInterest(t, rig.mux, []string{own, githubTopic})

	want := []string{own, interestIssueTopic, githubTopic}
	if !slices.Equal(answer.Topics, want) {
		t.Fatalf("answered topics = %v, want %v", answer.Topics, want)
	}
	stored, err := rig.deps.registry.Get(context.Background(), interestSession)
	if err != nil {
		t.Fatalf("read the stored interest: %v", err)
	}
	if !slices.Equal(stored.Topics, want) {
		t.Fatalf("stored topics = %v, want %v", stored.Topics, want)
	}
	for _, subject := range []string{lane, controller, other} {
		if matched := rig.deps.registry.Match("test-machine", subject); len(matched) != 0 {
			t.Fatalf("Match(%s) = %v, want no session after the heartbeat", subject, matched)
		}
	}
}

func sessionEntryRoute(t *testing.T, d *listenerDeps, sessionID string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	sessionEntryHandler(d).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/registry/"+sessionID, nil))
	return recorder
}

func decodeSessionInfo(t *testing.T, recorder *httptest.ResponseRecorder) listenerwire.SessionInfo {
	t.Helper()
	var info listenerwire.SessionInfo
	if err := json.NewDecoder(recorder.Body).Decode(&info); err != nil {
		t.Fatalf("decode the session entry answer: %v", err)
	}
	return info
}

func TestSessionEntryRouteAnswersASessionTheCacheHasNotRefilled(t *testing.T) {
	t.Parallel()
	claimant, observer := trailingListeners(t)
	entry := session.SessionEntry{
		SelfSubscribed: true,
		MachineID:      "test-machine",
		Host:           "worker-7",
		Dir:            "/test/ses_unseen",
		Title:          "a session this cache has not seen",
		Capabilities:   []string{"aside", "btw"},
	}
	if err := claimant.sessions.Put("ses_unseen", entry); err != nil {
		t.Fatalf("register ses_unseen: %v", err)
	}
	if _, err := observer.sessions.Get("ses_unseen"); err == nil {
		t.Fatal("the observer's cache already holds ses_unseen, so its read-through is not under test")
	}

	answer := sessionEntryRoute(t, observer, "ses_unseen")
	if answer.Code != http.StatusOK {
		t.Fatalf("GET /v1/registry/ses_unseen on a listener whose cache has not refilled: status %d %s, want 200",
			answer.Code, answer.Body.String())
	}
	got := decodeSessionInfo(t, answer)
	if got.SessionID != "ses_unseen" || got.Title != entry.Title || got.Host != entry.Host ||
		strings.Join(got.Capabilities, ",") != "aside,btw" {
		t.Fatalf("answer = %#v, want the registered session's id, title, host and capabilities", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestSessionEntryRouteAnswers404OnlyForAGoneRecord(t *testing.T) {
	t.Parallel()
	registry, sessions := setupSessionsTest(t, nil, []string{"ses_live"})
	state := &listenerDeps{registry: registry, sessions: sessions}

	gone := sessionEntryRoute(t, state, "ses_gone")
	if gone.Code != http.StatusNotFound {
		t.Fatalf("GET /v1/registry/ses_gone for a session that never registered: status %d %s, want 404",
			gone.Code, gone.Body.String())
	}
	const want = `{"error":"no live session ses_gone; this listener does not know when it last registered","state":"gone"}`
	if body := strings.TrimSpace(gone.Body.String()); body != want {
		t.Fatalf("body = %s, want exactly %s, whose error Dispatch classifies a delivery failure on", body, want)
	}

	if live := sessionEntryRoute(t, state, "ses_live"); live.Code != http.StatusOK {
		t.Fatalf("GET /v1/registry/ses_live for a registered session: status %d %s, want 200",
			live.Code, live.Body.String())
	}
}

func TestSessionEntryRouteAnswersServiceUnavailableWhenTheStoreReadDoesNotAnswer(t *testing.T) {
	t.Parallel()
	claimant, observer := trailingListeners(t)
	if err := claimant.sessions.Put("ses_unread", session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register ses_unread: %v", err)
	}
	began := stallSessionReads(t, observer.consumers, observer.sessions)
	fake := clocktest.New(time.Now())
	observer.clock = fake
	answered := serveOnItsOwn(sessionEntryHandler(observer), httptest.NewRequest(http.MethodGet, "/v1/registry/ses_unread", nil))
	answer := pastStalledRead(t, fake, began, "ses_unread", directGet, answered, "GET /v1/registry/ses_unread")
	if answer.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /v1/registry/ses_unread while the session bucket cannot be read: status %d %s, want 503",
			answer.Code, answer.Body.String())
	}
	if retryAfter := answer.Header().Get("Retry-After"); retryAfter != "1" {
		t.Fatalf("Retry-After = %q, want \"1\"", retryAfter)
	}
	var body listenerwire.APIError
	if err := json.NewDecoder(answer.Body).Decode(&body); err != nil {
		t.Fatalf("decode the unavailable answer: %v", err)
	}
	if !strings.HasPrefix(body.Error, "envoy: the message bus did not answer") {
		t.Fatalf("error = %q, want it to begin with the bus's own unavailable wording", body.Error)
	}
	if strings.HasPrefix(body.Error, contracts.NoLiveSession+" ") {
		t.Fatalf("error = %q, which Dispatch classifies as a gone session; a read that did not answer is not one", body.Error)
	}
}

// If this test fails because it is brittle, delete it.
func TestSessionEntryRouteAnswersTheSameBodyAsTheSessionsRow(t *testing.T) {
	t.Parallel()
	registry, sessions := setupSessionsTest(t,
		map[string][]string{"ses_listed": nil},
		[]string{"ses_listed"})
	claimRoles(t, registry, "ses_listed", "reviewer")
	state := &listenerDeps{registry: registry, sessions: sessions}

	list := httptest.NewRecorder()
	sessionsHandler(state).ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
	if list.Code != http.StatusOK {
		t.Fatalf("GET /v1/sessions: status %d %s, want 200", list.Code, list.Body.String())
	}
	var rows []listenerwire.SessionInfo
	if err := json.NewDecoder(list.Body).Decode(&rows); err != nil {
		t.Fatalf("decode the session list: %v", err)
	}
	var row listenerwire.SessionInfo
	for _, candidate := range rows {
		if candidate.SessionID == "ses_listed" {
			row = candidate
		}
	}
	if row.SessionID == "" || len(row.Roles) == 0 {
		t.Fatalf("rows = %#v, want ses_listed's row carrying its joined roles", rows)
	}

	answer := sessionEntryRoute(t, state, "ses_listed")
	if answer.Code != http.StatusOK {
		t.Fatalf("GET /v1/registry/ses_listed: status %d %s, want 200", answer.Code, answer.Body.String())
	}
	if got := decodeSessionInfo(t, answer); !reflect.DeepEqual(got, row) {
		t.Fatalf("the route answered %#v, want the list's row %#v", got, row)
	}
}

func TestSessionEntryRouteNamesTheClientInstanceThatRegistered(t *testing.T) {
	t.Parallel()
	const instance = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
	registry, sessions := setupSessionsTest(t, nil, nil)
	state := &listenerDeps{registry: registry, sessions: sessions}
	registerInstance(t, sessions, "ses_instanced", instance)
	registerInstance(t, sessions, "ses_instanceless", "")

	named := sessionEntryRoute(t, state, "ses_instanced")
	if named.Code != http.StatusOK {
		t.Fatalf("GET /v1/registry/ses_instanced: status %d %s, want 200", named.Code, named.Body.String())
	}
	if got := decodeSessionInfo(t, named); got.ClientInstanceID != instance {
		t.Fatalf("client_instance_id = %q, want the registering client instance %q", got.ClientInstanceID, instance)
	}

	instanceless := sessionEntryRoute(t, state, "ses_instanceless")
	if instanceless.Code != http.StatusOK {
		t.Fatalf("GET /v1/registry/ses_instanceless: status %d %s, want 200", instanceless.Code, instanceless.Body.String())
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(instanceless.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode the answer for a session registered with no client instance: %v", err)
	}
	if raw, ok := body["client_instance_id"]; ok {
		t.Fatalf("client_instance_id = %s, want the field left out where the registration names no process", raw)
	}
}

// If this test fails because it is brittle, delete it.
func TestSessionEntryRouteRefusesANonGETMethod(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	sessionEntryHandler(&listenerDeps{}).ServeHTTP(recorder,
		httptest.NewRequest(http.MethodDelete, "/v1/registry/ses_live", nil))
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE /v1/registry/ses_live: status %d %s, want 405", recorder.Code, recorder.Body.String())
	}
	if body := strings.TrimSpace(recorder.Body.String()); body != `{"error":"method not allowed"}` {
		t.Fatalf("body = %s, want the file's own method refusal", body)
	}
}

func registrationViewRoute(t *testing.T, d *listenerDeps, sessionID string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	sessionEntryHandler(d).ServeHTTP(recorder,
		httptest.NewRequest(http.MethodGet, "/v1/registry/"+sessionID+"?view=registration", nil))
	return recorder
}

func decodeRegistrationView(t *testing.T, recorder *httptest.ResponseRecorder) listenerwire.SessionRegistration {
	t.Helper()
	var answer listenerwire.SessionRegistration
	if err := json.NewDecoder(recorder.Body).Decode(&answer); err != nil {
		t.Fatalf("decode the registration view's answer: %v", err)
	}
	return answer
}

func registrationViewDeps(t *testing.T) *listenerDeps {
	t.Helper()
	client := setupPublishTestClient(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	waitForRegistry(t, registry)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1), session.WithSessionClock(clocktest.New(time.Now()).Now))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	waitForSessions(t, sessions)
	return onStillClock(&listenerDeps{client: client, registry: registry, sessions: sessions}, clocktest.New(time.Now()))
}

func TestSessionEntryRouteAnswersTheRegistrationViewWhileTheClaimsViewCannotAnswer(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_claims_view_refilling"
		instance  = "9a8b7c6d5e4f3a2b9a8b7c6d5e4f3a2b"
	)
	d := registrationViewDeps(t)
	registerInstance(t, d.sessions, sessionID, instance)
	stored, _ := d.sessions.Lookup(sessionID)
	refuseRoleClaimView(t, d.registry)

	full := sessionEntryRoute(t, d, sessionID)
	if full.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /v1/registry/%s while the claims view refuses: status %d %s, want the 503 that makes this view necessary",
			sessionID, full.Code, full.Body.String())
	}

	answer := registrationViewRoute(t, d, sessionID)
	if answer.Code != http.StatusOK {
		t.Fatalf("GET /v1/registry/%s?view=registration while the claims view refuses: status %d %s, want 200",
			sessionID, answer.Code, answer.Body.String())
	}
	got := decodeRegistrationView(t, answer)
	if got.SessionID != sessionID || got.ClientInstanceID != instance ||
		got.LastSeen != stored.UpdatedAt || got.UpdatedAt != stored.UpdatedAt || got.State != session.Live {
		t.Fatalf("the registration view answered %#v, want %s live, instance %q, last seen %d",
			got, sessionID, instance, stored.UpdatedAt)
	}
}

func TestSessionEntryRouteAnswersTheRegistrationViewWhileTheInterestRecordCannotBeRead(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_unreadable_interest_registration"
		instance  = "3c2b1a0f9e8d7c6b3c2b1a0f9e8d7c6b"
	)
	d := registrationViewDeps(t)
	registerInstance(t, d.sessions, sessionID, instance)
	stored, _ := d.sessions.Lookup(sessionID)
	interests, err := d.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	if _, err := interests.Put(sessionID, []byte("not a json interest record")); err != nil {
		t.Fatalf("write %s's unreadable interest record: %v", sessionID, err)
	}

	full := sessionEntryRoute(t, d, sessionID)
	if full.Code != http.StatusInternalServerError {
		t.Fatalf("GET /v1/registry/%s over an unreadable interest record: status %d %s, want the 500 that makes this view necessary",
			sessionID, full.Code, full.Body.String())
	}

	answer := registrationViewRoute(t, d, sessionID)
	if answer.Code != http.StatusOK {
		t.Fatalf("GET /v1/registry/%s?view=registration over an unreadable interest record: status %d %s, want 200",
			sessionID, answer.Code, answer.Body.String())
	}
	if got := decodeRegistrationView(t, answer); got.ClientInstanceID != instance || got.LastSeen != stored.UpdatedAt {
		t.Fatalf("the registration view answered %#v, want instance %q last seen %d", got, instance, stored.UpdatedAt)
	}
}

func TestSessionEntryRouteUnderTheRegistrationViewAnswersTheBucketsInstanceNotTheCachedOne(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_replaced_instance"
		cached    = "1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
		inBucket  = "2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
	)
	claimant, observer := trailingListeners(t)
	registerInstance(t, observer.sessions, sessionID, cached)
	registerInstance(t, claimant.sessions, sessionID, inBucket)
	if entry, _ := observer.sessions.Lookup(sessionID); entry.ClientInstanceID != cached {
		t.Fatalf("the observer's cache holds instance %q, so it is not the stale entry this test is about", entry.ClientInstanceID)
	}

	full := sessionEntryRoute(t, observer, sessionID)
	if full.Code != http.StatusOK {
		t.Fatalf("GET /v1/registry/%s: status %d %s, want 200", sessionID, full.Code, full.Body.String())
	}
	if got := decodeSessionInfo(t, full); got.ClientInstanceID != cached {
		t.Fatalf("the full answer named instance %q, want the cached %q: the cache does not trail the bucket here, so this test proves nothing",
			got.ClientInstanceID, cached)
	}

	answer := registrationViewRoute(t, observer, sessionID)
	if answer.Code != http.StatusOK {
		t.Fatalf("GET /v1/registry/%s?view=registration: status %d %s, want 200", sessionID, answer.Code, answer.Body.String())
	}
	if got := decodeRegistrationView(t, answer); got.ClientInstanceID != inBucket {
		t.Fatalf("the registration view named instance %q, want the bucket's %q", got.ClientInstanceID, inBucket)
	}
}

func TestSessionEntryRouteUnderTheRegistrationViewAnswersEveryRecordTheBucketHolds(t *testing.T) {
	t.Parallel()
	const instance = "7e6d5c4b3a291807e6d5c4b3a2918070"
	d, now := stalledSessionsRig(t)
	stoppedAt := register(t, d, "ses_stopped", session.SessionEntry{
		MachineID: "test-machine", Dir: "/test/stopped", SelfSubscribed: true, ClientInstanceID: instance,
	})

	now.advance(90 * time.Second)
	if refused := sessionEntryRoute(t, d, "ses_stopped"); refused.Code != http.StatusNotFound {
		t.Fatalf("GET /v1/registry/ses_stopped without include: status %d %s, want the 404 this view is asked instead of",
			refused.Code, refused.Body.String())
	}
	stalled := registrationViewRoute(t, d, "ses_stopped")
	if stalled.Code != http.StatusOK {
		t.Fatalf("GET /v1/registry/ses_stopped?view=registration past the live window: status %d %s, want 200",
			stalled.Code, stalled.Body.String())
	}
	if got := decodeRegistrationView(t, stalled); got.State != session.Unresponsive ||
		got.ClientInstanceID != instance || got.LastSeen != stoppedAt {
		t.Fatalf("the registration view answered %#v, want state unresponsive, instance %q, last seen %d",
			got, instance, stoppedAt)
	}

	now.advance(2 * time.Minute)
	gone := registrationViewRoute(t, d, "ses_stopped")
	if gone.Code != http.StatusOK {
		t.Fatalf("GET /v1/registry/ses_stopped?view=registration past the gone horizon: status %d %s, want 200",
			gone.Code, gone.Body.String())
	}
	if got := decodeRegistrationView(t, gone); got.State != session.Gone ||
		got.ClientInstanceID != instance || got.LastSeen != stoppedAt {
		t.Fatalf("the registration view answered %#v, want state gone, instance %q, last seen %d",
			got, instance, stoppedAt)
	}

	missing := registrationViewRoute(t, d, "ses_never_registered")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("GET /v1/registry/ses_never_registered?view=registration: status %d %s, want 404",
			missing.Code, missing.Body.String())
	}
	var refusal listenerwire.NoLiveSessionRefusal
	if err := json.Unmarshal(missing.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the refusal %s: %v", missing.Body.String(), err)
	}
	if !strings.HasPrefix(refusal.Error, contracts.NoLiveSession+" ses_never_registered") || refusal.State != session.Gone {
		t.Fatalf("the refusal = %+v, want the full answer's own wording and state gone", refusal)
	}
}

func TestSessionEntryRouteRefusesAViewValueItDoesNotKnow(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	sessionEntryHandler(&listenerDeps{}).ServeHTTP(recorder,
		httptest.NewRequest(http.MethodGet, "/v1/registry/ses_live?view=rows", nil))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("GET /v1/registry/ses_live?view=rows: status %d %s, want 400", recorder.Code, recorder.Body.String())
	}
	var refusal listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the refusal %s: %v", recorder.Body.String(), err)
	}
	if !strings.Contains(refusal.Error, "view") || len(refusal.Expected) != 1 || refusal.Expected[0] != "view" {
		t.Fatalf("the refusal = %+v, want it naming the view selector", refusal)
	}
}

func TestRoleAnswersNameALiveHoldersState(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const (
		role   = "state-on-the-200"
		holder = "ses_live_holder"
	)
	claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
	startStandIn(t, testnats.URL(t), holder)
	d := harness.publishDeps(t)

	recorder := httptest.NewRecorder()
	roleGetHandler(d, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/roles/"+role, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /v1/roles/%s: status %d %s, want 200", role, recorder.Code, recorder.Body.String())
	}
	var lookup struct {
		Holder      string        `json:"holder"`
		HolderState session.State `json:"holder_state"`
		LastSeen    int64         `json:"last_seen"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &lookup); err != nil {
		t.Fatalf("decode the lookup's answer %s: %v", recorder.Body.String(), err)
	}
	if lookup.Holder != holder || lookup.HolderState != session.Live || lookup.LastSeen == 0 {
		t.Fatalf("the lookup's 200 = %+v, want %s live with its last registration", lookup, holder)
	}

	published, _ := publishThrough(d, `{"topic":"`+contracts.RoleTopicPrefix+role+`","message":"take this","idempotency_key":"state-1"}`)
	if published.Code != http.StatusOK {
		t.Fatalf("publish to %s: status %d %s, want 200", role, published.Code, published.Body.String())
	}
	var answer listenerwire.PublishResponse
	if err := json.Unmarshal(published.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the publish answer %s: %v", published.Body.String(), err)
	}
	if answer.Holder != holder || answer.HolderState != session.Live {
		t.Fatalf("the publish's 200 = %+v, want holder %s and holder_state live", answer, holder)
	}
}

func TestSendsToAnUnresponsiveRecipientAreCountedOnlyWhenStored(t *testing.T) {
	t.Parallel()
	d, now := stalledSessionsRig(t)
	const target = "ses_counted_recipient"
	register(t, d, target, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	now.advance(90 * time.Second)
	met := metrics.New()
	d.sendsToUnresponsive = met.NewCounter("envoy_sends_unresponsive_total", "Sends accepted and stored for a recipient past the live window")
	counted := func() string {
		t.Helper()
		scrape := httptest.NewRecorder()
		met.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		for line := range strings.SplitSeq(scrape.Body.String(), "\n") {
			if value, ok := strings.CutPrefix(line, "envoy_sends_unresponsive_total "); ok {
				return value
			}
		}
		return "0"
	}
	useDispatchPrincipal(d, rigDispatchPrincipal)
	body := fmt.Sprintf(`{"target_session":%q,"source":"dispatch","source_session":"ses_sender","message":"stored for you","idempotency_key":"counted-1"}`, target)
	send := func(through *listenerDeps) *httptest.ResponseRecorder {
		t.Helper()
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(body))
		sendHandler(through, logging.New("test")).ServeHTTP(recorder, request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal)))
		return recorder
	}

	stored := send(d)
	var answer listenerwire.SendResponse
	if err := json.Unmarshal(stored.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the send answer %s: %v", stored.Body.String(), err)
	}
	if stored.Code != http.StatusOK || answer.RecipientState != session.Unresponsive || answer.Duplicate {
		t.Fatalf("the first send: status %d %s, want 200 stored for an unresponsive recipient", stored.Code, stored.Body.String())
	}
	if got := counted(); got != "1" {
		t.Fatalf("envoy_sends_unresponsive_total = %s after one stored send, want 1", got)
	}

	repeat := send(d)
	if err := json.Unmarshal(repeat.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the repeat's answer %s: %v", repeat.Body.String(), err)
	}
	if repeat.Code != http.StatusOK || !answer.Duplicate {
		t.Fatalf("the repeat: status %d %s, want 200 naming the duplicate the stream dropped", repeat.Code, repeat.Body.String())
	}
	if got := counted(); got != "1" {
		t.Fatalf("envoy_sends_unresponsive_total = %s after a duplicate the stream stored nothing new for, want 1", got)
	}

	closed, err := bus.Connect([]string{testnats.URL(t)}, bus.WithName("closed-sender"))
	if err != nil {
		t.Fatalf("connect the sender that will be stopped: %v", err)
	}
	closed.Close()
	unsent := send(&listenerDeps{client: closed, registry: d.registry, sessions: d.sessions, sendsToUnresponsive: d.sendsToUnresponsive, dispatchPrincipal: d.dispatchPrincipal})
	var refusal listenerwire.APIError
	if err := json.Unmarshal(unsent.Body.Bytes(), &refusal); unsent.Code == http.StatusOK || err != nil || slices.Contains(refusal.Expected, "source") {
		t.Fatalf("the send through a stopped client: status %d %s, want the bus's refusal", unsent.Code, unsent.Body.String())
	}
	if got := counted(); got != "1" {
		t.Fatalf("envoy_sends_unresponsive_total = %s after a send the bus never took, want 1", got)
	}
}

type noInterestRecordFixture struct {
	AfterThisChange map[string]json.RawMessage `json:"after_this_change"`
}

func readNoInterestRecordFixture(t *testing.T) noInterestRecordFixture {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/fixtures/envoy-session-no-interests.json")
	if err != nil {
		t.Fatalf("read the no-interest-record fixture: %v", err)
	}
	var fixture noInterestRecordFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the no-interest-record fixture: %v", err)
	}
	if len(fixture.AfterThisChange) == 0 {
		t.Fatalf("the fixture carries no row to compare: %+v", fixture)
	}
	return fixture
}

func rowSessionID(t *testing.T, row map[string]json.RawMessage) string {
	t.Helper()
	var sessionID string
	if err := json.Unmarshal(row["session_id"], &sessionID); err != nil {
		t.Fatalf("read a row's session_id: %v", err)
	}
	return sessionID
}

func seedNoInterestRecordSession(t *testing.T, sessions *session.SessionRegistry, row map[string]json.RawMessage) string {
	t.Helper()
	var listed session.ListEntry
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("re-encode the fixture row: %v", err)
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatalf("read the fixture row's session entry fields: %v", err)
	}
	if err := sessions.Put(listed.SessionID, listed.SessionEntry); err != nil {
		t.Fatalf("register %s: %v", listed.SessionID, err)
	}
	return listed.SessionID
}

var noInterestRecordClockKeys = map[string]bool{"updated_at": true, "last_seen": true}

func compareNoInterestRecordRow(t *testing.T, what string, got, want map[string]json.RawMessage) {
	t.Helper()
	for key := range got {
		if _, ok := want[key]; !ok {
			t.Errorf("%s: the answer carries %q = %s, which the fixture row does not state", what, key, got[key])
		}
	}
	for key, wantValue := range want {
		gotValue, ok := got[key]
		if !ok {
			t.Errorf("%s: the answer carries no %q; the fixture row states %s", what, key, wantValue)
			continue
		}
		if noInterestRecordClockKeys[key] {
			continue
		}
		if gotCompact, wantCompact := compactNoInterestRecordJSON(t, gotValue), compactNoInterestRecordJSON(t, wantValue); gotCompact != wantCompact {
			t.Errorf("%s: the answer: %q = %s, want %s", what, key, gotCompact, wantCompact)
		}
	}
	var updatedAt, lastSeen int64
	if err := json.Unmarshal(got["updated_at"], &updatedAt); err != nil {
		t.Errorf("%s: updated_at = %s, want an integer: %v", what, got["updated_at"], err)
	}
	if err := json.Unmarshal(got["last_seen"], &lastSeen); err != nil {
		t.Errorf("%s: last_seen = %s, want an integer: %v", what, got["last_seen"], err)
	}
	if updatedAt != lastSeen {
		t.Errorf("%s: updated_at = %d and last_seen = %d, want the one moment the session was registered",
			what, updatedAt, lastSeen)
	}
}

func compactNoInterestRecordJSON(t *testing.T, value json.RawMessage) string {
	t.Helper()
	var buffer bytes.Buffer
	if err := json.Compact(&buffer, value); err != nil {
		t.Fatalf("compact %s: %v", value, err)
	}
	return buffer.String()
}

func TestSessionsListRowForASessionWithNoInterestRecordMatchesTheFixture(t *testing.T) {
	t.Parallel()
	fixture := readNoInterestRecordFixture(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	sessionID := seedNoInterestRecordSession(t, sessions, fixture.AfterThisChange)

	list := httptest.NewRecorder()
	sessionsHandler(&listenerDeps{registry: registry, sessions: sessions}).ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
	if list.Code != http.StatusOK {
		t.Fatalf("GET /v1/sessions: status %d %s, want 200", list.Code, list.Body.String())
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(list.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode the session list: %v; body = %s", err, list.Body.String())
	}
	var row map[string]json.RawMessage
	for _, candidate := range rows {
		if rowSessionID(t, candidate) == sessionID {
			row = candidate
		}
	}
	if row == nil {
		t.Fatalf("the list carries no row for %s; body = %s", sessionID, list.Body.String())
	}
	compareNoInterestRecordRow(t, "GET /v1/sessions", row, fixture.AfterThisChange)
}

func TestSessionEntryRouteForASessionWithNoInterestRecordMatchesTheFixture(t *testing.T) {
	t.Parallel()
	fixture := readNoInterestRecordFixture(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	sessionID := seedNoInterestRecordSession(t, sessions, fixture.AfterThisChange)

	answer := sessionEntryRoute(t, &listenerDeps{registry: registry, sessions: sessions}, sessionID)
	if answer.Code != http.StatusOK {
		t.Fatalf("GET /v1/registry/%s: status %d %s, want 200", sessionID, answer.Code, answer.Body.String())
	}
	var row map[string]json.RawMessage
	if err := json.Unmarshal(answer.Body.Bytes(), &row); err != nil {
		t.Fatalf("GET /v1/registry/%s: decode the answer as a JSON object: %v; body = %s",
			sessionID, err, answer.Body.String())
	}
	compareNoInterestRecordRow(t, "GET /v1/registry/"+sessionID, row, fixture.AfterThisChange)
}

func admissionRefusalRig(t *testing.T, principal string) (*sessionConsumerRig, int) {
	t.Helper()
	rig := newSessionConsumerRig(t)
	withPublishRoute(t, rig.deps)
	useDispatchPrincipal(rig.deps, principal)
	return rig, int(rig.harness.client.Conn.MaxPayload())
}

func requireRefusedBeforeSize(t *testing.T, client *bus.Client, answer *httptest.ResponseRecorder, status int, field string, stored uint64) {
	t.Helper()
	requireFieldRefusal(t, answer, status, field)
	if body := answer.Body.String(); strings.Contains(body, "max payload") || strings.Contains(body, "relay frame") {
		t.Errorf("the refusal of %s names a size: %.500s", field, body)
	}
	if after := inventoryStoredCount(t, client, ">"); after != stored {
		t.Errorf("the refusal of %s stored %d messages, want none", field, after-stored)
	}
}

func TestARefusedRoleMarkIsAnswered403BeforeTheSizeCheck(t *testing.T) {
	t.Parallel()
	const principal = "system:serviceaccount:dispatch:role-mark-refused"
	rig, maxPayload := admissionRefusalRig(t, principal)
	const target = "ses_role_mark_refused"
	message := strings.Repeat("m", maxPayload+1)
	if room := maxPayload - bus.RelayFrameHeaderBytes(contracts.LegacyAgentSubject(target)); len(message) <= room {
		t.Fatalf("UNKNOWN: the message of %d bytes is within the %d its relay frame leaves", len(message), room)
	}
	stored := inventoryStoredCount(t, rig.harness.client, ">")
	answer := inventoryMessageCall(t, rig.mux, "send", map[string]any{"target_session": target, "role": "role-mark-refused", "message": message}, false, principal)
	requireRefusedBeforeSize(t, rig.harness.client, answer, http.StatusForbidden, "role", stored)
}

func TestInvalidMessageFieldsAreRefusedBeforeTheSizeCheck(t *testing.T) {
	t.Parallel()
	const principal = "system:serviceaccount:dispatch:fields-before-size"
	rig, maxPayload := admissionRefusalRig(t, principal)
	const target = "ses_fields_before_size"
	post := map[string]any{"kind": "comment", "id": "11111111-1111-4111-8111-111111111111"}
	type refusal struct {
		name, path, field string
		fields            map[string]any
		dispatch, bound   bool
		status            int
	}
	for _, step := range []struct {
		name string
		rows []refusal
	}{
		{"current source and principal", []refusal{
			{"a send whose source session the token does not prove", "send", "source_session", map[string]any{"target_session": target, "source_session": "ses_someone_else"}, false, true, http.StatusForbidden},
			{"a publish whose source session the token does not prove", "publish", "source_session", map[string]any{"topic": "notifications.team.fields-before-size", "source_session": "ses_someone_else"}, false, true, http.StatusForbidden},
			{"a send under GitHub's source", "send", "source", map[string]any{"target_session": target, "source": "github"}, false, false, http.StatusBadRequest},
			{"a publish under GitHub's source", "publish", "source", map[string]any{"topic": "notifications.team.fields-before-size", "source": "github"}, false, false, http.StatusBadRequest},
		}},
		{"parseKeepFor", []refusal{
			{"a keep_for from a caller that is not Dispatch", "publish", "keep_for", map[string]any{"topic": "notifications.role.fields-before-size", "keep_for": "3h"}, false, false, http.StatusForbidden},
			{"a keep_for on a send with no role mark", "send", "keep_for", map[string]any{"target_session": target, "keep_for": "3h"}, true, false, http.StatusBadRequest},
			{"a keep_for on a topic that is no role's", "publish", "keep_for", map[string]any{"topic": "notifications.team.fields-before-size", "keep_for": "3h"}, true, false, http.StatusBadRequest},
			{"a keep_for of no whole minute", "publish", "keep_for", map[string]any{"topic": "notifications.role.fields-before-size", "keep_for": "90s"}, true, false, http.StatusBadRequest},
		}},
		{"dispatchFieldRefusal", []refusal{
			{"a send under Dispatch's source from a caller that is not Dispatch", "send", "source", map[string]any{"target_session": target, "source": "dispatch"}, false, false, http.StatusForbidden},
			{"a role mark from a caller that is not Dispatch", "send", "role", map[string]any{"target_session": target, "role": "fields-before-size"}, false, false, http.StatusForbidden},
			{"a Dispatch post from a caller that is not Dispatch", "publish", "dispatch_post", map[string]any{"topic": "notifications.role.fields-before-size", "source": "dispatch", "dispatch_post": post}, false, false, http.StatusForbidden},
		}},
		{"refuseDispatchPost", []refusal{
			{"a Dispatch post on a topic that is no role's", "publish", "dispatch_post", map[string]any{"topic": "notifications.team.fields-before-size", "source": "dispatch", "dispatch_post": post}, true, false, http.StatusBadRequest},
			{"a Dispatch post under another source", "publish", "dispatch_post", map[string]any{"topic": "notifications.role.fields-before-size", "dispatch_post": post}, true, false, http.StatusBadRequest},
			{"a Dispatch post naming a source session", "publish", "dispatch_post", map[string]any{"topic": "notifications.role.fields-before-size", "source": "dispatch", "source_session": "ses_fields_sender", "dispatch_post": post}, true, false, http.StatusBadRequest},
			{"a Dispatch post naming no post", "publish", "dispatch_post", map[string]any{"topic": "notifications.role.fields-before-size", "source": "dispatch", "dispatch_post": map[string]any{"kind": "comment", "id": "not-a-uuid"}}, true, false, http.StatusBadRequest},
		}},
	} {
		t.Run(step.name, func(t *testing.T) {
			for _, row := range step.rows {
				t.Run(row.name, func(t *testing.T) {
					var handler http.Handler = rig.mux
					if row.bound {
						handler = http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
							rig.mux.ServeHTTP(w, request.WithContext(withBrokerCaller(request.Context(), ciphertoken.Caller{Session: "ses_fields_bound"})))
						})
					}
					fields := maps.Clone(row.fields)
					fields["message"] = strings.Repeat("m", maxPayload+1)
					stored := inventoryStoredCount(t, rig.harness.client, ">")
					answer := inventoryMessageCall(t, handler, row.path, fields, row.dispatch, principal)
					requireRefusedBeforeSize(t, rig.harness.client, answer, row.status, row.field, stored)
				})
			}
		})
	}
}

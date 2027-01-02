package session_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/session"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	owner      = "58f153a2-71ad-4f31-bb94-3e644defff51"
	inbox      = "notifications.agent." + owner
	kept       = "notifications.team.example.kept"
	blocked    = "notifications.github.example.private.pr.7"
	credential = "fake-listener-credential"
)

type fakeInbound struct {
	online  atomic.Bool
	flushed atomic.Int64
	subject atomic.Pointer[string]
}

func (f *fakeInbound) Connected() bool { return f.online.Load() }

func (f *fakeInbound) Subscribe(subject string) error {
	f.subject.Store(&subject)
	return nil
}

func (f *fakeInbound) Flush(context.Context) error {
	if !f.Connected() {
		return errors.New("inbound disconnected")
	}
	f.flushed.Add(1)
	return nil
}

func configFor(t *testing.T, mux *http.ServeMux) session.Config {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+credential {
			t.Error("the authenticated listener call had no bearer")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	caller, err := listenerclient.NewCaller(t.Context(), listenerclient.Options{BaseURL: server.URL, Bearer: credential})
	if err != nil {
		t.Fatal(err)
	}
	inbound := new(fakeInbound)
	inbound.online.Store(true)
	return session.Config{Caller: caller, HTTP: &listenerclient.Client{URL: server.URL, HTTP: server.Client(), Token: credential},
		Inbound: inbound, StateDir: t.TempDir(), Lookup: func(string) string { return "" }}
}

func open(t *testing.T, config session.Config) *session.Registrar {
	t.Helper()
	r, err := session.New(config)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func request() abi.Registration {
	return abi.Registration{SessionID: owner, ClientInstanceID: "process-one", Dir: "/work/terminal", Title: "Host title",
		Capabilities: []string{"ask"}, Host: "codex", Plugin: "codex-envoy", PluginVersion: "1.2.3",
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-one", ConfirmsGap: true,
			Resume:       &listenerwire.SubscribeResume{StreamID: "stream", Seq: new(uint64(44))},
			ConfirmedGap: &listenerwire.GapKey{StreamID: "older", Sequence: 3}}}
}

func readBody[T any](t *testing.T, r *http.Request) T {
	t.Helper()
	var body T
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Errorf("decode %s: %v", r.URL.Path, err)
	}
	return body
}

func writeBody(t *testing.T, w http.ResponseWriter, status int, body any) {
	t.Helper()
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		t.Errorf("encode listener response: %v", err)
	}
}

func interest(topics ...string) listenerwire.Interest {
	return listenerwire.Interest{SessionID: owner, MachineID: "machine-fixture", Dir: request().Dir,
		Topics: append([]string{inbox}, topics...)}
}

func registered(topics ...string) listenerwire.SubscribeResponse {
	return listenerwire.SubscribeResponse{Interest: interest(topics...), Delivery: &listenerwire.DeliveryAnswer{
		Mode: "consumer", Subject: "notifications.envoy.deliver." + owner, StreamID: "stream", ConsumerStart: 45}}
}

func endHandler(t *testing.T, mux *http.ServeMux, receive func(instance string)) {
	t.Helper()
	mux.HandleFunc("DELETE /v1/sessions/"+owner, func(w http.ResponseWriter, r *http.Request) {
		if receive != nil {
			receive(r.URL.Query().Get("client_instance_id"))
		}
		writeBody(t, w, http.StatusOK, listenerwire.DeleteSessionResponse{Deleted: new(true)})
	})
}

func TestRegistrationHeartbeatAndFencedEnd(t *testing.T) {
	mux := http.NewServeMux()
	config := configFor(t, mux)
	inbound := config.Inbound.(*fakeInbound)
	config.Lookup = func(name string) string {
		if name == "ENVOY_HEARTBEAT_MS" {
			return "50"
		}
		return ""
	}
	config.Title = func(_ context.Context, dir, sessionID string) string {
		if dir != request().Dir || sessionID != owner {
			t.Errorf("resolve title for %s in %s", sessionID, dir)
		}
		return "Resolved title"
	}
	config.Status = func() (string, string, bool) { return "relay", "listener", inbound.Connected() }
	prior := abi.Source{Kind: "sessions", Sessions: []string{"previous-session"}}
	config.Sources = func(context.Context) ([]abi.Source, error) { return []abi.Source{prior}, nil }
	type wireRegistration struct {
		listenerwire.SubscribeRequest
		TranscriptSources abi.Source `json:"transcript_sources"`
	}
	requests := make(chan wireRegistration, 8)
	mux.HandleFunc("POST /v1/interests/subscribe", func(w http.ResponseWriter, r *http.Request) {
		if inbound.flushed.Load() == 0 {
			t.Error("registration went out before the inbound flush")
		}
		if subscribed := inbound.subject.Load(); subscribed == nil || *subscribed != registered().Delivery.Subject {
			t.Error("registration went out before the receiver subscribed to the session's delivery subject")
		}
		body := readBody[wireRegistration](t, r)
		select {
		case requests <- body:
		default:
		}
		writeBody(t, w, http.StatusOK, registered(body.Topics...))
	})
	ended := make(chan string, 1)
	endHandler(t, mux, func(instance string) { ended <- instance })
	r := open(t, config)
	ctx := t.Context()
	input := request()
	first, err := r.Register(ctx, input)
	if err != nil || !reflect.DeepEqual(first, abi.Answer(registered())) {
		t.Fatalf("register = %+v, %v", first, err)
	}
	want := wireRegistration{SubscribeRequest: listenerwire.SubscribeRequest(input), TranscriptSources: prior}
	want.SelfSubscribed, want.Title, want.Topics = true, "Resolved title", []string{}
	for _, name := range []string{"initial request", "unchanged heartbeat"} {
		select {
		case got := <-requests:
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s = %#v, want %#v", name, got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("no %s", name)
		}
	}
	view, err := r.Describe(ctx)
	if err != nil || view.Session != owner || view.MachineID != first.MachineID || view.Title != want.Title || view.Dir != want.Dir || !view.Connected || view.Transport != "relay" || view.Build != "listener" || !slices.Equal(view.Topics, []abi.Topic{{Topic: inbox, Source: "registry"}}) {
		t.Fatalf("describe = %+v, %v", view, err)
	}
	if err := r.End(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-ended; got != input.ClientInstanceID {
		t.Fatalf("end instance = %q", got)
	}
	if got, err := r.Describe(ctx); got.Session != "" || !errors.As(err, new(*agentsocket.Error)) {
		t.Fatalf("describe after end = %+v, %v", got, err)
	}
}

func TestFollowSendsAnImmediateHeartbeatAndKeepsRefusal(t *testing.T) {
	mux := http.NewServeMux()
	config := configFor(t, mux)
	var posted [][]string
	mux.HandleFunc("POST /v1/interests/subscribe", func(w http.ResponseWriter, r *http.Request) {
		body := readBody[listenerwire.SubscribeRequest](t, r)
		posted = append(posted, body.Topics)
		if slices.Contains(body.Topics, blocked) {
			writeBody(t, w, http.StatusForbidden, listenerwire.EdgeRefusal{Refused: []string{blocked}, Reason: "repository_not_in_project"})
			return
		}
		answer := registered(body.Topics...)
		answer.Warnings = []string{"listener warning"}
		writeBody(t, w, http.StatusOK, answer)
	})
	r := open(t, config)
	ctx := t.Context()
	if _, err := r.Register(ctx, request()); err != nil {
		t.Fatal(err)
	}
	result, err := r.Follow(ctx, []string{kept, blocked})
	refusal := abi.TopicRefusal{Topic: blocked, Reason: "repository_not_in_project"}
	if err != nil || !slices.Equal(result.Added, []string{kept}) || !slices.Equal(result.Refused, []abi.TopicRefusal{refusal}) || !slices.Equal(result.Warnings, []string{"listener warning"}) || result.RegistrationError != "" {
		t.Fatalf("follow = %+v, %v", result, err)
	}
	if !reflect.DeepEqual(posted, [][]string{{}, {kept, blocked}, {kept}}) {
		t.Fatalf("registration topics = %v", posted)
	}
	view, err := r.Describe(ctx)
	if err != nil || !slices.Contains(view.Topics, abi.Topic{Topic: kept, Source: "both"}) || !slices.Equal(view.Refused, []abi.TopicRefusal{refusal}) {
		t.Fatalf("describe after refusal = %+v, %v", view, err)
	}
}

func TestOfflineChangesReplayWithoutRemovingInboxAndRole(t *testing.T) {
	mux := http.NewServeMux()
	config := configFor(t, mux)
	inbound := config.Inbound.(*fakeInbound)
	const offline = "not connected to Envoy: this holds from the next connection"
	const pattern = "notifications.team.example.new.>"
	const bare = "notifications.team.example.new"
	const existingRole = "notifications.role.owner"
	var registry = []string{kept, existingRole}
	mux.HandleFunc("POST /v1/interests/subscribe", func(w http.ResponseWriter, r *http.Request) {
		body := readBody[listenerwire.SubscribeRequest](t, r)
		for _, topic := range body.Topics {
			if !slices.Contains(registry, topic) {
				registry = append(registry, topic)
			}
		}
		writeBody(t, w, http.StatusOK, registered(registry...))
	})
	mux.HandleFunc("GET /v1/interests/"+owner, func(w http.ResponseWriter, _ *http.Request) {
		writeBody(t, w, http.StatusOK, listenerwire.InterestRow{Interest: interest(registry...)})
	})
	removed := make(chan listenerwire.UnsubscribeRequest, 2)
	mux.HandleFunc("POST /v1/interests/unsubscribe", func(w http.ResponseWriter, r *http.Request) {
		body := readBody[listenerwire.UnsubscribeRequest](t, r)
		registry = slices.DeleteFunc(registry, func(topic string) bool { return slices.Contains(body.Topics, topic) })
		writeBody(t, w, http.StatusOK, listenerwire.UnsubscribeResponse{Removed: body.Topics})
		removed <- body
	})
	mux.HandleFunc("POST /v1/roles/set", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("offline role reached listener")
		w.WriteHeader(http.StatusBadRequest)
	})
	r := open(t, config)
	ctx := t.Context()
	if _, err := r.Register(ctx, request()); err != nil {
		t.Fatal(err)
	}
	inbound.online.Store(false)
	follow, err := r.Follow(ctx, []string{pattern})
	if err != nil || follow.RegistrationError != offline || !slices.Equal(follow.Added, []string{pattern}) {
		t.Fatalf("offline follow = %+v, %v", follow, err)
	}
	view, err := r.Describe(ctx)
	if err != nil || view.Connected || !slices.Contains(view.Topics, abi.Topic{Topic: pattern, Source: "live"}) {
		t.Fatalf("offline describe = %+v, %v", view, err)
	}
	unfollow, err := r.Unfollow(ctx, []string{kept})
	if err != nil || unfollow.RegistrationError != offline || !slices.Equal(unfollow.Removed, []string{kept}) {
		t.Fatalf("offline unfollow = %+v, %v", unfollow, err)
	}
	_, err = r.Unfollow(ctx, nil)
	assertCode(t, err, "not_connected")
	_, err = r.Role(ctx, "new")
	assertCode(t, err, "not_connected")
	_, err = r.Follow(ctx, []string{"agent.not-my-session.>"})
	assertCode(t, err, "invalid")
	inbound.online.Store(true)
	r.Refresh()
	select {
	case body := <-removed:
		if body.ClientInstanceID != request().ClientInstanceID || !slices.Equal(body.Topics, []string{kept}) {
			t.Fatalf("pending unsubscribe = %+v", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the reconnect sent no pending unsubscribe")
	}
	unfollow, err = r.Unfollow(ctx, nil)
	if err != nil || unfollow.RegistrationError != "" || !slices.Contains(unfollow.Kept, inbox) || !slices.Contains(unfollow.Kept, existingRole) {
		t.Fatalf("online unfollow all = %+v, %v", unfollow, err)
	}
	select {
	case body := <-removed:
		if !slices.Equal(body.Topics, []string{bare, pattern}) {
			t.Fatalf("unsubscribe all also removed protected topics: %+v", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("unsubscribe all sent no request")
	}
}

func TestPendingTopicRemovalDoesNotBlockStartup(t *testing.T) {
	mux := http.NewServeMux()
	config := configFor(t, mux)
	inbound := config.Inbound.(*fakeInbound)
	mux.HandleFunc("POST /v1/interests/subscribe", func(w http.ResponseWriter, _ *http.Request) {
		writeBody(t, w, http.StatusOK, registered(kept))
	})
	var available atomic.Bool
	removed := make(chan listenerwire.UnsubscribeRequest, 1)
	mux.HandleFunc("POST /v1/interests/unsubscribe", func(w http.ResponseWriter, r *http.Request) {
		body := readBody[listenerwire.UnsubscribeRequest](t, r)
		if !available.Load() {
			writeBody(t, w, http.StatusServiceUnavailable, listenerwire.APIError{Error: "the filter update is temporarily unavailable"})
			return
		}
		writeBody(t, w, http.StatusOK, listenerwire.UnsubscribeResponse{Removed: body.Topics})
		removed <- body
	})
	first := open(t, config)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	if _, err := first.Register(ctx, request()); err != nil {
		t.Fatal(err)
	}
	inbound.online.Store(false)
	if result, err := first.Unfollow(ctx, []string{kept}); err != nil || result.RegistrationError == "" {
		t.Fatalf("offline unsubscribe = %+v, %v", result, err)
	}
	stop()
	inbound.online.Store(true)
	second := open(t, config)
	input := request()
	input.ClientInstanceID = "process-two"
	answer, err := second.Register(t.Context(), input)
	if err != nil || answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		t.Fatalf("confirmed registration with a pending removal = %+v, %v", answer, err)
	}
	view, err := second.Describe(t.Context())
	if err != nil || view.RegistrationError == "" {
		t.Fatalf("pending removal did not reach the session view: %+v, %v", view, err)
	}
	available.Store(true)
	second.Refresh()
	select {
	case body := <-removed:
		if body.ClientInstanceID != input.ClientInstanceID || !slices.Equal(body.Topics, []string{kept}) {
			t.Fatalf("restored removal = %+v", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the restored removal did not retry")
	}
}

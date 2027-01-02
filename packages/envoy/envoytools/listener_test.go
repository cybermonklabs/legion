package envoytools_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/envoytools/envoytoolstest"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

func membersBesideTheMessage(t *testing.T, tool, got, want string) {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal([]byte(got), &result); err != nil {
		t.Fatalf("%s: %q is not JSON: %v", tool, got, err)
	}
	if message, _ := result["message"].(string); message == "" {
		t.Errorf("%s: %s has no message", tool, got)
	}
	delete(result, "message")
	rest, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	sameJSON(t, tool, string(rest), want)
}

func TestSendResultsKeepTodaysMembers(t *testing.T) {
	lastSeen := "1793610900000"
	for _, tc := range []struct {
		name, answer, want string
	}{
		{"live", `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected","recipient_state":"live"}`,
			`{"event_id":"e-1","recipient":"` + sessionB + `","recipient_state":"live","confirmed":true,"state":"connected"}`},
		{"unconfirmed", `{"event_id":"e-1","state":"connected"}`,
			`{"event_id":"e-1","recipient":"` + sessionB + `","recipient_state":"live","confirmed":false,"state":"connected"}`},
		{"unresponsive", `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected","recipient_state":"unresponsive","last_seen":1762000000000}`,
			`{"event_id":"e-1","recipient":"` + sessionB + `","recipient_state":"unresponsive","confirmed":true,"state":"connected","last_seen":1762000000000}`},
		{"stopped", `{"event_id":"e-1","recipient":"` + sessionB + `","state":"stopped","last_seen":` + lastSeen + `}`,
			`{"event_id":"e-1","recipient":"` + sessionB + `","recipient_state":"live","confirmed":true,"state":"stopped","last_seen":` + lastSeen + `}`},
		{"stopped, sent before", `{"event_id":"e-1","recipient":"` + sessionB + `","state":"stopped","last_seen":` + lastSeen + `,"duplicate":true,"source":"agent","source_session":"` + sessionA + `"}`,
			`{"event_id":"e-1","recipient":"` + sessionB + `","recipient_state":"live","confirmed":true,"state":"stopped","last_seen":` + lastSeen + `}`},
		{"no receiver", `{"event_id":"e-1","recipient":"` + sessionB + `","state":"no_receiver"}`,
			`{"event_id":"e-1","recipient":"` + sessionB + `","confirmed":true,"state":"no_receiver"}`},
		{"key taken", `{"event_id":"held","topic":"notifications.agent.` + sessionB + `","source":"","payload_summary":"","duplicate":true}`,
			`{"event_id":"held","topic":"notifications.agent.` + sessionB + `","delivered":false,"key_taken":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: tc.answer})
			membersBesideTheMessage(t, "envoy_send", succeed(t, open(t, r), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"}), tc.want)
			sends := r.Requests("/v1/messages/send")
			if len(sends) != 1 {
				t.Fatalf("%d sends, want one", len(sends))
			}
			body := decoded(t, sends[0].Body)
			if body["target_session"] != sessionB || body["source_session"] != sessionA || body["message"] != "hi" {
				t.Errorf("send body %s", sends[0].Body)
			}
		})
	}
}

func TestPublishResultsKeepTodaysMembers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		answer string
		want   string
	}{
		{"recipients", 0, `{"event_id":"e-2","topic":"notifications.team.example","recipients":2,"recipients_connected":1}`,
			`{"event_id":"e-2","topic":"notifications.team.example","recipients":2,"recipients_connected":1}`},
		{"no recipient", 0, `{"event_id":"e-2","topic":"notifications.team.example","recipients":0}`,
			`{"event_id":"e-2","topic":"notifications.team.example","recipients":0}`},
		{"role holder", 0, `{"event_id":"e-2","topic":"notifications.role.reviewer","holder":"ses_holder","holder_state":"live"}`,
			`{"event_id":"e-2","topic":"notifications.role.reviewer","holder":"ses_holder","holder_state":"live"}`},
		{"kept for the role", http.StatusAccepted, `{"event_id":"event-kept","topic":"notifications.role.legion-architect","kept":true,"kept_reason":"unclaimed","kept_until":1794738600000}`,
			`{"event_id":"event-kept","topic":"notifications.role.legion-architect","kept":true,"kept_reason":"unclaimed","kept_until":1794738600000}`},
		{"key taken", 0, `{"event_id":"held","topic":"notifications.team.example","source":"","payload_summary":"","duplicate":true}`,
			`{"event_id":"held","topic":"notifications.team.example","delivered":false,"key_taken":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			r.Listener.Script(http.MethodPost, "/v1/messages/publish", listenerclienttest.Answer{Status: tc.status, Body: tc.answer})
			topic := decoded(t, []byte(tc.answer))["topic"].(string)
			membersBesideTheMessage(t, "envoy_publish", succeed(t, open(t, r), "envoy_publish", map[string]any{"topic": topic, "message": "the worker is stalled"}), tc.want)
		})
	}
}

func TestAKeyTakenWriteSaysTodaysText(t *testing.T) {
	for _, tc := range []struct {
		tool, route, topic string
		args               map[string]any
	}{
		{"envoy_send", "/v1/messages/send", "notifications.agent." + sessionB, map[string]any{"session_id": sessionB, "message": "hi"}},
		{"envoy_publish", "/v1/messages/publish", "notifications.team.example", map[string]any{"topic": "notifications.team.example", "message": "hi"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			r.Listener.Script(http.MethodPost, tc.route, listenerclienttest.Answer{Body: `{"event_id":"held-by-another","topic":"` + tc.topic + `","source":"","payload_summary":"","duplicate":true}`})
			got := decoded(t, []byte(succeed(t, open(t, r), tc.tool, tc.args)))["message"]
			if want := envoytoolstest.KeyTakenText(t, "held-by-another", tc.tool); got != want {
				t.Errorf("%s: a taken key says %q, want today's %q", tc.tool, got, want)
			}
		})
	}
}

func TestAKeyedWriteIsTriedOnceMoreWithItsKey(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Status: http.StatusServiceUnavailable, Body: `{"code":"bus_unanswered","error":"the bus did not answer"}`},
		listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`})
	succeed(t, open(t, r), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
	sends := r.Requests("/v1/messages/send")
	if len(sends) != 2 {
		t.Fatalf("%d attempts, want two", len(sends))
	}
	first, second := decoded(t, sends[0].Body)["idempotency_key"], decoded(t, sends[1].Body)["idempotency_key"]
	if first == nil || first == "" || first != second {
		t.Errorf("keys %v and %v, want one key on both attempts", first, second)
	}

	lost := envoyopstest.New(t).UnderOhMyPi(sessionA)
	lost.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true})
	if text := fail(t, open(t, lost), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"}); !strings.Contains(text, "\nApplied: unknown\n") {
		t.Errorf("a send with no answer: %q, want its outcome unknown", text)
	}
	if n := len(lost.Requests("/v1/messages/send")); n != 2 {
		t.Errorf("a keyed send with no answer was tried %d times, want two", n)
	}
}

type firstSendRefused struct {
	base     *http.Transport
	mu       sync.Mutex
	refusals int
	refuse   bool
	refused  int
	keys     []string
}

func newFirstSendRefused() *firstSendRefused { return newSendsRefused(1) }

func newSendsRefused(refusals int) *firstSendRefused {
	f := &firstSendRefused{refusals: refusals}
	dialer := &net.Dialer{}
	f.base = &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		f.mu.Lock()
		refuse := f.refuse
		if refuse {
			f.refuse = false
			f.refused++
		}
		f.mu.Unlock()
		if refuse {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		return dialer.DialContext(ctx, network, address)
	}}
	return f
}

func (f *firstSendRefused) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/send" || req.Body == nil {
		return f.base.RoundTrip(req)
	}
	data, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return nil, err
	}
	var body struct {
		Key string `json:"idempotency_key"`
	}
	_ = json.Unmarshal(data, &body)
	f.mu.Lock()
	f.keys = append(f.keys, body.Key)
	f.refuse = len(f.keys) <= f.refusals
	f.mu.Unlock()
	clone := req.Clone(req.Context())
	clone.Body = io.NopCloser(bytes.NewReader(data))
	clone.ContentLength = int64(len(data))
	return f.base.RoundTrip(clone)
}

func TestAKeyedSendTriesOnceMoreAfterARefusedConnectionOrA408WithItsKey(t *testing.T) {
	t.Run("a connection refused before any byte", func(t *testing.T) {
		r := envoyopstest.New(t).UnderOhMyPi(sessionA)
		r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`})
		config := r.Config()
		transport := newFirstSendRefused()
		config.Transport = transport
		text, failed := call(t, connect(t, envoytools.Options{Config: config}), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
		transport.mu.Lock()
		refused, keys := transport.refused, slices.Clone(transport.keys)
		transport.mu.Unlock()
		if refused != 1 {
			t.Fatalf("the test's transport refused %d connections of the send (%q), want its first: UNKNOWN", refused, text)
		}
		if failed || len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
			t.Errorf("a send whose first connection was refused: %q (error %t), attempts under keys %q; want a second attempt under the first attempt's key", text, failed, keys)
		}
		sends := r.Requests("/v1/messages/send")
		if len(sends) != 1 || len(keys) == 0 || decoded(t, sends[0].Body)["idempotency_key"] != keys[0] {
			t.Errorf("the listener got %d sends, want one under the key %q", len(sends), keys)
		}
	})
	t.Run("every connection refused", func(t *testing.T) {
		r := envoyopstest.New(t).UnderOhMyPi(sessionA)
		r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`})
		config := r.Config()
		transport := newSendsRefused(3)
		config.Transport = transport
		text, failed := call(t, connect(t, envoytools.Options{Config: config}), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
		transport.mu.Lock()
		refused, keys := transport.refused, slices.Clone(transport.keys)
		transport.mu.Unlock()
		if refused == 0 {
			t.Fatalf("the test's transport refused no connection of the send (%q): UNKNOWN", text)
		}
		if !failed || refused != 2 || len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
			t.Errorf("a send whose every connection was refused: %q (error %t), %d refused attempts under keys %q; want an error after a second attempt under the first attempt's key, and no third", text, failed, refused, keys)
		}
		if sends := r.Requests("/v1/messages/send"); len(sends) != 0 {
			t.Errorf("the listener got %d sends through refused connections, want none", len(sends))
		}
	})
	t.Run("a 408", func(t *testing.T) {
		r := envoyopstest.New(t).UnderOhMyPi(sessionA)
		r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Status: http.StatusRequestTimeout, Body: `{"code":"request_timeout","error":"the request took too long"}`},
			listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`})
		text, failed := call(t, open(t, r), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
		sends := r.Requests("/v1/messages/send")
		if len(sends) == 0 {
			t.Fatalf("no send reached the listener (%q): UNKNOWN", text)
		}
		var keys []any
		for _, send := range sends {
			keys = append(keys, decoded(t, send.Body)["idempotency_key"])
		}
		if failed || len(sends) != 2 || keys[0] == nil || keys[0] == "" || keys[0] != keys[1] {
			t.Errorf("a send answered 408: %q (error %t) with %d attempts under keys %v; want a second attempt under the first attempt's key", text, failed, len(sends), keys)
		}
	})
}

func sessionInfo(id, machine, host, label string) listenerwire.SessionInfo {
	return listenerwire.SessionInfo{SessionID: id, State: "live", MachineID: machine, Host: host, MachineLabel: label, Dir: "/work", Title: id[len(id)-4:], Capabilities: []string{"notify"}}
}

func listing(t *testing.T, sessions ...listenerwire.SessionInfo) listenerclienttest.Answer {
	t.Helper()
	if sessions == nil {
		sessions = []listenerwire.SessionInfo{}
	}
	body, err := json.Marshal(sessions)
	if err != nil {
		t.Fatal(err)
	}
	return listenerclienttest.Answer{Body: string(body)}
}

func TestSessionsSelectAMachineByIDHostOrLabel(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t,
		sessionInfo(sessionA, "pod-3f", "", ""),
		sessionInfo(sessionB, "m-2", "pod-3f", ""),
		sessionInfo(sessionC, "m-3", "h-3", "pod-3f"),
		sessionInfo("019b1d2e-0000-7000-8000-00000000000d", "m-4", "h-4", "other"),
	))
	session := open(t, r)
	var items []map[string]any
	if err := json.Unmarshal([]byte(succeed(t, session, "envoy_sessions", map[string]any{"machine": "pod-3f"})), &items); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, item := range items {
		id, _ := item["session_id"].(string)
		ids = append(ids, id)
		for name := range item {
			if !slices.Contains(todaysSessionMembers, name) {
				t.Errorf("member %s is not one of today's session members", name)
			}
		}
	}
	if want := []string{sessionA, sessionB, sessionC}; !slices.Equal(ids, want) {
		t.Errorf("machine pod-3f gives %v, want %v", ids, want)
	}
	if all := succeed(t, session, "envoy_sessions", nil); strings.Count(all, `"session_id"`) != 4 {
		t.Errorf("no filter gives %s, want all four sessions", all)
	}
}

func sameQuery(t *testing.T, what string, got, want url.Values) {
	t.Helper()
	if !maps.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Errorf("%s asked the listener %q, want %q", what, got.Encode(), want.Encode())
	}
}

func TestSessionsKeepAnUnresponsiveSessionAndAskForTheirSelectors(t *testing.T) {
	live := `{"session_id":"` + sessionB + `","machine_id":"m-2","host":"h-2","machine_label":"lab-2","dir":"/work/src/other","port":4100,"title":"peer",` +
		`"topics":[],"roles":[],"capabilities":["notify"],"self_subscribed":false,"last_seen":1793611500000,"state":"live","plugin":"claude-envoy","plugin_version":"0.9.0","delivery":"consumer"}`
	stalled := `{"session_id":"` + sessionC + `","machine_id":"m-5","host":"h-5","machine_label":"lab-5","dir":"/work/src/legion","port":4317,"title":"stalled lead",` +
		`"topics":["notifications.team.example"],"roles":["reviewer"],"capabilities":["notify"],"self_subscribed":true,"last_seen":1793610900000,"state":"unresponsive","plugin":"pi-envoy","plugin_version":"0.9.1","delivery":"stream"}`
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Body: `[` +
		strings.TrimSuffix(live, "}") + `,"updated_at":1793611400000},` + strings.TrimSuffix(stalled, "}") + `,"updated_at":1793610800000}]`})
	session := open(t, r)
	sameJSON(t, "envoy_sessions by dir and title", succeed(t, session, "envoy_sessions", map[string]any{"dir": "src", "title": "e"}), `[`+live+`,`+stalled+`]`)
	sameJSON(t, "envoy_sessions on h-5", succeed(t, session, "envoy_sessions", map[string]any{"machine": "h-5"}), `[`+stalled+`]`)
	reads := r.Requests("/v1/sessions")
	if len(reads) != 2 {
		t.Fatalf("%d listing reads, want one for each call", len(reads))
	}
	sameQuery(t, "envoy_sessions by dir and title", reads[0].Query, url.Values{"dir": {"src"}, "title": {"e"}, "include": {"unresponsive"}})
	sameQuery(t, "envoy_sessions on h-5", reads[1].Query, url.Values{"include": {"unresponsive"}})
}

func TestDiscoveryAndAPreviewAboveTheCommandsPageLimitGiveEverySession(t *testing.T) {
	count := listenerwire.MaxSessionPageLimit + 1
	var sessions, live []listenerwire.SessionInfo
	var ids []string
	for i := range count {
		id := fmt.Sprintf("019b1d2f-0000-7000-8000-%012d", i)
		s := sessionInfo(id, envoyopstest.Machine, envoyopstest.Machine, "")
		live = append(live, s)
		if i == count-1 {
			s.State = "unresponsive"
		}
		sessions = append(sessions, s)
		ids = append(ids, id)
	}
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	session := open(t, r)

	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessions...))
	var items []struct {
		SessionID string `json:"session_id"`
		State     string `json:"state"`
	}
	if err := json.Unmarshal([]byte(succeed(t, session, "envoy_sessions", map[string]any{"dir": "/work"})), &items); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, item := range items {
		got = append(got, item.SessionID)
	}
	if !slices.Equal(got, ids) {
		t.Errorf("envoy_sessions gave %d of the %d sessions the listener answered", len(got), count)
	}
	if len(items) == count && items[count-1].State != "unresponsive" {
		t.Errorf("envoy_sessions gave the unresponsive session as %q", items[count-1].State)
	}

	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, live...))
	var preview struct {
		Items []struct {
			SessionID string `json:"session_id"`
		} `json:"items"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal([]byte(succeed(t, session, "envoy_broadcast", map[string]any{"dry_run": true})), &preview); err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, item := range preview.Items {
		got = append(got, item.SessionID)
	}
	if !slices.Equal(got, ids) || preview.Total != count {
		t.Errorf("the broadcast preview gave %d sessions of total %d; want all %d the listener answered", len(got), preview.Total, count)
	}

	reads := r.Requests("/v1/sessions")
	if len(reads) != 2 {
		t.Fatalf("%d listing reads, want one for each call", len(reads))
	}
	for i, read := range reads {
		if read.Query.Has("limit") || read.Query.Has("page_token") {
			t.Errorf("listing read %d asked %s, want no limit and no page_token", i+1, read.Query.Encode())
		}
	}
	if sends := r.Requests("/v1/messages/send"); len(sends) != 0 {
		t.Errorf("the preview sent %d messages", len(sends))
	}
}

var todaysSessionMembers = []string{"session_id", "machine_id", "host", "machine_label", "dir", "port", "title", "topics", "roles", "capabilities",
	"self_subscribed", "last_seen", "state", "plugin", "plugin_version", "delivery"}

func TestRoleGetGivesTodaysMembers(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/roles/reviewer", listenerclienttest.Answer{Body: `{"role":"reviewer","holder":"` + sessionB + `","host":"h","last_seen":1762000000000,` +
		`"holder_state":"unresponsive","capabilities":[],"claim_revision":3,"dir":"/work","machine_id":"m","title":"t"}`})
	r.Listener.Script(http.MethodGet, "/v1/roles/missing", listenerclienttest.Answer{Status: http.StatusNotFound, Body: `{"code":"role_not_held","error":"no session holds missing"}`})
	session := open(t, r)
	sameJSON(t, "envoy_role_get", succeed(t, session, "envoy_role_get", map[string]any{"role": "reviewer"}),
		`{"role":"reviewer","holder":"`+sessionB+`","host":"h","last_seen":1762000000000,"state":"live","holder_state":"unresponsive"}`)
	if text := fail(t, session, "envoy_role_get", map[string]any{"role": "missing"}); !strings.Contains(text, "missing") {
		t.Errorf("a role nobody holds: %q", text)
	}
}

func TestRoleGetGivesTodaysStateForTheListenersAnswer(t *testing.T) {
	lastSeen := int64(1762000000000)
	answer, err := json.Marshal(listenerwire.RoleHolder{Role: "reviewer", Holder: sessionB, HolderState: "unresponsive", Host: "h", LastSeen: &lastSeen,
		Capabilities: []string{}, ClaimRevision: 3, Dir: "/work", MachineID: "m", Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(answer), `"state"`) {
		t.Fatalf("the listener's role answer %s has a state member, so the missing state is not checked: UNKNOWN", answer)
	}
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/roles/reviewer", listenerclienttest.Answer{Body: string(answer)})
	r.Listener.Script(http.MethodGet, "/v1/roles/odd", listenerclienttest.Answer{Body: strings.TrimSuffix(string(answer), "}") + `,"state":5}`})
	session := open(t, r)
	sameJSON(t, "envoy_role_get", succeed(t, session, "envoy_role_get", map[string]any{"role": "reviewer"}),
		`{"role":"reviewer","holder":"`+sessionB+`","host":"h","last_seen":1762000000000,"state":"live","holder_state":"unresponsive"}`)
	sameJSON(t, "a role answer with a member that listenerwire.RoleHolder does not have", succeed(t, session, "envoy_role_get", map[string]any{"role": "odd"}),
		`{"role":"reviewer","holder":"`+sessionB+`","host":"h","last_seen":1762000000000,"state":"live","holder_state":"unresponsive"}`)
}

func TestABroadcastSendsToTheListingItReadsAtSendTime(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionB, envoyopstest.Machine, "", ""), sessionInfo(sessionC, envoyopstest.Machine, "", "")))
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-1","state":"connected"}`})
	session := open(t, r)
	preview := decoded(t, []byte(succeed(t, session, "envoy_broadcast", map[string]any{"dry_run": true})))
	if preview["total"] != float64(2) || len(r.Requests("/v1/messages/send")) != 0 {
		t.Fatalf("dry run %v, want the listing of two and no send", preview)
	}
	d := "019b1d2e-0000-7000-8000-00000000000d"
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionC, envoyopstest.Machine, "", ""), sessionInfo(d, envoyopstest.Machine, "", "")))
	invocation := "6b3c1c8e-0d55-4a8e-9c35-0a3f4d1b2e77"
	var result struct {
		InvocationID string `json:"invocation_id"`
		Total        int    `json:"total"`
		Sent         []struct {
			SessionID string `json:"session_id"`
			Key       string `json:"key"`
		} `json:"sent"`
		Failed []json.RawMessage `json:"failed"`
	}
	text := succeed(t, session, "envoy_broadcast", map[string]any{"message": "rebase on main", "invocation_id": invocation})
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatal(err)
	}
	sends := r.Requests("/v1/messages/send")
	if result.InvocationID != invocation || len(result.Sent) != 2 || len(result.Failed) != 0 || len(sends) != 2 {
		t.Fatalf("broadcast %s with %d sends; want two sent, to the listing read at send time", text, len(sends))
	}
	for i, want := range []struct{ recipient, key string }{{sessionC, "5c665a74-b8f2-5a8a-8893-dca6eb64e3ca"}, {d, "63ec816c-1c0a-542f-a346-a29bd6a3ad48"}} {
		body := decoded(t, sends[i].Body)
		if result.Sent[i].SessionID != want.recipient || result.Sent[i].Key != want.key || body["target_session"] != want.recipient || body["idempotency_key"] != want.key {
			t.Errorf("step %d: %+v, body %s; want %s with key %s", i, result.Sent[i], sends[i].Body, want.recipient, want.key)
		}
	}
	lists := r.Requests("/v1/sessions")
	if len(lists) != 2 {
		t.Fatalf("%d listing reads, want one for the dry run and one at send time", len(lists))
	}
	for _, list := range lists {
		if list.Query.Get("machine") != envoyopstest.Machine || list.Query.Get("exclude_ids") != sessionA {
			t.Errorf("a broadcast listing asked %s, want machine %q without this session %s", list.Query.Encode(), envoyopstest.Machine, sessionA)
		}
	}
}

func TestABroadcastAsksTheListenerForItsSelectors(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	session := open(t, r)
	e, f := "019b1d2e-0000-7000-8000-00000000000e", "019b1d2e-0000-7000-8000-00000000000f"
	for _, tc := range []struct {
		name  string
		args  map[string]any
		ids   []string
		query url.Values
	}{
		{"this machine", map[string]any{"dry_run": true}, []string{sessionB},
			url.Values{"machine": {envoyopstest.Machine}, "subagents": {"false"}, "untitled": {"false"}, "exclude_ids": {sessionA}}},
		{"this machine by local (spec v99 lines 1240-1251: --local is the default)", map[string]any{"dry_run": true, "local": true}, []string{sessionB},
			url.Values{"machine": {envoyopstest.Machine}, "subagents": {"false"}, "untitled": {"false"}, "exclude_ids": {sessionA}}},
		{"a named machine", map[string]any{"dry_run": true, "machine": "pod-3f"}, []string{sessionC, e},
			url.Values{"machine": {"pod-3f"}, "subagents": {"false"}, "untitled": {"false"}, "exclude_ids": {sessionA}}},
		{"every machine by dir and title with untitled sessions; subagents stay excluded (spec Design line 1784)", map[string]any{"dry_run": true, "all_machines": true, "dir": "src/legion", "title": "lead", "subagents": true, "untitled": true},
			[]string{f}, url.Values{"dir": {"src/legion"}, "title": {"lead"}, "subagents": {"false"}, "exclude_ids": {sessionA}}},
	} {
		var sessions []listenerwire.SessionInfo
		for _, id := range tc.ids {
			sessions = append(sessions, sessionInfo(id, "m-"+id[len(id)-1:], "", ""))
		}
		r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessions...))
		before := len(r.Requests("/v1/sessions"))
		var preview struct {
			Items []struct {
				SessionID string `json:"session_id"`
			} `json:"items"`
			Total int `json:"total"`
		}
		if err := json.Unmarshal([]byte(succeed(t, session, "envoy_broadcast", tc.args)), &preview); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, item := range preview.Items {
			ids = append(ids, item.SessionID)
		}
		if !slices.Equal(ids, tc.ids) || preview.Total != len(tc.ids) {
			t.Errorf("%s: preview %v of %d, want %v", tc.name, ids, preview.Total, tc.ids)
		}
		reads := r.Requests("/v1/sessions")
		if len(reads) != before+1 {
			t.Fatalf("%s: %d listing reads, want one", tc.name, len(reads)-before)
		}
		sameQuery(t, tc.name, reads[before].Query, tc.query)
	}
	if sends := r.Requests("/v1/messages/send"); len(sends) != 0 {
		t.Fatalf("dry runs sent %d messages", len(sends))
	}

	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionB, "m-2", "", ""), sessionInfo(sessionC, "m-3", "", "")))
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-1","state":"connected"}`})
	before := len(r.Requests("/v1/sessions"))
	succeed(t, session, "envoy_broadcast", map[string]any{"message": "rebase on main", "all_machines": true, "dir": "src/legion", "title": "lead"})
	reads := r.Requests("/v1/sessions")
	if len(reads) != before+1 {
		t.Fatalf("the send made %d listing reads, want one", len(reads)-before)
	}
	sameQuery(t, "the send", reads[before].Query, url.Values{"dir": {"src/legion"}, "title": {"lead"}, "subagents": {"false"}, "untitled": {"false"}, "exclude_ids": {sessionA}})
	var targets []string
	for _, send := range r.Requests("/v1/messages/send") {
		target, _ := decoded(t, send.Body)["target_session"].(string)
		targets = append(targets, target)
	}
	if want := []string{sessionB, sessionC}; !slices.Equal(targets, want) {
		t.Errorf("the send went to %v, want %v", targets, want)
	}
}

func sentKeys(t *testing.T, sends []listenerclienttest.Request) map[string][]string {
	t.Helper()
	keys := map[string][]string{}
	for _, send := range sends {
		body := decoded(t, send.Body)
		target, _ := body["target_session"].(string)
		key, _ := body["idempotency_key"].(string)
		if body["message"] != "rebase on main" {
			t.Errorf("a send to %s carried %s, want the broadcast's message", target, send.Body)
		}
		if !slices.Contains(keys[target], key) {
			keys[target] = append(keys[target], key)
		}
	}
	return keys
}

func TestABroadcastThatLosesAnAnswerNamesEachOutcomeAndKeepsItsKeys(t *testing.T) {
	invocation := "0f8fad5b-d9cb-469f-a165-70867728950e"
	keys := map[string]string{sessionA: "0d5db34e-498b-5c79-90c5-d05ccd69cf5d", sessionB: "54984824-4698-58c1-8211-4f252df87bac"}
	r := envoyopstest.New(t).UnderOhMyPi(sessionC)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionA, envoyopstest.Machine, "", ""), sessionInfo(sessionB, envoyopstest.Machine, "", "")))
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionA + `","state":"connected"}`},
		listenerclienttest.Answer{Drop: true})
	session := open(t, r)
	args := map[string]any{"message": "rebase on main", "invocation_id": invocation}
	text := fail(t, session, "envoy_broadcast", args)
	if !strings.HasPrefix(text, "BROADCAST_INCOMPLETE: ") || !strings.Contains(text, "\nInvocation ID: "+invocation+"\n") {
		t.Errorf("a broadcast with a lost answer: %q, want BROADCAST_INCOMPLETE with its invocation ID", text)
	}
	lines := strings.Split(text, "\n")
	for recipient, outcome := range map[string]string{sessionA: "yes", sessionB: "unknown"} {
		if !slices.ContainsFunc(lines, func(line string) bool {
			return strings.Contains(line, recipient) && strings.Contains(line, keys[recipient]) && slices.Contains(strings.Fields(line), outcome)
		}) {
			t.Errorf("a broadcast with a lost answer: %q has no line with %s, its key %s and applied %s", text, recipient, keys[recipient], outcome)
		}
	}
	first := r.Requests("/v1/messages/send")
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-2","state":"connected"}`})
	succeed(t, session, "envoy_broadcast", args)
	firstKeys, secondKeys := sentKeys(t, first), sentKeys(t, r.Requests("/v1/messages/send")[len(first):])
	if len(firstKeys) != len(keys) || len(secondKeys) != len(keys) {
		t.Fatalf("the two calls sent to %v and %v, want both recipients each time", firstKeys, secondKeys)
	}
	for recipient, key := range keys {
		if !slices.Equal(firstKeys[recipient], []string{key}) || !slices.Equal(secondKeys[recipient], firstKeys[recipient]) {
			t.Errorf("%s got keys %v, then %v on the repeat; want %s both times", recipient, firstKeys[recipient], secondKeys[recipient], key)
		}
	}
}

type blocking struct {
	attempts       atomic.Int32
	start, end     sync.Once
	started, ended chan struct{}
}

func (b *blocking) RoundTrip(req *http.Request) (*http.Response, error) {
	b.attempts.Add(1)
	b.start.Do(func() { close(b.started) })
	<-req.Context().Done()
	b.end.Do(func() { close(b.ended) })
	return nil, req.Context().Err()
}

func TestACancelledCallStopsItsRequest(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Env["ENVOY_TOKEN"] = "token-for-the-cancel-case"
	config := r.Config()
	transport := &blocking{started: make(chan struct{}), ended: make(chan struct{})}
	config.Transport = transport
	server, err := envoytools.NewServer(envoytools.Options{Config: config})
	if err != nil {
		t.Fatal(err)
	}
	handled := make(chan struct{}, 1)
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, req)
			if method == "tools/call" {
				select {
				case handled <- struct{}{}:
				default:
				}
			}
			return result, err
		}
	})
	session := connectServer(t, server)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "envoy_sessions", Arguments: map[string]any{}})
		done <- err
	}()
	select {
	case <-transport.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the call reached no listener request within 5 s: UNKNOWN")
	}
	cancel()
	select {
	case <-transport.ended:
	case <-time.After(2 * time.Second):
		t.Error("the listener request did not end within 2 s of the cancel; only the client's own bound of 5 s on an attempt would end it")
	}
	select {
	case <-handled:
	case <-time.After(15 * time.Second):
		t.Fatal("the cancelled call's handler did not return within 15 s: UNKNOWN")
	}
	if n := transport.attempts.Load(); n != 1 {
		t.Errorf("the cancelled call made %d listener attempts; want the one the cancel stopped, and no attempt after it", n)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Error("the cancelled call returned no error")
		}
	case <-time.After(5 * time.Second):
		t.Error("the cancelled call did not return to the client within 5 s of its handler: UNKNOWN")
	}
	if trades := r.Broker.Sessions(); len(trades) != 0 {
		t.Errorf("the cancel case traded a credential: %v", trades)
	}
}

func TestASendOrPublishAnswerWithoutAnEventIDIsAnInvalidAnswer(t *testing.T) {
	for _, tc := range []struct {
		tool, path, valid string
		args              map[string]any
	}{
		{"envoy_send", "/v1/messages/send", `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`, map[string]any{"session_id": sessionB, "message": "hi"}},
		{"envoy_publish", "/v1/messages/publish", `{"event_id":"e-2","topic":"notifications.team.example","recipients":1}`, map[string]any{"topic": "notifications.team.example", "message": "hi"}},
	} {
		for _, status := range []int{http.StatusOK, http.StatusAccepted} {
			for _, body := range []string{`{}`, `null`} {
				r := envoyopstest.New(t).UnderOhMyPi(sessionA)
				r.Listener.Script(http.MethodPost, tc.path, listenerclienttest.Answer{Status: status, Body: body})
				text, failed := call(t, open(t, r), tc.tool, tc.args)
				if len(r.Requests(tc.path)) == 0 {
					t.Errorf("%s %d %s: no request reached the listener (%q): UNKNOWN", tc.tool, status, body, text)
					continue
				}
				switch {
				case !failed:
					t.Errorf("%s answered %d %s: %q; want an invalid answer, as today's server gives", tc.tool, status, body, text)
				case !strings.HasPrefix(text, "INVALID_ANSWER: ") || !strings.Contains(text+"\n", "\nApplied: answer_lost\n"):
					t.Errorf("%s answered %d %s: %q; want INVALID_ANSWER with its answer lost", tc.tool, status, body, text)
				default:
					key, _ := decoded(t, r.Requests(tc.path)[0].Body)["idempotency_key"].(string)
					if key == "" || problemOf(text).facts["Idempotency key"] != key {
						t.Errorf("%s answered %d %s: %q; want the request's key %q in the problem", tc.tool, status, body, text, key)
					}
				}
			}
		}
		r := envoyopstest.New(t).UnderOhMyPi(sessionA)
		r.Listener.Script(http.MethodPost, tc.path, listenerclienttest.Answer{Body: tc.valid})
		if text, failed := call(t, open(t, r), tc.tool, tc.args); failed {
			t.Errorf("control: %s answered %s: %q; want success", tc.tool, tc.valid, text)
		}
	}
}

var uuidText = regexp.MustCompile(`[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}`)

func TestAnIncompleteBroadcastShowsItsMintedIDAndEachUnsureStepsKey(t *testing.T) {
	for _, tc := range []struct {
		name    string
		unsure  listenerclienttest.Answer
		applied string
	}{
		{"a dropped answer", listenerclienttest.Answer{Drop: true}, "unknown"},
		{"a 2xx answer with no event_id", listenerclienttest.Answer{Body: `{}`}, "answer_lost"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).UnderOhMyPi(sessionC)
			r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionA, envoyopstest.Machine, "", ""), sessionInfo(sessionB, envoyopstest.Machine, "", "")))
			r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionA + `","state":"connected"}`}, tc.unsure, tc.unsure)
			session := open(t, r)
			text := fail(t, session, "envoy_broadcast", map[string]any{"message": "rebase on main"})
			first := r.Requests("/v1/messages/send")
			keys := sentKeys(t, first)
			if len(keys[sessionA]) != 1 || len(keys[sessionB]) != 1 {
				t.Fatalf("the broadcast sent keys %v (%q); want one key for each recipient", keys, text)
			}
			if !strings.Contains(text, keys[sessionB][0]) {
				t.Errorf("%q; want the key %s of the step whose answer is %s", text, keys[sessionB][0], tc.applied)
			}
			for _, line := range strings.Split(text, "\n") {
				if strings.Contains(line, sessionB) && strings.Contains(line, keys[sessionB][0]) && slices.Contains(strings.Fields(line), "yes") {
					t.Errorf("step line %q reports the %s step as applied", line, tc.applied)
				}
			}
			var minted []string
			for _, id := range uuidText.FindAllString(text, -1) {
				if id != keys[sessionA][0] && id != keys[sessionB][0] && !slices.Contains(minted, id) && !strings.Contains(sessionA+sessionB+sessionC, id) {
					minted = append(minted, id)
				}
			}
			if len(minted) != 1 {
				t.Fatalf("%q names %v beside the step keys; want the minted invocation ID alone", text, minted)
			}
			r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-2","state":"connected"}`}, listenerclienttest.Answer{Body: `{"event_id":"e-3","state":"connected"}`})
			succeed(t, session, "envoy_broadcast", map[string]any{"message": "rebase on main", "invocation_id": minted[0]})
			again := sentKeys(t, r.Requests("/v1/messages/send")[len(first):])
			for recipient, key := range keys {
				if !slices.Equal(again[recipient], key) {
					t.Errorf("%s got key %v on the call with invocation_id %s; want the first call's %v", recipient, again[recipient], minted[0], key)
				}
			}
		})
	}
}

func TestSessionAndRoleResultsKeepEveryMemberTheListenerSent(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Body: `[{"session_id":"` + sessionB + `","machine_id":"m-2","host":"","dir":"/work","port":4100,"title":"peer",` +
		`"topics":[],"roles":[],"capabilities":[],"self_subscribed":false,"last_seen":0,"plugin_version":"0.9.1","delivery":""}]`})
	r.Listener.Script(http.MethodGet, "/v1/roles/lead", listenerclienttest.Answer{Body: `{"role":"lead","holder":"` + sessionB + `","host":"","last_seen":1762000000000,"state":"live","holder_state":"live"}`})
	session := open(t, r)
	sameJSON(t, "envoy_sessions", succeed(t, session, "envoy_sessions", map[string]any{}),
		`[{"session_id":"`+sessionB+`","machine_id":"m-2","host":"","dir":"/work","port":4100,"title":"peer","topics":[],"roles":[],"capabilities":[],`+
			`"self_subscribed":false,"last_seen":0,"state":"live","plugin_version":"0.9.1","delivery":""}]`)
	sameJSON(t, "envoy_role_get", succeed(t, session, "envoy_role_get", map[string]any{"role": "lead"}),
		`{"role":"lead","holder":"`+sessionB+`","host":"","last_seen":1762000000000,"state":"live","holder_state":"live"}`)
}

func TestAnArgumentTheToolDoesNotNameIsIgnored(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t))
	text, failed := call(t, open(t, r), "envoy_sessions", map[string]any{"dir": "/work", "colour": "blue"})
	reads := r.Requests("/v1/sessions")
	if failed || len(reads) != 1 {
		t.Fatalf("envoy_sessions with a member it does not name: %q (error %t) after %d reads; want today's result, which strips the member", text, failed, len(reads))
	}
	sameQuery(t, "envoy_sessions with a member it does not name", reads[0].Query, url.Values{"dir": {"/work"}, "include": {"unresponsive"}})
}

func TestACancelledCallNamesTheCancelAndKeepsItsOutcome(t *testing.T) {
	for _, tc := range []struct {
		name, tool, method, path, answer string
		applied                          []string
		args                             map[string]any
	}{
		{"a read", "envoy_sessions", http.MethodGet, "/v1/sessions", `[]`, []string{"", listenerclient.AppliedNo}, map[string]any{}},
		{"a write", "envoy_send", http.MethodPost, "/v1/messages/send", `{"event_id":"e-1","recipient":"` + sessionB + `","state":"connected"}`,
			[]string{listenerclient.AppliedUnknown, listenerclient.AppliedAnswerLost}, map[string]any{"session_id": sessionB, "message": "hi"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arrived := make(chan struct{}, 4)
			var hold atomic.Bool
			hold.Store(true)
			held := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				_, _ = io.Copy(io.Discard, req.Body)
				if req.Method == tc.method && req.URL.Path == tc.path && hold.Load() {
					arrived <- struct{}{}
					<-req.Context().Done()
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.answer)
			}))
			t.Cleanup(held.Close)
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			r.Env["ENVOY_URL"] = held.URL
			config := r.Config()
			config.Transport = sessionPages{}
			server, err := envoytools.NewServer(envoytools.Options{Config: config})
			if err != nil {
				t.Fatal(err)
			}
			results := make(chan string, 4)
			server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
				return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
					result, err := next(ctx, method, req)
					if called, ok := result.(*mcp.CallToolResult); ok && called != nil && method == "tools/call" && len(called.Content) > 0 {
						if text, ok := called.Content[0].(*mcp.TextContent); ok {
							results <- text.Text
						}
					}
					return result, err
				}
			})
			session := connectServer(t, server)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
				done <- err
			}()
			select {
			case <-arrived:
			case <-time.After(5 * time.Second):
				t.Fatal("the call reached no listener request within 5 s: UNKNOWN")
			}
			cancel()
			var text string
			select {
			case text = <-results:
			case <-time.After(5 * time.Second):
				t.Fatal("the cancelled call gave the server no result within 5 s: UNKNOWN")
			}
			<-done
			if !strings.Contains(strings.ToLower(text), "cancel") || strings.HasPrefix(text, "TRANSPORT: ") || !slices.Contains(tc.applied, problemOf(text).facts["Applied"]) {
				t.Errorf("%s cancelled by the client: %q; want the cancel named, with an outcome of %q, as an operation that stopped in flight reports", tc.name, text, tc.applied)
			}
			hold.Store(false)
			if later, failed := call(t, session, tc.tool, tc.args); failed {
				t.Errorf("the call after the cancelled one: %q; want it to work", later)
			}
		})
	}
}

func TestACallCancelledWhileTheBearerCommandRunsLeavesTheNextCallItsBearer(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t))
	path := settingsFile(t, `{"envoy":{"enabled":true,"url":"`+r.Listener.URL()+`","token":"!touch started; sleep 2; printf command-token-7c1d"}}`)
	started := filepath.Join(filepath.Dir(path), "started")
	config := r.Config()
	config.SettingsPath = path
	config.Transport = sessionPages{}
	session := connect(t, envoytools.Options{Config: config})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "envoy_sessions", Arguments: map[string]any{}})
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the bearer command did not start within 5 s: UNKNOWN")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	if text, failed := call(t, session, "envoy_sessions", map[string]any{}); failed {
		t.Errorf("the call after one cancelled while the bearer command ran: %q; want it to get a bearer and work", text)
	}
	reads := r.Requests("/v1/sessions")
	if len(reads) == 0 || !strings.Contains(reads[len(reads)-1].Header.Get("Authorization"), "command-token-7c1d") {
		t.Errorf("the listener got %d reads, the last with Authorization %q; want the bearer command's token", len(reads), func() string {
			if len(reads) == 0 {
				return ""
			}
			return reads[len(reads)-1].Header.Get("Authorization")
		}())
	}
}

func TestABroadcastsUnknownSendIsRecoveredByOneSendWithItsKey(t *testing.T) {
	r := envoyopstest.New(t).UnderOhMyPi(sessionC)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionA, envoyopstest.Machine, "", ""), sessionInfo(sessionB, envoyopstest.Machine, "", "")))
	r.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Receipt: true}, listenerclienttest.Answer{Drop: true}, listenerclienttest.Answer{Drop: true}, listenerclienttest.Answer{Receipt: true})
	session := open(t, r)
	text := fail(t, session, "envoy_broadcast", map[string]any{"message": "rebase on main"})
	key := ""
	for _, line := range strings.Split(text, "\n") {
		if !strings.Contains(line, sessionB) || !slices.Contains(strings.Fields(line), "unknown") {
			continue
		}
		for _, id := range uuidText.FindAllString(line, -1) {
			if !strings.Contains(sessionA+sessionB+sessionC, id) {
				key = id
			}
		}
	}
	if key == "" {
		t.Fatalf("%q has no line that names %s, its unknown outcome and its key", text, sessionB)
	}
	succeed(t, session, "envoy_send", map[string]any{"session_id": sessionB, "message": "rebase on main", "idempotency_key": key})
	var stored []string
	for _, effect := range r.Listener.Effects("/v1/messages/send") {
		if body := decoded(t, effect.Body); body["target_session"] == sessionB {
			stored = append(stored, fmt.Sprint(body["idempotency_key"]))
		}
	}
	if !slices.Equal(stored, []string{key}) {
		t.Errorf("%s holds the stored messages with keys %v; want one, under the broadcast's key %s", sessionB, stored, key)
	}
}

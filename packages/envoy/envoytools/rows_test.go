package envoytools_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/envoytools/envoytoolstest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

func TestWhoamiWithoutASocketGivesTheSessionThatSessionViewSelfGives(t *testing.T) {
	ran := 0
	for _, c := range agentsessiontest.Cases() {
		if _, socket := c.Env[agentsession.SocketVar]; socket {
			continue
		}
		if _, kind := c.Env["ENVOY_AGENT_SOCKET_KIND"]; kind {
			continue
		}
		ran++
		t.Run(c.Name, func(t *testing.T) {
			r := envoyopstest.New(t)
			lookup := c.Lookup()
			config := r.Config()
			config.Lookup = func(name string) (string, bool) {
				if value, ok := lookup(name); ok {
					return value, ok
				}
				return r.Lookup(name)
			}
			config.Ancestry = c.Ancestry()
			text, failed := call(t, connect(t, envoytools.Options{Config: config}), "envoy_whoami", nil)
			if n := len(r.Listener.Requests()); n != 0 {
				t.Errorf("envoy_whoami without a socket made %d listener requests, want none", n)
			}
			p := problemOf(text)
			switch {
			case c.WantUnknownIdentity || c.WantSession == "":
				want := "NO_SESSION"
				if c.WantUnknownIdentity {
					want = "UNKNOWN_IDENTITY"
				}
				if !failed || p.code != want {
					t.Errorf("%s: %q (error %t); want %s", c.Name, text, failed, want)
				}
				for _, part := range c.WantReason {
					if !strings.Contains(text, part) {
						t.Errorf("%s: %q; want the reason, holding %q", c.Name, text, part)
					}
				}
			case failed:
				t.Fatalf("%s: %q; want the session", c.Name, text)
			default:
				if got := decoded(t, []byte(text))["session_id"]; got != c.WantSession {
					t.Errorf("%s: session_id %v, want %s", c.Name, got, c.WantSession)
				}
				r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(c.WantSession, envoyopstest.Machine, envoyopstest.Machine, "")))
			}
			ops, err := envoyops.New(config)
			if err != nil {
				t.Fatal(err)
			}
			self, err := ops.ViewSelf(t.Context())
			if err != nil {
				view := envoyops.Problem(err)
				if !failed || p.code != view.Code || p.detail != view.Detail {
					t.Errorf("%s: %q; want the refusal of envoy session view --self, %s: %s", c.Name, text, view.Code, view.Detail)
				}
				return
			}
			if got := decoded(t, []byte(text))["session_id"]; failed || got != self.Session {
				t.Errorf("%s: %q; want session_id %s, the session of envoy session view --self", c.Name, text, self.Session)
			}
		})
	}
	if ran == 0 {
		t.Fatal("agentsessiontest gave no case without a socket, so nothing ran: UNKNOWN")
	}
}

func receiverOf(t *testing.T, request listenerclienttest.Request) bool {
	t.Helper()
	if len(request.Body) == 0 {
		return false
	}
	var body struct {
		Port         int             `json:"port"`
		Capabilities []string        `json:"capabilities"`
		Delivery     json.RawMessage `json:"delivery"`
	}
	if err := json.Unmarshal(request.Body, &body); err != nil {
		return false
	}
	return body.Port != 0 || len(body.Capabilities) > 0 || len(body.Delivery) > 0
}

func interestOrRoleRoute(request listenerclienttest.Request) bool {
	switch {
	case request.Method == http.MethodPost && (request.Path == "/v1/interests/subscribe" || request.Path == "/v1/interests/unsubscribe" || request.Path == "/v1/roles/set"):
		return true
	case request.Method == http.MethodGet && request.Path == "/v1/interests/"+sessionA:
		return true
	}
	return false
}

func TestWithoutASocketNoToolOpensAReceiverOrCallsAnInterestOrRoleRoute(t *testing.T) {
	if !receiverOf(t, listenerclienttest.Request{Body: []byte(`{"capabilities":["notify"]}`)}) || receiverOf(t, listenerclienttest.Request{Body: []byte(`{"capabilities":[],"port":0}`)}) {
		t.Fatal("control: the receiver check does not tell a receiver's registration from a plain one")
	}
	if !interestOrRoleRoute(listenerclienttest.Request{Method: http.MethodPost, Path: "/v1/interests/subscribe"}) || interestOrRoleRoute(listenerclienttest.Request{Method: http.MethodGet, Path: "/v1/sessions"}) {
		t.Fatal("control: the route check does not tell an interest route from a session read")
	}
	record := `{"session_id":"` + sessionA + `","machine_id":"m","dir":"/work","topics":["notifications.team.example"],"updated_at":1}`
	r := envoyopstest.New(t).UnderOhMyPi(sessionA)
	r.Env["ENVOY_TOKEN"] = "token-for-the-receiver-case"
	scriptListenerWrites(r)
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionB, envoyopstest.Machine, envoyopstest.Machine, "")))
	r.Listener.Script(http.MethodGet, "/v1/roles/lead", listenerclienttest.Answer{Body: `{"role":"lead","holder":"` + sessionB + `","host":"h","last_seen":1762000000000,"state":"live","holder_state":"live"}`})
	r.Listener.Script(http.MethodPost, "/v1/interests/subscribe", listenerclienttest.Answer{Body: record})
	r.Listener.Script(http.MethodGet, "/v1/interests/"+sessionA, listenerclienttest.Answer{Body: record})
	r.Listener.Script(http.MethodPost, "/v1/interests/unsubscribe", listenerclienttest.Answer{Body: `{"removed":["notifications.team.example"]}`})
	r.Listener.Script(http.MethodPost, "/v1/roles/set", listenerclienttest.Answer{Body: record})
	session := open(t, r)
	args := maps.Clone(standaloneArguments)
	args["envoy_unsubscribe"] = map[string]any{"topics": []any{"notifications.team.example"}}
	called := 0
	for _, name := range listed(t, session) {
		if name == "slack_post" {
			continue
		}
		called++
		text, failed := call(t, session, name, args[name])
		refuses := slices.Contains(envoytoolstest.Local, name)
		switch {
		case refuses && (!failed || problemOf(text).code != "NO_SOCKET" || !strings.Contains(text, agentsession.SocketVar)):
			t.Errorf("%s without a socket: %q (error %t); want NO_SOCKET naming %s", name, text, failed, agentsession.SocketVar)
		case !refuses && failed:
			t.Errorf("%s without a socket: %q; want it to work", name, text)
		}
	}
	if called == 0 {
		t.Fatal("the server listed no tool to call: UNKNOWN")
	}
	for _, request := range r.Listener.Requests() {
		if receiverOf(t, request) {
			t.Errorf("%s %s registers a receiver: %s", request.Method, request.Path, request.Body)
		}
		if interestOrRoleRoute(request) {
			t.Errorf("the listener got %s %s; want no interest or role request without a socket (R41)", request.Method, request.Path)
		} else if !allowedListenerRoute(request) {
			t.Errorf("the tool server called %s %s", request.Method, request.Path)
		}
	}
}

func TestABroadcastPreviewReadsTheListingOnceAndWritesNothing(t *testing.T) {
	for _, socket := range []bool{false, true} {
		name := "without a socket"
		if socket {
			name = "with a socket"
		}
		t.Run(name, func(t *testing.T) {
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			if socket {
				r = envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
			}
			r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionB, envoyopstest.Machine, envoyopstest.Machine, "")))
			text := succeed(t, open(t, r), "envoy_broadcast", map[string]any{"dry_run": true})
			preview := decoded(t, []byte(text))
			reads, writes := r.Requests("/v1/sessions"), r.Requests("/v1/messages/send")
			if len(writes) != 0 {
				t.Errorf("the preview sent %d messages", len(writes))
			}
			if len(reads) != 1 || reads[0].Query.Has("limit") {
				t.Errorf("%d reads %v; want one complete read with no limit (R15)", len(reads), reads)
			}
			for _, member := range []string{"query", "items"} {
				if _, ok := preview[member]; !ok {
					t.Errorf("the preview %s has no %s", text, member)
				}
			}
		})
	}
}

func TestEachUndeliveredOutcomeGivesItsOwnResult(t *testing.T) {
	partial := envoyopstest.New(t).UnderOhMyPi(sessionC)
	partial.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionA, envoyopstest.Machine, "", ""), sessionInfo(sessionB, envoyopstest.Machine, "", "")))
	partial.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Body: `{"event_id":"e-1","recipient":"` + sessionA + `","state":"connected"}`},
		listenerclienttest.Answer{Status: http.StatusForbidden, Body: `{"code":"refused","error":"the listener refuses this recipient"}`})
	partialText := fail(t, open(t, partial), "envoy_broadcast", map[string]any{"message": "hi"})
	lines := strings.Split(partialText, "\n")
	for recipient, applied := range map[string]string{sessionA: "yes", sessionB: "no"} {
		if !slices.ContainsFunc(lines, func(line string) bool {
			return strings.Contains(line, recipient) && slices.Contains(strings.Fields(line), applied)
		}) {
			t.Errorf("a broadcast with one refused recipient: %q has no line naming %s with applied %s", partialText, recipient, applied)
		}
	}

	offline := envoyopstest.New(t).WithSocket(t, "", agentsockettest.Answer{Status: http.StatusServiceUnavailable, Body: `{"code":"not_connected","error":"the local program is not connected to Envoy"}`})
	offlineText := fail(t, open(t, offline), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
	if p := problemOf(offlineText); p.code != "not_connected" || p.facts["Applied"] != "no" || len(offline.Requests("/v1/messages/send")) != 0 {
		t.Errorf("a not_connected answer: %q with %d sends; want not_connected, applied no and no send", offlineText, len(offline.Requests("/v1/messages/send")))
	}

	stored := envoyopstest.New(t).UnderOhMyPi(sessionA)
	stored.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Status: http.StatusAccepted, Body: `{"event_id":"e-kept","recipient":"` + sessionB + `","kept":true,"kept_until":1794738600000}`})
	storedText := succeed(t, open(t, stored), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
	if got := decoded(t, []byte(storedText)); got["state"] != "kept" || got["kept_until"] != float64(1794738600000) {
		t.Errorf("a 202 answer: %s; want state kept with kept_until", storedText)
	}

	unknown := envoyopstest.New(t).UnderOhMyPi(sessionA)
	unknown.Listener.Script(http.MethodPost, "/v1/messages/send", listenerclienttest.Answer{Drop: true})
	unknownText := fail(t, open(t, unknown), "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
	sends := unknown.Requests("/v1/messages/send")
	if len(sends) == 0 {
		t.Fatalf("the dropped answer case sent nothing (%q): UNKNOWN", unknownText)
	}
	key, _ := decoded(t, sends[0].Body)["idempotency_key"].(string)
	if p := problemOf(unknownText); p.facts["Applied"] != "unknown" || key == "" || !strings.Contains(unknownText, key) {
		t.Errorf("a dropped answer: %q; want applied unknown with the key %q", unknownText, key)
	}

	texts := []string{partialText, offlineText, storedText, unknownText}
	for i := range texts {
		for j := i + 1; j < len(texts); j++ {
			if texts[i] == texts[j] {
				t.Errorf("outcomes %d and %d give the same result %q", i, j, texts[i])
			}
		}
	}
}

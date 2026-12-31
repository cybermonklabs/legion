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
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/envoytools/envoytoolstest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

func TestAFailedInterestReadKeepsTheWriteAndNamesTheRead(t *testing.T) {
	const reason = "fixture: the interest record could not be read"
	read := "/v1/interests/" + sessionA
	for _, tc := range []struct {
		tool     string
		args     map[string]any
		declined []string
		route    string
		answer   string
	}{
		{"envoy_subscribe", map[string]any{"topics": []any{"notifications.team.extra"}}, []string{"R42"}, "/subscribe", `{"added":["notifications.team.extra"],"already":[],"refused":[],"warnings":["w1"]}`},
		{"envoy_subscribe", map[string]any{"topics": []any{"notifications.team.extra"}}, []string{"P1"}, "/subscribe", `{"added":["notifications.team.extra"],"already":[],"refused":[],"warnings":["w1"]}`},
		{"envoy_subscribe", map[string]any{"topics": []any{"notifications.team.extra"}}, []string{"P1", "R42"}, "/subscribe", `{"added":["notifications.team.extra"],"already":[],"refused":[],"warnings":["w1"]}`},
		{"envoy_role_set", map[string]any{"role": "lead"}, []string{"R42"}, "/role", `{"role":"lead","released":"","warnings":["w1"]}`},
		{"envoy_role_set", map[string]any{"role": "lead"}, []string{"P4"}, "/role", `{"role":"lead","released":"","warnings":["w1"]}`},
		{"envoy_list", nil, []string{"R42"}, "", ""},
		{"envoy_list", nil, []string{"P2"}, "", ""},
	} {
		t.Run(tc.tool+" "+outcomeName(tc.declined), func(t *testing.T) {
			r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, `,"topics":[{"topic":"notifications.team.example","source":"both"}]`))
			if tc.route != "" {
				r.Socket.Script(http.MethodPost, tc.route, agentsockettest.Answer{Body: tc.answer})
			}
			r.Listener.Script(http.MethodGet, read, listenerclienttest.Answer{Status: http.StatusInternalServerError, Body: `{"error":"` + reason + `"}`})
			text, failed := call(t, openWithChoices(t, r, tc.declined), tc.tool, tc.args)
			if len(r.Requests(read)) == 0 {
				t.Fatalf("%s made no interest read (%q), so its failure was not seen: UNKNOWN", tc.tool, text)
			}
			if tc.tool == "envoy_list" {
				if !failed || !strings.Contains(text, reason) || !strings.Contains(text, read) {
					t.Errorf("envoy_list with a failed interest read: %q (error %t); want a tool error that names the read %s and gives its reason", text, failed, read)
				}
				return
			}
			if failed {
				t.Fatalf("%s after its socket write applied, with a failed interest read: %q; want the socket's result", tc.tool, text)
			}
			if writes := r.SocketRequests(tc.route); len(writes) != 1 {
				t.Errorf("%d socket writes to %s, want the one that applied", len(writes), tc.route)
			}
			var result struct {
				SessionID string   `json:"session_id"`
				MachineID string   `json:"machine_id"`
				Topics    []string `json:"topics"`
				Warnings  []string `json:"warnings"`
			}
			if err := json.Unmarshal([]byte(text), &result); err != nil {
				t.Fatal(err)
			}
			if _, ok := decoded(t, []byte(text))["updated_at"]; ok {
				t.Errorf("%s: %s holds updated_at, which the failed read did not give", tc.tool, text)
			}
			if result.SessionID != sessionA || result.MachineID != "pod-3f" || !slices.Contains(result.Topics, "notifications.team.example") {
				t.Errorf("%s: %s; want the members of the socket's GET /session", tc.tool, text)
			}
			if len(result.Warnings) != 2 || result.Warnings[0] != "w1" || !strings.Contains(result.Warnings[1], reason) || !strings.Contains(result.Warnings[1], read) {
				t.Errorf("%s: warnings %q; want the socket's w1 and one line that names the read %s and gives its reason", tc.tool, result.Warnings, read)
			}
		})
	}
}

func TestWhoamiWithoutASocketGivesTheOutcomeOfP9ForEachSessionCase(t *testing.T) {
	ran := 0
	for _, c := range agentsessiontest.Cases() {
		if _, socket := c.Env[agentsession.SocketVar]; socket {
			continue
		}
		if _, kind := c.Env["ENVOY_AGENT_SOCKET_KIND"]; kind {
			continue
		}
		ran++
		for _, declined := range [][]string{nil, {"P9"}} {
			t.Run(c.Name+" "+outcomeName(declined), func(t *testing.T) {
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
				text, failed := call(t, connect(t, envoytools.Options{Config: config, Choices: choicesOf(t, declined...)}), "envoy_whoami", nil)
				if n := len(r.Listener.Requests()); n != 0 {
					t.Errorf("envoy_whoami without a socket made %d listener requests, want none", n)
				}
				p := problemOf(text)
				switch {
				case declined == nil:
					if !failed || p.code != "NO_SOCKET" || !strings.Contains(text, agentsession.SocketVar) {
						t.Errorf("the change of P9: %q (error %t); want NO_SOCKET naming %s", text, failed, agentsession.SocketVar)
					}
				case c.WantUnknownIdentity || c.WantSession == "":
					want := "NO_SESSION"
					if c.WantUnknownIdentity {
						want = "UNKNOWN_IDENTITY"
					}
					if !failed || p.code != want {
						t.Errorf("the alternative of P9 for %s: %q (error %t); want %s", c.Name, text, failed, want)
					}
					for _, part := range c.WantReason {
						if !strings.Contains(text, part) {
							t.Errorf("the alternative of P9 for %s: %q; want the reason, holding %q", c.Name, text, part)
						}
					}
				default:
					if failed {
						t.Fatalf("the alternative of P9 for %s: %q; want the session", c.Name, text)
					}
					if got := decoded(t, []byte(text))["session_id"]; got != c.WantSession {
						t.Errorf("the alternative of P9 for %s: session_id %v, want %s", c.Name, got, c.WantSession)
					}
				}
			})
		}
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

func TestWithoutASocketNoToolOpensAReceiverInEitherOutcomeOfR41(t *testing.T) {
	if !receiverOf(t, listenerclienttest.Request{Body: []byte(`{"capabilities":["notify"]}`)}) || receiverOf(t, listenerclienttest.Request{Body: []byte(`{"capabilities":[],"port":0}`)}) {
		t.Fatal("control: the receiver check does not tell a receiver's registration from a plain one")
	}
	record := `{"session_id":"` + sessionA + `","machine_id":"m","dir":"/work","topics":["notifications.team.example"],"updated_at":1}`
	for _, declined := range [][]string{nil, {"R41"}} {
		t.Run(outcomeName(declined), func(t *testing.T) {
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			r.Env["ENVOY_TOKEN"] = "token-for-the-receiver-case"
			scriptListenerWrites(r)
			r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionB, envoyopstest.Machine, envoyopstest.Machine, "")))
			r.Listener.Script(http.MethodGet, "/v1/roles/lead", listenerclienttest.Answer{Body: `{"role":"lead","holder":"` + sessionB + `","host":"h","last_seen":1762000000000,"state":"live","holder_state":"live"}`})
			r.Listener.Script(http.MethodGet, "/v1/sessions/"+sessionB, listenerclienttest.Answer{Body: `{"session_id":"` + sessionB + `","state":"live"}`})
			r.Listener.Script(http.MethodPost, "/v1/interests/subscribe", listenerclienttest.Answer{Body: record})
			r.Listener.Script(http.MethodGet, "/v1/interests/"+sessionA, listenerclienttest.Answer{Body: record})
			r.Listener.Script(http.MethodPost, "/v1/interests/unsubscribe", listenerclienttest.Answer{Body: `{"removed":["notifications.team.example"]}`})
			r.Listener.Script(http.MethodPost, "/v1/roles/set", listenerclienttest.Answer{Body: record})
			session := openWithChoices(t, r, declined)
			args := maps.Clone(standaloneArguments)
			args["envoy_unsubscribe"] = map[string]any{"topics": []any{"notifications.team.example"}}
			called := 0
			for _, name := range listed(t, session) {
				if name == "slack_post" || strings.HasPrefix(name, "envoy_config") {
					continue
				}
				called++
				text, failed := call(t, session, name, args[name])
				refuses := name == "envoy_inbox" || name == "envoy_whoami" || (declined == nil && slices.Contains(envoytoolstest.Local, name))
				switch {
				case refuses && (!failed || problemOf(text).code != "NO_SOCKET"):
					t.Errorf("%s without a socket: %q (error %t); want NO_SOCKET", name, text, failed)
				case !refuses && failed:
					t.Errorf("%s without a socket: %q; want it to work", name, text)
				}
			}
			if called == 0 {
				t.Fatal("the server listed no tool to call: UNKNOWN")
			}
			routes := map[string]int{}
			for _, request := range r.Listener.Requests() {
				if receiverOf(t, request) {
					t.Errorf("%s %s registers a receiver: %s", request.Method, request.Path, request.Body)
				}
				if interestOrRoleRoute(request) {
					routes[request.Method+" "+request.Path]++
					if got := request.Header.Get("Authorization"); got != "Bearer "+r.Env["ENVOY_TOKEN"] {
						t.Errorf("%s %s carried Authorization %q, want the caller's bearer", request.Method, request.Path, got)
					}
				} else if !allowedListenerRoute(request) && !(request.Method == http.MethodGet && request.Path == "/v1/sessions/"+sessionB) {
					t.Errorf("the tool server called %s %s", request.Method, request.Path)
				}
			}
			if declined == nil {
				if len(routes) != 0 {
					t.Errorf("under the rule of R41 the listener got interest or role requests %v, want none", routes)
				}
				return
			}
			for _, route := range []string{"POST /v1/interests/subscribe", "POST /v1/interests/unsubscribe", "POST /v1/roles/set", "GET /v1/interests/" + sessionA} {
				if routes[route] == 0 {
					t.Errorf("under R41 declined the listener got no %s; got %v", route, routes)
				}
			}
		})
	}
}

func TestABroadcastPreviewReadsOnceUnderR15sYesAndNothingUnderItsNo(t *testing.T) {
	for _, socket := range []bool{false, true} {
		for _, declined := range [][]string{nil, {"R15"}} {
			t.Run(outcomeName(declined), func(t *testing.T) {
				r := envoyopstest.New(t).UnderOhMyPi(sessionA)
				if socket {
					r = envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
				}
				r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t, sessionInfo(sessionB, envoyopstest.Machine, envoyopstest.Machine, "")))
				before := 0
				if r.Socket != nil {
					before = len(r.Socket.Requests())
				}
				text := succeed(t, openWithChoices(t, r, declined), "envoy_broadcast", map[string]any{"dry_run": true})
				preview := decoded(t, []byte(text))
				reads, writes := r.Requests("/v1/sessions"), r.Requests("/v1/messages/send")
				if len(writes) != 0 {
					t.Errorf("the preview sent %d messages", len(writes))
				}
				if _, ok := preview["query"]; !ok {
					t.Errorf("the preview %s has no query", text)
				}
				if declined == nil {
					if len(reads) != 1 || reads[0].Query.Has("limit") {
						t.Errorf("the change of R15: %d reads %v; want one complete read with no limit", len(reads), reads)
					}
					if _, ok := preview["items"]; !ok {
						t.Errorf("the change of R15: %s has no items", text)
					}
					return
				}
				if n := len(r.Listener.Requests()); n != 0 {
					t.Errorf("the alternative of R15 made %d listener requests, want none", n)
				}
				if r.Socket != nil && len(r.Socket.Requests()) != before {
					t.Errorf("the alternative of R15 made %d socket requests, want none", len(r.Socket.Requests())-before)
				}
				if _, ok := preview["items"]; ok {
					t.Errorf("the alternative of R15: %s lists items it did not read", text)
				}
			})
		}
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

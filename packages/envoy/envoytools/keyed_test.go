package envoytools_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

const sendRoute = "/v1/messages/send"

func sendKeys(t *testing.T, requests []listenerclienttest.Request) []string {
	t.Helper()
	var keys []string
	for _, request := range requests {
		key, _ := decoded(t, request.Body)["idempotency_key"].(string)
		keys = append(keys, key)
	}
	return keys
}

func oneKeyTwice(keys []string, want string) bool {
	return len(keys) == 2 && keys[0] != "" && keys[0] == keys[1] && (want == "" || keys[0] == want)
}

var failed500 = listenerclienttest.Answer{Status: http.StatusInternalServerError, Body: `{"code":"internal","error":"the listener failed"}`}

func TestAKeyedSendAnswered500IsSentOnceMoreWithItsKey(t *testing.T) {
	if !oneKeyTwice([]string{"k", "k"}, "") || oneKeyTwice([]string{"k"}, "") || oneKeyTwice([]string{"k", "j"}, "") || oneKeyTwice([]string{"k", "k"}, "j") {
		t.Fatal("control: the key check does not tell two requests under one key from one request, two keys or another key")
	}
	const given = "5b0f4a1e-2c3d-4e5f-8a9b-0c1d2e3f4a5b"
	for _, tc := range []struct {
		name string
		args map[string]any
		key  string
	}{
		{"the key the tool gives", map[string]any{"session_id": sessionB, "message": "hi"}, ""},
		{"the caller's key", map[string]any{"session_id": sessionB, "message": "hi", "idempotency_key": given}, given},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			r.Listener.Script(http.MethodPost, sendRoute, failed500, listenerclienttest.Answer{Receipt: true})
			text, failed := call(t, open(t, r), "envoy_send", tc.args)
			keys := sendKeys(t, r.Requests(sendRoute))
			if len(keys) == 0 {
				t.Fatalf("no send reached the listener (%q): UNKNOWN", text)
			}
			if !oneKeyTwice(keys, tc.key) {
				t.Errorf("a keyed envoy_send answered 500 made %d requests under keys %q; want two under one key %q (part (7), R13)", len(keys), keys, tc.key)
			}
			if failed {
				t.Errorf("the second attempt got the listener's receipt, and the call gave the error %q", text)
			}
		})
	}
}

func TestAKeyedSendOutsideAGrantStoresOneMessageAfterADroppedA500OrA408Answer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first listenerclienttest.Answer
	}{
		{"a dropped answer", listenerclienttest.Answer{Drop: true}},
		{"a 500", failed500},
		{"a 408", listenerclienttest.Answer{Status: http.StatusRequestTimeout, Body: `{"code":"request_timeout","error":"the request took too long"}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := envoyopstest.New(t).UnderOhMyPi(sessionA)
			r.Listener.Script(http.MethodPost, sendRoute, tc.first, listenerclienttest.Answer{Receipt: true})
			session := open(t, r)
			text, failed := call(t, session, "envoy_send", map[string]any{"session_id": sessionB, "message": "hi"})
			keys := sendKeys(t, r.Requests(sendRoute))
			if len(keys) == 0 {
				t.Fatalf("no send reached the listener (%q): UNKNOWN", text)
			}
			if failed || !oneKeyTwice(keys, "") {
				t.Errorf("%q (error %t) after %d requests under keys %q; want two requests under one key and the receipt", text, failed, len(keys), keys)
			}
			stored := sendKeys(t, r.Listener.Effects(sendRoute))
			if len(stored) != 1 || !slices.Contains(keys, stored[0]) {
				t.Errorf("the fake listener stored %d messages under keys %q after %s; want one, under the send's key %q", len(stored), stored, tc.name, keys)
			}
			succeed(t, session, "envoy_send", map[string]any{"session_id": sessionB, "message": "hi", "idempotency_key": "0c5e7a2b-9d41-4f36-a8b2-6e1d3c4f5a70"})
			if n := len(r.Listener.Effects(sendRoute)); n != 2 {
				t.Errorf("control: a send under another key left %d stored messages, want two, so the count does not see a second store", n)
			}
		})
	}
}

func socketCalls(r *envoyopstest.Rig, from int) (reads, writes int, first string) {
	if r.Socket == nil {
		return 0, 0, ""
	}
	for i, request := range r.Socket.Requests()[from:] {
		if i == 0 {
			first = request.Method + " " + request.Path
		}
		switch {
		case request.Method == http.MethodGet && request.Path == "/session":
			reads++
		case request.Method != http.MethodGet:
			writes++
		}
	}
	return reads, writes, first
}

func socketRequestCount(r *envoyopstest.Rig) int {
	if r.Socket == nil {
		return 0
	}
	return len(r.Socket.Requests())
}

func TestAKeyThatIsNotALowerCaseUUIDIsRefusedInTodaysWordsBeforeAnySend(t *testing.T) {
	var today struct {
		Source string `json:"source"`
		Cases  []struct {
			Key  string `json:"key"`
			Rows string `json:"rows"`
			Text string `json:"text"`
		} `json:"cases"`
	}
	readFixture(t, "today/key-refusals.json", &today)
	if today.Source == "" || len(today.Cases) == 0 {
		t.Fatal("testdata/today/key-refusals.json gives no source or no case, so nothing was compared: UNKNOWN")
	}
	const lower = "0c5e7a2b-9d41-4f36-a8b2-6e1d3c4f5a70"
	for _, setup := range []struct {
		name  string
		rig   func() *envoyopstest.Rig
		reads int
	}{
		{"no socket, under Oh My Pi", func() *envoyopstest.Rig { return envoyopstest.New(t).UnderOhMyPi(sessionA) }, 0},
		{"a socket whose session has no grant", func() *envoyopstest.Rig { return envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, "")) }, 1},
		{"a Go harness task turn", func() *envoyopstest.Rig {
			return envoyopstest.New(t).WithSocket(t, "go-harness", socketSession(sessionA, `,"turn_mode":"assigned"`))
		}, 1},
	} {
		for _, c := range today.Cases {
			t.Run(setup.name+"/"+c.Key, func(t *testing.T) {
				r := setup.rig()
				if (r.Socket == nil) != (setup.reads == 0) {
					t.Fatalf("the setup has socket %v; want a socket exactly where a read is counted", r.Socket)
				}
				scriptListenerWrites(r)
				session := open(t, r)
				listenerBefore, socketBefore := len(r.Listener.Requests()), socketRequestCount(r)
				text, failed := call(t, session, "envoy_send", map[string]any{"session_id": sessionB, "message": "hi", "idempotency_key": c.Key})
				if !failed || text != c.Text {
					t.Errorf("a send under %s (%s): %q (error %t); want exactly\n%s", c.Key, c.Rows, text, failed, c.Text)
				}
				if n := len(r.Listener.Requests()) - listenerBefore; n != 0 {
					t.Errorf("the refused key made %d listener requests, want none", n)
				}
				if reads, writes, _ := socketCalls(r, socketBefore); reads != setup.reads || writes != 0 {
					t.Errorf("the refused key made %d socket GET /session and %d socket writes; want %d and 0", reads, writes, setup.reads)
				}
				succeed(t, session, "envoy_send", map[string]any{"session_id": sessionB, "message": "hi", "idempotency_key": lower})
				if keys := sendKeys(t, r.Requests(sendRoute)); !slices.Equal(keys, []string{lower}) {
					t.Errorf("control: a send under the lower-case UUID %s made sends under %q; want one under it, so a send under a refused key would show", lower, keys)
				}
			})
		}
	}
}

func TestAGoHarnessMessageTurnTakesItsGrantKeyAndNamesItWhenItRefusesAnother(t *testing.T) {
	g := agentsockettest.NewGrantCase(t)
	if g.Route != "envoy.send" || len(g.Key) != 32 {
		t.Fatalf("the grant case grants %s with key %q; this test sends under a 32-digit envoy.send grant: UNKNOWN", g.Route, g.Key)
	}
	r := envoyopstest.New(t).WithServer(g.Server, "go-harness")
	scriptListenerWrites(r)
	session := open(t, r)
	if text := fail(t, session, "envoy_send", map[string]any{"session_id": g.Destination, "message": "hi"}); !strings.HasPrefix(text, "turn_over: ") {
		t.Fatalf("the grant case's first session read: %q; want turn_over before its message turn", text)
	}

	listenerBefore, socketBefore := len(r.Listener.Requests()), socketRequestCount(r)
	text, failed := call(t, session, "envoy_send", map[string]any{"session_id": g.Destination, "message": "hi", "idempotency_key": "ABC"})
	lines := strings.Split(text, "\n")
	if !failed || len(lines) != 2 || lines[0] != "envoy_send was not called: 1 problem" || !strings.HasPrefix(lines[1], "- ") {
		t.Fatalf("a send under ABC in a grant turn: %q (error %t); want the one-problem header and one problem line", text, failed)
	}
	for _, part := range []string{"idempotency_key", "lower-case UUID", g.Key} {
		if !strings.Contains(lines[1], part) {
			t.Errorf("problem line %q does not name %s", lines[1], part)
		}
	}
	if n := len(r.Listener.Requests()) - listenerBefore; n != 0 {
		t.Errorf("the refused key made %d listener requests, want none", n)
	}
	if reads, writes, _ := socketCalls(r, socketBefore); reads != 1 || writes != 0 {
		t.Errorf("the refused key made %d socket GET /session and %d socket writes; want 1 and 0", reads, writes)
	}

	listenerBefore, socketBefore = len(r.Listener.Requests()), socketRequestCount(r)
	succeed(t, session, "envoy_send", map[string]any{"session_id": g.Destination, "message": "hi", "idempotency_key": g.Key})
	if _, writes, first := socketCalls(r, socketBefore); first != "GET /session" || writes != 0 {
		t.Errorf("the send under the grant key began with socket request %q and made %d socket writes; want GET /session first and no socket write", first, writes)
	}
	sends := r.Listener.Requests()[listenerBefore:]
	if len(sends) != 1 || sends[0].Method != http.MethodPost || sends[0].Path != sendRoute {
		t.Fatalf("the send under the grant key made the listener requests %v; want one POST %s", sends, sendRoute)
	}
	if key := decoded(t, sends[0].Body)["idempotency_key"]; key != g.Key {
		t.Errorf("the send under the grant key carried idempotency_key %v, want the grant's %s", key, g.Key)
	}
}

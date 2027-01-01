package envoytools_test

import (
	"net/http"
	"testing"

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

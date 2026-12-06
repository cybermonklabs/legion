package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
)

// TestEveryProjectReaderSeesTheTransitionsConfirmations starts with the public
// shape over HTTP. The other transition shapes extend this same real-router case.
func TestEveryProjectReaderSeesTheTransitionsConfirmations(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createSuggestionProject(t, handler, "PRIV")
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	peer := &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
	peer.Start()
	t.Cleanup(peer.Close)
	t.Run("personsCredential", func(t *testing.T) {
		for _, version := range []string{"v1", "v2"} {
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, peer.URL+"/api/"+version+"/projects/PRIV/privacy", nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("X-Dispatch-User", "alice")
			response, err := peer.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != http.StatusOK {
				t.Fatalf("privacy read over HTTP at %s: status=%d body=%s; want 200", version, response.StatusCode, body)
			}
			var answer map[string]json.RawMessage
			if err := json.Unmarshal(body, &answer); err != nil {
				t.Fatal(err)
			}
			for field, want := range map[string]string{"project": `"PRIV"`, "state": `"public"`, "closing_since": "null", "confirmations": "[]", "public_since": "null", "return_confirmations": "[]"} {
				if string(answer[field]) != want {
					t.Errorf("%s %s = %s, want %s", version, field, answer[field], want)
				}
			}
		}
	})
	for _, name := range []string{"closingConfirmations", "returnConfirmations", "earlierTransitionNotShown"} {
		t.Run(name, func(t *testing.T) {
			r := newPrivacyRouteRig(t, func(c *privacyRigConfig) { c.daemon = true })
			since := r.close()
			switch name {
			case "closingConfirmations":
				r.confirmExcept(since)
				person := r.privacy("alice")
				if len(person.Confirmations) != len(r.confirmers)+1 {
					t.Fatalf("person did not see all proofs: %+v", person)
				}
				for _, who := range []string{"daemon", "session-watch"} {
					if got := r.privacy(who); !reflect.DeepEqual(got, person) {
						t.Fatalf("%s saw a different answer: %+v; person %+v", who, got, person)
					}
				}
			case "returnConfirmations":
				r.public()
				returned := r.privacy("alice")
				for _, stopper := range []string{"daemon", "store-fence"} {
					r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/return-confirmations/"+stopper, stopper, map[string]any{"public_since": returned.PublicSince}, 200, "")
				}
				person := r.privacy("alice")
				if len(person.ReturnConfirmations) != 2 {
					t.Fatalf("person did not see both return proofs: %+v", person)
				}
				for _, who := range []string{"daemon", "session-watch"} {
					if got := r.privacy(who); !reflect.DeepEqual(got, person) {
						t.Fatalf("%s saw a different return: %+v; person %+v", who, got, person)
					}
				}
			case "earlierTransitionNotShown":
				r.confirm("session-watch", since)
				r.public()
				returned := r.privacy("alice")
				r.expect("PUT", "/api/v2/projects/"+r.key+"/privacy/return-confirmations/store-fence", "store-fence", map[string]any{"public_since": returned.PublicSince}, 200, "")
				r.close()
				answer := r.privacy("alice")
				if len(answer.Confirmations) != 0 || len(answer.ReturnConfirmations) != 0 || answer.PublicSince != nil {
					t.Fatalf("old transition leaked into current answer: %+v", answer)
				}
			}
		})
	}
}

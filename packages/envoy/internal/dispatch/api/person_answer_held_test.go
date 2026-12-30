package api

import (
	"encoding/json"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"
)

func TestThePersonAnswerCarriesHeld(t *testing.T) {
	t.Parallel()
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is unset")
	}
	const (
		ada        = "ada@example.com"
		bob        = "bob@example.com"
		unreadable = "carol@example.com"
	)
	adaRead := time.Date(2025, time.January, 2, 3, 4, 5, 0, time.UTC)
	bobRead := adaRead.Add(time.Minute)
	issuer := newS1ServiceIssuer(t)
	handler, database, _ := newTestServer(t, testServerOptions{
		oidc:           issuer.verifier(t),
		accessAccounts: []core.ServiceSubject{{Subject: s1ServiceTokenSubject}},
		standing: standingAnswers{
			ada: {Held: true, AsOf: adaRead},
			bob: {AsOf: bobRead},
		},
	})
	for _, person := range []string{ada, bob, unreadable} {
		seedS1Member(t, database, person, "full")
	}
	account := issuer.mint(t, s1ServiceTokenSubject)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, row := range []struct {
			person string
			held   string
			asOf   string
		}{
			{ada, "true", `"2025-01-02T03:04:05Z"`},
			{bob, "false", `"2025-01-02T03:05:05Z"`},
			{unreadable, "", ""},
		} {
			t.Run(version+"/"+row.person, func(t *testing.T) {
				response := agentRequest(t, handler, http.MethodGet, version+"/access/person?person="+row.person, nil, account)
				if response.Code != http.StatusOK {
					t.Fatalf("person answer: got %d %s, want 200", response.Code, response.Body.String())
				}
				answer := decodeBody[map[string]json.RawMessage](t, response)
				for key, want := range map[string]string{
					"person": strconv.Quote(row.person), "member_kind": `"full"`,
					"held": row.held, "as_of": row.asOf, "not_held_until": "",
				} {
					if got := string(answer[key]); got != want {
						t.Errorf("%s's %s = %q, want %q (empty means absent)", row.person, key, got, want)
					}
				}
			})
		}
	}
}

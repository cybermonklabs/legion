package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
)

const outageMoveSession = "019a0000-1234-7000-8000-0000000000ab"

// A legacy move that the listener would admit with a fresh private-project list is answered 503
// private_projects_unknown with Retry-After: 1 while that list is stale, the same as the source
// registering again, and is not refused 403 as a principal change without continuity. A move whose
// topics stay inside the projects its token names needs no list and is admitted in both states.
// A move whose prior key is not the recorded one is refused 403 in both states, and is not taken
// for an outage. Each refused row leaves the known-session record naming the source.
func TestALegacyMoveDuringAPrivateListOutageAnswersRetryable(t *testing.T) {
	t.Parallel()
	const legacy = "system:serviceaccount:example-legacy:runner"
	for _, row := range []struct {
		name     string
		stale    bool
		move     bool
		projects []string
		admitted bool
		wrongKey bool
	}{
		{"move inside its token's projects, list read", false, true, []string{"INFRA"}, true, false},
		{"move inside its token's projects, list stale", true, true, []string{"INFRA"}, true, false},
		{"move asking an unnamed public project, list read", false, true, []string{"INFRA", "PUB"}, true, false},
		{"move asking an unnamed public project, list stale", true, true, []string{"INFRA", "PUB"}, false, false},
		{"source again inside the move's projects, list stale", true, false, []string{"INFRA"}, false, false},
		{"source again asking an unnamed public project, list stale", true, false, []string{"INFRA", "PUB"}, false, false},
		{"move with a wrong prior key asking an unnamed public project, list read", false, true, []string{"INFRA", "PUB"}, false, true},
		{"move with a wrong prior key asking an unnamed public project, list stale", true, true, []string{"INFRA", "PUB"}, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, blind, _ := newPrivateOutageRig(t)
			c := &accessCase{private: rig, rig: rig.edgeRig}
			c.rig.broker.Says("source-token", serviceAnswer(outageMoveSession, legacy, c.rig.caller.JKT()))
			requireStatus(t, c.rig.subscribe(t, "source-token", outageMoveSession, c.topics(row.projects...)...), http.StatusOK, "the source registration")
			before, found, err := c.rig.deps.known.Read(t.Context(), outageMoveSession)
			if err != nil || !found || before.Principal != "service:"+legacy || !before.PrincipalRecorded {
				t.Fatalf("precondition: record %+v found %t err %v", before, found, err)
			}

			mover := ciphertokentest.NewCaller(t)
			claims := sessionAnswer(outageMoveSession, "eve@example.com", mover.JKT())
			claims.Projects = []string{"INFRA"}
			claims.PersonPod, claims.SandboxUID = true, "019a0000-1234-7000-8000-00000000000b"
			priorKey := c.rig.caller.JKT()
			if row.wrongKey {
				priorKey = ciphertokentest.NewCaller(t).JKT()
			}
			prior, err := json.Marshal(map[string]any{"prior_registration": map[string]string{
				"principal": "service:" + legacy, "key_thumbprint": priorKey,
			}})
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(prior, &claims); err != nil {
				t.Fatal(err)
			}
			c.rig.broker.Says("move-token", claims)
			if row.stale {
				blind()
			}

			var answer *httptest.ResponseRecorder
			if row.move {
				answer = httptest.NewRecorder()
				c.rig.handler.ServeHTTP(answer, brokerTokenRequest(t, mover, http.MethodPost, "/v1/interests/subscribe", "move-token",
					consumerRegistration(outageMoveSession, "epoch-1", c.topics(row.projects...)...)))
			} else {
				answer = c.rig.subscribe(t, "source-token", outageMoveSession, c.topics(row.projects...)...)
			}
			t.Logf("answer: %d Retry-After %q %s", answer.Code, answer.Header().Get("Retry-After"), strings.TrimSpace(answer.Body.String()))

			after, found, err := c.rig.deps.known.Read(t.Context(), outageMoveSession)
			if err != nil || !found {
				t.Fatalf("read the known-session record: found %t, %v", found, err)
			}
			if row.admitted {
				requireStatus(t, answer, http.StatusOK, row.name)
				if after.Principal != "person:eve@example.com" || !after.PrincipalRecorded || after.PendingMove != nil {
					t.Fatalf("an admitted move left the record %+v, want it to name person:eve@example.com with no pending move", after)
				}
				return
			}
			if row.wrongKey {
				requireStatus(t, answer, http.StatusForbidden, row.name)
				if !strings.Contains(answer.Body.String(), "the move does not match") {
					t.Fatalf("%s: want the move mismatch refusal, got %s", row.name, strings.TrimSpace(answer.Body.String()))
				}
			} else {
				requirePrivateListOutage(t, answer, row.name)
			}
			if after.Principal != before.Principal || !after.PrincipalRecorded || after.PendingMove != nil || after.KeyThumbprint != before.KeyThumbprint {
				t.Fatalf("a refused registration changed the record: %+v, want principal %q key %q with no pending move", after, before.Principal, before.KeyThumbprint)
			}
		})
	}
}

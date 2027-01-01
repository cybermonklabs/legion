package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const moveSession = "019a0000-1234-7000-8000-0000000000aa"

// A move that asks for a refused private topic is judged with its moves: a wrong prior key is refused
// 403 as a move mismatch, an exact move gets the topic refusal and leaves the known-session record
// as it was, and a destination that reuses the prior key is refused 403 before anything changes.
func TestAMoveThatAsksARefusedTopicIsJudgedAsAMove(t *testing.T) {
	t.Parallel()
	both := []string{"INFRA", "PRIV"}
	for _, row := range []struct {
		name     string
		wrongKey bool
		sameKey  bool
	}{{"wrong prior key", true, false}, {"exact move", false, false}, {"destination reuses the prior key", false, true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := &accessCase{}
			c.private = newPrivateRig(t)
			c.rig = c.private.edgeRig
			c.rig.deps.known = openKnownSessionsOn(t, c.rig.harness.client.Conn, time.Now)
			const legacy = "system:serviceaccount:example-legacy:runner"
			source := serviceAnswer(moveSession, legacy, c.rig.caller.JKT())
			c.rig.broker.Says("source-token", source)
			requireStatus(t, c.rig.subscribe(t, "source-token", moveSession, c.topics(both...)...), http.StatusOK, "the source registration")
			c.private.makePrivate(t, "PRIV")
			held := func() (projects, topics, admitted []string) {
				t.Helper()
				entry, found, err := c.rig.deps.sessions.StoredByWriter(testwait.Context(t), moveSession)
				if err != nil || !found {
					t.Fatalf("read the session's entry: found %t, %v", found, err)
				}
				interest, _, err := c.rig.deps.registry.FromLeader(testwait.Context(t), moveSession)
				if err != nil {
					t.Fatalf("read the session's interests: %v", err)
				}
				admitted, _ = c.rig.relays.delivery.admissions.of(moveSession)
				return entry.Projects, interest.Topics, admitted
			}
			projects, topics, admitted := held()
			if privTopic := contracts.DispatchRecordTopicPrefix + "PRIV.>"; !slices.Contains(topics, privTopic) {
				t.Fatalf("precondition: topics %v lack %s", topics, privTopic)
			}
			before, found, err := c.rig.deps.known.Read(t.Context(), moveSession)
			if err != nil || !found || before.Principal != "service:"+legacy {
				t.Fatalf("precondition: record %+v found %t err %v", before, found, err)
			}

			mover := ciphertokentest.NewCaller(t)
			if row.sameKey {
				mover = c.rig.caller
			}
			claims := sessionAnswer(moveSession, "eve@example.com", mover.JKT())
			claims.Projects = []string{"INFRA"}
			claims.PersonPod, claims.SandboxUID = true, "019a0000-1234-7000-8000-00000000000a"
			priorKey := c.rig.caller.JKT()
			if row.wrongKey {
				priorKey = "wrong-prior-key"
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
			asked := append(c.topics("INFRA"), contracts.DispatchRecordTopicPrefix+"PRIV.PRIV-9.plan.recorded")
			recorder := httptest.NewRecorder()
			c.rig.handler.ServeHTTP(recorder, brokerTokenRequest(t, mover, http.MethodPost, "/v1/interests/subscribe", "move-token",
				consumerRegistration(moveSession, "epoch-1", asked...)))
			t.Logf("answer: %d %s", recorder.Code, strings.TrimSpace(recorder.Body.String()))
			requireStatus(t, recorder, http.StatusForbidden, "the move with a refused topic")

			after, found, err := c.rig.deps.known.Read(t.Context(), moveSession)
			if err != nil || !found || after.Principal != before.Principal || !after.PrincipalRecorded || after.PendingMove != nil {
				t.Fatalf("the known-session record changed: %+v (found %t, err %v)", after, found, err)
			}
			afterProjects, afterTopics, afterAdmitted := held()
			t.Logf("projects %v -> %v; topics %v -> %v; admitted %v -> %v", projects, afterProjects, topics, afterTopics, admitted, afterAdmitted)
			if row.wrongKey || row.sameKey {
				if want := map[bool]string{true: "the move does not match", false: "requires the attested destination Sandbox"}[row.wrongKey]; !strings.Contains(recorder.Body.String(), want) {
					t.Fatalf("want the move mismatch refusal, got %s", recorder.Body.String())
				}
				if !slices.Equal(afterProjects, projects) || !slices.Equal(afterTopics, topics) || !slices.Equal(afterAdmitted, admitted) {
					t.Fatalf("a refused move changed the session")
				}
				return
			}
			if slices.Contains(afterTopics, contracts.DispatchRecordTopicPrefix+"PRIV.>") {
				t.Fatalf("an admissible move with a refused topic left the private topic stored: %v", afterTopics)
			}
		})
	}
}

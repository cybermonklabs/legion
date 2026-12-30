//go:build testhooks

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARegistrationThatTheSessionsKeyDoesNotProveChangesNothing: another person holds a token of the
// same session, for INFRA alone, and registers with it, once with the session's own topics and once
// with one that is refused. Both are answered 403, and the session keeps its projects, its topics
// and, at an edge, its admission: PRIV's record still arrives. Where the read of the session's record
// fails, a refused registration is answered 503. Where the listener has no known-session store open,
// it is answered 403, and the session's own registration without the refused topic is stored.
// Nothing of the session changes in either.
func TestARegistrationThatTheSessionsKeyDoesNotProveChangesNothing(t *testing.T) {
	t.Parallel()
	both := []string{"INFRA", "PRIV"}
	for _, listener := range []struct {
		name  string
		edge  bool
		broad bool
	}{{"ordinary, every project", false, true}, {"ordinary, each by name", false, false}, {"edge", true, false}} {
		for _, row := range []struct {
			name    string
			refused bool
			closed  bool
			failing bool
			want    int
		}{
			{"its own topics", false, false, false, http.StatusForbidden},
			{"a refused topic", true, false, false, http.StatusForbidden},
			{"a refused topic, no store open", true, true, false, http.StatusForbidden},
			{"a refused topic, the read fails", true, false, true, http.StatusServiceUnavailable},
		} {
			t.Run(listener.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				c := &accessCase{broad: listener.broad}
				if listener.edge {
					c.rig = newEdgeRigServing(t, both)
				} else {
					c.private = newPrivateRig(t)
					c.rig = c.private.edgeRig
					c.private.makePrivate(t, "INFRA")
					c.private.makePrivate(t, "PRIV")
				}
				reads := &knownLeaderReads{}
				c.rig.deps.known = openKnownSessionsOn(t, c.rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(reads.wrap))
				reads.open(t, c.rig.url)
				c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
				c.register(t, http.StatusOK, c.token(both...), c.topics(both...)...)
				c.requireNone(t)
				held := func() (projects, topics, admitted []string) {
					t.Helper()
					entry, found, err := c.rig.deps.sessions.StoredByWriter(testwait.Context(t), accessSession)
					if err != nil || !found {
						t.Fatalf("read the session's entry: found %t, %v", found, err)
					}
					row, _, err := c.rig.deps.registry.FromLeader(testwait.Context(t), accessSession)
					if err != nil {
						t.Fatalf("read the session's interests: %v", err)
					}
					admitted, _ = c.rig.relays.delivery.admissions.of(accessSession)
					return entry.Projects, row.Topics, admitted
				}
				projects, topics, admitted := held()
				if !slices.Equal(projects, both) {
					t.Fatalf("precondition: the session's entry names %v, want %v", projects, both)
				}

				stranger := ciphertokentest.NewCaller(t)
				answer := sessionAnswer(accessSession, "eve@example.com", stranger.JKT())
				answer.Projects = []string{"INFRA"}
				c.rig.broker.Says("access-token-of-eve", answer)
				asked := c.topics("INFRA")
				if row.refused {
					asked = append(asked, contracts.DispatchRecordTopicPrefix+"PRIV.PRIV-9.plan.recorded")
				}
				if row.closed {
					if err := c.rig.harness.client.JS().DeleteStream("KV_" + bus.KnownSessionBucket); err != nil {
						t.Fatalf("take the known sessions away: %v", err)
					}
				}
				if row.failing {
					reads.arm(accessSession, func(context.Context, int) error {
						return errors.New("the leader of the known sessions does not answer")
					}, nil)
				}
				recorder := httptest.NewRecorder()
				c.rig.handler.ServeHTTP(recorder, brokerTokenRequest(t, stranger, http.MethodPost, "/v1/interests/subscribe", "access-token-of-eve", consumerRegistration(accessSession, "epoch-1", asked...)))
				requireStatus(t, recorder, row.want, "the other person's registration of the session")

				afterProjects, afterTopics, afterAdmitted := held()
				if !slices.Equal(afterProjects, projects) || !slices.Equal(afterTopics, topics) || !slices.Equal(afterAdmitted, admitted) {
					t.Fatalf("after it the session has the projects %v, the topics %v and the admission %v; want %v, %v and %v as before", afterProjects, afterTopics, afterAdmitted, projects, topics, admitted)
				}
				record := c.record(t, "PRIV", true)
				requireFrames(t, c.standIn.receive(t, 1), record)
				c.requireNone(t)
				if row.closed {
					c.register(t, http.StatusOK, c.token("INFRA"), c.topics("INFRA")...)
					if projects, _, _ := held(); !slices.Equal(projects, []string{"INFRA"}) {
						t.Fatalf("the session's own registration left the projects %v, want its token's", projects)
					}
				}
			})
		}
	}
}

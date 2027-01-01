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

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestARegistrationThatTheSessionsKeyDoesNotProveChangesNothing: another person holds a token of the
// same session, for INFRA alone, and registers with it, once with the session's own topics and once
// with one that is refused. Both are answered 403, and the session keeps its projects, its topics
// and, at an edge, its admission: PRIV's record still arrives. Where the read of the session's record
// fails, a refused registration is answered 503. Where the listener has no known-session store open,
// it is answered 503 with Retry-After: 1, and the session's own registration with the refused topic is
// answered 403. Nothing of the session changes in any of them. The session's own registration without
// that topic is stored at an edge, and is answered 503 where it would lose a private project.
// Each refusal is counted once, by its cause. Control: answer it with no cause, and it is counted as other.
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
			cause   refusal.Cause
		}{
			{"its own topics", false, false, false, http.StatusForbidden, refusal.RegistrationNotProven},
			{"a refused topic", true, false, false, http.StatusForbidden, refusal.RegistrationNotProven},
			{"a refused topic, no store open", true, true, false, http.StatusServiceUnavailable, refusal.KnownRecordUnreadable},
			{"a refused topic, the read fails", true, false, true, http.StatusServiceUnavailable, refusal.KnownRecordUnreadable},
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
				counted := countsRefusals(c.rig.deps)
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
				counted(t, row.cause, 1)
				if retry := recorder.Header().Get("Retry-After"); (row.want == http.StatusServiceUnavailable) != (retry == "1") {
					t.Errorf("the answer %d has Retry-After %q, want 1 with a 503 alone", recorder.Code, retry)
				}
				unchanged := func(by string) {
					t.Helper()
					afterProjects, afterTopics, afterAdmitted := held()
					if !slices.Equal(afterProjects, projects) || !slices.Equal(afterTopics, topics) || !slices.Equal(afterAdmitted, admitted) {
						t.Fatalf("after %s registration the session has the projects %v, the topics %v and the admission %v; want %v, %v and %v as before", by, afterProjects, afterTopics, afterAdmitted, projects, topics, admitted)
					}
				}
				unchanged("the other person's")
				if row.closed {
					c.register(t, http.StatusForbidden, c.token("INFRA"), asked...)
					unchanged("the session's own refused")
				}
				record := c.record(t, "PRIV", true)
				requireFrames(t, c.standIn.receive(t, 1), record)
				c.requireNone(t)
				if row.closed {
					want, left := http.StatusServiceUnavailable, both
					if listener.edge {
						want, left = http.StatusOK, []string{"INFRA"}
					}
					c.register(t, want, c.token("INFRA"), c.topics("INFRA")...)
					if projects, _, _ := held(); !slices.Equal(projects, left) {
						t.Fatalf("the session's own registration left the projects %v, want %v", projects, left)
					}
				}
			})
		}
	}
}

// TestARefusedRegistrationLeavesANewerOnesAccess: a registration that lost PRIV and is refused begins
// to narrow the session's access when one whose token names PRIV is stored. The refused one leaves
// that access whole, and the session's topics with it. It fails where a registration narrows a second
// time once it is refused, since that second time reads the newer entry, and where the refused one
// removes the topics its own token may not follow.
func TestARefusedRegistrationLeavesANewerOnesAccess(t *testing.T) {
	t.Parallel()
	both := []string{"INFRA", "PRIV"}
	private := newPrivateRigWith(t, privateRigOptions{})
	private.makePrivate(t, "PRIV")
	c := &accessCase{rig: private.edgeRig, private: private}
	c.register(t, http.StatusOK, c.token(both...), c.topics(both...)...)

	relaying := c.rig.deps.sessions
	stored := 0
	entries := &bucketWriteProbe{beforeUpdate: func(key string) {
		if key != accessSession || stored > 0 {
			return
		}
		stored++
		entry, err := relaying.Get(accessSession)
		if err != nil {
			t.Errorf("read the session's entry: %v", err)
		}
		entry.AdmissionToken = "newer"
		if err := relaying.Put(accessSession, entry); err != nil {
			t.Errorf("store the newer registration: %v", err)
		}
	}}
	sessions, err := session.OpenSessionRegistry(t.Context(), c.rig.harness.client.Conn, session.WithSessionReplicas(1), session.WithSessionBucketWrap(entries.wrap))
	if err != nil {
		t.Fatalf("open the refusing listener's session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	testwait.Eventually(t, "the refusing listener's cache to hold the session", func() bool {
		_, err := sessions.Get(accessSession)
		return err == nil
	})

	follows := func() (topics, filter []string) {
		t.Helper()
		interest, _, err := c.rig.deps.registry.FromLeader(testwait.Context(t), accessSession)
		if err != nil {
			t.Fatalf("read the session's interests: %v", err)
		}
		info, err := c.rig.deps.consumers.consumers.Info(testwait.Context(t), accessSession)
		if err != nil {
			t.Fatalf("read the session's consumer: %v", err)
		}
		return interest.Topics, info.Config.FilterSubjects
	}
	topics, filter := follows()
	if priv := contracts.DispatchRecordTopicPrefix + "PRIV.>"; !slices.Contains(topics, priv) || !slices.Contains(filter, priv) {
		t.Fatalf("precondition: the session follows %v by the filter %v, want %s in both", topics, filter, priv)
	}

	c.registerElsewhere(t, sessions, http.StatusForbidden, c.token("INFRA"), append(c.topics("INFRA"), contracts.DispatchRecordTopicPrefix+"PRIV.PRIV-9.plan.recorded")...)
	if entry := leaderEntry(t, private, accessSession); stored != 1 || entry.AdmissionToken != "newer" || !slices.Equal(entry.Projects, both) {
		t.Fatalf("after %d newer registration and the refusal the entry names %v under admission %q, want %v under the newer one's", stored, entry.Projects, entry.AdmissionToken, both)
	}
	if afterTopics, afterFilter := follows(); !slices.Equal(afterTopics, topics) || !slices.Equal(afterFilter, filter) {
		t.Fatalf("after the refusal the session follows %v by the filter %v, want %v and %v as before", afterTopics, afterFilter, topics, filter)
	}
}

// TestAListenerWhoseCopyLacksTheSessionNarrowsItsAccess: a session's token names PRIV and its next
// one does not. The registration with that one reaches a listener whose copy of the session registry
// does not hold the session yet, and fails. PRIV's records reach the session no more, whether that
// listener's own read of the entry from the leader answers or fails. It fails where that listener
// decides by its own copy alone, and where it takes a failed read for an entry that loses nothing.
func TestAListenerWhoseCopyLacksTheSessionNarrowsItsAccess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		failed error
	}{{"the leader answers", nil}, {"the leader read fails", errors.New("the leader of the session registry does not answer")}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			narrowsWhereTheCopyLacksTheSession(t, row.failed)
		})
	}
}

func narrowsWhereTheCopyLacksTheSession(t *testing.T, failed error) {
	t.Helper()
	private := newPrivateRigWith(t, privateRigOptions{nakDelay: 20 * time.Millisecond})
	private.makePrivate(t, "INFRA")
	private.makePrivate(t, "PRIV")
	c := &accessCase{rig: private.edgeRig, private: private}
	lacking, err := session.OpenSessionRegistry(t.Context(), c.rig.harness.client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the other listener's session registry: %v", err)
	}
	lacking.StopWatch()
	c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
	c.register(t, http.StatusOK, c.token("INFRA", "PRIV"), c.topics("INFRA", "PRIV")...)
	c.requireNone(t)
	if _, err := lacking.Get(accessSession); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the other listener's copy holds the session: %v", err)
	}

	if failed != nil {
		t.Cleanup(lacking.SetStoredByWriterSeamForTest(accessSession, session.SessionEntry{}, false, failed))
	}
	restore := limitMessageSize(t, c.rig.relayRig, "KV_"+bus.InterestBucket, 1)
	c.registerElsewhere(t, lacking, http.StatusRequestEntityTooLarge, c.token("INFRA"), append(c.topics("INFRA"), "notifications.dispatch.issue.OSS.>")...)
	restore()

	testwait.Until(t, "the relaying listener's copy to hold the narrowed access", func() ([]string, bool) {
		entry, err := c.rig.deps.sessions.Get(accessSession)
		return entry.Projects, err == nil && slices.Equal(entry.Projects, []string{"INFRA"})
	})
	own := c.record(t, "INFRA", true)
	c.record(t, "PRIV", true)
	requireFrames(t, c.standIn.receive(t, 1), own)
	c.requireNone(t)
}

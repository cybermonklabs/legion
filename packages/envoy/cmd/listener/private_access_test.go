package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const accessSession = "ses_access"

type accessCase struct {
	rig     *edgeRig
	private *privateRig
	standIn *sessionStandIn
	offset  *atomic.Int64
	broad   bool
}

func (c *accessCase) token(projects ...string) string {
	projects = slices.Sorted(slices.Values(projects))
	token := "access-token-of-" + accessSession + "-" + strings.Join(projects, "-")
	answer := sessionAnswer(accessSession, "outside@example.com", c.rig.caller.JKT())
	answer.Projects = projects
	c.rig.broker.Says(token, answer)
	return token
}

func (c *accessCase) topics(projects ...string) []string {
	if c.broad {
		return []string{contracts.DispatchRecordTopicPrefix + ">"}
	}
	topics := make([]string, len(projects))
	for i, project := range projects {
		topics[i] = contracts.DispatchRecordTopicPrefix + project + ".>"
	}
	return topics
}

func (c *accessCase) register(t *testing.T, want int, token string, topics ...string) {
	t.Helper()
	c.rig.harness.sessionClock.Advance(time.Millisecond)
	requireStatus(t, c.rig.subscribe(t, token, accessSession, topics...), want, "the session's registration")
}

func (c *accessCase) registerElsewhere(t *testing.T, sessions *session.SessionRegistry, want int, token string, topics ...string) {
	t.Helper()
	deps, logger := *c.rig.deps, c.rig.harness.config.logger
	deps.sessions = sessions
	routes := http.NewServeMux()
	registerV1Routes(routes, &deps, "test-machine", logger)
	here := c.rig.handler
	c.rig.handler = apiAuth(listenerAPIAuth{brokers: c.private.brokers, logger: logger}, routes)
	c.register(t, want, token, topics...)
	c.rig.handler = here
}

func (c *accessCase) record(t *testing.T, project string, private bool) contracts.Envelope {
	t.Helper()
	issue := project + "-1"
	subject := contracts.DispatchRecordTopicPrefix + project + "." + issue + ".plan.recorded"
	if private {
		subject = contracts.PrivateSubject(project, subject)
	}
	return storeRecordOn(t, c.rig.relayRig, subject, project, issue, "plan.recorded", "access-"+id.New())
}

func (c *accessCase) requireNone(t *testing.T) relayedFrame {
	t.Helper()
	return c.rig.noneThroughMarker(t, c.standIn, accessSession)
}

func (c *accessCase) forgetScope(t *testing.T) {
	t.Helper()
	if _, mark, err := c.rig.deps.sessions.NarrowCredentialWithin(t.Context(), accessSession, nil, 0, false); err != nil || mark == 0 {
		t.Fatalf("take the recorded projects away: mark %d, %v", mark, err)
	}
	testwait.Eventually(t, "the session's access to be one nothing recorded", func() bool {
		entry, err := c.rig.deps.sessions.Get(accessSession)
		return err == nil && !entryScope(entry).known
	})
}

func privateRecordMessage(t *testing.T, project string) bus.SessionMessage {
	t.Helper()
	subject := contracts.PrivateSubject(project, contracts.DispatchRecordTopicPrefix+project+"."+project+"-1.plan.recorded")
	return bus.SessionMessage{Subject: subject, Data: routed(t, issueEvent(project, "plan.recorded", map[string]string{"body": "private"}), subject, "")}
}

func forwardedFrom(origin, sessionID string, data []byte) bus.SessionMessage {
	return bus.SessionMessage{Subject: contracts.LegacyAgentSubject(sessionID), Header: natsgo.Header{native.HeaderOriginSubject: {origin}}, Data: data}
}

// TestAPrivateRecordFollowsTheSessionsAccess is every way a session's access to the private project
// PRIV changes on an ordinary listener, for a session that follows every project's records and for
// one that follows each project by name. After each change the session's own project's record and a
// public one arrive, and PRIV's arrives where the session's last token names PRIV and never
// otherwise, on this listener and on one that reads the session's entry afresh, as a restarted
// listener or another that takes the session over does.
func TestAPrivateRecordFollowsTheSessionsAccess(t *testing.T) {
	t.Parallel()
	const refusedTopic = contracts.DispatchRecordTopicPrefix + "PRIV.PRIV-9.plan.recorded"
	both, own := []string{"INFRA", "PRIV"}, []string{"INFRA"}
	rows := []struct {
		name       string
		start      []string
		public     bool
		change     func(*testing.T, *accessCase)
		has        bool
		unfollowed bool
	}{
		{name: "the next registration loses it", start: both, change: func(t *testing.T, c *accessCase) {
			c.register(t, http.StatusOK, c.token(own...), c.topics("INFRA", "OSS")...)
		}},
		{name: "the next registration gains it, and a record withheld before stays withheld", start: own, has: true, change: func(t *testing.T, c *accessCase) {
			c.record(t, "PRIV", true)
			c.requireNone(t)
			c.register(t, http.StatusOK, c.token(both...), c.topics("INFRA", "PRIV", "OSS")...)
		}},
		{name: "a registration that lost it is refused", start: both, change: func(t *testing.T, c *accessCase) {
			c.register(t, http.StatusForbidden, c.token(own...), append(c.topics("INFRA", "OSS"), refusedTopic)...)
		}},
		{name: "a registration that lost it is refused while the project is public", start: both, public: true, change: func(t *testing.T, c *accessCase) {
			c.private.makePrivate(t, "ELSE")
			c.register(t, http.StatusForbidden, c.token(own...), append(c.topics("INFRA", "OSS"), contracts.DispatchRecordTopicPrefix+"ELSE.>")...)
			c.private.makePrivate(t, "PRIV")
		}},
		{name: "a registration that lost it fails once it is admitted", start: both, change: func(t *testing.T, c *accessCase) {
			restore := limitMessageSize(t, c.rig.relayRig, "KV_"+bus.InterestBucket, 1)
			c.register(t, http.StatusRequestEntityTooLarge, c.token(own...), append(c.topics("INFRA", "OSS"), "notifications.dispatch.issue.OSS.>")...)
			restore()
		}},
		{name: "a registration that lost it meets no list of private projects", start: both, change: func(t *testing.T, c *accessCase) {
			c.offset.Store(int64(privateProjectsStale + time.Minute))
			c.register(t, http.StatusServiceUnavailable, c.token(own...), append(c.topics("INFRA", "OSS"), "notifications.dispatch.issue.>")...)
			c.offset.Store(0)
		}},
		{name: "a role claim's token lost it", start: both, change: func(t *testing.T, c *accessCase) {
			requireStatus(t, c.private.claimAs(t, c.token(own...), accessSession, "access-reviewer"), http.StatusOK, "the claim")
		}},
		{name: "a role claim's token gained it", start: own, has: true, unfollowed: true, change: func(t *testing.T, c *accessCase) {
			requireStatus(t, c.private.claimAs(t, c.token(both...), accessSession, "access-reviewer"), http.StatusOK, "the claim")
		}},
		{name: "the project becomes private", start: own, public: true, change: func(t *testing.T, c *accessCase) {
			before := c.record(t, "PRIV", false)
			requireFrames(t, c.standIn.receive(t, 1), before)
			c.private.makePrivate(t, "PRIV")
		}},
		{name: "the project becomes public again", start: own, change: func(t *testing.T, c *accessCase) {
			c.private.makePublic(t, "PRIV")
			c.register(t, http.StatusOK, c.token(own...), c.topics("INFRA", "PRIV", "OSS")...)
			after := c.record(t, "PRIV", false)
			requireFrames(t, c.standIn.receive(t, 1), after)
		}},
		{name: "a record waits for a session whose access nothing recorded, which registers without it", start: both, change: func(t *testing.T, c *accessCase) {
			c.forgetScope(t)
			c.record(t, "PRIV", true)
			c.requireNone(t)
			c.register(t, http.StatusOK, c.token(own...), c.topics("INFRA", "OSS")...)
		}},
		{name: "a record waits for a session whose access nothing recorded, which registers with it", start: both, has: true, change: func(t *testing.T, c *accessCase) {
			c.forgetScope(t)
			waiting := c.record(t, "PRIV", true)
			c.requireNone(t)
			c.register(t, http.StatusOK, c.token(both...), c.topics("INFRA", "PRIV", "OSS")...)
			requireFrames(t, c.standIn.receive(t, 1), waiting)
		}},
		{name: "a service's session is refused with a token that names other projects", has: true, unfollowed: true, change: func(t *testing.T, c *accessCase) {
			c.register(t, http.StatusForbidden, c.token(own...), append(c.topics("INFRA", "OSS"), refusedTopic)...)
		}},
	}
	for _, follow := range []struct {
		name  string
		broad bool
	}{{"every project", true}, {"each by name", false}} {
		for _, row := range rows {
			t.Run(follow.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				c := &accessCase{offset: &atomic.Int64{}, broad: follow.broad}
				c.private = newPrivateRigWith(t, privateRigOptions{nakDelay: 20 * time.Millisecond,
					now: func() time.Time { return time.Now().Add(time.Duration(c.offset.Load())) }})
				c.rig = c.private.edgeRig
				c.private.makePrivate(t, "INFRA")
				if !row.public {
					c.private.makePrivate(t, "PRIV")
				}
				c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
				follows := c.topics("INFRA", "PRIV", "OSS")
				switch {
				case row.start == nil:
					requireStatus(t, c.private.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(accessSession, "epoch-1", follows...)), http.StatusOK, "the service's registration")
				default:
					if !row.public && !slices.Contains(row.start, "PRIV") {
						follows = c.topics("INFRA", "OSS")
					}
					c.register(t, http.StatusOK, c.token(row.start...), follows...)
				}
				c.requireNone(t)

				row.change(t, c)

				want := []contracts.Envelope{c.record(t, "INFRA", true)}
				if record := c.record(t, "PRIV", true); row.has && (c.broad || !row.unfollowed) {
					want = append(want, record)
				}
				want = append(want, c.record(t, "OSS", false))
				requireFrames(t, c.standIn.receive(t, len(want)), want...)
				c.requireNone(t)

				afresh, err := session.OpenSessionRegistry(t.Context(), c.rig.harness.client.Conn, session.WithSessionReplicas(1))
				if err != nil {
					t.Fatalf("open another listener's session registry: %v", err)
				}
				t.Cleanup(afresh.StopWatch)
				other := &sessionRelays{sessions: afresh, delivery: &sessionDelivery{}, private: c.private.private}
				action := frameDrop
				if row.has {
					action = framePass
				}
				testwait.Until(t, "another listener's relay to answer for a record of PRIV as this one does", func() (frameVerdict, bool) {
					got := other.privateWithholds(accessSession, privateRecordMessage(t, "PRIV"))
					return got, got.action == action
				})
			})
		}
	}
}

func limitMessageSize(t *testing.T, rig *relayRig, stream string, size int32) (restore func()) {
	t.Helper()
	js := rig.harness.client.JS()
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	set := func(size int32) {
		t.Helper()
		config := info.Config
		config.MaxMsgSize = size
		if _, err := js.UpdateStream(&config); err != nil {
			t.Fatalf("limit a message of %s to %d bytes: %v", stream, size, err)
		}
	}
	set(size)
	return func() { t.Helper(); set(info.Config.MaxMsgSize) }
}

func (c *accessCase) endNarrowing() {
	c.rig.harness.sessionClock.Advance(c.rig.deps.registrationBudgetOr() + knownRecordWriteBound())
}

// TestAnEdgeRelaysAPrivateRecordByTheSessionsAccess is the same table on an edge listener, where no
// session can follow every project. A refusal at another replica narrows the stored entry alone, so
// the two lists of the session's projects differ here: every frame of the session waits until the
// next registration, which then decides each, and nothing waits longer. A replica that admitted no
// registration of the session relays it nothing.
func TestAnEdgeRelaysAPrivateRecordByTheSessionsAccess(t *testing.T) {
	t.Parallel()
	both, own := []string{"INFRA", "PRIV"}, []string{"INFRA"}
	refusedElsewhere := func(t *testing.T, c *accessCase, projects ...string) (waiting []contracts.Envelope) {
		if _, mark, err := c.rig.deps.sessions.NarrowCredentialWithin(t.Context(), accessSession, own, 0, false); err != nil || mark == 0 {
			t.Fatalf("the other replica's narrowing: mark %d, %v", mark, err)
		}
		for _, project := range projects {
			waiting = append(waiting, c.record(t, project, true))
		}
		c.awaitGivenBack(t, min(len(waiting), relayEdgeInFlight))
		return waiting
	}
	for _, row := range []struct {
		name       string
		start      []string
		change     func(*testing.T, *accessCase)
		action     frameAction
		unfollowed bool
	}{
		{name: "the next registration loses it", start: both, action: frameDrop, change: func(t *testing.T, c *accessCase) {
			c.register(t, http.StatusOK, c.token(own...), c.topics("INFRA")...)
		}},
		{name: "the next registration gains it", start: own, action: framePass, change: func(t *testing.T, c *accessCase) {
			c.register(t, http.StatusOK, c.token(both...), c.topics("INFRA", "PRIV")...)
		}},
		{name: "a registration that lost it is refused", start: both, action: frameDrop, change: func(t *testing.T, c *accessCase) {
			c.register(t, http.StatusForbidden, c.token(own...), c.topics("INFRA", "PRIV")...)
			c.endNarrowing()
		}},
		{name: "another replica's refusal is followed by a registration that lost it", start: both, action: frameDrop, change: func(t *testing.T, c *accessCase) {
			waiting := refusedElsewhere(t, c, "INFRA", "PRIV")
			c.register(t, http.StatusOK, c.token(own...), c.topics("INFRA")...)
			requireFrames(t, c.standIn.receive(t, 1), waiting[0])
		}},
		{name: "another replica's refusal is followed by a registration that has it", start: both, action: framePass, change: func(t *testing.T, c *accessCase) {
			waiting := refusedElsewhere(t, c, "INFRA", "PRIV")
			c.register(t, http.StatusOK, c.token(both...), c.topics("INFRA", "PRIV")...)
			frames := c.standIn.receive(t, len(waiting))
			slices.SortFunc(frames, func(a, b relayedFrame) int { return cmp.Compare(a.seq, b.seq) })
			requireFrames(t, frames, waiting...)
		}},
		{name: "another replica's refusal is followed by a registration that lost it and meets a repository outage", start: both, action: frameDrop, change: func(t *testing.T, c *accessCase) {
			waiting := refusedElsewhere(t, c, append(slices.Repeat([]string{"PRIV"}, relayEdgeInFlight+1), "INFRA")...)
			c.rig.repositories.failWith(http.StatusServiceUnavailable)
			c.register(t, http.StatusServiceUnavailable, c.token(own...), append(c.topics("INFRA"), "notifications.github.acme.priv.>")...)
			c.endNarrowing()
			requireFrames(t, c.standIn.receive(t, 1), waiting[len(waiting)-1])
		}},
		{name: "the stored entry names the same projects in another order", start: both, action: framePass, change: func(t *testing.T, c *accessCase) {
			entry, err := c.rig.deps.sessions.Get(accessSession)
			if err != nil {
				t.Fatal(err)
			}
			slices.Reverse(entry.Projects)
			if err := c.rig.deps.sessions.Put(accessSession, entry); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a role claim's token lost it", start: both, action: frameDrop, change: func(t *testing.T, c *accessCase) {
			requireStatus(t, c.claim(t, c.token(own...)), http.StatusOK, "the claim")
		}},
		{name: "a role claim's token gained it", start: own, action: framePass, unfollowed: true, change: func(t *testing.T, c *accessCase) {
			requireStatus(t, c.claim(t, c.token(both...)), http.StatusOK, "the claim")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := &accessCase{rig: newEdgeRigServing(t, both, func(relays *sessionRelays) { relays.nakDelay = 20 * time.Millisecond })}
			c.rig.deps.known = openKnownSessionsOn(t, c.rig.harness.client.Conn, time.Now)
			c.rig.deps.consumers.consumers.SetMaxAckPending(relayEdgeInFlight)
			c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
			c.register(t, http.StatusOK, c.token(row.start...), c.topics(row.start...)...)
			c.requireNone(t)

			row.change(t, c)

			if got := c.rig.relays.edgeWithholds(accessSession, privateRecordMessage(t, "PRIV")); got.action != row.action {
				t.Fatalf("the relay answers %d (%q) for a record of PRIV, want %d", got.action, got.reason, row.action)
			}
			want := []contracts.Envelope{c.record(t, "INFRA", true)}
			if record := c.record(t, "PRIV", true); row.action == framePass && !row.unfollowed {
				want = append(want, record)
			}
			requireFrames(t, c.standIn.receive(t, len(want)), want...)
			c.requireNone(t)

			started := &sessionRelays{sessions: c.rig.deps.sessions, delivery: &sessionDelivery{}, repositories: c.rig.reader}
			if got := started.edgeWithholds(accessSession, privateRecordMessage(t, "PRIV")); got.action != frameHold {
				t.Fatalf("a replica that admitted no registration answers %d (%q), want a hold", got.action, got.reason)
			}
		})
	}
}

func (c *accessCase) awaitGivenBack(t *testing.T, messages int) {
	t.Helper()
	var from uint64
	testwait.Until(t, fmt.Sprintf("the relay to give %d messages of the session back twice more", messages), func() (string, bool) {
		info, err := c.rig.deps.consumers.consumers.Info(testwait.Context(t), accessSession)
		if err != nil {
			t.Fatalf("read the session's consumer: %v", err)
		}
		if info.NumAckPending != messages {
			from = 0
		} else if from == 0 {
			from = info.Delivered.Consumer
		}
		return fmt.Sprintf("%d deliveries, %d pending", info.Delivered.Consumer, info.NumAckPending),
			from != 0 && info.Delivered.Consumer >= from+2*uint64(messages)
	})
}

// TestAnEdgeKeepsAGithubEventWhileTheSessionsAccessChanges: a session's token names INFRA, then PRIV,
// and both work in acme/pub. The first registration with the new token narrows the session's access
// to no project and then fails, before the listener admits it or after. An event of acme/pub that
// comes once the time of the failed one has passed waits until the next registration and arrives
// then, with no gap. It fails where the relay asks which repositories no project works in: it then
// acknowledges the event as withheld and tells of a gap.
func TestAnEdgeKeepsAGithubEventWhileTheSessionsAccessChanges(t *testing.T) {
	t.Parallel()
	const event = "notifications.github.acme.pub.>"
	for _, row := range []struct {
		name   string
		status int
		fail   func(*testing.T, *accessCase) (restore func())
	}{
		{"before it is admitted", http.StatusServiceUnavailable, func(_ *testing.T, c *accessCase) func() {
			c.rig.repositories.failWith(http.StatusServiceUnavailable)
			return func() { c.rig.repositories.failWith(0) }
		}},
		{"after it is admitted", http.StatusRequestEntityTooLarge, func(t *testing.T, c *accessCase) func() {
			return limitMessageSize(t, c.rig.relayRig, "KV_"+bus.InterestBucket, 1)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := &accessCase{rig: newEdgeRigServing(t, []string{"INFRA", "PRIV"}, func(relays *sessionRelays) { relays.nakDelay = 20 * time.Millisecond })}
			c.rig.repositories.serve("INFRA", "PRIV")
			c.rig.repositories.answer("INFRA", "acme/pub")
			c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
			c.register(t, http.StatusOK, c.token("INFRA"), append(c.topics("INFRA"), event)...)
			c.requireNone(t)

			restore := row.fail(t, c)
			c.register(t, row.status, c.token("PRIV"), append(c.topics("PRIV"), event)...)
			c.endNarrowing()
			stored := c.rig.storeGithubEvent(t, "acme/pub", "pr.9")
			c.awaitGivenBack(t, 1)
			restore()
			c.register(t, http.StatusOK, c.token("PRIV"), append(c.topics("PRIV"), event)...)

			frames := c.standIn.receive(t, 1)
			requireFrames(t, frames, stored)
			requireFrameGap(t, frames[0], false)
		})
	}
}

// TestARefusedRegistrationLeavesANewerOnesAccess: a registration that lost PRIV and is refused begins
// to narrow the session's access when one whose token names PRIV is stored. The refused one leaves
// that access whole. It fails where a registration narrows a second time once it is refused, since
// that second time reads the newer entry.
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

	c.registerElsewhere(t, sessions, http.StatusForbidden, c.token("INFRA"), append(c.topics("INFRA"), contracts.DispatchRecordTopicPrefix+"PRIV.PRIV-9.plan.recorded")...)
	if entry := leaderEntry(t, private, accessSession); stored != 1 || entry.AdmissionToken != "newer" || !slices.Equal(entry.Projects, both) {
		t.Fatalf("after %d newer registration and the refusal the entry names %v under admission %q, want %v under the newer one's", stored, entry.Projects, entry.AdmissionToken, both)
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

func (c *accessCase) claim(t *testing.T, token string) *httptest.ResponseRecorder {
	t.Helper()
	return c.rig.call(t, http.MethodPost, token, "/v1/roles/set", `{"session_id":"`+accessSession+`","role":"INFRA.access-reviewer"}`)
}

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

// TestEachGateHoldsARecordToTheSessionsProjects asks the three gates one question: an ordinary
// listener's relay, which reads the projects of the session's entry, an edge listener's, which reads
// those of its admission, and a relay socket, which reads those of the token that opened it. They
// agree on a private subject, but that an edge listener gives a frame back to a session of no
// project, whose token it never admits. On a public one an ordinary listener passes every public
// project's record, and the other two only a record of the session's own. A copy on the session's own
// subject that was first published on a private one is held as the record itself; the relay names no
// private origin to a socket, which reads the project from the record.
func TestEachGateHoldsARecordToTheSessionsProjects(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	reader := newRepositoryStandIn(t, []string{"PRIV"}, edgeRepositoryFixture())
	repositories := newEdgeRepositories(reader.server.URL, listenerBrokerAccount(edgeAccountToken), []string{"INFRA", "PRIV"}, newEdgeWithheldCounter(rig.met), rig.harness.config.logger)
	public := func(project string) bus.SessionMessage {
		subject := contracts.DispatchRecordTopicPrefix + project + "." + project + "-1.plan.recorded"
		return bus.SessionMessage{Subject: subject, Data: routed(t, issueEvent(project, "plan.recorded", map[string]string{"body": "public"}), subject, "")}
	}
	private := privateRecordMessage(t, "PRIV")
	for _, row := range []struct {
		name                   string
		projects               []string
		message                bus.SessionMessage
		origin                 string
		ordinary, edge, socket frameAction
	}{
		{"a private record of its own project", []string{"INFRA", "PRIV"}, private, "", framePass, framePass, framePass},
		{"a private record of another project", []string{"INFRA"}, private, "", frameDrop, frameDrop, frameDrop},
		{"a private record, to a token of no project", []string{}, private, "", frameDrop, frameGiveBack, frameDrop},
		{"a forwarded private record of its own project", []string{"INFRA", "PRIV"}, private, private.Subject, framePass, framePass, framePass},
		{"a forwarded private record of another project", []string{"INFRA"}, private, private.Subject, frameDrop, frameDrop, frameDrop},
		{"a forwarded private record, to a token of no project", []string{}, private, private.Subject, frameDrop, frameGiveBack, frameDrop},
		{"a forward whose private origin is no record of its project", []string{"INFRA", "PRIV"}, private, contracts.PrivateSubject("INFRA", contracts.PublicForm(private.Subject)), frameDrop, frameDrop, framePass},
		{"a public record of its own project", []string{"PRIV"}, public("PRIV"), "", framePass, framePass, framePass},
		{"a public record of another private project", []string{"INFRA"}, public("PRIV"), "", frameDrop, frameDrop, frameDrop},
		{"a public record of another public project", []string{"INFRA"}, public("OSS"), "", framePass, frameDrop, frameDrop},
	} {
		t.Run(row.name, func(t *testing.T) {
			sessionID := "ses_gate_" + id.New()
			if err := rig.deps.sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", Projects: row.projects, BrokerToken: true}); err != nil {
				t.Fatal(err)
			}
			message := row.message
			if row.origin != "" {
				message = forwardedFrom(row.origin, sessionID, message.Data)
			}
			ordinary := &sessionRelays{sessions: rig.deps.sessions, private: rig.private}
			if got := ordinary.privateWithholds(sessionID, message); got.action != row.ordinary {
				t.Errorf("an ordinary listener's relay answers %d (%q), want %d", got.action, got.reason, row.ordinary)
			}
			edge := &sessionRelays{sessions: rig.deps.sessions, delivery: &sessionDelivery{}, repositories: repositories}
			edge.delivery.admissions.admit(sessionID, row.projects)
			if got := edge.edgeWithholds(sessionID, message); got.action != row.edge {
				t.Errorf("an edge listener's relay answers %d (%q), want %d", got.action, got.reason, row.edge)
			} else if got.action == frameDrop && got.reason != withheldProjectNotHeld {
				t.Errorf("an edge listener's relay drops the record as %q, want %q", got.reason, withheldProjectNotHeld)
			}
			socket := socketOver(t, rig.relayRig, sessionID, row.projects)
			shown, scope := bus.RelayFrameSubjects(message.Subject, bus.KeepOf(message.Subject, message.Header).Origin)
			header := natsgo.Header{}
			bus.MarkRelayScope(header, scope)
			if got, err := socket.frameVerdict(shown, &natsgo.Msg{Header: header, Data: message.Data}); err != nil || got.action != row.socket {
				t.Errorf("a relay socket answers %d (%q), %v, want %d", got.action, got.reason, err, row.socket)
			}
		})
	}
}

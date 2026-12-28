package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

const accessRole = "PRIV.access-reviewer"

func newClaimCase(t *testing.T, edge bool) (*accessCase, *knownLeaderReads) {
	t.Helper()
	c := &accessCase{}
	if edge {
		c.rig = newEdgeRigServing(t, []string{"INFRA", "PRIV"})
	} else {
		c.private = newPrivateRig(t)
		c.rig = c.private.edgeRig
		c.private.makePrivate(t, "INFRA")
		c.private.makePrivate(t, "PRIV")
	}
	reads := &knownLeaderReads{}
	c.rig.deps.known = openKnownSessionsOn(t, c.rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(reads.wrap))
	reads.open(t, c.rig.url)
	return c, reads
}

func (c *accessCase) claimWith(t *testing.T, caller *ciphertokentest.Caller, token, sessionID string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	c.rig.handler.ServeHTTP(recorder, brokerTokenRequest(t, caller, http.MethodPost, "/v1/roles/set", token,
		fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, sessionID, accessRole)))
	return recorder
}

func (c *accessCase) tokenOf(caller *ciphertokentest.Caller, person string, projects ...string) string {
	token := "access-token-of-" + person + "-" + caller.JKT()
	answer := sessionAnswer(accessSession, person, caller.JKT())
	answer.Projects = projects
	c.rig.broker.Says(token, answer)
	return token
}

type recordedProjects struct {
	entry, admitted, record []string
	entryKnown, recordKnown bool
}

func (c *accessCase) recorded(t *testing.T, withRecord bool) recordedProjects {
	t.Helper()
	entry, found, err := c.rig.deps.sessions.StoredByWriter(testwait.Context(t), accessSession)
	if err != nil || !found {
		t.Fatalf("read the session's entry: found %t, %v", found, err)
	}
	held := recordedProjects{entry: entry.Projects, entryKnown: entry.CredentialRecorded()}
	held.admitted, _ = c.rig.relays.delivery.admissions.of(accessSession)
	if withRecord {
		record, found, err := c.rig.deps.known.Read(testwait.Context(t), accessSession)
		if err != nil || !found {
			t.Fatalf("read the session's known-session record: found %t, %v", found, err)
		}
		held.record, held.recordKnown = record.ScopeProjects(), record.ScopeRecorded()
	}
	return held
}

func (r recordedProjects) same(other recordedProjects) bool {
	return slices.Equal(r.entry, other.entry) && slices.Equal(r.admitted, other.admitted) && slices.Equal(r.record, other.record) &&
		r.entryKnown == other.entryKnown && r.recordKnown == other.recordKnown
}

// TestARoleClaimThatTheSessionsKeyDoesNotProveKeepsItsProjects: a token of another person names the
// session and, of projects, PRIV alone, where the session's own names INFRA. Whatever its claim of a
// role comes to, the session's entry, its known-session record and an edge listener's admission name
// INFRA as before, so INFRA's record arrives and PRIV's does not.
func TestARoleClaimThatTheSessionsKeyDoesNotProveKeepsItsProjects(t *testing.T) {
	t.Parallel()
	const peer = "ses_access_peer"
	for _, listener := range []struct {
		name string
		edge bool
	}{{"ordinary", false}, {"edge", true}} {
		for _, row := range []struct {
			name    string
			prepare func(*testing.T, *accessCase, *knownLeaderReads) (restore func())
			want    int
			gone    bool
		}{
			{name: "accepted", want: http.StatusOK},
			{name: "accepted, no known-session store open", want: http.StatusOK, gone: true, prepare: func(t *testing.T, c *accessCase, _ *knownLeaderReads) func() {
				if err := c.rig.harness.client.JS().DeleteStream("KV_" + bus.KnownSessionBucket); err != nil {
					t.Fatalf("take the known sessions away: %v", err)
				}
				return func() {}
			}},
			{name: "refused", want: http.StatusConflict, prepare: func(t *testing.T, c *accessCase, _ *knownLeaderReads) func() {
				token := c.rig.personToken(peer, "PRIV")
				requireStatus(t, c.rig.subscribe(t, token, peer), http.StatusOK, "the peer's registration")
				requireStatus(t, c.claimWith(t, c.rig.caller, token, peer), http.StatusOK, "the peer's claim")
				return func() {}
			}},
			{name: "failed", want: http.StatusRequestEntityTooLarge, prepare: func(t *testing.T, c *accessCase, _ *knownLeaderReads) func() {
				return limitMessageSize(t, c.rig.relayRig, "KV_"+bus.RoleClaimBucket, 1)
			}},
			{name: "the read of the session's record fails", want: http.StatusServiceUnavailable, prepare: func(_ *testing.T, _ *accessCase, reads *knownLeaderReads) func() {
				reads.arm(accessSession, func(context.Context, int) error {
					return errors.New("the leader of the known sessions does not answer")
				}, nil)
				return reads.disarm
			}},
		} {
			t.Run(listener.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				c, reads := newClaimCase(t, listener.edge)
				c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
				c.register(t, http.StatusOK, c.token("INFRA"), c.topics("INFRA")...)
				c.requireNone(t)
				before := c.recorded(t, !row.gone)
				if !slices.Equal(before.entry, []string{"INFRA"}) || !before.entryKnown {
					t.Fatalf("precondition: the session's entry names %v, recorded %t, want INFRA recorded", before.entry, before.entryKnown)
				}

				restore := func() {}
				if row.prepare != nil {
					restore = row.prepare(t, c, reads)
				}
				other := ciphertokentest.NewCaller(t)
				claim := c.claimWith(t, other, c.tokenOf(other, "eve@example.com", "PRIV"), accessSession)
				restore()
				requireStatus(t, claim, row.want, "the other person's claim for the session")

				if after := c.recorded(t, !row.gone); !after.same(before) {
					t.Fatalf("after the claim the session's projects read %+v, want %+v as before", after, before)
				}
				own := c.record(t, "INFRA", true)
				c.record(t, "PRIV", true)
				requireFrames(t, c.standIn.receive(t, 1), own)
				c.requireNone(t)
			})
		}
	}
}

// TestAProvenRoleClaimRecordsItsTokensProjects: a claim with the session's own key, or with another
// key of the same person, records the projects of its token on the entry, on the known-session
// record and, at an edge, on the admission.
func TestAProvenRoleClaimRecordsItsTokensProjects(t *testing.T) {
	t.Parallel()
	for _, edge := range []bool{false, true} {
		for _, ownKey := range []bool{true, false} {
			t.Run(fmt.Sprintf("edge %t, the session's own key %t", edge, ownKey), func(t *testing.T) {
				t.Parallel()
				c, _ := newClaimCase(t, edge)
				c.register(t, http.StatusOK, c.token("INFRA"), c.topics("INFRA")...)
				caller := c.rig.caller
				if !ownKey {
					caller = ciphertokentest.NewCaller(t)
				}
				requireStatus(t, c.claimWith(t, caller, c.tokenOf(caller, "outside@example.com", "PRIV"), accessSession), http.StatusOK, "the claim")

				want := recordedProjects{entry: []string{"PRIV"}, record: []string{"PRIV"}, entryKnown: true, recordKnown: true}
				if edge {
					want.admitted = []string{"PRIV"}
				}
				if after := c.recorded(t, true); !after.same(want) {
					t.Fatalf("after the claim the session's projects read %+v, want %+v", after, want)
				}
			})
		}
	}
}

// TestAnEdgeRoleClaimIsJudgedByTheRegistrationThatItsRefreshFound: between the first read of the
// session's record that a claim makes and its refresh, the session registers again by its proof
// under another key. The projects recorded are those of that registration, not the claim's.
func TestAnEdgeRoleClaimIsJudgedByTheRegistrationThatItsRefreshFound(t *testing.T) {
	t.Parallel()
	c, reads := newClaimCase(t, true)
	registered := c.rig.subscribe(t, c.token("INFRA"), accessSession, c.topics("INFRA")...)
	requireStatus(t, registered, http.StatusOK, "the session's registration")
	var proof string
	if err := json.Unmarshal(registrationKeyFields(t, registered.Body.Bytes())["registration_proof"], &proof); err != nil || proof == "" {
		t.Fatalf("the registration answers the proof %q, %v", proof, err)
	}
	next := ciphertokentest.NewCaller(t)
	token := c.tokenOf(next, "eve@example.com", "INFRA")
	body := strings.TrimSuffix(consumerRegistration(accessSession, "epoch-1", c.topics("INFRA")...), "}") + fmt.Sprintf(`,"registration_proof":%q}`, proof)
	taken := httptest.NewRecorder()
	reads.arm(accessSession, func(context.Context, int) error { return nil }, func(int, error) {
		reads.disarm()
		c.rig.harness.sessionClock.Advance(time.Millisecond)
		c.rig.handler.ServeHTTP(taken, brokerTokenRequest(t, next, http.MethodPost, "/v1/interests/subscribe", token, body))
	})
	requireStatus(t, c.claimWith(t, c.rig.caller, c.token("PRIV"), accessSession), http.StatusOK, "the claim")
	requireStatus(t, taken, http.StatusOK, "the registration by the session's proof")

	if after := c.recorded(t, true); !slices.Equal(after.entry, []string{"INFRA"}) || !slices.Equal(after.record, []string{"INFRA"}) {
		t.Fatalf("after the claim the session's projects read %+v, want INFRA on its entry and its record", after)
	}
}

// TestARoleClaimThatNamesNoProjectShowsAPrivateSessionToNoOther: a session of the private project
// PRIV claims a role with its own key and a token that names no project. A token of INFRA does not
// see it, before the session stops and after, and a token of PRIV does.
func TestARoleClaimThatNamesNoProjectShowsAPrivateSessionToNoOther(t *testing.T) {
	t.Parallel()
	c, _ := newClaimCase(t, false)
	const reader, peer = "ses_access_reader", "ses_access_peer"
	c.register(t, http.StatusOK, c.token("PRIV"), c.topics("PRIV")...)
	infra, priv := c.rig.namedToken(reader, "INFRA"), c.rig.personToken(peer, "INFRA", "PRIV")
	requireSeen := func(when, who, token string, want bool) {
		t.Helper()
		if _, seen := listed(t, c.rig.call(t, http.MethodGet, token, "/v1/sessions", ""))[accessSession]; seen != want {
			t.Errorf("%s, the list for a token of %s names the session: %t, want %t", when, who, seen, want)
		}
	}
	requireSeen("before the claim", "INFRA", infra, false)

	claim := c.rig.call(t, http.MethodPost, c.token(), "/v1/roles/set", `{"session_id":"`+accessSession+`","role":"access-reviewer"}`)
	requireStatus(t, claim, http.StatusOK, "the claim with a token of no project")

	requireSeen("after the claim", "INFRA", infra, false)
	requireSeen("after the claim", "every private project", priv, true)
	requireStatus(t, c.rig.call(t, http.MethodGet, infra, "/v1/registry/"+accessSession, ""), http.StatusNotFound, "the read of the session by a token of INFRA")
	if after := c.recorded(t, true); len(after.entry) != 0 || after.entryKnown || len(after.record) != 0 || after.recordKnown {
		t.Errorf("after the claim the session's projects read %+v, want none and none recorded", after)
	}

	requireStatus(t, c.rig.call(t, http.MethodDelete, c.token("PRIV"), "/v1/sessions/"+accessSession, ""), http.StatusOK, "the session's stop")
	requireStatus(t, c.rig.call(t, http.MethodPost, infra, "/v1/messages/send",
		fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"to a stopped session"}`, accessSession, reader)), http.StatusNotFound, "a send to the stopped session by a token of INFRA")
}

type projectSwap struct {
	c        *accessCase
	answered chan *httptest.ResponseRecorder
	release  func()
}

// swapAProject registers a session of INFRA and OSS that follows acme/pub, a repository of INFRA and
// of PRIV, and then again with a token of OSS and PRIV. That second registration has narrowed the
// session's projects to OSS and waits for its answer about the repositories until release.
func swapAProject(t *testing.T) *projectSwap {
	t.Helper()
	const event = "notifications.github.acme.pub.>"
	c := &accessCase{rig: newEdgeRigServing(t, []string{"INFRA", "OSS", "PRIV"}, func(relays *sessionRelays) { relays.nakDelay = 20 * time.Millisecond })}
	c.rig.repositories.serve("INFRA", "OSS", "PRIV")
	c.rig.repositories.answer("INFRA", "acme/pub")
	c.rig.repositories.answer("OSS", "acme/oss")
	c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
	c.register(t, http.StatusOK, c.token("INFRA", "OSS"), append(c.topics("INFRA", "OSS"), event)...)
	c.requireNone(t)

	swap := &projectSwap{c: c, answered: make(chan *httptest.ResponseRecorder, 1), release: c.rig.repositories.hold()}
	t.Cleanup(swap.release)
	token := c.token("OSS", "PRIV")
	go func() {
		swap.answered <- c.rig.subscribe(t, token, accessSession, append(c.topics("OSS", "PRIV"), event)...)
	}()
	testwait.Eventually(t, "the registration to narrow the session's projects", func() bool {
		entry, err := c.rig.deps.sessions.Get(accessSession)
		return err == nil && slices.Equal(entry.Projects, []string{"OSS"})
	})
	return swap
}

// storeWaiting stores an event of acme/pub and returns once the relay has given it back.
func (s *projectSwap) storeWaiting(t *testing.T) contracts.Envelope {
	t.Helper()
	consumers := s.c.rig.deps.consumers.consumers
	info := func() *jetstream.ConsumerInfo {
		t.Helper()
		info, err := consumers.Info(testwait.Context(t), accessSession)
		if err != nil {
			t.Fatalf("read the session's consumer: %v", err)
		}
		return info
	}
	before := info().Delivered.Consumer
	stored := s.c.rig.storeGithubEvent(t, "acme/pub", "pr.9")
	judged := testwait.Until(t, "the relay to judge the event", func() (*jetstream.ConsumerInfo, bool) {
		info := info()
		return info, info.Delivered.Consumer > before+1 || info.Delivered.Consumer > before && info.NumAckPending == 0
	})
	if judged.NumAckPending == 0 {
		t.Fatalf("the relay ended the event of acme/pub while the registration still ran, so the session never gets it")
	}
	return stored
}

// TestAnEdgeKeepsAGithubEventWhileARegistrationSwapsAProject: an event of a repository that the
// project a session loses and the one it gains share arrives between the two. It waits until the
// registration has ended. The session then gets it once, or, where the registration failed and left
// it the project it kept alone, not at all.
func TestAnEdgeKeepsAGithubEventWhileARegistrationSwapsAProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		fails  int
	}{{"the registration is stored", http.StatusOK, 0}, {"the registration fails", http.StatusServiceUnavailable, http.StatusServiceUnavailable}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			swap := swapAProject(t)
			c := swap.c
			stored := swap.storeWaiting(t)
			c.rig.repositories.failWith(row.fails)
			swap.release()
			requireStatus(t, testwait.Receive(t, "the registration's answer", swap.answered), row.status, "the registration that swaps INFRA for PRIV")

			if row.status == http.StatusOK {
				frames := c.standIn.receive(t, 1)
				requireFrames(t, frames, stored)
				requireFrameGap(t, frames[0], false)
			} else {
				testwait.Eventually(t, "the relay to withhold the event by the project that the session kept", func() bool {
					return c.rig.withheld(t, withheldNotInProject) == 1
				})
			}
			c.requireNone(t)
		})
	}
}

// TestAnEdgeKeepsATopicWhileARegistrationSwapsAProject: the pass that removes the topics of a
// repository no project of the session works in runs between the two, and the session goes on
// following the repository they share.
func TestAnEdgeKeepsATopicWhileARegistrationSwapsAProject(t *testing.T) {
	t.Parallel()
	const event = "notifications.github.acme.pub.>"
	swap := swapAProject(t)
	pruneEdgeInterests(t.Context(), swap.c.rig.deps, "test-machine")
	row, _, err := swap.c.rig.deps.registry.FromLeader(testwait.Context(t), accessSession)
	if err != nil {
		t.Fatalf("read the session's interests: %v", err)
	}
	if !slices.Contains(row.Topics, event) {
		t.Fatalf("after the pass the session follows %v, want %s among them", row.Topics, event)
	}
	swap.release()
	requireStatus(t, testwait.Receive(t, "the registration's answer", swap.answered), http.StatusOK, "the registration that swaps INFRA for PRIV")
}

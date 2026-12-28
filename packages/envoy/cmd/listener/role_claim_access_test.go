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

func registrationProof(t *testing.T, registered *httptest.ResponseRecorder) string {
	t.Helper()
	var proof string
	if err := json.Unmarshal(registrationKeyFields(t, registered.Body.Bytes())["registration_proof"], &proof); err != nil || proof == "" {
		t.Fatalf("the registration answers the proof %q, %v", proof, err)
	}
	return proof
}

func (c *accessCase) registerProving(t *testing.T, caller *ciphertokentest.Caller, token, proof string, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	c.rig.harness.sessionClock.Advance(time.Millisecond)
	body := strings.TrimSuffix(consumerRegistration(accessSession, "epoch-1", topics...), "}") + fmt.Sprintf(`,"registration_proof":%q}`, proof)
	recorder := httptest.NewRecorder()
	c.rig.handler.ServeHTTP(recorder, brokerTokenRequest(t, caller, http.MethodPost, "/v1/interests/subscribe", token, body))
	return recorder
}

func (c *accessCase) giveRoleToAPeer(t *testing.T) {
	t.Helper()
	const peer = "ses_access_peer"
	token := c.rig.personToken(peer, "PRIV")
	requireStatus(t, c.rig.subscribe(t, token, peer), http.StatusOK, "the peer's registration")
	requireStatus(t, c.claimWith(t, c.rig.caller, token, peer), http.StatusOK, "the peer's claim")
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
			{name: "accepted, no known-session store built", want: http.StatusOK, gone: true, prepare: func(_ *testing.T, c *accessCase, _ *knownLeaderReads) func() {
				c.rig.deps.known = nil
				return func() {}
			}},
			{name: "refused", want: http.StatusConflict, prepare: func(t *testing.T, c *accessCase, _ *knownLeaderReads) func() {
				c.giveRoleToAPeer(t)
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
			{name: "the read of the session's record is denied", want: http.StatusServiceUnavailable, prepare: func(_ *testing.T, _ *accessCase, reads *knownLeaderReads) func() {
				reads.arm(accessSession, func(context.Context, int) error { return bus.ErrPublishDenied }, nil)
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

// TestARoleClaimDuringARegistrationKeepsTheRegistrationsProjects: a claim arrives once a
// registration of the session under another key has written the session's entry and before it has
// written its known-session record. The claim is accepted, the registration is stored, and the
// entry, the record and an edge listener's admission name the registration's projects.
func TestARoleClaimDuringARegistrationKeepsTheRegistrationsProjects(t *testing.T) {
	t.Parallel()
	for _, edge := range []bool{false, true} {
		for _, first := range []bool{false, true} {
			t.Run(fmt.Sprintf("edge %t, the session's first registration %t", edge, first), func(t *testing.T) {
				t.Parallel()
				c, _ := newClaimCase(t, edge)
				var proof string
				if !first {
					registered := c.rig.subscribe(t, c.token("PRIV"), accessSession, c.topics("PRIV")...)
					requireStatus(t, registered, http.StatusOK, "the session's first registration")
					proof = registrationProof(t, registered)
				}
				var claims []*httptest.ResponseRecorder
				c.rig.deps.afterRegistrationUnlock = func(string) {
					claims = append(claims, c.claimWith(t, c.rig.caller, c.token("PRIV"), accessSession))
				}
				next := ciphertokentest.NewCaller(t)
				registered := c.registerProving(t, next, c.tokenOf(next, "eve@example.com", "INFRA"), proof, c.topics("INFRA")...)
				if len(claims) != 1 {
					t.Fatalf("precondition: %d claims were made during the registration, want 1", len(claims))
				}
				requireStatus(t, claims[0], http.StatusOK, "the claim during the registration")
				requireStatus(t, registered, http.StatusOK, "the registration under another key")

				want := recordedProjects{entry: []string{"INFRA"}, record: []string{"INFRA"}, entryKnown: true, recordKnown: true}
				if edge {
					want.admitted = []string{"INFRA"}
				}
				if after := c.recorded(t, true); !after.same(want) {
					t.Fatalf("after the registration the session's projects read %+v, want %+v", after, want)
				}
			})
		}
	}
}

// TestARoleClaimMovesTheRelayOnlyWhereItsKeyIsProven: a claim through a listener on another machine
// than the one the session registered on moves the session's relay there where the claim's token
// proves the session's key. Any other claim leaves it where it is, and the session goes on
// receiving its messages.
func TestARoleClaimMovesTheRelayOnlyWhereItsKeyIsProven(t *testing.T) {
	t.Parallel()
	for _, edge := range []bool{false, true} {
		for _, row := range []struct {
			name, machine string
			proven        bool
		}{{"proven", "another-machine", true}, {"not proven", "test-machine", false}} {
			t.Run(fmt.Sprintf("edge %t, %s", edge, row.name), func(t *testing.T) {
				t.Parallel()
				c, _ := newClaimCase(t, edge)
				c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
				c.register(t, http.StatusOK, c.token("INFRA"), c.topics("INFRA")...)
				c.requireNone(t)
				caller, token := c.rig.caller, c.token("PRIV")
				if !row.proven {
					caller = ciphertokentest.NewCaller(t)
					token = c.tokenOf(caller, "eve@example.com", "PRIV")
				}

				logger := c.rig.harness.config.logger
				c.rig.handler = apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, c.rig.broker), edgeProjects: c.rig.projects, logger: logger},
					roleSetHandler(c.rig.deps, "another-machine", logger))
				requireStatus(t, c.claimWith(t, caller, token, accessSession), http.StatusOK, "the claim through the other machine's listener")

				entry, found, err := c.rig.deps.sessions.StoredByWriter(testwait.Context(t), accessSession)
				if err != nil || !found || entry.MachineID != row.machine {
					t.Fatalf("after the claim the session's entry names the machine %q, found %t, %v; want %q", entry.MachineID, found, err, row.machine)
				}
				if row.proven {
					return
				}
				stored := c.record(t, "INFRA", true)
				requireFrames(t, c.standIn.receive(t, 1), stored)
				c.requireNone(t)
			})
		}
	}
}

// TestARoleClaimLandsWhereTheReadOfTheSessionsRecordDoesNotAnswer: the read ends within the claim's
// budget, so the session holds the role, and the claim is answered 503 for its client to claim
// again.
func TestARoleClaimLandsWhereTheReadOfTheSessionsRecordDoesNotAnswer(t *testing.T) {
	t.Parallel()
	for _, edge := range []bool{false, true} {
		t.Run(fmt.Sprintf("edge %t", edge), func(t *testing.T) {
			t.Parallel()
			c, reads := newClaimCase(t, edge)
			c.register(t, http.StatusOK, c.token("PRIV"), c.topics("PRIV")...)
			clock := c.rig.harness.sessionClock
			onStillClock(c.rig.deps, clock)
			reads.arm(accessSession, func(ctx context.Context, _ int) error {
				for ctx.Err() == nil {
					clock.Advance(sendRequestBound(handoverReadBound))
				}
				return ctx.Err()
			}, nil)
			claim := c.claimWith(t, c.rig.caller, c.token("PRIV"), accessSession)
			reads.disarm()
			requireStatus(t, claim, http.StatusServiceUnavailable, "the claim whose read of the session's record does not answer")
			held, err := c.rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), accessRole)
			if err != nil || held.HolderSessionID != accessSession {
				t.Fatalf("after the claim %q holds the role, %v; want %q", held.HolderSessionID, err, accessSession)
			}
		})
	}
}

// TestAnEdgeAdmitsARoleClaimsProjectsOnceTheEntryNamesThem: a claim with the session's own key and a
// token of other projects changes an edge listener's admission only once it has landed, and one
// whose token names the entry's projects admits the session whatever the claim comes to. The
// session's messages arrive by the projects that then stand.
func TestAnEdgeAdmitsARoleClaimsProjectsOnceTheEntryNamesThem(t *testing.T) {
	t.Parallel()
	both := []string{"INFRA", "PRIV"}
	for _, row := range []struct {
		name             string
		claims, admitted []string
		refused, unheld  bool
		arrives          string
	}{
		{name: "refused, fewer projects", claims: []string{"PRIV"}, refused: true, admitted: both, arrives: "INFRA"},
		{name: "refused, the same projects, on a listener that admitted nothing", claims: both, refused: true, unheld: true, admitted: both, arrives: "INFRA"},
		{name: "accepted, fewer projects, on a listener that admitted nothing", claims: []string{"PRIV"}, unheld: true, admitted: []string{"PRIV"}, arrives: "PRIV"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c, _ := newClaimCase(t, true)
			c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
			c.register(t, http.StatusOK, c.token(both...), c.topics(both...)...)
			c.requireNone(t)
			want := http.StatusOK
			if row.refused {
				want = http.StatusConflict
				c.giveRoleToAPeer(t)
			}
			if row.unheld {
				c.rig.endRelayForWantOfAnAdmission(t, accessSession)
			}
			requireStatus(t, c.claimWith(t, c.rig.caller, c.token(row.claims...), accessSession), want, "the session's claim")

			if after := c.recorded(t, true); !slices.Equal(after.admitted, row.admitted) || !slices.Equal(after.entry, row.admitted) {
				t.Fatalf("after the claim the session's projects read %+v, want %v on its admission and its entry", after, row.admitted)
			}
			stored := c.record(t, row.arrives, true)
			requireFrames(t, c.standIn.receive(t, 1), stored)
			c.requireNone(t)
		})
	}
}

// TestAnEdgeKeepsATopicWhileItsAdmissionAndTheEntryDiffer: the pass that removes the topics of a
// repository no project of the session works in leaves a session's topics alone while the listener's
// admission and the session's entry name different projects.
func TestAnEdgeKeepsATopicWhileItsAdmissionAndTheEntryDiffer(t *testing.T) {
	t.Parallel()
	const event = "notifications.github.acme.priv.>"
	c, _ := newClaimCase(t, true)
	c.rig.repositories.serve("INFRA", "PRIV")
	c.register(t, http.StatusOK, c.token("INFRA"), append(c.topics("INFRA"), event)...)
	c.rig.tick(t)
	c.rig.relays.delivery.admissions.admit(accessSession, []string{"PRIV"})
	c.requireFollows(t, event)
}

// TestAnEdgeKeepsTheProjectsOfARegistrationThatOvertakesARoleClaim: right after a claim's read of the
// session's record the session registers again, by its proof under another key or by its own key. The
// projects recorded and admitted are those of that registration, not the claim's, and the session goes
// on following a repository of theirs.
func TestAnEdgeKeepsTheProjectsOfARegistrationThatOvertakesARoleClaim(t *testing.T) {
	t.Parallel()
	const event = "notifications.github.acme.priv.>"
	for _, row := range []struct {
		name     string
		read     int
		projects []string
		by       func(*testing.T, *accessCase, []string) (*ciphertokentest.Caller, string)
	}{
		{"after the first read, by the proof under another key", 1, []string{"INFRA"}, func(t *testing.T, c *accessCase, projects []string) (*ciphertokentest.Caller, string) {
			key := ciphertokentest.NewCaller(t)
			return key, c.tokenOf(key, "eve@example.com", projects...)
		}},
		{"after the second read, by the session's own key", 2, []string{"INFRA", "PRIV"}, func(_ *testing.T, c *accessCase, projects []string) (*ciphertokentest.Caller, string) {
			return c.rig.caller, c.token(projects...)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c, reads := newClaimCase(t, true)
			c.rig.repositories.serve("INFRA", "PRIV")
			topics := append(c.topics("INFRA"), event)
			registered := c.rig.subscribe(t, c.token("INFRA"), accessSession, topics...)
			requireStatus(t, registered, http.StatusOK, "the session's registration")
			proof, claim := registrationProof(t, registered), c.token("PRIV")
			key, token := row.by(t, c, row.projects)
			var overtaking *httptest.ResponseRecorder
			reads.arm(accessSession, func(context.Context, int) error { return nil }, func(n int, _ error) {
				if n != row.read {
					return
				}
				reads.disarm()
				overtaking = c.registerProving(t, key, token, proof, topics...)
			})
			requireStatus(t, c.claimWith(t, c.rig.caller, claim, accessSession), http.StatusOK, "the claim")
			if overtaking == nil {
				t.Fatalf("UNKNOWN: the claim made no read %d of the session's record, so nothing overtook it", row.read)
			}
			requireStatus(t, overtaking, http.StatusOK, "the registration that overtakes the claim")

			want := recordedProjects{entry: row.projects, admitted: row.projects, record: row.projects, entryKnown: true, recordKnown: true}
			if after := c.recorded(t, true); !after.same(want) {
				t.Fatalf("after the claim the session's projects read %+v, want %+v", after, want)
			}
			c.rig.tick(t)
			c.requireFollows(t, event)
		})
	}
}

func (c *accessCase) requireFollows(t *testing.T, topic string) {
	t.Helper()
	pruneEdgeInterests(testwait.Context(t), c.rig.deps, "test-machine")
	row, _, err := c.rig.deps.registry.FromLeader(testwait.Context(t), accessSession)
	if err != nil {
		t.Fatalf("read the session's interests: %v", err)
	}
	if !slices.Contains(row.Topics, topic) {
		t.Fatalf("after the pass that removes the topics of other repositories the session follows %v, want %s among them", row.Topics, topic)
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

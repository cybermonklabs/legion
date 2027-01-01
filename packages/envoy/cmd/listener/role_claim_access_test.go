//go:build testhooks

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
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

// TestARoleClaimThatTheSessionsKeyDoesNotProveChangesNothing: a token of another person names the
// session and, of projects, PRIV alone, where the session's own names INFRA. Its claim of a role is
// refused, also where the session's known-session record cannot be read, and the session's entry,
// that record and an edge listener's admission name INFRA as before, so INFRA's record arrives and
// PRIV's does not.
func TestARoleClaimThatTheSessionsKeyDoesNotProveChangesNothing(t *testing.T) {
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
			{name: "the session's record names another person", want: http.StatusForbidden},
			{name: "no known-session store open", want: http.StatusServiceUnavailable, gone: true, prepare: func(t *testing.T, c *accessCase, _ *knownLeaderReads) func() {
				if err := c.rig.harness.client.JS().DeleteStream("KV_" + bus.KnownSessionBucket); err != nil {
					t.Fatalf("take the known sessions away: %v", err)
				}
				return func() {}
			}},
			{name: "the read of the session's record fails", want: http.StatusServiceUnavailable, prepare: func(_ *testing.T, _ *accessCase, reads *knownLeaderReads) func() {
				reads.arm(accessSession, func(context.Context, int) error {
					return errors.New("the leader of the known sessions does not answer")
				}, nil)
				return reads.disarm
			}},
		} {
			if listener.edge && row.gone {
				continue
			}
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

				c.requireHolder(t, accessRole, "")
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
// written its known-session record. The claim is answered 503 and takes no role, the registration is
// stored, and the entry, the record and an edge listener's admission name the registration's
// projects.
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
				requireStatus(t, claims[0], http.StatusServiceUnavailable, "the claim during the registration")
				c.requireHolder(t, accessRole, "")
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

// TestARegistrationThatOvertakesARoleClaimKeepsTheEdgesMemory: a registration of the session under
// another key adds INFRA. An edge listener's memory names INFRA already, and the entry not yet, when a
// role claim with the session's earlier projects passes its first check. The registration's entry
// lands before the claim's refresh, so the claim is refused by its second check. The memory names the
// registration's projects at that moment, and so do the entry, the record and the memory at the end.
func TestARegistrationThatOvertakesARoleClaimKeepsTheEdgesMemory(t *testing.T) {
	t.Parallel()
	c, _ := newClaimCase(t, true)
	entries := &bucketWriteProbe{}
	c.reopenSessions(t, entries.wrap)
	earlier, both := c.token("PRIV"), []string{"INFRA", "PRIV"}
	first := c.rig.subscribe(t, earlier, accessSession, c.topics("PRIV")...)
	requireStatus(t, first, http.StatusOK, "the session's first registration")
	proof := registrationProof(t, first)

	refreshes, lands := make(chan struct{}), make(chan struct{})
	claims := make(chan *httptest.ResponseRecorder, 1)
	var sent atomic.Int64
	var landed atomic.Bool
	var claim *httptest.ResponseRecorder
	var during []string
	entries.set(func() {
		entries.beforeSend = func(_, key string) error {
			if key != accessSession {
				return nil
			}
			switch sent.Add(1) {
			case 1:
				go func() { claims <- c.claimWith(t, c.rig.caller, earlier, accessSession) }()
				testwait.Receive(t, "the claim to refresh the session's entry", refreshes)
			case 2:
				close(refreshes)
				<-lands
			}
			return nil
		}
		entries.after = func(write observedBucketWrite) {
			if write.key != accessSession || !landed.CompareAndSwap(false, true) {
				return
			}
			close(lands)
			claim = testwait.Receive(t, "the claim's answer", claims)
			during, _ = c.rig.relays.delivery.admissions.of(accessSession)
		}
	})
	next := ciphertokentest.NewCaller(t)
	registered := c.registerProving(t, next, c.tokenOf(next, "eve@example.com", both...), proof, c.topics(both...)...)
	if claim == nil {
		t.Fatalf("UNKNOWN: no claim ran while the registration's entry landed: %d %s", registered.Code, registered.Body.String())
	}
	requireStatus(t, claim, http.StatusServiceUnavailable, "the claim that the registration overtook")
	c.requireHolder(t, accessRole, "")
	if !slices.Equal(during, both) {
		t.Errorf("as the claim was refused, the edge listener's memory named %v, want the registration's %v", during, both)
	}
	requireStatus(t, registered, http.StatusOK, "the registration under another key")
	want := recordedProjects{entry: both, admitted: both, record: both, entryKnown: true, recordKnown: true}
	if after := c.recorded(t, true); !after.same(want) {
		t.Errorf("after the registration the session's projects read %+v, want %+v", after, want)
	}
}

func (c *accessCase) keepForRole(t *testing.T, role string) contracts.Envelope {
	t.Helper()
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, "kept for "+role)
	kept, err := keepRoleMessage(*c.rig.deps.delivery, role, item, bus.ForwardKeep(item.Topic, bus.Keep{}))
	if err != nil || kept.sequence == 0 {
		t.Fatalf("keep a message for %s: stored at %d, %v", role, kept.sequence, err)
	}
	return item
}

func (c *accessCase) requireWaits(t *testing.T, role string) {
	t.Helper()
	awaitKeptHandoversIdle(t, c.rig.deps.delivery, role)
	lane := keptLane{role: role}
	head, err := readKeptLaneHead(testwait.Context(t), c.rig.harness.client, lane)
	if err != nil {
		t.Fatalf("read %s's kept lane: %v", role, err)
	}
	if !head.left {
		t.Fatalf("%s's cursor stands at %d and its last kept message at %d, want the message after the cursor", role, head.cursor.Kept, head.last)
	}
	c.requireNone(t)
}

func (c *accessCase) requireArrivesOnce(t *testing.T, role string, kept ...contracts.Envelope) {
	t.Helper()
	requireFrames(t, c.standIn.receive(t, len(kept)), kept...)
	awaitKeptHandoversIdle(t, c.rig.deps.delivery, role)
	sweepOnce(testwait.Context(t), *c.rig.deps.delivery)
	c.requireNone(t)
}

// TestAMessageThatThePublisherRuleRefusesHoldsBackNoLaneOfAPrivateRole: the holder of a role of PRIV has
// an entry that does not name PRIV. A message that names a publisher which did not send it stands on the
// role's lane before a genuine one. A sweep of a listener with the publisher rule on ends the first and
// stops at the second, and the holder gets that one once its entry names PRIV.
func TestAMessageThatThePublisherRuleRefusesHoldsBackNoLaneOfAPrivateRole(t *testing.T) {
	t.Parallel()
	c, reads := newClaimCase(t, false)
	c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
	c.register(t, http.StatusOK, c.token("INFRA"), c.topics("INFRA")...)
	c.requireNone(t)
	c.skipClaimHandovers(t)
	c.claimNotStored(t, reads)
	forged := newEnvelope("github", contracts.RoleTopicPrefix+accessRole, "forged")
	refused := sourceRuleStore(t, c.rig.harness.client, bus.KeptRoleSubject(accessRole), forged, "")
	kept := c.keepForRole(t, accessRole)
	checking := *c.rig.deps.delivery
	checking.client = sourceRuleClient(t, c.rig.url, true)

	sweepOnce(testwait.Context(t), checking)
	c.requireWaits(t, accessRole)
	head, err := readKeptLaneHead(testwait.Context(t), c.rig.harness.client, keptLane{role: accessRole})
	if err != nil || head.cursor.Kept != refused {
		t.Fatalf("the sweep left the lane's cursor at %d (%v), want it after the refused message at %d", head.cursor.Kept, err, refused)
	}

	requireStatus(t, c.private.claimAs(t, c.token("PRIV"), accessSession, accessRole), http.StatusOK, "the claim that names PRIV")
	sweepOnce(testwait.Context(t), checking)
	c.requireArrivesOnce(t, accessRole, kept)
}

// claimNotStored is a claim that takes accessRole with a token of PRIV, on a session whose entry the
// server refuses to store once the claim has refreshed it.
func (c *accessCase) claimNotStored(t *testing.T, reads *knownLeaderReads) {
	t.Helper()
	restore := func() {}
	reads.arm(accessSession, func(_ context.Context, n int) error {
		if n == 2 {
			restore = limitMessageSize(t, c.rig.relayRig, "KV_"+bus.SessionBucket, 1)
		}
		return nil
	}, nil)
	claim := c.claimWith(t, c.rig.caller, c.token("PRIV"), accessSession)
	reads.disarm()
	restore()
	requireStatus(t, claim, http.StatusRequestEntityTooLarge, "the claim that leaves the session's projects")
	c.requireHolder(t, accessRole, accessSession)
}

// TestAPrivateRolesKeptMessageWaitsUntilTheHoldersEntryNamesItsProject: a session of INFRA claims a
// role of the private project PRIV, and the claim lands without changing the session's projects. The
// role's kept message stays on its lane, and it arrives once when a claim or a registration of the
// session records PRIV.
func TestAPrivateRolesKeptMessageWaitsUntilTheHoldersEntryNamesItsProject(t *testing.T) {
	t.Parallel()
	for _, later := range []struct {
		name string
		act  func(*testing.T, *accessCase)
	}{
		{"a claim", func(t *testing.T, c *accessCase) {
			requireStatus(t, c.private.claimAs(t, c.token("PRIV"), accessSession, accessRole), http.StatusOK, "the claim that names PRIV")
		}},
		{"a registration", func(t *testing.T, c *accessCase) {
			c.register(t, http.StatusOK, c.token("PRIV"), c.topics("PRIV")...)
		}},
	} {
		t.Run(later.name, func(t *testing.T) {
			t.Parallel()
			c, reads := newClaimCase(t, false)
			c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
			c.register(t, http.StatusOK, c.token("INFRA"), c.topics("INFRA")...)
			c.requireNone(t)
			kept := c.keepForRole(t, accessRole)

			c.claimNotStored(t, reads)
			c.requireWaits(t, accessRole)

			later.act(t, c)
			c.requireArrivesOnce(t, accessRole, kept)
		})
	}
}

func (c *accessCase) skipClaimHandovers(t *testing.T) {
	t.Helper()
	c.rig.deps.delivery.takeoverFaults = &takeoverFaultHooks{}
	setTakeoverFaults(t, *c.rig.deps.delivery, takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
}

// withTheCopyOfNow opens another listener of the rig whose copy of the session entries stays as the
// bucket holds them now, with PRIV among the session's projects.
func (c *accessCase) withTheCopyOfNow(t *testing.T) func() listenerDeliveryHandlerConfig {
	t.Helper()
	copied, err := session.OpenSessionRegistry(t.Context(), c.rig.harness.client.Conn, session.WithSessionReplicas(1),
		session.WithSessionClock(c.rig.harness.sessionClock.Now))
	if err != nil {
		t.Fatalf("open the other listener's session registry: %v", err)
	}
	waitForSessions(t, copied)
	copied.StopWatch()
	return func() listenerDeliveryHandlerConfig {
		if entry, err := copied.Get(accessSession); err != nil || !slices.Contains(entry.Projects, "PRIV") {
			t.Fatalf("the other listener's copy holds %v of the session (%v), want PRIV among its projects", entry.Projects, err)
		}
		other := *c.rig.deps.delivery
		other.sessions = copied
		return other
	}
}

func (c *accessCase) besideDispatch() listenerDeliveryHandlerConfig {
	beside := *c.rig.deps.delivery
	beside.privateProjects = walkedPrivateProjects(config.Service{NoSessionConsumerGrant: true}, nil)
	return beside
}

// TestTheSweepLeavesAPrivateRolesKeptMessageUntilTheHoldersEntryNamesItsProject: a sweep leaves the
// messages on their lane while the holder's entry does not name PRIV, also on the listener beside
// Dispatch, which reads no list of private projects, and on one whose copy of the entry is from before
// the holder gave PRIV up. The next sweep once the entry names PRIV hands each over once, in the order
// they were kept.
func TestTheSweepLeavesAPrivateRolesKeptMessageUntilTheHoldersEntryNamesItsProject(t *testing.T) {
	t.Parallel()
	c, reads := newClaimCase(t, false)
	c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
	c.register(t, http.StatusOK, c.token("INFRA", "PRIV"), c.topics("INFRA")...)
	earlier := c.withTheCopyOfNow(t)
	c.register(t, http.StatusOK, c.token("INFRA"), c.topics("INFRA")...)
	c.requireNone(t)
	c.skipClaimHandovers(t)
	c.claimNotStored(t, reads)
	kept := []contracts.Envelope{c.keepForRole(t, accessRole), c.keepForRole(t, accessRole)}

	beside := c.besideDispatch()
	for name, cfg := range map[string]listenerDeliveryHandlerConfig{"ordinary": *c.rig.deps.delivery, "beside Dispatch": beside, "with an earlier copy": earlier()} {
		t.Log("a sweep of the listener:", name)
		sweepOnce(testwait.Context(t), cfg)
		c.requireWaits(t, accessRole)
	}

	requireStatus(t, c.private.claimAs(t, c.token("PRIV"), accessSession, accessRole), http.StatusOK, "the claim that names PRIV")
	sweepOnce(testwait.Context(t), beside)
	c.requireArrivesOnce(t, accessRole, kept...)
}

// TestTheListenerBesideDispatchLeavesAPublicRolesKeptMessageToAnotherListener: a session of INFRA
// holds a role of the public project OSS. The listener beside Dispatch, which reads no list of private
// projects, leaves the role's kept message on its lane, and the next sweep of an ordinary listener
// hands it over once.
func TestTheListenerBesideDispatchLeavesAPublicRolesKeptMessageToAnotherListener(t *testing.T) {
	t.Parallel()
	const role = "OSS.access-reviewer"
	c, _ := newClaimCase(t, false)
	c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
	c.register(t, http.StatusOK, c.token("INFRA"), c.topics("INFRA")...)
	c.requireNone(t)
	c.skipClaimHandovers(t)
	c.private.read(t)
	requireStatus(t, c.private.claimAs(t, c.token("INFRA"), accessSession, role), http.StatusOK, "the claim of "+role)
	kept := c.keepForRole(t, role)

	sweepOnce(testwait.Context(t), c.besideDispatch())
	c.requireWaits(t, role)

	sweepOnce(testwait.Context(t), *c.rig.deps.delivery)
	c.requireArrivesOnce(t, role, kept)
}

// TestAPublicRolesKeptMessageReachesAHolderWhoseEntryDoesNotNameItsProject: a session of INFRA claims
// a role of the public project OSS, or one of no project, and the role's kept message arrives.
func TestAPublicRolesKeptMessageReachesAHolderWhoseEntryDoesNotNameItsProject(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"OSS.access-reviewer", "access-reviewer"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			c, _ := newClaimCase(t, false)
			c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
			c.register(t, http.StatusOK, c.token("INFRA"), c.topics("INFRA")...)
			c.requireNone(t)
			kept := c.keepForRole(t, role)
			c.private.read(t)
			requireStatus(t, c.private.claimAs(t, c.token("INFRA"), accessSession, role), http.StatusOK, "the claim of "+role)
			c.requireArrivesOnce(t, role, kept)
		})
	}
}

func (c *accessCase) requireHolder(t *testing.T, role, want string) {
	t.Helper()
	held, err := c.rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), role)
	if err != nil || held.HolderSessionID != want {
		t.Fatalf("after the claim %q holds %s, %v; want %q", held.HolderSessionID, role, err, want)
	}
}

// TestAControllersNoticesLeaveItsFormerHolderWithAClaimThatIsNotAnswered200: a claim takes a
// controller's role from another session and lands, and its answer is an error, since its projects
// could not be stored on the session's known-session record. A notice published after the answer does
// not reach the former holder.
func TestAControllersNoticesLeaveItsFormerHolderWithAClaimThatIsNotAnswered200(t *testing.T) {
	t.Parallel()
	const former, role, lane = "ses_access_former", "legion-access-controller", "notifications.legion.access.controller"
	c, _ := newClaimCase(t, false)
	standIn := startSessionStandIn(t, c.rig.url, former, answerDone)
	holder := c.rig.personToken(former, "PRIV")
	claims := func(token, sessionID string) *httptest.ResponseRecorder {
		return c.rig.call(t, http.MethodPost, token, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role))
	}
	requireStatus(t, c.rig.subscribe(t, holder, former), http.StatusOK, "the former holder's registration")
	requireStatus(t, claims(holder, former), http.StatusOK, "the former holder's claim")
	requireStatus(t, c.rig.subscribe(t, holder, former, lane), http.StatusOK, "the former holder's registration for its notices")
	noticed, _ := c.rig.storeEvent(t, lane)
	requireFrames(t, standIn.receive(t, 1), noticed)
	c.register(t, http.StatusOK, c.token("INFRA", "PRIV"), c.topics("INFRA", "PRIV")...)

	restore := limitMessageSize(t, c.rig.relayRig, "KV_"+bus.KnownSessionBucket, 1)
	claim := claims(c.token("PRIV"), accessSession)
	restore()
	requireStatus(t, claim, http.StatusRequestEntityTooLarge, "the claim that takes the role")
	c.requireHolder(t, role, accessSession)

	c.rig.storeEvent(t, lane)
	c.rig.noneThroughMarker(t, standIn, former)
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
	c.rig.relays.delivery.admissions.admitUnstored(accessSession, []string{"PRIV"})()
	c.requireFollows(t, event)
}

// TestAnEdgeKeepsTheProjectsOfARegistrationThatOvertakesARoleClaim: right after a claim's read of the
// session's record, before the claim refreshes the entry or after, the session registers again, by its
// proof under another key or by its own key. The projects recorded and admitted are those of that
// registration, not the claim's, and the session goes on following a repository of theirs.
func TestAnEdgeKeepsTheProjectsOfARegistrationThatOvertakesARoleClaim(t *testing.T) {
	t.Parallel()
	const event = "notifications.github.acme.priv.>"
	underAnotherKey := func(t *testing.T, c *accessCase, projects []string) (*ciphertokentest.Caller, string) {
		key := ciphertokentest.NewCaller(t)
		return key, c.tokenOf(key, "eve@example.com", projects...)
	}
	for _, row := range []struct {
		name     string
		read     int
		claimed  int
		projects []string
		by       func(*testing.T, *accessCase, []string) (*ciphertokentest.Caller, string)
	}{
		{"before the refresh, by the proof under another key", 1, http.StatusForbidden, []string{"INFRA"}, underAnotherKey},
		{"after the refresh, by the proof under another key", 2, http.StatusOK, []string{"INFRA"}, underAnotherKey},
		{"after the refresh, by the session's own key", 2, http.StatusOK, []string{"INFRA", "PRIV"}, func(_ *testing.T, c *accessCase, projects []string) (*ciphertokentest.Caller, string) {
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
			requireStatus(t, c.claimWith(t, c.rig.caller, claim, accessSession), row.claimed, "the claim")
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

// TestAnEdgeKeepsTheAdmissionOfANewerRegistration: a session registers again while an older request of
// its own still runs: a claim that has written its projects on the session's entry, or a registration
// that is refused for a topic. The entry and the edge listener's admission name the projects of the
// newer registration, and a record of one arrives.
func TestAnEdgeKeepsTheAdmissionOfANewerRegistration(t *testing.T) {
	t.Parallel()
	newer := []string{"INFRA", "PRIV"}
	for _, row := range []struct {
		name   string
		status int
		during func(entries *bucketWriteProbe, overtake func())
		older  func(*testing.T, *accessCase) *httptest.ResponseRecorder
	}{
		{"than a claim that has written the entry", http.StatusOK, func(entries *bucketWriteProbe, overtake func()) {
			entries.answer = func(write observedBucketWrite) error {
				if write.key == accessSession && strings.Contains(string(write.value), `"projects":["OSS"]`) {
					overtake()
				}
				return nil
			}
		}, func(t *testing.T, c *accessCase) *httptest.ResponseRecorder {
			return c.rig.call(t, http.MethodPost, c.token("OSS"), "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":"OSS.access-reviewer"}`, accessSession))
		}},
		{"than a registration that is refused", http.StatusForbidden, func(entries *bucketWriteProbe, overtake func()) {
			entries.beforeUpdate = func(key string) {
				if key == accessSession {
					overtake()
				}
			}
		}, func(t *testing.T, c *accessCase) *httptest.ResponseRecorder {
			return c.rig.subscribe(t, c.token("INFRA"), accessSession, c.topics("INFRA", "PRIV")...)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var c *accessCase
			var token string
			var armed atomic.Bool
			var overtaking *httptest.ResponseRecorder
			entries := &bucketWriteProbe{}
			row.during(entries, func() {
				if armed.CompareAndSwap(true, false) {
					c.rig.harness.sessionClock.Advance(time.Millisecond)
					overtaking = c.rig.subscribe(t, token, accessSession, c.topics(newer...)...)
				}
			})
			c = newSwapCase(t, session.WithSessionBucketWrap(entries.wrap))
			c.rig.deps.known = openKnownSessionsOn(t, c.rig.harness.client.Conn, time.Now)
			token = c.token(newer...)
			c.register(t, http.StatusOK, c.token("INFRA", "OSS"), c.topics("INFRA", "OSS")...)
			c.requireNone(t)

			armed.Store(true)
			older := row.older(t, c)
			if overtaking == nil {
				t.Fatalf("UNKNOWN: no registration ran during the older request, which answered %d %s", older.Code, older.Body)
			}
			requireStatus(t, overtaking, http.StatusOK, "the newer registration")
			requireStatus(t, older, row.status, "the older request")

			if after := c.recorded(t, true); !slices.Equal(after.entry, newer) || !slices.Equal(after.admitted, newer) {
				t.Fatalf("after both the session's projects read %+v, want %v on its entry and its admission", after, newer)
			}
			stored := c.record(t, "PRIV", true)
			requireFrames(t, c.standIn.receive(t, 1), stored)
			c.requireNone(t)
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

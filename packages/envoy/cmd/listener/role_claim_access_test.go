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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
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
			endNoRead(c, reads)
			claim := c.claimWith(t, c.rig.caller, c.token("PRIV"), accessSession)
			reads.disarm()
			requireStatus(t, claim, http.StatusServiceUnavailable, "the claim whose read of the session's record does not answer")
			c.requireHolds(t, accessRole)
		})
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

type unrecordedClaim struct {
	name   string
	status int
	claim  func(*testing.T, *accessCase, *knownLeaderReads) *httptest.ResponseRecorder
}

func unrecordedClaims() []unrecordedClaim {
	claimWhoseSecondRead := func(answers func(*testing.T, *accessCase) (restore func(), err error)) func(*testing.T, *accessCase, *knownLeaderReads) *httptest.ResponseRecorder {
		return func(t *testing.T, c *accessCase, reads *knownLeaderReads) *httptest.ResponseRecorder {
			t.Helper()
			restore := func() {}
			reads.arm(accessSession, func(_ context.Context, n int) (err error) {
				if n == 2 {
					restore, err = answers(t, c)
				}
				return err
			}, nil)
			claim := c.claimWith(t, c.rig.caller, c.token("PRIV"), accessSession)
			reads.disarm()
			restore()
			return claim
		}
	}
	return []unrecordedClaim{
		{"the second read of the session's record fails", http.StatusServiceUnavailable, claimWhoseSecondRead(func(*testing.T, *accessCase) (func(), error) {
			return func() {}, bus.ErrPublishDenied
		})},
		{"the projects are not stored", http.StatusRequestEntityTooLarge, claimWhoseSecondRead(func(t *testing.T, c *accessCase) (func(), error) {
			return limitMessageSize(t, c.rig.relayRig, "KV_"+bus.SessionBucket, 1), nil
		})},
		{"the token does not prove the session's key", http.StatusOK, func(t *testing.T, c *accessCase, _ *knownLeaderReads) *httptest.ResponseRecorder {
			other := ciphertokentest.NewCaller(t)
			return c.claimWith(t, other, c.tokenOf(other, "eve@example.com", "PRIV"), accessSession)
		}},
	}
}

// TestAPrivateRolesKeptMessageWaitsUntilTheHoldersEntryNamesItsProject: a session of INFRA claims a
// role of the private project PRIV, and the claim lands without changing the session's projects. The
// role's kept message stays on its lane, and it arrives once when a claim or a registration of the
// session records PRIV.
func TestAPrivateRolesKeptMessageWaitsUntilTheHoldersEntryNamesItsProject(t *testing.T) {
	t.Parallel()
	for _, way := range unrecordedClaims() {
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
			t.Run(way.name+", then "+later.name, func(t *testing.T) {
				t.Parallel()
				c, reads := newClaimCase(t, false)
				c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
				c.register(t, http.StatusOK, c.token("INFRA"), c.topics("INFRA")...)
				c.requireNone(t)
				kept := c.keepForRole(t, accessRole)

				requireStatus(t, way.claim(t, c, reads), way.status, "the claim that leaves the session's projects")
				c.requireHolds(t, accessRole)
				c.requireWaits(t, accessRole)

				later.act(t, c)
				c.requireArrivesOnce(t, accessRole, kept)
			})
		}
	}
}

func (c *accessCase) skipClaimHandovers(t *testing.T) {
	t.Helper()
	c.rig.deps.delivery.takeoverFaults = &takeoverFaultHooks{}
	setTakeoverFaults(t, *c.rig.deps.delivery, takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
}

func (c *accessCase) besideDispatch() listenerDeliveryHandlerConfig {
	beside := *c.rig.deps.delivery
	beside.privateProjects = walkedPrivateProjects(config.Service{NoSessionConsumerGrant: true}, nil)
	return beside
}

// TestTheSweepLeavesAPrivateRolesKeptMessageUntilTheHoldersEntryNamesItsProject: a sweep leaves the
// messages on their lane while the holder's entry does not name PRIV, also on the listener beside
// Dispatch, which reads no list of private projects, and the next sweep once the entry names PRIV
// hands each over once, in the order they were kept.
func TestTheSweepLeavesAPrivateRolesKeptMessageUntilTheHoldersEntryNamesItsProject(t *testing.T) {
	t.Parallel()
	c, _ := newClaimCase(t, false)
	c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
	c.register(t, http.StatusOK, c.token("INFRA"), c.topics("INFRA")...)
	c.requireNone(t)
	c.skipClaimHandovers(t)
	other := ciphertokentest.NewCaller(t)
	requireStatus(t, c.claimWith(t, other, c.tokenOf(other, "eve@example.com", "PRIV"), accessSession), http.StatusOK, "the claim that leaves the session's projects")
	kept := []contracts.Envelope{c.keepForRole(t, accessRole), c.keepForRole(t, accessRole)}

	beside := c.besideDispatch()
	for name, cfg := range map[string]listenerDeliveryHandlerConfig{"ordinary": *c.rig.deps.delivery, "beside Dispatch": beside} {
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

func endNoRead(c *accessCase, reads *knownLeaderReads) {
	clock := c.rig.harness.sessionClock
	onStillClock(c.rig.deps, clock)
	reads.arm(accessSession, func(ctx context.Context, _ int) error {
		for ctx.Err() == nil {
			clock.Advance(sendRequestBound(handoverReadBound))
		}
		return ctx.Err()
	}, nil)
}

func (c *accessCase) requireHolds(t *testing.T, role string) {
	t.Helper()
	held, err := c.rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), role)
	if err != nil || held.HolderSessionID != accessSession {
		t.Fatalf("after the claim %q holds %s, %v; want %q", held.HolderSessionID, role, err, accessSession)
	}
}

// TestAControllersNoticesLeaveItsFormerHolderWithAClaimThatIsNotAnswered200: a claim takes a
// controller's role from another session and lands, and its answer is an error, since the session's
// record did not answer or the claim's projects could not be stored on it. A notice published after
// the answer does not reach the former holder.
func TestAControllersNoticesLeaveItsFormerHolderWithAClaimThatIsNotAnswered200(t *testing.T) {
	t.Parallel()
	const former, role, lane = "ses_access_former", "legion-access-controller", "notifications.legion.access.controller"
	for _, row := range []struct {
		name   string
		status int
		fail   func(*testing.T, *accessCase, *knownLeaderReads) (restore func())
	}{
		{"the session's record does not answer", http.StatusServiceUnavailable, func(_ *testing.T, c *accessCase, reads *knownLeaderReads) func() {
			endNoRead(c, reads)
			return reads.disarm
		}},
		{"the projects are not stored", http.StatusRequestEntityTooLarge, func(t *testing.T, c *accessCase, _ *knownLeaderReads) func() {
			return limitMessageSize(t, c.rig.relayRig, "KV_"+bus.KnownSessionBucket, 1)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c, reads := newClaimCase(t, false)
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

			restore := row.fail(t, c, reads)
			claim := claims(c.token("PRIV"), accessSession)
			restore()
			requireStatus(t, claim, row.status, "the claim that takes the role")
			c.requireHolds(t, role)

			c.rig.storeEvent(t, lane)
			c.rig.noneThroughMarker(t, standIn, former)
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

type projectSwap struct {
	answered chan *httptest.ResponseRecorder
	release  func()
}

const sharedEvents = "notifications.github.acme.pub.>"

func newSwapCase(t *testing.T, sessionOptions ...session.SessionRegistryOption) *accessCase {
	t.Helper()
	url := testnats.URL(t)
	c := &accessCase{rig: newEdgeRigServingOn(t, []string{"INFRA", "OSS", "PRIV"},
		newRelayRigUnownedOnAs(t, relayRigClient(t, url), url, relayPauseFirst, relayPauseMax, nil, sessionOptions...),
		func(relays *sessionRelays) { relays.nakDelay = 20 * time.Millisecond })}
	onStillClock(c.rig.deps, c.rig.harness.sessionClock)
	c.serveSharedRepository()
	c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
	return c
}

func (c *accessCase) serveSharedRepository() {
	c.rig.repositories.serve("INFRA", "OSS", "PRIV")
	c.rig.repositories.answer("INFRA", "acme/pub")
	c.rig.repositories.answer("OSS", "acme/oss")
}

func (c *accessCase) registerForSwap(t *testing.T) {
	t.Helper()
	c.register(t, http.StatusOK, c.token("INFRA", "OSS"), append(c.topics("INFRA", "OSS"), sharedEvents)...)
	c.requireNone(t)
}

func (c *accessCase) startSwap(t *testing.T, listener *accessCase) *projectSwap {
	t.Helper()
	swap := &projectSwap{answered: make(chan *httptest.ResponseRecorder, 1), release: listener.rig.repositories.hold()}
	t.Cleanup(swap.release)
	token := c.token("OSS", "PRIV")
	go func() {
		swap.answered <- listener.rig.subscribe(t, token, accessSession, append(c.topics("OSS", "PRIV"), sharedEvents)...)
	}()
	return swap
}

func (c *accessCase) swapThrough(t *testing.T, listener *accessCase) *projectSwap {
	t.Helper()
	swap := c.startSwap(t, listener)
	testwait.Eventually(t, "the registration to narrow the session's projects", func() bool {
		entry, err := c.rig.deps.sessions.Get(accessSession)
		return err == nil && slices.Equal(entry.Projects, []string{"OSS"})
	})
	return swap
}

func (c *accessCase) anotherEdge(t *testing.T, machine string) *accessCase {
	t.Helper()
	other := &accessCase{standIn: c.standIn, rig: newEdgeRigServingOn(t, c.rig.projects,
		newRelayRigUnownedOn(t, relayRigClient(t, c.rig.url), c.rig.url, relayPauseFirst, relayPauseMax),
		func(relays *sessionRelays) { relays.machineID, relays.nakDelay = machine, 20*time.Millisecond })}
	onStillClock(other.rig.deps, other.rig.harness.sessionClock)
	other.serveSharedRepository()
	other.rig.relays.setOwned(machine != c.rig.relays.machineID)
	other.rig.broker, other.rig.caller = c.rig.broker, c.rig.caller
	routes, logger := http.NewServeMux(), other.rig.harness.config.logger
	registerV1Routes(routes, other.rig.deps, machine, logger)
	other.rig.handler = apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, c.rig.broker), edgeProjects: other.rig.projects, logger: logger}, routes)
	return other
}

func (c *accessCase) consumer(t *testing.T) *jetstream.ConsumerInfo {
	t.Helper()
	info, err := c.rig.deps.consumers.consumers.Info(testwait.Context(t), accessSession)
	if err != nil {
		t.Fatalf("read the session's consumer: %v", err)
	}
	return info
}

func (c *accessCase) observeAcknowledgement(t *testing.T, other *accessCase) func(*testing.T, uint64) {
	t.Helper()
	unlock := c.rig.deps.consumers.locks.lock(accessSession)
	defer unlock()
	unlockOther := other.rig.deps.consumers.locks.lock(accessSession)
	defer unlockOther()
	info := c.consumer(t)
	conn := c.rig.harness.client.Conn
	sub, err := conn.SubscribeSync("$JS.EVENT.METRIC.CONSUMER.ACK." + bus.Stream + "." + info.Name)
	if err != nil {
		t.Fatalf("subscribe to the session consumer's acknowledgements: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the acknowledgement subscription: %v", err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream to sample the session consumer's acknowledgements: %v", err)
	}
	cfg := info.Config
	cfg.SampleFrequency = "100%"
	if _, err := js.UpdateConsumer(testwait.Context(t), bus.Stream, cfg); err != nil {
		t.Fatalf("sample every acknowledgement of the session consumer: %v", err)
	}
	return func(t *testing.T, seq uint64) {
		t.Helper()
		msg, err := sub.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("receive the session consumer's acknowledgement of sequence %d: %v", seq, err)
		}
		var acknowledged struct {
			StreamSeq uint64 `json:"stream_seq"`
		}
		if err := json.Unmarshal(msg.Data, &acknowledged); err != nil {
			t.Fatalf("decode the session consumer's acknowledgement: %v", err)
		}
		if acknowledged.StreamSeq != seq {
			t.Fatalf("the session consumer acknowledged sequence %d, want %d", acknowledged.StreamSeq, seq)
		}
	}
}

func (c *accessCase) storeWaiting(t *testing.T) contracts.Envelope {
	t.Helper()
	before := c.consumer(t).Delivered.Consumer
	stored := c.rig.storeGithubEvent(t, "acme/pub", "pr.9")
	testwait.Eventually(t, "the event to reach the relay", func() bool { return c.consumer(t).Delivered.Consumer > before })
	c.requireWaiting(t)
	return stored
}

func (c *accessCase) requireWaiting(t *testing.T) {
	t.Helper()
	before := c.consumer(t).Delivered.Consumer
	judged := testwait.Until(t, "the relay to judge the event again", func() (*jetstream.ConsumerInfo, bool) {
		info := c.consumer(t)
		return info, info.NumAckPending == 0 || info.Delivered.Consumer > before+1
	})
	if judged.NumAckPending == 0 {
		t.Fatalf("the relay ended the event of acme/pub while the registration still ran, so the session never gets it")
	}
}

func (c *accessCase) awaitEnded(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the relay to end every message of the session", func() bool {
		info := c.consumer(t)
		return info.NumPending == 0 && info.NumAckPending == 0
	})
}

// TestAnEdgeKeepsAGithubEventWhileARegistrationSwapsAProject: an event of a repository that the
// project a session loses and the one it gains share arrives between the two. It waits until the
// registration has ended. The session then gets it once, and nothing of the session waits longer,
// or, where the registration failed and left it the project it kept alone, not at all.
func TestAnEdgeKeepsAGithubEventWhileARegistrationSwapsAProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		fails  int
	}{{"the registration is stored", http.StatusOK, 0}, {"the registration fails", http.StatusServiceUnavailable, http.StatusServiceUnavailable}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newSwapCase(t)
			c.registerForSwap(t)
			swap := c.swapThrough(t, c)
			stored := c.storeWaiting(t)
			c.rig.repositories.failWith(row.fails)
			swap.release()
			requireStatus(t, testwait.Receive(t, "the registration's answer", swap.answered), row.status, "the registration that swaps INFRA for PRIV")

			if row.status == http.StatusOK {
				frames := c.standIn.receive(t, 1)
				requireFrames(t, frames, stored)
				requireFrameGap(t, frames[0], false)
				if entry, err := c.rig.deps.sessions.Get(accessSession); err != nil || c.rig.deps.sessions.Narrowing(entry) {
					t.Errorf("after the registration the entry reads as one that a registration still changes, until %d, %v", entry.NarrowedUntil, err)
				}
			} else {
				c.endNarrowing()
				testwait.Eventually(t, "the relay to withhold the event by the project that the session kept", func() bool {
					return c.rig.withheld(t, withheldNotInProject) == 1
				})
			}
			c.requireNone(t)
		})
	}
}

// TestAnEdgeKeepsAWaitingGithubEventWhileARegistrationNarrowsItsAdmission: a refusal through another
// listener left the entry OSS alone, so an event of a repository of INFRA waits at the edge that
// admitted INFRA and OSS. A registration there swaps INFRA for PRIV, which shares the repository. It
// takes no project from the entry, and the event waits on before and after its write of the entry.
// The session gets it once the registration has ended.
func TestAnEdgeKeepsAWaitingGithubEventWhileARegistrationNarrowsItsAdmission(t *testing.T) {
	t.Parallel()
	var swapping atomic.Bool
	writing, write := make(chan struct{}), make(chan struct{})
	goOn := sync.OnceFunc(func() { close(write) })
	entries := &bucketWriteProbe{beforeUpdate: func(key string) {
		if key == accessSession && swapping.CompareAndSwap(true, false) {
			close(writing)
			<-write
		}
	}}
	c := newSwapCase(t, session.WithSessionBucketWrap(entries.wrap))
	t.Cleanup(goOn)
	c.registerForSwap(t)
	if _, mark, err := c.rig.deps.sessions.NarrowCredentialWithin(t.Context(), accessSession, []string{"OSS"}, 0, false); err != nil || mark == 0 {
		t.Fatalf("the other listener's narrowing: mark %d, %v", mark, err)
	}
	stored := c.storeWaiting(t)

	swapping.Store(true)
	asked := c.rig.repositories.calls.Load()
	swap := c.startSwap(t, c)
	testwait.Receive(t, "the registration to write the entry", writing)
	c.requireWaiting(t)
	goOn()
	testwait.Eventually(t, "the registration to wait for a repository answer", func() bool { return c.rig.repositories.calls.Load() > asked })
	c.requireWaiting(t)

	swap.release()
	requireStatus(t, testwait.Receive(t, "the registration's answer", swap.answered), http.StatusOK, "the registration that swaps INFRA for PRIV")
	requireFrames(t, c.standIn.receive(t, 1), stored)
	c.requireNone(t)
}

// TestAnEdgeKeepsATopicWhileARegistrationSwapsAProject: the pass that removes the topics of a
// repository no project of the session works in runs between the two, and the session goes on
// following the repository they share.
func TestAnEdgeKeepsATopicWhileARegistrationSwapsAProject(t *testing.T) {
	t.Parallel()
	c := newSwapCase(t)
	c.registerForSwap(t)
	swap := c.swapThrough(t, c)
	c.requireFollows(t, sharedEvents)
	swap.release()
	requireStatus(t, testwait.Receive(t, "the registration's answer", swap.answered), http.StatusOK, "the registration that swaps INFRA for PRIV")
}

// TestAnEdgeKeepsAGithubEventWhileARegistrationRunsThroughAnotherListener: the session once
// registered through an edge listener with OSS, and later through another one with INFRA and OSS. A
// registration through the other swaps INFRA for PRIV, and an event of a repository that INFRA and
// PRIV share reaches the first, which relays the session: as another replica of the same machine, or
// since a claim with the older token moved the relay there. That claim is refused, or it lands and
// the event comes before it has recorded its projects. Once it records them, the first listener
// delivers the event and the server processes its acknowledgement while the registration still
// waits. In the other rows the event waits for the registration to end. The session goes on
// following the repository.
func TestAnEdgeKeepsAGithubEventWhileARegistrationRunsThroughAnotherListener(t *testing.T) {
	t.Parallel()
	const role, peer = "INFRA.access-reviewer", "ses_access_peer"
	for _, row := range []struct {
		name, machine string
		claim         int
	}{
		{"of the same machine", "test-machine", 0},
		{"of another machine, and a claim is refused", "another-machine", http.StatusConflict},
		{"of another machine, and a claim lands", "another-machine", http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c, reads := newSwapCase(t), &knownLeaderReads{}
			c.rig.deps.known = openKnownSessionsOn(t, c.rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(reads.wrap))
			reads.open(t, c.rig.url)
			other := c.anotherEdge(t, row.machine)
			other.rig.deps.known = openKnownSessionsOn(t, other.rig.harness.client.Conn, time.Now)
			claims := func(token, sessionID string) *httptest.ResponseRecorder {
				return c.rig.call(t, http.MethodPost, token, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, sessionID, role))
			}
			if row.claim == http.StatusConflict {
				token := c.rig.personToken(peer, "INFRA")
				requireStatus(t, c.rig.subscribe(t, token, peer), http.StatusOK, "the peer's registration")
				requireStatus(t, claims(token, peer), http.StatusOK, "the peer's claim")
			}
			c.register(t, http.StatusOK, c.token("OSS"), c.topics("OSS")...)
			older := c.token("INFRA", "OSS")
			other.register(t, http.StatusOK, older, append(c.topics("INFRA", "OSS"), sharedEvents)...)
			c.rig.tick(t)

			swap := c.swapThrough(t, other)
			var stored contracts.Envelope
			var frames []relayedFrame
			if row.claim == http.StatusOK {
				landed, record, claimed := make(chan struct{}), make(chan struct{}), make(chan *httptest.ResponseRecorder, 1)
				goOn := sync.OnceFunc(func() { close(record) })
				t.Cleanup(goOn)
				reads.arm(accessSession, func(_ context.Context, n int) error {
					if n == 2 {
						close(landed)
						<-record
					}
					return nil
				}, nil)
				go func() { claimed <- claims(older, accessSession) }()
				testwait.Receive(t, "the claim to land", landed)
				stored = c.storeWaiting(t)
				acknowledged := c.observeAcknowledgement(t, other)
				goOn()
				requireStatus(t, testwait.Receive(t, "the claim's answer", claimed), row.claim, "the claim with the older token")
				frames = c.standIn.receive(t, 1)
				if got := frames[0].listener(); got != c.rig.relays.inbox {
					t.Fatalf("the event arrived through listener %q, want the claiming listener %q while the registration still waits", got, c.rig.relays.inbox)
				}
				acknowledged(t, frames[0].seq)
			} else {
				if row.claim != 0 {
					requireStatus(t, claims(older, accessSession), row.claim, "the claim with the older token")
				}
				stored = c.storeWaiting(t)
			}
			c.requireFollows(t, sharedEvents)

			swap.release()
			requireStatus(t, testwait.Receive(t, "the registration's answer", swap.answered), http.StatusOK, "the registration that swaps INFRA for PRIV")
			if row.machine == "test-machine" {
				c.register(t, http.StatusOK, c.token("OSS", "PRIV"), append(c.topics("OSS", "PRIV"), sharedEvents)...)
			}
			if row.claim != http.StatusOK {
				frames = c.standIn.receive(t, 1)
			}
			requireFrames(t, frames, stored)
			requireFrameGap(t, frames[0], false)
			c.requireNone(t)
		})
	}
}

// TestAnEdgesClockDecidesOnlyHowLongAnEventWaits: a registration through one edge listener swaps
// INFRA for PRIV while another one relays the session, and their clocks differ by more than the
// registration may take. Where the relay's runs ahead, it ends an event of a repository that the two
// projects share while the registration still runs. Where it runs behind, the event waits longer
// once the registration has failed. A record of INFRA reaches the session in neither, and the
// events after the next registration arrive.
func TestAnEdgesClockDecidesOnlyHowLongAnEventWaits(t *testing.T) {
	t.Parallel()
	const skew = time.Minute
	for _, row := range []struct {
		name          string
		ahead, behind time.Duration
		status        int
	}{
		{"it runs ahead", skew, 0, http.StatusOK},
		{"it runs behind", 0, skew, http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newSwapCase(t)
			other := c.anotherEdge(t, "test-machine")
			c.rig.harness.sessionClock.Advance(row.ahead)
			other.rig.harness.sessionClock.Advance(row.behind)
			c.register(t, http.StatusOK, c.token("OSS"), c.topics("OSS")...)
			other.register(t, http.StatusOK, c.token("INFRA", "OSS"), append(c.topics("INFRA", "OSS"), sharedEvents)...)
			c.rig.tick(t)

			swap := c.swapThrough(t, other)
			c.record(t, "INFRA", true)
			c.requireNone(t)
			if row.status == http.StatusOK {
				c.rig.storeGithubEvent(t, "acme/pub", "pr.9")
				c.awaitEnded(t)
				c.requireNone(t)
			} else {
				c.storeWaiting(t)
				other.rig.repositories.failWith(row.status)
			}
			swap.release()
			requireStatus(t, testwait.Receive(t, "the registration's answer", swap.answered), row.status, "the registration that swaps INFRA for PRIV")
			if row.status != http.StatusOK {
				c.endNarrowing()
				c.awaitGivenBack(t, 2)
				c.rig.harness.sessionClock.Advance(2 * skew)
				c.awaitEnded(t)
				c.requireNone(t)
			}

			c.register(t, http.StatusOK, c.token("OSS", "PRIV"), append(c.topics("OSS", "PRIV"), sharedEvents)...)
			later := c.rig.storeGithubEvent(t, "acme/pub", "pr.10")
			requireFrames(t, c.standIn.receive(t, 1), later)
			c.requireNone(t)
		})
	}
}

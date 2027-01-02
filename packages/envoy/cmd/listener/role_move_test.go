//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const (
	keptMessages = "notifications.envoy.kept."
	keptCutoffs  = keptMessages + "cutoff."
)

func (r *sidesRig) moves(t *testing.T, to roles.Group) {
	t.Helper()
	leaves := roles.GroupService
	if to.Side == roles.GroupService {
		leaves = roles.GroupListener
	}
	r.leaves(t, leaves, to)
}

func (r *sidesRig) leaves(t *testing.T, leaves roles.GroupSide, to roles.Group) {
	t.Helper()
	js, err := r.admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	small := onListener(sidesSmall)
	rolestoretest.Serve(t, r.admin, small, movingFrom(leaves))
	stopped, err := js.GetLastMsg("KV_"+bus.RoleGroupsBucket, "$KV."+bus.RoleGroupsBucket+"."+bus.RoleGroupRest)
	if err != nil {
		t.Fatal(err)
	}
	group, err := roles.DecodeGroup(bus.RoleGroupRest, stopped.Data)
	if err != nil {
		t.Fatal(err)
	}
	holders, cutoff := bus.RoleLeasesBucket, contracts.CutoffValue(group.Number)
	if leaves == roles.GroupListener {
		holders = bus.RoleClaimBucket
		for number := range uint64(topology.RoleMailStreams) {
			if _, err := js.Publish(contracts.KeptCutoffSubject(contracts.CutoffRest, number), cutoff); err != nil {
				t.Fatal(err)
			}
		}
	}
	rolestoretest.Put(t, r.admin, holders, contracts.CutoffKey(contracts.CutoffRest), cutoff)
	rolestoretest.Serve(t, r.admin, small, to)
}

func (r *sidesRig) movesToTheService(t *testing.T, held bool) {
	t.Helper()
	r.moves(t, onService())
	r.stop()
	r.startService(t)
	if held {
		r.claimsDirectly(t, sidesHolder, sidesRole)
	}
}

func (r *sidesRig) carriesTheHolder(t *testing.T, session string) {
	t.Helper()
	role, err := rolelease.ParseRole(sidesRole)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := rolelease.EncodeLease(rolelease.Lease{
		Role: role, Epoch: r.claimAtListener(t, sidesRole).BoundEpoch + 1,
		Holder: &rolelease.Holder{
			Session: session, Process: "epoch-1", Sees: rolelease.Visibility{Known: true, Projects: []string{role.Project}}, ClaimedAt: time.Now(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := presence.Write(testwait.Context(t), r.admin, session, native.Presence{SessionID: session, ClientInstanceID: "epoch-1"}); err != nil {
		t.Fatal(err)
	}
	rolestoretest.Put(t, r.admin, bus.RoleLeasesBucket, role.Key(), lease)
}

func (r *sidesRig) awaitKeptCall(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "a call to wait for the end of the stop", func() bool {
		calls, _ := r.deps.sides.keptNow()
		return calls == 1
	})
}

func TestAMessageThatIsStoredLateReachesTheSideThatServesItsRoleByNow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		held   bool
		status int
	}{{"held", true, http.StatusOK}, {"free", false, http.StatusAccepted}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), onListener())
			holder, sender := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
			if row.held {
				rig.takes(t, holder, sidesHolder, sidesRole)
			}
			rig.awaitHandoverIdle(t, sidesRole)
			sides, moved := rig.deps.sides, false
			last := sides.last
			sides.last = func(ctx context.Context, stream, subject string) (bus.StreamValue, error) {
				value, err := last(ctx, stream, subject)
				if stream == bus.Stream && !moved {
					moved = true
					rig.movesToTheService(t, row.held)
				}
				return value, err
			}
			before := rig.storedByTheListener(t)
			requireStatus(t, rig.publish(t, sender, sidesOther, sidesRole, "late"), row.status, "a send whose role moves before it is stored")
			if !moved {
				t.Fatal("UNKNOWN: the send asked for no cutoff of the log, so the role never moved")
			}
			after := rig.storedByTheListener(t)
			maps.DeleteFunc(after, func(subject string, _ uint64) bool { return strings.HasPrefix(subject, keptCutoffs) })
			if !maps.Equal(before, after) {
				t.Errorf("the log of the listener went from %v to %v, want nothing stored there", before, after)
			}
			if copies := rig.mailOf(t, sidesRole); copies != 1 {
				t.Errorf("the service holds %d copies of the message, want one", copies)
			}
		})
	}
}

func TestASendWhoseAnswerIsLostInAMoveIsDoneOnceOnOneSide(t *testing.T) {
	t.Parallel()
	onThreeServers := func(t *testing.T, small, rest roles.Group) *sidesRig {
		return newSidesRigOver(t, testnats.StartCluster(t, 3), small, rest)
	}
	for _, row := range []struct {
		name                  string
		rig                   func(*testing.T, roles.Group, roles.Group) *sidesRig
		stored, claimEnds     bool
		movesInTry            int
		atListener, atService int
	}{
		{"the log has stored it", onThreeServers, true, false, 1, 1, 0},
		{"the log has stored it, and the role moves in the second try", onThreeServers, true, false, 2, 1, 0},
		{"the log has stored it, and no claim is left at the listener", onThreeServers, true, true, 1, 1, 0},
		{"the log has not stored it", newSidesRig, false, false, 1, 0, 1},
		{"the log has not stored it, and the role moves in the second try", newSidesRig, false, false, 2, 0, 1},
		{"the log has not stored it, and no claim is left at the listener", newSidesRig, false, true, 1, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := row.rig(t, onListener(sidesSmall), onListener())
			holder, sender := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
			rig.takes(t, holder, sidesHolder, sidesRole)
			rig.awaitHandoverIdle(t, sidesRole)
			forward, tries := rig.deps.delivery.forwardRole, 0
			rig.deps.delivery.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
				tries++
				first := tries == 1
				if first && row.stored {
					if wait, err := forward(ctx, subject, item, msgID, timeout, keep); err != nil {
						t.Errorf("UNKNOWN: the first try stored nothing: %v", err)
					} else if _, err := wait(); err != nil {
						t.Errorf("UNKNOWN: the first try stored nothing: %v", err)
					}
				}
				if tries == row.movesInTry {
					rig.movesToTheService(t, true)
				}
				if first && row.claimEnds {
					rolestoretest.Drop(t, rig.admin, bus.RoleClaimBucket, sidesRole)
					testwait.Eventually(t, "the listener to hear that nobody holds the role there", func() bool {
						held, err := roles.ResolveHolder(ctx, rig.deps.registry, roleHolderSessions{rig.deps.sessions, rig.deps.clk()}, sidesRole)
						return err == nil && held.State == roles.Unclaimed
					})
				}
				if first {
					return func() (bus.StoredAck, error) { return bus.StoredAck{}, bus.ErrUnacknowledged }, nil
				}
				return forward(ctx, subject, item, msgID, timeout, keep)
			}
			requireStatus(t, rig.publish(t, sender, sidesOther, sidesRole, "lost-answer"), http.StatusOK, "a send whose first answer is lost while its role moves")
			if tries < row.movesInTry {
				t.Errorf("UNKNOWN: the send ended after %d tries, and the role moves in try %d", tries, row.movesInTry)
			}
			if atListener, atService := len(rig.storedFor(t, sidesHolder)), rig.mailOf(t, sidesRole); atListener != row.atListener || atService != row.atService {
				t.Errorf("the log holds the message %d times and the service %d times, want %d and %d", atListener, atService, row.atListener, row.atService)
			}
		})
	}
}

func newSidesRigWithoutNotes(t *testing.T) *sidesRig {
	t.Helper()
	_, url := testnats.StartConfig(t, "", []string{"-js"}, true)
	rig := &sidesRig{serviceLogs: &logtest.Buffer{}}
	rig.privateRig = newPrivateRigWith(t, privateRigOptions{url: url, now: time.Now})
	rig.admin = testnats.Connect(t, url)
	rig.followSides(t)
	return rig
}

func TestAMessageWithoutANoteIsRefusedByTheCutoffOfEitherGroup(t *testing.T) {
	t.Parallel()
	for _, group := range []contracts.CutoffGroup{contracts.CutoffSmall, contracts.CutoffRest} {
		for _, answer := range []string{"is heard", "is lost"} {
			t.Run(string(group)+", and the first answer "+answer, func(t *testing.T) {
				t.Parallel()
				rig := newSidesRigWithoutNotes(t)
				js, err := rig.admin.JetStream(testnats.MaxWait(t))
				if err != nil {
					t.Fatal(err)
				}
				store := func(key string, before func(tries int) error) (bus.StoredAck, error) {
					tries := 0
					return rig.deps.sides.store(t.Context(), sidesRole, key, func(ctx context.Context, on *bus.LastOn) (bus.StoredAck, error) {
						tries++
						if err := before(tries); err != nil {
							return bus.StoredAck{}, err
						}
						return rig.deps.delivery.keepPublish(ctx, bus.KeptRoleSubject(sidesRole), passEnvelope(sidesRole, "agent", sidesWriter, key, "late"), key, bus.Keep{On: on})
					})
				}
				nothing := func(int) error { return nil }
				early, err := store("early", nothing)
				if err != nil || early.Sequence == 0 {
					t.Fatalf("a message before the cutoff is stored as %+v with %v", early, err)
				}
				late := func(tries int) error {
					if tries > 1 {
						return nil
					}
					if _, err := js.Publish(roleCutoffSubject(group, sidesRole), contracts.CutoffValue(7)); err != nil {
						t.Error(err)
					}
					if answer == "is lost" {
						return bus.ErrUnacknowledged
					}
					return nil
				}
				if ack, err := store("late", late); err == nil {
					t.Errorf("a message that came after the cutoff is stored as %+v, want that its sender hears no such thing", ack)
				}
				if ack, err := store("late", nothing); err == nil {
					t.Errorf("the same message sent again is stored as %+v, want that its sender hears no such thing", ack)
				}
			})
		}
	}
}

func TestACallInAStopIsDoneOnWhicheverSideServesAfterIt(t *testing.T) {
	t.Parallel()
	for _, after := range []roles.Group{onListener(), onService()} {
		for _, act := range []struct {
			name   string
			status int
			holder string
			do     func(rig *sidesRig, t *testing.T, token string) *httptest.ResponseRecorder
			done   func(rig *sidesRig, t *testing.T, answer string) (atListener, atService bool)
		}{
			{"a claim", http.StatusOK, "", func(rig *sidesRig, t *testing.T, token string) *httptest.ResponseRecorder {
				return rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole})
			}, func(rig *sidesRig, t *testing.T, _ string) (bool, bool) {
				return rig.claimAtListener(t, sidesRole).HolderSessionID == sidesHolder, rig.storedHolder(t, sidesRole).session == sidesHolder
			}},
			{"a release", http.StatusOK, sidesHolder, func(rig *sidesRig, t *testing.T, token string) *httptest.ResponseRecorder {
				return rig.release(t, token, sidesHolder, "epoch-1", sidesRole)
			}, func(rig *sidesRig, t *testing.T, _ string) (bool, bool) {
				lease := rig.storedHolder(t, sidesRole)
				return rig.claimAtListener(t, sidesRole).HolderSessionID == "", lease.epoch != 0 && lease.session == ""
			}},
			{"a lookup", http.StatusOK, sidesOther, func(rig *sidesRig, t *testing.T, token string) *httptest.ResponseRecorder {
				return rig.call(t, http.MethodGet, token, "/v1/roles/"+sidesRole, "")
			}, func(_ *sidesRig, _ *testing.T, answer string) (bool, bool) {
				return strings.Contains(answer, fmt.Sprintf(`"holder":%q`, sidesHolder)), strings.Contains(answer, fmt.Sprintf(`"holder":%q`, sidesOther))
			}},
			{"a send", http.StatusAccepted, "", func(rig *sidesRig, t *testing.T, token string) *httptest.ResponseRecorder {
				return rig.publish(t, token, sidesHolder, sidesRole, "in-a-stop")
			}, func(rig *sidesRig, t *testing.T, _ string) (bool, bool) {
				kept := 0
				for subject, count := range rig.storedByTheListener(t) {
					if strings.HasPrefix(subject, keptMessages) && !strings.HasPrefix(subject, keptCutoffs) {
						kept += int(count)
					}
				}
				return kept == 1, rig.mailOf(t, sidesRole) == 1
			}},
		} {
			t.Run(act.name+" before "+string(after.Side), func(t *testing.T) {
				t.Parallel()
				rig := newSidesRig(t, onListener(sidesSmall), onListener())
				token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
				if act.holder != "" {
					rig.register(t, sidesOther, "epoch-1", "INFRA")
					rig.takes(t, token, sidesHolder, sidesRole)
					rig.awaitHandoverIdle(t, sidesRole)
				}
				rig.callsWait.Store(true)
				rig.readsTheMove(t)
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() { answered <- act.do(rig, t, token) }()
				rig.awaitKeptCall(t)
				if after.Side == roles.GroupService {
					if act.holder != "" {
						rig.carriesTheHolder(t, act.holder)
					}
					rig.moves(t, after)
				} else {
					rolestoretest.Serve(t, rig.admin, onListener(sidesSmall), after)
				}
				answer := testwait.Receive(t, "the call to end", answered)
				requireStatus(t, answer, act.status, act.name+" that came in the stop")
				atListener, atService := act.done(rig, t, answer.Body.String())
				if serves := after.Side == roles.GroupService; atListener == serves || atService != serves {
					t.Errorf("%s is done at the listener: %t, at the service: %t, and %s serves the role", act.name, atListener, atService, after.Side)
				}
			})
		}
	}
}

func TestTheMetricsShowHowManyCallsWaitInAStopAndForHowLong(t *testing.T) {
	t.Parallel()
	clk, met := clocktest.New(time.Now()), metrics.New()
	sides := &roleSides{clk: clk}
	sides.registerSeries(met)
	requireWaiting := func(when string, calls, longest float64) {
		t.Helper()
		gotCalls := seriesValue(t, met, "envoy_listener_role_calls_waiting")
		gotLongest := seriesValue(t, met, "envoy_listener_role_call_longest_wait_seconds")
		if gotCalls != calls || gotLongest != longest {
			t.Errorf("%s, %v calls wait and the longest for %v s, want %v and %v s", when, gotCalls, gotLongest, calls, longest)
		}
	}
	requireWaiting("before any call", 0, 0)
	firstEnds := sides.keeps()
	clk.Advance(3 * time.Second)
	secondEnds := sides.keeps()
	clk.Advance(time.Second)
	requireWaiting("with two calls", 2, 4)
	firstEnds()
	requireWaiting("once the first has its answer", 1, 1)
	secondEnds()
	requireWaiting("once both have their answers", 0, 0)
}

func TestAClaimOnARevisionWhoseRoleMovesBeforeItsLookStandsOnlyWhereTheMoverCarriedItOver(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		carried bool
		status  int
	}{{true, http.StatusOK}, {false, http.StatusConflict}} {
		t.Run(fmt.Sprintf("carried over: %t", row.carried), func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), onListener())
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			sides, moved := rig.deps.sides, false
			last := sides.last
			sides.last = func(ctx context.Context, stream, subject string) (bus.StreamValue, error) {
				if stream == roleClaimStream && !moved && rig.claimAtListener(t, sidesRole).HolderSessionID == sidesHolder {
					moved = true
					rig.movesToTheService(t, row.carried)
				}
				return last(ctx, stream, subject)
			}
			requireStatus(t, rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole, "if_claim_revision": 0}), row.status, "a claim on a revision whose role moves after its write")
			if !moved {
				t.Fatal("UNKNOWN: the claim read no cutoff after its write, so the role never moved")
			}
			if holds := rig.storedHolder(t, sidesRole).session == sidesHolder; holds != row.carried {
				t.Errorf("the session holds the role at the service: %t, want %t", holds, row.carried)
			}
		})
	}
}

func TestAnActThatTheServiceNoLongerServesIsDoneAtTheListener(t *testing.T) {
	t.Parallel()
	holderIs := func(want string) func(t *testing.T, rig *sidesRig) {
		return func(t *testing.T, rig *sidesRig) {
			if claim := rig.claimAtListener(t, sidesRole); claim.HolderSessionID != want {
				t.Errorf("the claim stands as %+v at the listener, want its holder %q", claim, want)
			}
		}
	}
	for _, row := range []struct {
		name string
		act  func(t *testing.T, rig *sidesRig, holder, other string) *httptest.ResponseRecorder
		done func(t *testing.T, rig *sidesRig)
	}{
		{"a claim", func(t *testing.T, rig *sidesRig, _, other string) *httptest.ResponseRecorder {
			return rig.claimRole(t, other, "/v1/roles/set", map[string]any{"session_id": sidesOther, "role": sidesRole})
		}, holderIs(sidesOther)},
		{"a release", func(t *testing.T, rig *sidesRig, holder, _ string) *httptest.ResponseRecorder {
			return rig.release(t, holder, sidesHolder, "epoch-1", sidesRole)
		}, holderIs("")},
		{"a lookup", func(t *testing.T, rig *sidesRig, _, other string) *httptest.ResponseRecorder {
			answer := rig.call(t, http.MethodGet, other, "/v1/roles/"+sidesRole, "")
			if !strings.Contains(answer.Body.String(), sidesHolder) {
				t.Errorf("the lookup answered %s, want it to name %s", answer.Body, sidesHolder)
			}
			return answer
		}, holderIs(sidesHolder)},
		{"a send", func(t *testing.T, rig *sidesRig, _, other string) *httptest.ResponseRecorder {
			return rig.publish(t, other, sidesOther, sidesRole, "after-the-way-back")
		}, func(t *testing.T, rig *sidesRig) {
			if got := rig.storedFor(t, sidesHolder); len(got) != 1 {
				t.Errorf("the holder gets %+v, want the message once", got)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), onListener())
			holder, other := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
			rig.takes(t, holder, sidesHolder, sidesRole)
			rig.awaitHandoverIdle(t, sidesRole)
			rig.moves(t, onService())
			current := rig.readKeys.Load()
			before := map[string]rolestore.GroupRead{}
			for _, key := range roleKeys {
				read, err := (*current)(t.Context(), key)
				if err != nil {
					t.Fatal(err)
				}
				before[key] = read
			}
			stale := readKey(func(_ context.Context, key string) (rolestore.GroupRead, error) { return before[key], nil })
			rig.readKeys.Store(&stale)
			testwait.Eventually(t, "the listener to read that the service serves the group", func() bool { return rig.deps.sides.of(sidesRole).service() })
			rig.moves(t, onListener())
			rig.stop()
			rig.startService(t)
			defer rig.atCall(1, func() { rig.readKeys.Store(current) })()
			calls := rig.watchCalls(t)
			requireStatus(t, row.act(t, rig, holder, other), http.StatusOK, row.name+" for a role that went back to the listener")
			if heard := rig.heard(t, calls); len(heard) == 0 {
				t.Error("UNKNOWN: the service got no call, so the listener knew of the move before it could be told")
			}
			row.done(t, rig)
			if lease := rig.storedHolder(t, sidesRole); lease.session != "" {
				t.Errorf("the service holds the lease %+v, want none", lease)
			}
		})
	}
}

func TestTheCutoffOfARoleHasTheNumberOfItsStreamOfRoleMail(t *testing.T) {
	t.Parallel()
	for role, want := range map[string]string{
		"ACME.reviewer": keptCutoffs + "rest-2", "reviewer": keptCutoffs + "rest-1", "legion-infra-infra-8535-architect": keptCutoffs + "rest-2",
	} {
		if got := roleCutoffSubject(contracts.CutoffRest, role); got != want {
			t.Errorf("a message of role %s rests on %s, and the program that moves it writes %s", role, got, want)
		}
	}
}

func TestACutoffWithoutARecordOfAnyGroupStopsTheListener(t *testing.T) {
	t.Parallel()
	none := keyAnswer{read: nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread), err: rolestore.ErrNoRoleService}
	small, rest := holderCutoffSubject(contracts.CutoffSmall), holderCutoffSubject(contracts.CutoffRest)
	for _, row := range []struct {
		name    string
		cutoffs map[string]string
		unread  error
		away    roleAway
	}{
		{"none", nil, nil, ""},
		{"of the small group", map[string]string{small: `{"v":1,"number":7}`}, nil, roleStoresLost},
		{"of every other role", map[string]string{rest: `{"v":1,"number":7}`}, nil, roleStoresLost},
		{"of a move that nobody can number", map[string]string{rest: `{"v":1}`}, nil, roleStoresLost},
		{"a value that no mover wrote", map[string]string{small: "ses_gone"}, nil, ""},
		{"a store that does not answer", nil, errors.New("no answer"), roleKeyUnread},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRouterRig(t, none, none)
			rig.last = func(_ context.Context, _, subject string) (bus.StreamValue, error) {
				return bus.StreamValue{Data: []byte(row.cutoffs[subject])}, row.unread
			}
			rig.lookAll(t)
			side := roles.GroupListener
			if row.away != "" {
				side = roles.GroupMoving
			}
			rig.require(t, "with that cutoff at the start", sidesRole, side, row.away)
		})
	}
	for _, role := range []string{sidesSmall, sidesRole} {
		t.Run("one that comes while the listener serves "+role, func(t *testing.T) {
			t.Parallel()
			rig := newRouterRig(t, none, none)
			cutoffs := map[string]string{}
			var asking sync.Mutex
			var asked []string
			rig.last = func(_ context.Context, _, subject string) (bus.StreamValue, error) {
				asking.Lock()
				defer asking.Unlock()
				asked = append(asked, subject)
				return bus.StreamValue{Data: []byte(cutoffs[subject])}, nil
			}
			rig.lookAll(t)
			looked := len(rig.asked)
			asked = nil
			if err := rig.stillServes(t.Context(), rolelease.ActHeartbeat, role); err != nil || !slices.Equal(asked, []string{small, rest}) || len(rig.asked) != looked {
				t.Errorf("without a cutoff the act hears %v after the cutoffs %q and %d reads of the records, want nothing but both cutoffs", err, asked, len(rig.asked)-looked)
			}
			cutoffs[small] = `{"v":1,"number":7}`
			away, is := awayOf(rig.stillServes(t.Context(), rolelease.ActClaim, role))
			if !is || away.why != roleStoresLost {
				t.Errorf("once a cutoff stands the act hears %v, want that the stores of the role service are lost", away)
			}
		})
	}
}

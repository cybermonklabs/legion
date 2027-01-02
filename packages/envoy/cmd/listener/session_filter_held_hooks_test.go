//go:build testhooks

package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A rebuild of a session consumer's filter that finds the session's interest row missing while
// the session is live keeps the filter the consumer has, for each writer that reads the row and
// each way the row goes missing, so no message of a topic the session follows is skipped: a held
// relay restart starts no pull, and a relay already pulling when another writer holds keeps
// pulling under the kept filter. The hold is counted, logged and held in the listener's gauge,
// and stays so a minute later, until the session's next heartbeat - the same request as its last
// registration - stores the row. A filter rebuilt from the missing row keeps the agent subject
// alone: the restart's pull then moves the consumer past the messages stored before and during
// the hold, and the pulling relay is offered nothing of the topic. A role claim made while the row
// is missing writes no row, so every writer still holds after it. A relay restart whose row goes
// missing between its read and its settle's read holds in that settle and starts no pull either,
// whether or not a newer row came first: a pull under its filter would skip any topic only that
// newer row named.
// A relay restart of a held session reads the row from the interest bucket's leader, so a copy
// that lags the leader and still answers the lost row ends no hold.
func TestAHeldInterestRowSkipsNoFollowedMessageOnAnyRebuild(t *testing.T) {
	t.Parallel()
	t.Run("a fresh listener serves the series at 0", func(t *testing.T) {
		t.Parallel()
		rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
		counted, held := heldMetrics(t, rig.sessionConsumerRig)
		if got := held(); got != 0 {
			t.Errorf("a fresh listener serves %d sessions held, want 0", got)
		}
		for _, writer := range heldRebuildCases {
			for _, cause := range missingRowCauses {
				if got := counted(writer.writer, cause.cause); got != 0 {
					t.Errorf("a fresh listener serves %d held rebuilds for writer %q and cause %q, want 0", got, writer.writer, cause.cause)
				}
			}
		}
	})
	for _, writer := range heldRebuildCases {
		for _, cause := range missingRowCauses {
			t.Run(writer.name+"/"+cause.name, func(t *testing.T) {
				t.Parallel()
				sessionID := "ses_held_" + strings.NewReplacer(" ", "_", "'", "").Replace(writer.name+"_"+cause.name)
				if writer.restart {
					requireRestartHeld(t, writer, cause.cause, sessionID, cause.lose)
				} else {
					requirePullingHeld(t, writer, cause.cause, sessionID, cause.lose)
				}
			})
		}
	}
	for _, writer := range heldRebuildCases {
		if !writer.takesReturns {
			continue
		}
		writer.returned = true
		for _, cause := range []int{0, 2} {
			cause := missingRowCauses[cause]
			t.Run("a session that came back/"+writer.name+"/"+cause.name, func(t *testing.T) {
				t.Parallel()
				sessionID := "ses_held_back_" + strings.NewReplacer(" ", "_", "'", "").Replace(writer.name+"_"+cause.name)
				if writer.restart {
					requireRestartHeld(t, writer, cause.cause, sessionID, cause.lose)
				} else {
					requirePullingHeld(t, writer, cause.cause, sessionID, cause.lose)
				}
			})
		}
	}
	for _, restart := range heldRebuildCases {
		if !restart.settles {
			continue
		}
		for _, cause := range missingRowCauses {
			for _, newer := range []bool{true, false} {
				writer := restart
				writer.name += " whose settle finds the row " + cause.name
				if newer {
					writer.name += " after a newer row"
				}
				writer.rebuild = restartSettleHeld(newer)
				t.Run(writer.name, func(t *testing.T) {
					t.Parallel()
					sessionID := "ses_held_" + strings.NewReplacer(" ", "_", "'", "").Replace(writer.name)
					requireRestartHeld(t, writer, cause.cause, sessionID, cause.lose)
				})
			}
		}
	}
	for _, cause := range []int{0, 2} {
		cause := missingRowCauses[cause]
		t.Run("a role claim before any registration over a "+cause.name+" row", func(t *testing.T) {
			t.Parallel()
			requireClaimLeavesTheHold(t, cause.name, cause.cause, cause.lose)
		})
	}
	t.Run("a relay restart of a held session whose bucket copy lags its leader", func(t *testing.T) {
		t.Parallel()
		requireLaggingCopyLeavesTheHold(t)
	})
}

func requireLaggingCopyLeavesTheHold(t *testing.T) {
	t.Helper()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	counted, held := heldMetrics(t, rig.sessionConsumerRig)
	const sessionID = "ses_held_copy_lags_its_leader"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", heldFollowed))
	var restarts []heldRebuildCase
	var runs []*relayRun
	for _, writer := range heldRebuildCases {
		if writer.restart {
			restarts = append(restarts, writer)
			runs = append(runs, writer.prepare(t, rig, sessionID))
		}
	}
	filter := rig.filters(t, sessionID)
	before := rig.store(t, heldMessage)
	rig.awaitPending(t, sessionID, 1)
	stale, err := interestBucket(t, rig.sessionConsumerRig).Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's interest row before it is lost: %v", sessionID, err)
	}
	deleted := missingRowCauses[0]
	deleted.lose(t, rig.sessionConsumerRig, sessionID)
	ctx := testwait.Context(t)
	if _, pull, outcome := rig.relays.restart(ctx, &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)}); pull != nil {
		pull.Stop()
		t.Fatalf("the restart over the %s row pulled, outcome %v, want it held", deleted.name, outcome)
	}
	if got := held(); got != 1 {
		t.Fatalf("the listener serves %d sessions held after the restart over the %s row, want 1", got, deleted.name)
	}

	holdInterestCopyAt(t, rig.harness.registry, stale)
	if row, _, err := rig.harness.registry.RefreshAt(ctx, sessionID); err != nil || !slices.Contains(row.Topics, heldFollowed) {
		t.Fatalf("UNKNOWN: a direct get of %s's row answers %+v, %v, not the row the copy behind holds, so the case tests nothing", sessionID, row, err)
	}
	if _, _, err := rig.harness.registry.RefreshAtLeader(ctx, sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("UNKNOWN: the leader's read of %s's row answers %v, not that it holds none, so the case tests nothing", sessionID, err)
	}

	calls := countConsumerCalls(rig, sessionID)
	for i, writer := range restarts {
		was := counted(writer.writer, deleted.cause)
		_, pull, outcome := rig.relays.restart(ctx, runs[i])
		if pull != nil {
			pull.Stop()
			t.Errorf("the %s of the held session over a copy behind its leader started a pull, want none", writer.name)
		}
		if outcome != relayRetry {
			t.Errorf("the %s of the held session over a copy behind its leader answered %v, want relayRetry", writer.name, outcome)
		}
		if got := held(); got != 1 {
			t.Errorf("after the %s over a copy behind its leader the listener serves %d sessions held, want 1", writer.name, got)
		}
		if got := counted(writer.writer, deleted.cause); got <= was {
			t.Errorf("the %s over a copy behind its leader left the held-rebuild count for writer %q and cause %q at %d, want it risen", writer.name, writer.writer, deleted.cause, got)
		}
	}
	if made := calls(); len(made) != 0 {
		t.Errorf("the restarts of the held session over a copy behind its leader made consumer calls %v, want none", made)
	}
	if got := rig.filters(t, sessionID); !slices.Equal(got, filter) {
		t.Errorf("the restarts over a copy behind its leader left the filter %v, want the %v it had", got, filter)
	}
	requireNothingPulled(t, rig, sessionID, before)
}

// A session that follows nothing, or that is gone, is never held. Each act that empties a live
// session's row stores the row with no topics rather than deleting it, so the rebuild after it
// reads a row and narrows the filter to the agent subject alone, as the act asks. Each act that
// takes the last topic a session follows leaves the agent subject a registration stores. A gone
// session - its record deleted by a clean stop, or standing past the gone horizon - with an absent
// row makes no consumer call at a relay restart, a repair or a narrowing. None of them counts,
// holds or logs a hold. A delete in place of the empty row would leave a missing row, which the
// rebuild would hold, keeping the unfollowed topics on the consumer.
func TestASessionThatFollowsNothingOrIsGoneIsNeverHeld(t *testing.T) {
	t.Parallel()
	unsubscribe := func(t *testing.T, rig *relayRig, sessionID string, topics []string) {
		t.Helper()
		named, _ := json.Marshal(topics)
		rig.post(t, "/v1/interests/unsubscribe", `{"session_id":"`+sessionID+`","topics":`+string(named)+`}`)
	}
	acts := []struct {
		name    string
		empties bool
		act     func(t *testing.T, rig *relayRig, sessionID string)
	}{
		{"unsubscribe of every topic", true, func(t *testing.T, rig *relayRig, sessionID string) {
			t.Helper()
			unsubscribe(t, rig, sessionID, []string{})
		}},
		{"DELETE /v1/interests/<session_id>", true, func(t *testing.T, rig *relayRig, sessionID string) {
			t.Helper()
			recorder := httptest.NewRecorder()
			rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/v1/interests/"+sessionID, nil))
			if recorder.Code != http.StatusNoContent {
				t.Fatalf("DELETE /v1/interests/%s: status %d %s, want 204", sessionID, recorder.Code, recorder.Body.String())
			}
		}},
		{"unsubscribe naming the agent subject", true, func(t *testing.T, rig *relayRig, sessionID string) {
			t.Helper()
			unsubscribe(t, rig, sessionID, []string{heldFollowed, contracts.LegacyAgentSubject(sessionID)})
		}},
		{"unsubscribe of the last followed topic", false, func(t *testing.T, rig *relayRig, sessionID string) {
			t.Helper()
			unsubscribe(t, rig, sessionID, []string{heldFollowed})
		}},
		{"claim of a registered former holder's last role topic", false, func(t *testing.T, rig *relayRig, sessionID string) {
			t.Helper()
			role := contracts.ControllerRoleToken("emptiedclaim")
			rig.post(t, "/v1/roles/set", `{"session_id":"`+sessionID+`","role":"`+role+`"}`)
			unsubscribe(t, rig, sessionID, []string{heldFollowed})
			const claimant = "ses_emptied_claimant"
			rig.subscribe(t, consumerRegistration(claimant, "epoch-1"))
			rig.post(t, "/v1/roles/set", `{"session_id":"`+claimant+`","role":"`+role+`"}`)
		}},
	}
	for _, act := range acts {
		t.Run(act.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			counted, held := heldMetrics(t, rig.sessionConsumerRig)
			sessionID := "ses_emptied_" + strings.NewReplacer(" ", "_", "/", "_", "<", "", ">", "", "'", "").Replace(act.name)
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", heldFollowed))
			requireFilters(t, rig.sessionConsumerRig, sessionID, heldFollowed)

			act.act(t, rig, sessionID)
			want := []string{contracts.LegacyAgentSubject(sessionID)}
			if act.empties {
				want = []string{}
			}
			row, _, err := rig.harness.registry.RefreshAt(testwait.Context(t), sessionID)
			if err != nil || !slices.Equal(row.Topics, want) {
				t.Fatalf("after the %s the bucket answers row %+v (%v) for %s, want a stored row with topics %q", act.name, row, err, sessionID, want)
			}
			requireFilters(t, rig.sessionConsumerRig, sessionID)
			if _, pull, outcome := rig.relays.restart(testwait.Context(t), &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)}); pull == nil {
				t.Errorf("the restart after the %s pulled nothing, outcome %v, want a pull on the agent subject", act.name, outcome)
			} else {
				pull.Stop()
			}
			requireFilters(t, rig.sessionConsumerRig, sessionID)
			requireNeverHeld(t, rig.sessionConsumerRig, sessionID, act.name, counted, held)
		})
	}
	t.Run("the edge's prune of its GitHub topics", func(t *testing.T) {
		t.Parallel()
		rig := newEdgeRigServing(t, []string{"PRIV"})
		counted, held := heldMetrics(t, rig.sessionConsumerRig)
		const sessionID, pruned = "ses_emptied_edge_prune", "notifications.github.acme.two.>"
		token := rig.personToken(sessionID, "PRIV")
		requireStatus(t, rig.subscribe(t, token, sessionID, pruned), http.StatusOK, "the registration")
		rig.tick(t)
		rig.repositories.answer("PRIV", "acme/pub")
		rig.tick(t)
		pruneEdgeInterests(testwait.Context(t), rig.deps, "test-machine")
		want := []string{contracts.LegacyAgentSubject(sessionID)}
		if row := bucketInterestRow(t, rig.harness.client, sessionID); !slices.Equal(row.Topics, want) {
			t.Fatalf("after the prune %s's row holds %q, want %q", sessionID, row.Topics, want)
		}
		requireFilters(t, rig.sessionConsumerRig, sessionID)
		requireNeverHeld(t, rig.sessionConsumerRig, sessionID, "prune", counted, held)
	})
	gone := []struct {
		name  string
		leave func(t *testing.T, rig *relayRig, sessionID string)
	}{
		{"its record deleted by a clean stop", func(t *testing.T, rig *relayRig, sessionID string) {
			t.Helper()
			recorder := httptest.NewRecorder()
			rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/v1/sessions/"+sessionID, nil))
			if recorder.Code != http.StatusOK {
				t.Fatalf("DELETE /v1/sessions/%s: status %d %s, want 200", sessionID, recorder.Code, recorder.Body.String())
			}
			rig.deps.consumers.awaitDeletes(testwait.Context(t))
		}},
		{"its record standing past the gone horizon", func(t *testing.T, rig *relayRig, _ string) {
			t.Helper()
			rig.harness.sessionClock.Advance(session.LiveWindow + session.GoneHorizon + time.Minute)
		}},
	}
	for _, gone := range gone {
		t.Run("a gone session, "+gone.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			counted, held := heldMetrics(t, rig.sessionConsumerRig)
			sessionID := "ses_gone_" + strings.ReplaceAll(gone.name, " ", "_")
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", heldFollowed))
			gone.leave(t, rig, sessionID)
			testwait.Eventually(t, "the session cache to read "+sessionID+" gone", func() bool {
				_, state := rig.harness.sessions.Lookup(sessionID)
				return state == session.Gone
			})
			if err := interestBucket(t, rig.sessionConsumerRig).Delete(sessionID); err != nil {
				t.Fatalf("delete %s's interest row: %v", sessionID, err)
			}

			calls := countConsumerCalls(rig, sessionID)
			if _, pull, _ := rig.relays.restart(testwait.Context(t), &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)}); pull != nil {
				pull.Stop()
				t.Errorf("the restart of gone %s pulled, want nothing", sessionID)
			}
			_ = repairConsumer(t, rig, sessionID)
			narrowFormerHolder(testwait.Context(t), rig.deps, rig.harness.config.logger, contracts.ControllerRoleToken("heldgone"), "ses_gone_claimant", sessionID)
			if made := calls(); len(made) != 0 {
				t.Errorf("the restart, repair and narrowing of gone %s made consumer calls %v, want none", sessionID, made)
			}
			requireNeverHeld(t, rig.sessionConsumerRig, sessionID, "restart, repair and narrowing", counted, held)
		})
	}
}

func countConsumerCalls(rig *relayRig, sessionID string) func() []string {
	name, _ := bus.SessionConsumerName(sessionID)
	var mu sync.Mutex
	var calls []string
	count := func(what string) func(string) error {
		return func(consumer string) error {
			if consumer == name {
				mu.Lock()
				calls = append(calls, what)
				mu.Unlock()
			}
			return nil
		}
	}
	consumers := rig.deps.consumers.consumers
	consumers.SetInfoFault(count("read"))
	consumers.SetCreateFault(count("create"))
	return func() []string {
		consumers.SetInfoFault(nil)
		consumers.SetCreateFault(nil)
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

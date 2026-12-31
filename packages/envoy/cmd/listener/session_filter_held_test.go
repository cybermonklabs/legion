package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

var missingRowCauses = []struct {
	name  string
	cause string
	lose  func(t *testing.T, rig *sessionConsumerRig, sessionID string)
}{
	{"deleted", "absent", func(t *testing.T, rig *sessionConsumerRig, sessionID string) {
		t.Helper()
		if err := interestBucket(t, rig).Delete(sessionID); err != nil {
			t.Fatalf("delete %s's interest row: %v", sessionID, err)
		}
	}},
	{"removed", "absent", func(t *testing.T, rig *sessionConsumerRig, sessionID string) {
		t.Helper()
		subject := "$KV." + bus.InterestBucket + "." + sessionID
		if err := rig.harness.client.JS().PurgeStream("KV_"+bus.InterestBucket, &natsgo.StreamPurgeRequest{Subject: subject}); err != nil {
			t.Fatalf("remove the stream messages of %s's interest row: %v", sessionID, err)
		}
		if _, ok := rig.harness.registry.Cached(sessionID); !ok {
			t.Fatalf("the listener's copy of the bucket holds no row for %s; the case needs a copy that still holds the row the bucket lost", sessionID)
		}
	}},
	{"undecodable", "undecodable", func(t *testing.T, rig *sessionConsumerRig, sessionID string) {
		t.Helper()
		if _, err := interestBucket(t, rig).Put(sessionID, []byte("{no interest row")); err != nil {
			t.Fatalf("store an undecodable row for %s: %v", sessionID, err)
		}
	}},
}

type heldRebuildCase struct {
	name    string
	writer  string
	restart bool
	settles bool
	prepare func(t *testing.T, rig *relayRig, sessionID string) *relayRun
	rebuild func(t *testing.T, rig *relayRig, sessionID string, run *relayRun, lose func()) *bus.SessionPull
}

var heldRebuildCases = []heldRebuildCase{
	{name: "relay restart through KeepListed", writer: filterAfterRestart, restart: true, prepare: func(t *testing.T, rig *relayRig, sessionID string) *relayRun {
		t.Helper()
		listedAt := rig.deps.consumers.mark()
		consumers, whole := rig.relays.listConsumers()
		if !whole {
			t.Fatalf("the relays' list of the session consumers came back partial")
		}
		listed := consumers[sessionID]
		if listed == nil {
			t.Fatalf("the relays' list holds no consumer of %s", sessionID)
		}
		return &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1), listed: listed, listedAt: listedAt}
	}, rebuild: restartHeld},
	{name: "relay restart through RestartAtFloor", writer: filterAfterRestart, restart: true, settles: true, prepare: func(t *testing.T, rig *relayRig, sessionID string) *relayRun {
		return &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)}
	}, rebuild: restartHeld},
	{name: "relay restart through RestartAtFloorDroppingRequests", writer: filterAfterRestart, restart: true, settles: true, prepare: func(t *testing.T, rig *relayRig, sessionID string) *relayRun {
		t.Helper()
		_, pull, outcome := rig.relays.restart(testwait.Context(t), &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)})
		if pull == nil {
			t.Fatalf("the restart before the case pulled nothing for %s, outcome %v", sessionID, outcome)
		}
		pull.Stop()
		return &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1), lost: pull}
	}, rebuild: restartHeld},
	{name: "refollow after an unsubscribe", writer: filterAfterUnsubscribe, rebuild: func(t *testing.T, rig *relayRig, sessionID string, _ *relayRun, lose func()) *bus.SessionPull {
		t.Helper()
		lose()
		rig.post(t, "/v1/interests/unsubscribe", `{"session_id":"`+sessionID+`","topics":["notifications.team.heldunfollowed.all"]}`)
		return nil
	}},
	{name: "settle of an unanswered registration", writer: filterAfterUnansweredRegistration, rebuild: func(t *testing.T, rig *relayRig, sessionID string, _ *relayRun, lose func()) *bus.SessionPull {
		t.Helper()
		passes := 0
		rig.deps.consumers.afterRegisterFilter = func() {
			passes++
			if passes < registrationPlanAttempts {
				if _, err := interestBucket(t, rig.sessionConsumerRig).Put(sessionID, []byte("{another writer's value")); err != nil {
					t.Errorf("store a value under %s's key past the registration's plan: %v", sessionID, err)
				}
				return
			}
			if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{heldFollowed}); err != nil {
				t.Errorf("store %s's row past the registration's plan: %v", sessionID, err)
			}
			lose()
		}
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1", heldFollowed))))
		rig.deps.consumers.afterRegisterFilter = nil
		if recorder.Code == http.StatusOK {
			t.Fatalf("the registration whose every write was refused answered 200: %s", recorder.Body.String())
		}
		return nil
	}},
	{name: "repair of the session's consumer", writer: "repair after registration", rebuild: func(t *testing.T, rig *relayRig, sessionID string, _ *relayRun, lose func()) *bus.SessionPull {
		t.Helper()
		lose()
		if err := repairConsumer(t, rig, sessionID); err != nil {
			t.Fatalf("repair %s's consumer: %v", sessionID, err)
		}
		return nil
	}},
	{name: "narrowing of a controller role's former holder", writer: filterAfterTakeover, rebuild: func(t *testing.T, rig *relayRig, sessionID string, _ *relayRun, lose func()) *bus.SessionPull {
		t.Helper()
		lose()
		narrowFormerHolder(testwait.Context(t), rig.deps, rig.harness.config.logger, contracts.ControllerRoleToken("heldnarrow"), "ses_held_claimant", sessionID)
		return nil
	}},
}

func restartHeld(t *testing.T, rig *relayRig, _ string, run *relayRun, lose func()) *bus.SessionPull {
	t.Helper()
	lose()
	_, pull, _ := rig.relays.restart(testwait.Context(t), run)
	return pull
}

func restartSettleHeld(newer bool) func(t *testing.T, rig *relayRig, sessionID string, run *relayRun, lose func()) *bus.SessionPull {
	return func(t *testing.T, rig *relayRig, sessionID string, run *relayRun, lose func()) *bus.SessionPull {
		t.Helper()
		lost := false
		rig.deps.consumers.afterStoredRowRead = func() {
			if lost {
				return
			}
			lost = true
			if newer {
				if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID}, []string{heldAdded}); err != nil {
					t.Errorf("store a newer row for %s past the restart's read: %v", sessionID, err)
				}
			}
			lose()
		}
		defer func() { rig.deps.consumers.afterStoredRowRead = nil }()
		_, pull, _ := rig.relays.restart(testwait.Context(t), run)
		return pull
	}
}

const (
	heldFollowed     = "notifications.dispatch.issue.HELDFOLLOWED.>"
	heldMessage      = "notifications.dispatch.issue.HELDFOLLOWED.comment"
	heldAdded        = "notifications.dispatch.issue.HELDADDED.>"
	heldAddedMessage = "notifications.dispatch.issue.HELDADDED.comment"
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

func requireRestartHeld(t *testing.T, writer heldRebuildCase, cause, sessionID string, lose func(*testing.T, *sessionConsumerRig, string)) {
	t.Helper()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	counted, held := heldMetrics(t, rig.sessionConsumerRig)
	heartbeat := consumerRegistration(sessionID, "epoch-1", heldFollowed)
	rig.subscribe(t, heartbeat)
	run := writer.prepare(t, rig, sessionID)
	filter := rig.filters(t, sessionID)
	before := rig.store(t, heldMessage)
	rig.awaitPending(t, sessionID, 1)

	if pull := writer.rebuild(t, rig, sessionID, run, func() { lose(t, rig.sessionConsumerRig, sessionID) }); pull != nil {
		pull.Stop()
		t.Errorf("the %s over a %s row started a pull, want none until the row is stored again", writer.name, cause)
	}
	requireHeldRebuild(t, rig, sessionID, filter, writer, cause, counted, held)
	during := rig.store(t, heldMessage)
	rig.awaitPending(t, sessionID, 2)
	requireNothingPulled(t, rig, sessionID, before)
	requireHeldAMinuteLater(t, rig, sessionID, filter, held)
	requireNothingPulled(t, rig, sessionID, before)

	rig.subscribe(t, heartbeat)
	requireRowStoredAgain(t, rig, sessionID)
	_, pull, outcome := rig.relays.restart(testwait.Context(t), &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)})
	if pull == nil {
		t.Fatalf("the restart after the heartbeat stored the row pulled nothing, outcome %v", outcome)
	}
	defer pull.Stop()
	if got := held(); got != 0 {
		t.Errorf("the restart that built its filter from the stored row left the listener serving %d sessions held, want 0 before any re-check", got)
	}
	for _, want := range []uint64{before, during} {
		message, err := pull.Next(testwait.Context(t))
		if err != nil {
			t.Fatalf("the pull after the heartbeat answered %v, want the followed-topic message at %d", err, want)
		}
		if message.StreamSeq != want {
			t.Fatalf("the pull after the heartbeat delivered the message at %d (%s), want the followed-topic message at %d", message.StreamSeq, message.Subject, want)
		}
	}
}

func requirePullingHeld(t *testing.T, writer heldRebuildCase, cause, sessionID string, lose func(*testing.T, *sessionConsumerRig, string)) {
	t.Helper()
	rig := newRelayRig(t)
	counted, held := heldMetrics(t, rig.sessionConsumerRig)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	heartbeat := consumerRegistration(sessionID, "epoch-1", heldFollowed)
	rig.subscribe(t, heartbeat)
	before, _ := rig.storeEvent(t, heldMessage)
	requireFrames(t, standIn.receive(t, 1), before)
	filter := rig.filters(t, sessionID)

	writer.rebuild(t, rig, sessionID, nil, func() { lose(t, rig.sessionConsumerRig, sessionID) })
	requireHeldRebuild(t, rig, sessionID, filter, writer, cause, counted, held)
	during, _ := rig.storeEvent(t, heldMessage)
	requireFrames(t, standIn.receive(t, 1), during)
	requireHeldAMinuteLater(t, rig, sessionID, filter, held)
	later, _ := rig.storeEvent(t, heldMessage)
	requireFrames(t, standIn.receive(t, 1), later)

	rig.subscribe(t, heartbeat)
	requireRowStored(t, rig, sessionID, held)
	after, _ := rig.storeEvent(t, heldMessage)
	requireFrames(t, standIn.receive(t, 1), after)
}

func requireClaimLeavesTheHold(t *testing.T, name, cause string, loseRow func(*testing.T, *sessionConsumerRig, string)) {
	t.Helper()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	counted, held := heldMetrics(t, rig.sessionConsumerRig)
	sessionID := "ses_held_claim_before_registration_" + name
	heartbeat := consumerRegistration(sessionID, "epoch-1", heldFollowed)
	rig.subscribe(t, heartbeat)
	runs := make([]*relayRun, len(heldRebuildCases))
	for i, writer := range heldRebuildCases {
		if writer.prepare != nil {
			runs[i] = writer.prepare(t, rig, sessionID)
		}
	}
	filter := rig.filters(t, sessionID)
	before := rig.store(t, heldMessage)
	rig.awaitPending(t, sessionID, 1)
	lose := func() { loseRow(t, rig.sessionConsumerRig, sessionID) }
	lose()
	lost := storedRowBytes(t, rig.sessionConsumerRig, sessionID)

	answer := rig.post(t, "/v1/roles/set", `{"session_id":"`+sessionID+`","role":"held-claim-role"}`)
	var claimed struct {
		Topics json.RawMessage `json:"topics"`
	}
	if err := json.Unmarshal([]byte(answer), &claimed); err != nil || string(claimed.Topics) != "[]" {
		t.Errorf("the claim answered %s (%v), want an empty topic list, which envoy-client's RoleSetWireSchema parses", answer, err)
	}
	if got := storedRowBytes(t, rig.sessionConsumerRig, sessionID); got != lost {
		t.Fatalf("after the claim the bucket holds %q under %s's key, want the %q it held before: only a registration creates a row or replaces one this build cannot decode", got, sessionID, lost)
	}

	for i, writer := range heldRebuildCases {
		was := counted(writer.writer, cause)
		if pull := writer.rebuild(t, rig, sessionID, runs[i], lose); pull != nil {
			pull.Stop()
			t.Errorf("the %s after the claim started a pull, want none until a registration stores the row", writer.name)
		}
		if got := counted(writer.writer, cause); got <= was {
			t.Errorf("the %s after the claim left the held-rebuild count for writer %q and cause %q at %d, want it risen", writer.name, writer.writer, cause, got)
		}
		if got := rig.filters(t, sessionID); !slices.Equal(got, filter) {
			t.Errorf("the %s after the claim left the filter %v, want the %v it had", writer.name, got, filter)
		}
	}
	requireNothingPulled(t, rig, sessionID, before)
	recheckHeld(t, rig.sessionConsumerRig)
	if got := held(); got != 1 {
		t.Errorf("the listener serves %d sessions held after the claim and a minute's re-check, want 1", got)
	}

	rig.subscribe(t, heartbeat)
	requireRowStored(t, rig, sessionID, held)
	_, pull, outcome := rig.relays.restart(testwait.Context(t), &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)})
	if pull == nil {
		t.Fatalf("the restart after the heartbeat stored the row pulled nothing, outcome %v", outcome)
	}
	defer pull.Stop()
	if message, err := pull.Next(testwait.Context(t)); err != nil || message.StreamSeq != before {
		t.Fatalf("the pull after the heartbeat delivered %+v (%v), want the followed-topic message at %d", message, err, before)
	}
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

// A relay restart whose settle meets a copy of the interest bucket behind its leader pulls under
// the leader's newest row. At the restart's read of the row, the bucket takes a newer row naming
// one more topic (heldAdded), whose message was stored before the restart, so a pull under the
// restart's own filter would move the consumer past it. In the first case the settle's direct get
// answers the newer row, and every later direct get answers the restart's own row from a copy
// behind: the corrective pass reads the row from the leader, writes the newer row's filter and
// stands on it. A corrective pass that read by a direct get would write the restart's row again
// and pull under it. In the second, the row is deleted and stored again under the restart, and
// every direct get answers the delete from a copy behind: the settle's judgement of the missing
// row finds the newer row on the leader, and the revision it answers starts the corrective pass.
// A settle that judged the row and kept the direct get's revision of 0 would end on the
// restart's filter.
func TestARestartWhoseSettleMeetsACopyBehindItsLeaderPullsUnderTheNewestRow(t *testing.T) {
	t.Parallel()
	for _, behind := range []struct {
		name  string
		newer func(t *testing.T, kv natsgo.KeyValue, read natsgo.KeyValueEntry) func(n int32) (natsgo.KeyValueEntry, error)
	}{
		{"restarts_row_after_the_settles_read", func(t *testing.T, kv natsgo.KeyValue, read natsgo.KeyValueEntry) func(int32) (natsgo.KeyValueEntry, error) {
			storeNewerRow(t, kv, read, heldAdded)
			return func(n int32) (natsgo.KeyValueEntry, error) {
				if n == 1 {
					return nil, nil
				}
				return read, nil
			}
		}},
		{"delete_of_the_row_stored_again", func(t *testing.T, kv natsgo.KeyValue, read natsgo.KeyValueEntry) func(int32) (natsgo.KeyValueEntry, error) {
			if err := kv.Delete(read.Key()); err != nil {
				t.Errorf("delete %s's interest row under the restart: %v", read.Key(), err)
			}
			storeNewerRow(t, kv, read, heldAdded)
			return func(int32) (natsgo.KeyValueEntry, error) { return nil, natsgo.ErrKeyNotFound }
		}},
	} {
		t.Run(behind.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			sessionID := "ses_settle_behind_" + behind.name
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", heldFollowed))
			before := rig.store(t, heldMessage)
			rig.awaitPending(t, sessionID, 1)
			added := rig.store(t, heldAddedMessage)
			kv := interestBucket(t, rig.sessionConsumerRig)
			read, err := kv.Get(sessionID)
			if err != nil {
				t.Fatalf("read %s's interest row before the restart: %v", sessionID, err)
			}
			var gets *atomic.Int32
			rig.deps.consumers.afterStoredRowRead = func() {
				if gets == nil {
					gets = holdInterestCopyBy(t, rig.harness.registry, sessionID, behind.newer(t, kv, read))
				}
			}
			_, pull, outcome := rig.relays.restart(testwait.Context(t), &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)})
			rig.deps.consumers.afterStoredRowRead = nil
			if pull == nil {
				t.Fatalf("the restart whose settle met a copy behind its leader pulled nothing (outcome %d), want a pull under the newest row", outcome)
			}
			defer pull.Stop()
			after := rig.store(t, heldMessage)
			for _, want := range []uint64{before, added, after} {
				message, err := pull.Next(testwait.Context(t))
				if err != nil {
					t.Fatalf("the restart's pull answered %v, want the message at %d", err, want)
				}
				if message.StreamSeq != want {
					t.Fatalf("the restart's pull delivered the message at %d (%s), want the message at %d: its filter is not the newest row's", message.StreamSeq, message.Subject, want)
				}
			}
			if gets == nil || gets.Load() < 2 {
				t.Fatalf("UNKNOWN: the copy behind answered no direct get after the settle's corrective pass, so the case tests nothing")
			}
		})
	}
}

func storeNewerRow(t *testing.T, kv natsgo.KeyValue, read natsgo.KeyValueEntry, topic string) {
	t.Helper()
	var row map[string]any
	if err := json.Unmarshal(read.Value(), &row); err != nil {
		t.Fatalf("decode %s's interest row: %v", read.Key(), err)
	}
	topics, _ := row["topics"].([]any)
	row["topics"] = append(topics, topic)
	value, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("encode %s's newer interest row: %v", read.Key(), err)
	}
	if _, err := kv.Put(read.Key(), value); err != nil {
		t.Errorf("store %s's newer interest row: %v", read.Key(), err)
	}
}

// The minute's re-check keeps a session that a writer holds again after the re-check's own read.
// The re-check reads the held session's row from the interest bucket's leader and finds it stored,
// a heartbeat wrote it; before the re-check acts on that read the row is lost again and a repair
// of the session's consumer holds. The session stays held, as that hold stands, and the next
// re-check after a heartbeat drops it. A re-check that dropped every session its read found stored
// would leave the gauge at 0 while the repair's hold stands.
func TestTheRecheckKeepsASessionHeldAgainAfterItsRead(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	_, held := heldMetrics(t, rig.sessionConsumerRig)
	const sessionID = "ses_held_again_after_the_recheck_read"
	heartbeat := consumerRegistration(sessionID, "epoch-1", heldFollowed)
	rig.subscribe(t, heartbeat)
	bucket := interestBucket(t, rig.sessionConsumerRig)
	hold := func() {
		if err := bucket.Delete(sessionID); err != nil {
			t.Errorf("delete %s's interest row: %v", sessionID, err)
			return
		}
		if err := repairConsumer(t, rig, sessionID); err != nil {
			t.Errorf("repair %s's consumer over its deleted row: %v", sessionID, err)
		}
	}
	hold()
	if got := held(); got != 1 {
		t.Fatalf("the listener serves %d sessions held after the repair over the deleted row, want 1", got)
	}
	rig.subscribe(t, heartbeat)
	requireRowStoredAgain(t, rig, sessionID)

	var heldAgain atomic.Bool
	runAfterLeaderRead(t, rig.harness.registry, sessionID, func() {
		hold()
		heldAgain.Store(true)
	})
	recheckHeld(t, rig.sessionConsumerRig)
	if !heldAgain.Load() {
		t.Fatalf("UNKNOWN: the re-check made no read of %s's row from the interest bucket's leader, so nothing held it again after that read", sessionID)
	}
	if got := held(); got != 1 {
		t.Errorf("the re-check whose read found the row stored, with the row lost and the session held again after that read, left the listener serving %d sessions held, want 1", got)
	}
	requireHeldLine(t, rig.sessionConsumerRig, sessionID, repairWriter(repairAfterRegistration), rowAbsent)

	rig.subscribe(t, heartbeat)
	requireRowStored(t, rig, sessionID, held)
}

func requireHeldRebuild(t *testing.T, rig *relayRig, sessionID string, filter []string, writer heldRebuildCase, cause string, counted func(writer, cause string) int64, held func() int64) {
	t.Helper()
	if got := rig.filters(t, sessionID); !slices.Equal(got, filter) {
		t.Errorf("the %s over a %s row left the filter %v, want the %v it had", writer.name, cause, got, filter)
	}
	if got := counted(writer.writer, cause); got < 1 {
		t.Errorf("the held-rebuild count for writer %q and cause %q is %d after the %s, want it risen", writer.writer, cause, got, writer.name)
	}
	if got := held(); got != 1 {
		t.Errorf("the listener serves %d sessions held after the %s over a %s row, want 1", got, writer.name, cause)
	}
	requireHeldLine(t, rig.sessionConsumerRig, sessionID, writer.writer, cause)
}

func requireHeldAMinuteLater(t *testing.T, rig *relayRig, sessionID string, filter []string, held func() int64) {
	t.Helper()
	lines := len(heldLines(t, rig.sessionConsumerRig, sessionID))
	recheckHeld(t, rig.sessionConsumerRig)
	if got := held(); got != 1 {
		t.Errorf("a minute after the hold, with no registration, the listener serves %d sessions held, want 1", got)
	}
	if got := len(heldLines(t, rig.sessionConsumerRig, sessionID)); got != lines+1 {
		t.Errorf("a minute after the hold the listener logged %d more held lines for %s, want 1", got-lines, sessionID)
	}
	if got := rig.filters(t, sessionID); !slices.Equal(got, filter) {
		t.Errorf("a minute after the hold the filter is %v, want the %v it had", got, filter)
	}
}

func requireNothingPulled(t *testing.T, rig *relayRig, sessionID string, first uint64) {
	t.Helper()
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	if info.Delivered.Stream >= first {
		t.Errorf("the consumer of %s delivered through %d, past the followed-topic message at %d that no relay received", sessionID, info.Delivered.Stream, first)
	}
	if info.NumWaiting != 0 {
		t.Errorf("%d pull requests of %s's consumer wait at the server while it is held, want none", info.NumWaiting, sessionID)
	}
}

func requireRowStored(t *testing.T, rig *relayRig, sessionID string, held func() int64) {
	t.Helper()
	requireRowStoredAgain(t, rig, sessionID)
	recheckHeld(t, rig.sessionConsumerRig)
	if got := held(); got != 0 {
		t.Errorf("the re-check after the heartbeat stored the row left %d sessions held, want 0", got)
	}
}

func requireRowStoredAgain(t *testing.T, rig *relayRig, sessionID string) {
	t.Helper()
	row, _, err := rig.harness.registry.RefreshAt(testwait.Context(t), sessionID)
	if err != nil || !slices.Contains(row.Topics, heldFollowed) {
		t.Fatalf("after the heartbeat the bucket answers row %+v (%v) for %s, want one holding %s", row, err, sessionID, heldFollowed)
	}
}

func storedRowBytes(t *testing.T, rig *sessionConsumerRig, sessionID string) string {
	t.Helper()
	entry, err := interestBucket(t, rig).Get(sessionID)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return ""
	}
	if err != nil {
		t.Fatalf("read %s's interest key: %v", sessionID, err)
	}
	return string(entry.Value())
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

func requireNeverHeld(t *testing.T, rig *sessionConsumerRig, sessionID, what string, counted func(writer, cause string) int64, held func() int64) {
	t.Helper()
	if lines := heldLines(t, rig, sessionID); len(lines) != 0 {
		t.Errorf("after the %s the listener logged %d held lines for %s, want none: %v", what, len(lines), sessionID, lines)
	}
	for _, writer := range heldRebuildCases {
		for _, cause := range missingRowCauses {
			if got := counted(writer.writer, cause.cause); got != 0 {
				t.Errorf("after the %s the held-rebuild count for writer %q and cause %q is %d, want 0", what, writer.writer, cause.cause, got)
			}
		}
	}
	if got := held(); got != 0 {
		t.Errorf("after the %s the listener serves %d sessions held, want 0", what, got)
	}
}

func interestBucket(t *testing.T, rig *sessionConsumerRig) natsgo.KeyValue {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	return kv
}

func heldLines(t *testing.T, rig *sessionConsumerRig, sessionID string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(rig.harness.logs.String()) {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["level"] == "ERROR" &&
			record["msg"] == "listener held a session consumer filter: the session's interest row is missing" &&
			record["session_id"] == sessionID {
			lines = append(lines, record)
		}
	}
	return lines
}

func requireHeldLine(t *testing.T, rig *sessionConsumerRig, sessionID, writer, cause string) {
	t.Helper()
	for _, line := range heldLines(t, rig, sessionID) {
		if line["writer"] == writer && line["cause"] == cause {
			return
		}
	}
	t.Errorf("the log holds no held-rebuild line for %s with writer %q and cause %q:\n%s", sessionID, writer, cause, rig.harness.logs.String())
}

package writerhold

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

const storeMadeOnRequest = "KV_envoy_webhook_handled"

var storesOnlyTheTopologyJobMakes = []string{"KV_envoy_fanout", "KV_envoy_fanout_liveness", "KV_envoy_session_records", storeMadeOnRequest}

func (h *heldStack) loseStores(stores ...string) {
	h.t.Helper()
	id := h.s.Prepare(h.t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(h.t, id)
	h.deleteStores(stores...)
	h.s.Release(h.t, id)
}

func (h *heldStack) deleteStores(stores ...string) {
	h.t.Helper()
	nc := h.heldOperatorConn()
	defer nc.Close()
	js, err := jetstream.New(nc)
	require.NoError(h.t, err)
	for _, store := range stores {
		require.NoError(h.t, js.DeleteStream(context.Background(), store), "delete %s", store)
	}
}

func (h *heldStack) putStoreBack(store string) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	nc := h.heldOperatorConn()
	defer nc.Close()
	legacy, err := nc.JetStream(nats.MaxWait(time.Minute))
	require.NoError(h.t, err)
	if bucket := strings.TrimPrefix(store, kvStreamPrefix); slices.Contains(bus.CopiedBuckets(), bucket) {
		_, err = bus.CreateCopiedBucket(ctx, nc, legacy, bucket, 3)
	} else {
		stream, declared := streamset.Find(streamset.Declared(streamset.Settings{Replicas: 3}), store)
		require.True(h.t, declared, "%s is not declared", store)
		err = streamset.Ensure(ctx, nc, legacy, stream)
	}
	require.NoError(h.t, err, "make %s again", store)
	h.s.AwaitStreamLeaders(h.t, []string{store})
}

func (h *heldStack) completeHold() string {
	h.t.Helper()
	ctx := context.Background()
	id := h.s.Prepare(h.t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(h.t, id)
	_, err := h.s.Records.Admit(ctx, id, holdrecord.Request{Command: CommandStreamsUpdate}, nil)
	require.NoError(h.t, err)
	require.NoError(h.t, h.s.Records.AppendDone(ctx, id, CommandStreamsUpdate, nil))
	require.True(h.t, h.journal(id).Complete)
	return id
}

func (h *heldStack) endHold(action, id string, named ...string) (int, string, string) {
	h.t.Helper()
	args := []string{action, "--hold", id, "--reason", "end the hold"}
	for _, store := range named {
		args = append(args, "--missing-store", store)
	}
	return h.run(args...)
}

// The stores are compared before the hold's end changes anything: each refusal leaves the row and
// the barrier key as they were, and the release that was refused passes once the stores are back.
func TestHoldReleaseRefusesUntilEveryStoreIsBack(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	h.awaitStreamLeaders()
	roles, measure := kvStreamPrefix+bus.RoleClaimBucket, streamset.MeasureStream
	id := h.completeHold()
	h.putBarriers(bus.InterestBucket)
	h.deleteStores(roles, measure)
	row := h.rowText()
	refused := func(what, action string, named []string, says ...string) {
		t.Helper()
		code, _, stderr := h.endHold(action, id, named...)
		require.Equal(t, 1, code, "%s: %s", what, stderr)
		for _, words := range says {
			require.Contains(t, stderr, words, what)
		}
		require.Equal(t, row, h.rowText(), "%s changed the row", what)
		held := h.heldOperatorConn()
		defer held.Close()
		require.EqualValues(t, 1, barrierKeyRecords(t, held, bus.InterestBucket), "%s removed the barrier key", what)
	}
	const lacksBoth, bothFlags = "the hub lacks ENVOY_MEASURE, KV_envoy_roles", "--missing-store ENVOY_MEASURE --missing-store KV_envoy_roles\n"
	refused("release", actionRelease, nil, lacksBoth, "envoy-infra hold abort --hold "+id+" ", bothFlags)
	refused("abort with no name", actionAbort, nil, lacksBoth, "with exactly: "+bothFlags)
	refused("abort with one name of two", actionAbort, []string{roles}, lacksBoth, "with exactly: "+bothFlags)
	refused("abort with a name too many", actionAbort, []string{roles, measure, bus.Stream}, lacksBoth, "with exactly: "+bothFlags)

	h.putStoreBack(measure)
	refused("abort with a name whose store is back", actionAbort, []string{roles, measure},
		"the hub lacks KV_envoy_roles;", "with exactly: --missing-store KV_envoy_roles\n")
	h.putStoreBack(roles)
	refused("abort with names whose stores are all back", actionAbort, []string{roles, measure}, "so run hold release")

	code, _, stderr := h.endHold(actionRelease, id)
	require.Zero(t, code, "the same release with every store back: %s", stderr)
	h.requireNoBarrierKeyAfterTheMove(bus.InterestBucket)
}

// Abort is the way out for a store that cannot come back: it ends a complete hold only after the
// release's refusal, and its intent keeps the names that the operator gave.
func TestHoldAbortEndsAHoldWithoutTheStoreItNames(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	h.awaitStreamLeaders()
	roles := kvStreamPrefix + bus.RoleClaimBucket
	id := h.completeHold()
	h.deleteStores(roles)

	code, _, stderr := h.endHold(actionAbort, id, roles)
	require.Equal(t, 1, code, "abort before any release: %s", stderr)
	require.Contains(t, stderr, "the record is complete")
	code, _, stderr = h.endHold(actionRelease, id)
	require.Equal(t, 1, code, "release with %s missing: %s", roles, stderr)

	code, stdout, stderr := h.endHold(actionAbort, id, roles, roles)
	require.Zero(t, code, "abort naming the missing store: %s", stderr)
	require.Contains(t, stdout, "the hub lacks "+roles+"; the abort ends the hold without them")
	require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase)
	intent, ok := h.journal(id).Latest(holdrecord.CommandAbort, holdrecord.StateIntent)
	require.True(t, ok)
	require.Equal(t, "true", intent.Inputs["missing_store."+roles])
	h.requireStreamAbsent(roles)
}

// A hub without accounts lacks each store that waits for them, and a hub that nobody asked to hold an
// opt-in store lacks it. `hold set` records them, so each end passes without them.
func TestHoldEndsWithoutAStoreMadeOnlyOnRequest(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	h.awaitStreamLeaders()
	h.loseStores(storesOnlyTheTopologyJobMakes...)
	id := h.prepared(holdrecord.WorkflowCutover)
	code, _, stderr := h.run(actionSet, "--hold", id, "--reason", "a hub without the stores")
	require.Zero(t, code, "hold set: %s", stderr)
	require.Equal(t, storesOnlyTheTopologyJobMakes, holdrecord.ExpectedAbsent(h.journal(id)))
	code, stdout, stderr := h.endHold(actionRelease, id)
	require.Zero(t, code, "release without %v: %s", storesOnlyTheTopologyJobMakes, stderr)
	for _, store := range storesOnlyTheTopologyJobMakes {
		require.Contains(t, stdout, "the hub does not hold "+store+", which was absent when the hold was set")
	}
	require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase)

	id = h.s.Prepare(t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(t, id, storesOnlyTheTopologyJobMakes...)
	_, err := h.s.Records.Admit(t.Context(), id, holdrecord.Request{Command: CommandStreamsUpdate}, nil)
	require.NoError(t, err)
	require.NoError(t, h.s.Records.AppendStop(t.Context(), id, CommandStreamsUpdate, "the update's stop"))
	code, stdout, stderr = h.endHold(actionAbort, id)
	require.Zero(t, code, "abort without %v: %s", storesOnlyTheTopologyJobMakes, stderr)
	require.NotContains(t, stdout, "the hub lacks")
	require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase)
}

// An opt-in store that the hub held at `hold set` is missing like any other once the hub loses it.
func TestHoldReleaseRefusesWithoutAStoreMadeOnRequestThatTheHoldLost(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	h.awaitStreamLeaders()
	id := h.prepared(holdrecord.WorkflowCutover)
	code, _, stderr := h.run(actionSet, "--hold", id, "--reason", "a hub with the store")
	require.Zero(t, code, "hold set: %s", stderr)
	h.deleteStores(storeMadeOnRequest)
	code, _, stderr = h.endHold(actionRelease, id)
	require.Equal(t, 1, code, "release with %s lost: %s", storeMadeOnRequest, stderr)
	require.Contains(t, stderr, "the hub lacks "+storeMadeOnRequest+";")
	require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase)

	h.putStoreBack(storeMadeOnRequest)
	code, _, stderr = h.endHold(actionRelease, id)
	require.Zero(t, code, "release once %s is back: %s", storeMadeOnRequest, stderr)
}

// A broker older than this command does not grant the read of an opt-in store before the hold. `hold
// set` then says what to deploy, and leaves the journal and the row as they were.
func TestHoldSetWithAnOlderBrokerSaysToDeployTheBrokerFirst(t *testing.T) {
	h := newHeldStack(t)
	id := h.prepared(holdrecord.WorkflowCutover)
	row, read := h.rowText(), fmt.Sprintf(natsserver.JSApiStreamInfoT, storeMadeOnRequest)
	h.op.Connect = func(context.Context) (*nats.Conn, error) {
		return nats.Connect(nats.DefaultURL, nats.InProcessServer(storesHub(t, func(subject string) string {
			if subject == read {
				return refuses + subject
			}
			return ""
		})), nats.NoReconnect())
	}
	code, _, stderr := h.run(actionSet, "--hold", id, "--reason", "an older broker")
	require.Equal(t, 2, code, "hold set: %s", stderr)
	require.Contains(t, stderr, "UNKNOWN "+StepPreflight)
	require.Contains(t, stderr, storeMadeOnRequest)
	require.Contains(t, stderr, "deploy the broker first")
	require.Empty(t, h.journal(id).Ops)
	require.Equal(t, row, h.rowText())
}

// requireNoExceptionOf loses store, which a stopped command of hold id found, and requires that the
// hold's release refuses for it.
func (h *heldStack) requireNoExceptionOf(id, store string) {
	h.t.Helper()
	require.Empty(h.t, holdrecord.ExpectedAbsent(h.journal(id)))
	h.deleteStores(store)
	code, _, stderr := h.endHold(actionRelease, id)
	require.Equal(h.t, 1, code, "release with %s lost: %s", store, stderr)
	require.Contains(h.t, stderr, "the hub lacks "+store+";")
}

// A release that stops for one store has found another, which `hold set` recorded as absent. That
// ends the exception, so the next release refuses for the store when the hub has lost it since.
func TestHoldAStoppedReleaseRecordsAnExceptedStoreThatItFinds(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	h.awaitStreamLeaders()
	excepted, other := kvStreamPrefix+bus.MergeStateBucket, kvStreamPrefix+bus.RoleClaimBucket
	id := h.s.Prepare(t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(t, id, excepted)
	h.deleteStores(other)
	code, _, stderr := h.endHold(actionRelease, id)
	require.Equal(t, 1, code, "release with %s missing: %s", other, stderr)
	require.Contains(t, stderr, "the hub lacks "+other+";")

	h.putStoreBack(other)
	h.requireNoExceptionOf(id, excepted)
}

// The same for an abort that stops: here its names are wrong.
func TestHoldAStoppedAbortRecordsAnExceptedStoreThatItFinds(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	h.awaitStreamLeaders()
	excepted, other := kvStreamPrefix+bus.MergeStateBucket, kvStreamPrefix+bus.RoleClaimBucket
	h.loseStores(excepted)
	id := h.s.Prepare(t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(t, id, excepted)
	h.deleteStores(other)
	code, _, stderr := h.endHold(actionRelease, id)
	require.Equal(t, 1, code, "release with %s missing: %s", other, stderr)
	require.Equal(t, []string{excepted}, holdrecord.ExpectedAbsent(h.journal(id)))

	h.putStoreBack(excepted)
	code, _, stderr = h.endHold(actionAbort, id, streamset.MeasureStream)
	require.Equal(t, 1, code, "abort with a name of another store: %s", stderr)
	require.Equal(t, holdrecord.LeftUnchanged, h.lastEntry(id).Outputs["left"])

	h.putStoreBack(other)
	h.requireNoExceptionOf(id, excepted)
}

// The same for a command that runs in the hold and stops with nothing changed.
func TestHoldAStoppedHeldCommandRecordsAnExceptedStoreThatItFinds(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	h.awaitStreamLeaders()
	excepted := kvStreamPrefix + bus.MergeStateBucket
	id := h.s.Prepare(t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(t, id, excepted)
	refused := errors.New("the change refused")
	_, err := RunHeld(t.Context(), h.s.Records, h.op, HeldCommand{
		Workflow: holdrecord.WorkflowStreamsUpdate, Command: CommandStreamsUpdate, HoldID: id,
		Reason: "an update that changes nothing",
		Change: func(context.Context, *nats.Conn, string) (map[string]Change, map[string]string, error) {
			return nil, nil, refused
		},
	}, io.Discard)
	require.ErrorIs(t, err, refused)
	require.Equal(t, holdrecord.LeftUnchanged, h.lastEntry(id).Outputs["left"])
	h.requireNoExceptionOf(id, excepted)
}

// A rerun of `hold set` that stops before its new intent, here at the serving broker's read, has read
// the stores by then.
func TestHoldASetStoppedBeforeItsIntentRecordsAnExceptedStoreThatItFinds(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	h.awaitStreamLeaders()
	excepted := kvStreamPrefix + bus.MergeStateBucket
	inputs := h.stackProbeRecord(time.Time{})
	maps.Copy(inputs, holdrecord.ExpectedAbsentInputs([]string{excepted}))
	id := h.stoppedSetWith(inputs)
	h.d.ServingBroker = func(context.Context, BrokerSelection) (BrokerReading, error) {
		return BrokerReading{}, refusef(StepPreflight, "the serving broker runs another build")
	}
	code, _, stderr := h.run(actionSet, "--hold", id, "--reason", "a broker of another build")
	require.Equal(t, 1, code, "hold set's rerun: %s", stderr)
	require.Contains(t, stderr, "the serving broker runs another build")
	require.Equal(t, holdrecord.StateStop, h.lastEntry(id).State)
	h.requireNoExceptionOf(id, excepted)
}

// An abort that is refused for its names changed nothing, so release still ends a hold in which no
// other command ran.
func TestHoldReleaseEndsAHoldAfterAnAbortRefusedForItsNames(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	h.awaitStreamLeaders()
	roles := kvStreamPrefix + bus.RoleClaimBucket
	id := h.s.Prepare(t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(t, id)
	h.deleteStores(roles)

	code, _, stderr := h.endHold(actionRelease, id)
	require.Equal(t, 1, code, "release with %s missing: %s", roles, stderr)
	code, _, stderr = h.endHold(actionAbort, id, streamset.MeasureStream)
	require.Equal(t, 1, code, "abort with a name of another store: %s", stderr)
	require.Contains(t, stderr, "with exactly: --missing-store "+roles+"\n")
	require.Equal(t, holdrecord.LeftUnchanged, h.lastEntry(id).Outputs["left"])

	h.putStoreBack(roles)
	code, _, stderr = h.endHold(actionRelease, id)
	require.Zero(t, code, "release once %s is back: %s", roles, stderr)
}

// Another run can complete the record while abort starts. Abort then needs each missing store named,
// as on every complete record. It fails when abort compares by a journal older than its admission.
func TestHoldAbortComparesTheStoresByTheJournalOfItsAdmission(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	h.awaitStreamLeaders()
	ctx, roles := context.Background(), kvStreamPrefix+bus.RoleClaimBucket
	id := h.s.Prepare(t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(t, id)
	update := holdrecord.Request{Command: CommandStreamsUpdate}
	_, err := h.s.Records.Admit(ctx, id, update, nil)
	require.NoError(t, err)
	require.NoError(t, h.s.Records.AppendStop(ctx, id, CommandStreamsUpdate, "the first run's stop"))
	h.deleteStores(roles)
	row, other := h.rowText(), h.s.Broker.Client(t)
	h.afterTheNextRead(recordsPath, func() {
		_, err := other.Admit(ctx, id, update, nil)
		if err == nil {
			err = other.AppendDone(ctx, id, CommandStreamsUpdate, nil)
		}
		if err == nil {
			_, err = other.Admit(ctx, id, holdrecord.Request{Command: holdrecord.CommandRelease}, nil)
		}
		if err == nil {
			err = other.AppendStop(ctx, id, holdrecord.CommandRelease, "the hub lacks "+roles)
		}
		if err != nil {
			t.Errorf("complete hold %s from another run: %v", id, err)
		}
	})

	code, _, stderr := h.endHold(actionAbort, id)
	require.Equal(t, 1, code, "abort with no name: %s", stderr)
	require.Contains(t, stderr, "with exactly: --missing-store "+roles+"\n")
	require.Equal(t, row, h.rowText(), "the refused abort changed the row")
}

// A reading that the hub refuses says nothing of what is missing, so neither command takes it as a
// loss or as a pass. The release on the hub itself then ends the same hold.
func TestHoldStoresThatCannotBeReadEndNoHold(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	h.awaitStreamLeaders()
	roles := kvStreamPrefix + bus.RoleClaimBucket
	id := h.completeHold()
	row := h.rowText()
	connect := h.op.Connect
	for _, refused := range []string{natsserver.JSApiStreams, fmt.Sprintf(natsserver.JSApiStreamInfoT, roles)} {
		h.op.Connect = func(context.Context) (*nats.Conn, error) {
			return nats.Connect(nats.DefaultURL, nats.InProcessServer(storesHub(t, func(subject string) string {
				if subject == refused {
					return refuses + subject
				}
				return ""
			})), nats.NoReconnect())
		}
		for _, end := range []struct {
			action string
			named  []string
		}{{actionRelease, nil}, {actionAbort, []string{roles}}} {
			code, _, stderr := h.endHold(end.action, id, end.named...)
			require.Equal(t, 2, code, "%s with %s refused: %s", end.action, refused, stderr)
			require.Contains(t, stderr, "UNKNOWN "+StepStores, "%s with %s refused", end.action, refused)
			require.Contains(t, stderr, refused, "%s with %s refused", end.action, refused)
			require.NotContains(t, stderr, "the hub lacks", "%s with %s refused", end.action, refused)
			require.Equal(t, row, h.rowText(), "%s with %s refused changed the row", end.action, refused)
		}
	}
	h.op.Connect = connect
	code, _, stderr := h.endHold(actionRelease, id)
	require.Zero(t, code, "the release on the hub: %s", stderr)
}

// storesHub lists every store of the table and answers each one's info, but where other answers.
func storesHub(t *testing.T, other func(subject string) string) standIn {
	names, infos := namesPage(t, tableStores()...), map[string]string{}
	for _, store := range tableStores() {
		infos[fmt.Sprintf(natsserver.JSApiStreamInfoT, store)] = ledInfo(t, store, "n1")
	}
	return func(subject string) string {
		if answer := other(subject); answer != "" {
			return answer
		}
		if subject == natsserver.JSApiStreams {
			return names
		}
		return infos[subject]
	}
}

// A listed store whose info one server answers `stream not found` is not missing, and it is no pass
// until the hub answers its info.
func TestHoldAListedStoreThatAnswersNotFoundIsReadAgain(t *testing.T) {
	roles := kvStreamPrefix + bus.RoleClaimBucket
	for _, row := range []struct {
		name   string
		missed int
		took   time.Duration
		check  func(t *testing.T, err error)
	}{
		{"its info comes at the third read", 2, 2 * restartPoll, func(t *testing.T, err error) { require.NoError(t, err) }},
		{"its info never comes", 1 << 30, streamInfoWithin, func(t *testing.T, err error) {
			requireUnknown(t, err, StepStores, roles, "stream not found")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			reads := 0
			var read storesRead
			var err error
			took := onStandIn(t, storesHub(t, func(subject string) string {
				if subject != fmt.Sprintf(natsserver.JSApiStreamInfoT, roles) {
					return ""
				}
				if reads++; reads <= row.missed {
					return streamNotFound
				}
				return ""
			}), func(ctx context.Context, nc *nats.Conn) {
				op := &Operator{Connect: func(context.Context) (*nats.Conn, error) { return nc, nil }}
				read, err = op.readStores(ctx, holdrecord.Done{})
			})
			row.check(t, err)
			require.Empty(t, read)
			require.Equal(t, row.took, took, "the reading ended with %v", err)
		})
	}
}

// One server's `stream not found` in hold set's first run is no expected absence once the same run
// finds the hub listing the store: when the hub then loses it, the release refuses.
func TestHoldAStoreThatTheSetsRerunFoundIsMissingWhenItIsGone(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	h.awaitStreamLeaders()
	selection := kvStreamPrefix + bus.SessionConsumersBucket
	h.loseStores(selection)
	id := h.prepared(holdrecord.WorkflowCutover)
	h.makeAfterStep1(bus.SessionConsumersBucket)
	code, _, stderr := h.run(actionSet, "--hold", id, "--reason", "step 1 reads a store absent")
	require.Equal(t, 2, code, "hold set: %s", stderr)
	intent, ok := h.journal(id).Latest(holdrecord.CommandSet, holdrecord.StateIntent)
	require.True(t, ok)
	require.Equal(t, "true", intent.Inputs["expected_absent."+selection])
	require.Empty(t, holdrecord.ExpectedAbsent(h.journal(id)), "the run's stop does not record the store that it found")

	code, _, stderr = h.run(actionSet, "--hold", id, "--reason", "the rerun reads it")
	require.Zero(t, code, "hold set's rerun: %s", stderr)
	require.Empty(t, holdrecord.ExpectedAbsent(h.journal(id)))
	h.deleteStores(selection)
	code, _, stderr = h.endHold(actionRelease, id)
	require.Equal(t, 1, code, "release with %s gone: %s", selection, stderr)
	require.Contains(t, stderr, "the hub lacks "+selection)
}

// A killed set's rerun that reads a store which the hold excepts writes that in an intent of its own
// before it goes on, so a rerun that is killed too leaves the sighting on record. The test reads the
// journal at the rerun's next step, where a kill writes no stop.
func TestHoldAKilledSetsRerunEndsTheExceptionOfAStoreThatItFinds(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	h.awaitStreamLeaders()
	selection := kvStreamPrefix + bus.SessionConsumersBucket
	id := h.prepared(holdrecord.WorkflowCutover)
	inputs := h.stackProbeRecord(time.Time{})
	maps.Copy(inputs, holdrecord.ExpectedAbsentInputs([]string{selection}))
	_, err := h.s.Records.Admit(context.Background(), id, holdrecord.Request{Command: holdrecord.CommandSet}, inputs)
	require.NoError(t, err)
	connect, calls, excepted := h.op.Connect, 0, []string{selection}
	h.op.Connect = func(ctx context.Context) (*nats.Conn, error) {
		if calls++; calls == 2 {
			excepted = holdrecord.ExpectedAbsent(h.journal(id))
			return nil, errors.New("the hub is away")
		}
		return connect(ctx)
	}
	code, _, stderr := h.run(actionSet, "--hold", id, "--reason", "the killed set's rerun")
	h.op.Connect = connect
	require.Equal(t, 2, code, "hold set's rerun, whose second connection fails: %s", stderr)
	require.Equal(t, natsgrant.OperatorPhaseHeld, h.row().Phase)
	require.Empty(t, excepted, "the rerun went on with no record of the store that it found")

	h.deleteStores(selection)
	code, _, stderr = h.endHold(actionRelease, id)
	require.Equal(t, 1, code, "release with %s gone: %s", selection, stderr)
	require.Contains(t, stderr, "the hub lacks "+selection)
}

func barrierHubConnect(t *testing.T, hub *barrierHub) func(context.Context) (*nats.Conn, error) {
	return func(context.Context) (*nats.Conn, error) {
		return testnats.ConnectSeed(t, hub.url, "", nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	}
}

// The operator's login lists its own account alone, so a store that the list lacks is missing only
// on a hub whose configuration is read and declares no account.
func TestHoldAnUnlistedStoreIsMissingOnlyOnAHubOfOneAccount(t *testing.T) {
	roles := kvStreamPrefix + bus.RoleClaimBucket
	hub := (&barrierHub{unlisted: []string{roles}}).start(t)
	read := func(host Host, d holdrecord.Done) (storesRead, error) {
		op := &Operator{Hub: Hub{Host: host}, Connect: barrierHubConnect(t, hub)}
		return op.readStores(t.Context(), d)
	}
	accounts := wholeSource()
	accounts.Files["nats.conf"] += "accounts { A: {} }\n"
	for name, host := range map[string]Host{
		"a hub with accounts":             factsHost{source: accounts},
		"a host that answers no source":   factsHost{err: errors.New("no answer")},
		"a hold with no host to ask":      nil,
		"a source that names no server":   factsHost{source: &Source{}},
		"a host that read nothing at all": factsHost{},
	} {
		_, err := read(host, holdrecord.Done{})
		var unknown *Unknown
		require.ErrorAs(t, err, &unknown, name)
	}
	_, err := read(factsHost{source: accounts}, holdrecord.Done{})
	require.ErrorContains(t, err, "s0's configuration declares accounts (accounts)")

	one := factsHost{source: wholeSource()}
	stores, err := read(one, holdrecord.Done{})
	require.NoError(t, err)
	require.Equal(t, storesRead{missing: []string{roles}}, stores)
	stores, err = read(one, holdrecord.Done{Ops: []holdrecord.Operation{{Command: holdrecord.CommandSet, State: holdrecord.StateIntent,
		Inputs: holdrecord.ExpectedAbsentInputs([]string{roles})}}})
	require.NoError(t, err)
	require.Equal(t, storesRead{expectedAbsent: []string{roles}}, stores)
}

// Only abort takes the flag, and only for a store that it can compare: a name that no reading can
// match would be signed into the journal, whose size is limited.
func TestHoldOnlyAbortTakesAMissingStoreOfTheTable(t *testing.T) {
	deps := Deps{Records: func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
		return nil, errors.New("the broker's routes, which a usage error never opens")
	}}
	ends := []string{"--hold", "h", "--reason", "r", "--nats", "nats://hub"}
	const notTaken = "--missing-store is not taken: only abort ends a hold without a store"
	for _, row := range []struct {
		action string
		flags  []string
		store  string
		says   string
	}{
		{actionRelease, ends, streamset.MeasureStream, notTaken},
		{actionKeygen, nil, streamset.MeasureStream, notTaken},
		{actionBrokerCheck, nil, streamset.MeasureStream, notTaken},
		{actionAbort, ends, "ENVOY_MEASURES", `--missing-store "ENVOY_MEASURES" is no store of the table`},
	} {
		t.Run(row.action, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := slices.Concat([]string{row.action, "--missing-store", row.store}, row.flags, commonArgs)
			require.Equal(t, 2, Command(t.Context(), args, &stdout, &stderr, deps), "%s", stderr.String())
			require.Contains(t, stderr.String(), row.says)
		})
	}
}

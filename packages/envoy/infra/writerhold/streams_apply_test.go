package writerhold

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/infra/topologyrecord"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const sessionsStore = kvStreamPrefix + bus.SessionBucket

var recordName = topologyrecord.Name{Namespace: "envoy", Name: "envoy-topology-report"}

// record makes the topology record's ConfigMap, holding data, and has the stack's runs write it.
func (h *heldStack) record(data map[string]string) {
	h.t.Helper()
	h.t.Setenv(topologyrecord.Variable, recordName.String())
	_, err := h.s.Kube.Client.CoreV1().ConfigMaps(recordName.Namespace).Create(h.t.Context(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: recordName.Name, Namespace: recordName.Namespace, ResourceVersion: "1"}, Data: data,
	}, metav1.CreateOptions{})
	require.NoError(h.t, err)
}

// setRecord puts data in the ConfigMap in place of what it holds, as another writer's update.
func (h *heldStack) setRecord(ctx context.Context, data map[string]string) error {
	maps := h.s.Kube.Client.CoreV1().ConfigMaps(recordName.Namespace)
	held, err := maps.Get(ctx, recordName.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	held.Data = data
	_, err = maps.Update(ctx, held, metav1.UpdateOptions{})
	return err
}

func (h *heldStack) recorded() map[string]string {
	h.t.Helper()
	held, err := h.s.Kube.Client.CoreV1().ConfigMaps(recordName.Namespace).Get(h.t.Context(), recordName.Name, metav1.GetOptions{})
	require.NoError(h.t, err)
	return held.Data
}

func (h *heldStack) lanes() []string {
	h.t.Helper()
	keyed := topology.Declared()[0].HeldSubjects
	require.Len(h.t, keyed, 2)
	return slices.DeleteFunc(h.streamInfo(bus.Stream).Config.Subjects, func(subject string) bool { return !slices.Contains(keyed, subject) })
}

func lanesDenied(context.Context, HubFlags, string, []string) error { return nil }

// standing is what stood while the fake CLI ran a command.
type standing struct {
	phase  natsgrant.OperatorPhase
	record map[string]string
	err    error
}

// watched is a standard output that calls a mark's function once the run has printed the mark, before
// the run goes on.
type watched struct {
	bytes.Buffer
	marks map[string]func()
}

func (w *watched) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	for mark, seen := range w.marks {
		if strings.Contains(w.String(), mark) {
			delete(w.marks, mark)
			seen()
		}
	}
	return n, err
}

// operation runs `envoy-infra streams <args>`, and answers with its output what stood at each command
// of the fake CLI.
func (h *heldStack) operation(args ...string) (code int, stdout, stderr string, at map[string]standing) {
	h.t.Helper()
	at = map[string]standing{}
	out := &watched{marks: map[string]func(){}}
	for _, command := range []string{"preview", "up"} {
		out.marks["pulumi "+command+" ran"] = func() {
			row, rowErr := h.s.Records.Row(context.Background())
			held, err := h.s.Kube.Client.CoreV1().ConfigMaps(recordName.Namespace).Get(context.Background(), recordName.Name, metav1.GetOptions{})
			at[command] = standing{phase: row.Phase, record: held.Data, err: errors.Join(rowErr, err)}
		}
	}
	var diagnostics bytes.Buffer
	code = StreamsCommand(context.Background(), h.streamsArgs(args...), out, &diagnostics, h.d)
	h.t.Logf("envoy-infra streams %s: exit %d\n%s%s", strings.Join(args, " "), code, out.String(), diagnostics.String())
	return code, out.String(), diagnostics.String(), at
}

// requireEnded requires the hold of the last run to have ended with the entries ends.
func (h *heldStack) requireEnded(ends ...string) {
	h.t.Helper()
	row := h.row()
	require.Equal(h.t, natsgrant.OperatorPhaseReleased, row.Phase, "the operation left its hold set")
	commands := h.journalCommands(row.HoldID)
	require.Equal(h.t, ends, commands[max(0, len(commands)-len(ends)):], "%v", commands)
}

var (
	releasedAfter = []string{"streams update intent", "streams update done", "hold release intent", "hold release done"}
	abortedAfter  = []string{"streams update intent", "streams update stop", "hold abort intent", "hold abort done"}
)

// raiseALimit has the hub hold a store's byte limit above its row's, which the update refuses after it
// has applied the rows before it.
func (h *heldStack) raiseALimit() {
	h.t.Helper()
	h.asOperatorWithoutTheSteps(func(ctx context.Context, nc *nats.Conn) {
		h.update(ctx, nc, loweredStore, func(config *jetstream.StreamConfig) { config.MaxBytes *= 2 })
	})
}

// An operation that owes an apply runs one update in one hold of its own, records how the update ended,
// ends the hold, and only then is its apply made: while the CLI runs, the row is released and the
// record holds the update's end with the operation's key. The command makes that apply at its
// checkout's commit, or runs no CLI and prints the commit and the stack it was given.
//
// An update that ended refused is followed by its apply all the same, since it recorded its keys: with
// the command's own apply the refusal is still the command's failure, and with the caller's it exits 0.
// An update that failed, whose keys no record holds, and one that would shorten the session age, which
// applies nothing, are followed by none, and exit non-zero.
//
// Controls: an operation that applies inside its hold; one that makes no apply after a refused update;
// one that prints an owed apply after an update that failed, or after an age it refused; one that
// writes the age it was given though the update did not apply it.
func TestHoldAnOperationEndsItsHoldBeforeItsApply(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	caller := []string{"--apply-by-caller", "--stack", "staging", "--commit", commit}
	owed := "OWED apply commit=" + commit + " stack=staging\n"
	start := func(t *testing.T) (*heldStack, *fakePulumi, *applyReadBack) {
		f := newFakePulumi(t)
		h := newHeldStack(t)
		h.seedProtectedStreams()
		h.d.LaneDeny = lanesDenied
		h.record(map[string]string{"run-id": "the Job's", "result": "failed", "job-hold": "{}", "session-max-age": "2h0m0s"})
		read := h.installApplyReadBack(f)
		return h, f, read
	}
	requireStood := func(t *testing.T, at map[string]standing, result, lanes, age string) {
		t.Helper()
		for _, command := range []string{"preview", "up"} {
			stood, ran := at[command]
			require.True(t, ran, "no pulumi %s ran", command)
			require.NoError(t, stood.err)
			require.Equal(t, natsgrant.OperatorPhaseReleased, stood.phase, "pulumi %s ran inside the hold", command)
			require.Equal(t, result, stood.record["result"], "pulumi %s ran before the update's end was recorded", command)
			require.Equal(t, lanes, stood.record["lanes"])
			require.Equal(t, age, stood.record["session-max-age"])
			require.Equal(t, "{}", stood.record["job-hold"])
			require.NotEqual(t, "the Job's", stood.record["run-id"])
		}
	}

	t.Run("the lanes", func(t *testing.T) {
		h, f, read := start(t)
		read.log = "stream ENVOY_NOTIFICATIONS: allow_batched is absent, declared true: owed, the held streams update turns fast batch publishes on\n"
		code, stdout, _, at := h.operation(append([]string{wordLanes, "--lanes"}, f.form()...)...)
		require.Zero(t, code)
		requireStood(t, at, "passed", "on", "2h0m0s")
		f.requireApplied()
		require.Equal(t, 1, read.runs)
		require.Contains(t, stdout, "read back: topology check passed")
		require.NotContains(t, stdout, "OWED")
		require.Len(t, h.lanes(), 2)
		h.requireEnded(append([]string{"hold set intent", "hold set done"}, releasedAfter...)...)
	})

	t.Run("the lanes of a refused update", func(t *testing.T) {
		h, f, read := start(t)
		h.raiseALimit()
		code, _, stderr, at := h.operation(append([]string{wordLanes, "--lanes"}, f.form()...)...)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, loweredStore)
		requireStood(t, at, "refused", "on", "2h0m0s")
		require.Contains(t, at["preview"].record["refused"], loweredStore)
		f.requireApplied()
		require.Equal(t, 1, read.runs)
		require.Len(t, h.lanes(), 2)
		h.requireEnded(abortedAfter...)
	})

	t.Run("the lanes of a refused update for the caller", func(t *testing.T) {
		h, f, read := start(t)
		h.raiseALimit()
		code, stdout, stderr, _ := h.operation(append([]string{wordLanes, "--lanes"}, caller...)...)
		require.Zero(t, code)
		require.True(t, strings.HasSuffix(stdout, owed), stdout)
		require.Contains(t, stderr, "the update was refused, and its apply follows")
		require.Empty(t, f.runs())
		require.Zero(t, read.runs)
		require.Equal(t, "refused", h.recorded()["result"])
		require.Equal(t, "on", h.recorded()["lanes"])
		h.requireEnded(abortedAfter...)
	})

	t.Run("a longer session age", func(t *testing.T) {
		h, f, read := start(t)
		code, stdout, _, at := h.operation(append([]string{wordSessionAge, "--session-max-age", "3h"}, f.form()...)...)
		require.Zero(t, code)
		requireStood(t, at, "passed", "", "3h0m0s")
		f.requireApplied()
		require.Equal(t, 1, read.runs)
		require.Contains(t, stdout, "read back: topology check passed")
		require.Equal(t, 3*time.Hour, h.streamInfo(sessionsStore).Config.MaxAge)
		digest := topology.InputsDigest(topology.Inputs{SessionMaxAge: 3 * time.Hour})
		require.NotEqual(t, topology.InputsDigest(topology.DefaultInputs()), digest)
		for _, stream := range streamset.Declared(streamset.Settings{Replicas: 3, SessionMaxAge: 3 * time.Hour}) {
			if stream.Row != nil && !stream.Row.Unresolved() {
				require.Equal(t, digest, h.streamInfo(stream.Name).Config.Metadata[topology.InputsMetadataKey], stream.Name)
			}
		}
		h.requireEnded(releasedAfter...)
	})

	for _, form := range []string{"command", "caller"} {
		t.Run("a shorter session age for the "+form, func(t *testing.T) {
			h, f, read := start(t)
			args := []string{wordSessionAge, "--session-max-age", "1h"}
			if form == "caller" {
				args = append(args, caller...)
			} else {
				args = append(args, f.form()...)
			}
			before := h.streamInfo(sessionsStore).Config
			code, stdout, stderr, _ := h.operation(args...)
			require.Equal(t, 1, code)
			require.Contains(t, stderr, sessionsStore+": max_age")
			require.Contains(t, stderr, "no held command lowers it")
			require.NotContains(t, stdout, "OWED")
			require.Empty(t, f.runs())
			require.Zero(t, read.runs)
			require.Equal(t, before, h.streamInfo(sessionsStore).Config)
			h.requireStreamAbsent(streamset.MeasureStream)
			require.Equal(t, "refused", h.recorded()["result"])
			require.Equal(t, "2h0m0s", h.recorded()["session-max-age"])
			h.requireEnded(abortedAfter...)
		})
	}

	t.Run("an apply that fails", func(t *testing.T) {
		h, f, read := start(t)
		f.write("fail", "up\n")
		code, _, stderr, at := h.operation(append([]string{wordLanes, "--lanes"}, f.form()...)...)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "the update is recorded, and its envoy-cluster/ apply to stack prod is still owed: pulumi up")
		requireStood(t, at, "passed", "on", "2h0m0s")
		require.Zero(t, read.runs)
		require.Equal(t, "passed", h.recorded()["result"])
		h.requireEnded(releasedAfter...)
	})

	t.Run("a read-back that fails", func(t *testing.T) {
		h, f, read := start(t)
		read.log = "stream ENVOY_CI_EVENTS: max_age is 24h0m0s, declared 72h0m0s\n"
		read.exit = 1
		code, _, stderr, at := h.operation(append([]string{wordLanes, "--lanes"}, f.form()...)...)
		require.Equal(t, 1, code)
		require.Contains(t, stderr, "the read-back after the envoy-cluster/ apply found differences")
		require.Contains(t, stderr, "ENVOY_CI_EVENTS")
		requireStood(t, at, "passed", "on", "2h0m0s")
		f.requireApplied()
		require.Equal(t, 1, read.runs)
		h.requireEnded(releasedAfter...)
	})

	t.Run("an update that fails", func(t *testing.T) {
		h, f, read := start(t)
		h.brokerFails(journalWrite(CommandStreamsUpdate, holdrecord.StateDone))
		code, stdout, _, _ := h.operation(append([]string{wordLanes, "--lanes"}, caller...)...)
		require.NotZero(t, code)
		require.NotContains(t, stdout, "OWED")
		require.Empty(t, f.runs())
		require.Zero(t, read.runs)
		require.Equal(t, "failed", h.recorded()["result"])
		require.NotContains(t, h.recorded(), "lanes")
		h.requireEnded(abortedAfter...)
	})
}

// updateInAHold runs `envoy-infra streams update` with args in a hold set without its steps, and then
// ends that hold.
func (h *heldStack) updateInAHold(args ...string) (code int, stdout, stderr string) {
	h.t.Helper()
	id := h.s.Prepare(h.t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(h.t, id)
	code, stdout, stderr = h.streamsRun(nil, append([]string{"update", "--hold", id}, args...)...)
	end := actionRelease
	if code != 0 {
		end = actionAbort
	}
	ended, _, _ := h.run(end, "--hold", id, "--reason", "the update ended")
	require.Zero(h.t, ended)
	return code, stdout, stderr
}

// Each update writes its run to the record that the input names, and none where it names none. Without
// --lanes it leaves the record's lanes as they are, on and absent alike; with them it records them on
// though this build has no read of their deny, so that the hub captures neither, the page says so and
// the record owes both. An update whose record cannot be started changes nothing at the hub, and one
// that failed after its changes records neither key. Where a topology Job's run began while the update
// ran, the update's end adds its own two keys to that run's record and says so.
//
// Controls: an update that writes the lanes it was not given; one that records its keys after a
// failure; one that goes on with no record of its start.
func TestHoldAnUpdateWritesItsRunToTheRecord(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	job := map[string]string{"run-id": "the Job's", "digest": "old", "result": "failed", "failure": "x", "job-hold": "{}"}

	h.t.Setenv(topologyrecord.Variable, recordName.String())
	code, _, stderr := h.updateInAHold()
	require.NotZero(t, code)
	require.Contains(t, stderr, "start the topology record "+recordName.String())
	h.requireStreamAbsent(streamset.MeasureStream)

	h.record(job)
	h.t.Setenv(topologyrecord.Variable, "")
	code, _, _ = h.updateInAHold()
	require.Zero(t, code)
	require.Equal(t, job, h.recorded(), "an update given no record wrote one")

	h.t.Setenv(topologyrecord.Variable, recordName.String())
	code, _, _ = h.updateInAHold()
	require.Zero(t, code)
	first := h.recorded()
	require.Regexp(t, "^[0-9a-f]{32}$", first["run-id"])
	require.Equal(t, "passed", first["result"])
	require.Equal(t, "2h0m0s", first["session-max-age"])
	require.Equal(t, "{}", first["job-hold"])
	require.NotContains(t, first, "lanes")
	require.NotContains(t, first, "failure")
	require.Contains(t, first["owed"], topologyrecord.ReasonLaneKey)

	code, _, stderr = h.updateInAHold("--lanes")
	require.Zero(t, code)
	require.Contains(t, stderr, ErrNoLaneDenyRead.Error())
	require.Contains(t, stderr, "streams update --lanes")
	require.Empty(t, h.lanes())
	require.Equal(t, "on", h.recorded()["lanes"])
	require.Contains(t, h.recorded()["owed"], topologyrecord.ReasonLaneKey)
	code, _, _ = h.updateInAHold()
	require.Zero(t, code)
	require.Equal(t, "on", h.recorded()["lanes"], "an update without the lanes changed the record's")

	require.NoError(t, h.setRecord(t.Context(), job))
	h.brokerFails(journalWrite(CommandStreamsUpdate, holdrecord.StateDone))
	code, _, _ = h.updateInAHold("--lanes")
	require.NotZero(t, code)
	require.Equal(t, "failed", h.recorded()["result"])
	require.NotContains(t, h.recorded(), "lanes")
	require.NotContains(t, h.recorded(), "session-max-age")

	h.d.LaneDeny = func(ctx context.Context, _ HubFlags, floor string, lanes []string) error {
		if floor != aFloor || len(lanes) != 2 {
			return errors.New("the lanes' deny was read for another floor or other lanes")
		}
		return h.setRecord(ctx, map[string]string{"run-id": "a later Job's", "digest": "new", "job-hold": "{}"})
	}
	code, stdout, _ := h.updateInAHold("--lanes")
	require.Zero(t, code)
	require.Len(t, h.lanes(), 2)
	require.Contains(t, stdout, "another run's id stands in the topology record")
	require.Equal(t, map[string]string{"run-id": "a later Job's", "digest": "new", "job-hold": "{}", "lanes": "on", "session-max-age": "2h0m0s"}, h.recorded())
}

// The retention of the row that --retention-row names is set to its row's by the held update, which
// names it in the hold's journal, and an update given no row refuses the difference.
//
// Control: a run that does not hand its update the row.
func TestHoldAnUpdateSetsTheRetentionOfTheRowItIsGiven(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	code, _, _ := h.updateInAHold()
	require.Zero(t, code)
	h.asOperatorWithoutTheSteps(func(ctx context.Context, nc *nats.Conn) {
		h.update(ctx, nc, topology.IntakeDeliveriesStream, func(config *jetstream.StreamConfig) { config.Retention = jetstream.LimitsPolicy })
	})
	code, _, stderr := h.updateInAHold()
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "retention")
	code, stdout, _ := h.updateInAHold("--retention-row", topology.IntakeDeliveriesStream)
	require.Zero(t, code)
	require.Contains(t, stdout, "set retention from Limits to Interest")
	require.Equal(t, nats.InterestPolicy, h.streamInfo(topology.IntakeDeliveriesStream).Config.Retention)
	intent, ok := h.journal(h.row().HoldID).Latest(CommandStreamsUpdate, holdrecord.StateIntent)
	require.True(t, ok)
	require.Equal(t, topology.IntakeDeliveriesStream, intent.Inputs["retention_row"])
}

package writerhold

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natsgrant"
)

// streamsRun runs `envoy-infra streams <args>` in the stack with the hold's flags, recorded the
// census's reader of the recorded session consumers, a reader of fresh names that names none, and
// no writer of the daemon stores.
func (h *heldStack) streamsRun(recorded RecordedSessionConsumers, args ...string) (int, string, string) {
	h.t.Helper()
	return h.streamsRunWith(recorded, nil, args...)
}

// streamsRunWith is streamsRun with stores, the census's writer of the daemon stores' stream ids.
func (h *heldStack) streamsRunWith(recorded RecordedSessionConsumers, stores StreamIDWriter, args ...string) (int, string, string) {
	h.t.Helper()
	return h.streamsRunReaders(CensusReaders{Recorded: recorded, FreshNames: noFreshNames, Stores: stores}, args...)
}

// streamsRunReaders runs `envoy-infra streams <args>` in the stack with readers.
func (h *heldStack) streamsRunReaders(readers CensusReaders, args ...string) (int, string, string) {
	h.t.Helper()
	var stdout, stderr bytes.Buffer
	d := h.d
	d.Readers = readers
	code := StreamsCommand(context.Background(), h.streamsArgs(args...), &stdout, &stderr, d)
	h.t.Logf("envoy-infra streams %s: exit %d\n%s%s", strings.Join(args, " "), code, stdout.String(), stderr.String())
	return code, stdout.String(), stderr.String()
}

// streamsArgs are args with the hold's flags of the stack, three copies unless args give
// --replicas, and a reason unless they give one.
func (h *heldStack) streamsArgs(args ...string) []string {
	full := append(append([]string{}, args...), commonArgs...)
	full = append(full, "--nats", h.s.Cluster.URL(), "--probe-token-file", "/dev/null")
	if !slices.Contains(args, "--replicas") {
		full = append(full, "--replicas", "3")
	}
	if !strings.Contains(strings.Join(args, " "), "--reason") {
		full = append(full, "--reason", "the row's streams "+args[0])
	}
	return full
}

// noStores is a writer of the daemon stores' stream ids for a stack with no daemon store: it
// changes nothing.
func noStores(context.Context, *nats.Conn, DaemonDeployments, []string, []string) (StreamIDResult, error) {
	return StreamIDResult{}, nil
}

// noFreshNames is a reader of the recorded fresh names for a stack with no selection record: it
// names none.
func noFreshNames(context.Context, *nats.Conn, DaemonDeployments, []string, string, []string) (FreshNamesRead, error) {
	return FreshNamesRead{Names: map[string][]string{}}, nil
}

// journalCommands are the hold's journal entries, each "<command> <state>".
func (h *heldStack) journalCommands(id string) []string {
	h.t.Helper()
	var out []string
	for _, op := range h.journal(id).Ops {
		out = append(out, op.Command+" "+op.State)
	}
	return out
}

// streamReplicas reads stream's replica count as the operator.
func (h *heldStack) streamReplicas(stream string) int {
	h.t.Helper()
	nc, err := h.s.ConnectOperator(context.Background())
	require.NoError(h.t, err)
	defer nc.Close()
	js, err := jetstream.New(nc)
	require.NoError(h.t, err)
	s, err := js.Stream(context.Background(), stream)
	require.NoError(h.t, err, "read %s", stream)
	return s.CachedInfo().Config.Replicas
}

// setReplicas updates stream to replicas copies as the operator under a hold of no steps
// (asOperatorWithoutTheSteps), through updateReplicas, which sends the update again until it is
// answered and then reads the stream back at that count.
func (h *heldStack) setReplicas(stream string, replicas int) {
	h.t.Helper()
	h.asOperatorWithoutTheSteps(func(ctx context.Context, nc *nats.Conn) {
		js, err := jetstream.New(nc)
		require.NoError(h.t, err)
		require.NoError(h.t, updateReplicas(ctx, js, stream, replicas, replicasUpdateTry), "set %s to %d copies", stream, replicas)
	})
}

// asOperatorWithoutTheSteps runs change on the operator's connection under a streams-update hold
// of no steps (holdtest's HoldWithoutTheSteps), once every protected stream's group has a leader,
// within three minutes, and then writes the update's intent and done entry and releases the hold,
// and waits for every leader again.
func (h *heldStack) asOperatorWithoutTheSteps(change func(ctx context.Context, nc *nats.Conn)) {
	h.t.Helper()
	ctx := context.Background()
	h.awaitStreamLeaders()
	id := h.s.Prepare(h.t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(h.t, id)
	nc, err := h.s.ConnectOperator(ctx)
	require.NoError(h.t, err)
	within, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	change(within, nc)
	nc.Close()
	_, err = h.s.Records.Admit(ctx, id, holdrecord.Request{Command: CommandStreamsUpdate}, nil)
	require.NoError(h.t, err)
	require.NoError(h.t, h.s.Records.AppendDone(ctx, id, CommandStreamsUpdate, nil))
	h.s.Release(h.t, id)
	h.awaitStreamLeaders()
}

// replicasUpdateTry bounds one read or update of a stream in updateReplicas: a clustered stream's
// update is answered by its group's leader alone (nats-server's processClusterUpdateStream), so a
// request sent while the group elects is never answered and is sent again.
const replicasUpdateTry = 10 * time.Second

// updateReplicas sets stream's copies to replicas on js, each read and each update bounded to try
// and sent again until answered, within ctx, then reads the stream until its configuration holds
// replicas copies. An update the server applied whose answer was lost is applied again, which
// answers the same.
func updateReplicas(ctx context.Context, js jetstream.JetStream, stream string, replicas int, try time.Duration) error {
	once := func(call func(context.Context) error) error {
		for {
			attempt, cancel := context.WithTimeout(ctx, try)
			err := call(attempt)
			cancel()
			if err == nil {
				return nil
			}
			select {
			case <-ctx.Done():
				return errors.Join(err, ctx.Err())
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	var config jetstream.StreamConfig
	if err := once(func(ctx context.Context) error {
		s, err := js.Stream(ctx, stream)
		if err == nil {
			config = s.CachedInfo().Config
		}
		return err
	}); err != nil {
		return fmt.Errorf("read %s: %w", stream, err)
	}
	config.Replicas = replicas
	if err := once(func(ctx context.Context) error { _, err := js.UpdateStream(ctx, config); return err }); err != nil {
		return fmt.Errorf("update %s: %w", stream, err)
	}
	return once(func(ctx context.Context) error {
		s, err := js.Stream(ctx, stream)
		if err != nil {
			return err
		}
		if got := s.CachedInfo().Config.Replicas; got != replicas {
			return fmt.Errorf("%s holds %d copies, not %d", stream, got, replicas)
		}
		return nil
	})
}

// requireStreamAbsent reads stream as the operator and requires the server's `stream not found`.
func (h *heldStack) requireStreamAbsent(stream string) {
	h.t.Helper()
	nc, err := h.s.ConnectOperator(context.Background())
	require.NoError(h.t, err)
	defer nc.Close()
	js, err := jetstream.New(nc)
	require.NoError(h.t, err)
	_, err = js.Stream(context.Background(), stream)
	require.ErrorIs(h.t, err, jetstream.ErrStreamNotFound, "read %s", stream)
}

// The streams commands: the operator's released grant reads only,
// so it makes no stream, ENVOY_MEASURE included, and changes none. As the `measure` entry,
// `streams check` reports a copied bucket at one replica fewer than the build's. Then `streams
// update` in its own hold makes the missing ENVOY_MEASURE and brings the bucket to the build's
// count, its postcheck passes, and it writes the hold's journal: hold set, then the update's intent
// and its done entry. Controls: under Operator(OperatorPhaseReleased), a STREAM.CREATE of
// ENVOY_MEASURE, KV_legion_agents, KV_envoy_merge_state, KV_envoy_webhook_redelivery and
// ENVOY_NOTIFICATIONS, and a STREAM.UPDATE of KV_envoy_sessions, are each refused. It fails when
// the operator's released grant can make or change a stream, or when the held update cannot repair
// what check reports.
func TestHoldTheStreamsCommands(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	ctx := context.Background()
	settings := streamset.Settings{Replicas: 3}
	// The seed makes the protected streams alone (streamset.EnsureStreams), so ENVOY_MEASURE is
	// absent, and the update is its one maker.
	h.requireStreamAbsent(streamset.MeasureStream)
	bucket := kvStreamPrefix + bus.RoleClaimBucket
	h.setReplicas(bucket, 2)

	// The controls: the released grant makes and changes no stream. The test's own operator
	// connection ends before any hold: a second operator connection, reconnecting through the
	// hold's restarts, is one the hold's report refuses (TestHoldReportASecondOperator).
	released, err := h.s.ConnectOperator(ctx)
	require.NoError(t, err)
	controls := []struct{ subject, stream string }{
		{"$JS.API.STREAM.CREATE." + streamset.MeasureStream, streamset.MeasureStream},
		{"$JS.API.STREAM.CREATE." + kvStreamPrefix + bus.LegionAgentBucket, kvStreamPrefix + bus.LegionAgentBucket},
		{"$JS.API.STREAM.CREATE." + kvStreamPrefix + bus.MergeStateBucket, kvStreamPrefix + bus.MergeStateBucket},
		{"$JS.API.STREAM.CREATE." + kvStreamPrefix + bus.WebhookRedeliveryBucket, kvStreamPrefix + bus.WebhookRedeliveryBucket},
		{"$JS.API.STREAM.CREATE." + bus.Stream, bus.Stream},
		{"$JS.API.STREAM.UPDATE." + kvStreamPrefix + bus.SessionBucket, kvStreamPrefix + bus.SessionBucket},
	}
	// The hub answers no request the grant refuses, so each waits out its 3 s: at once, not in turn.
	refusals := make([]error, len(controls))
	var asked sync.WaitGroup
	for i, request := range controls {
		asked.Go(func() {
			_, refusals[i] = released.Request(request.subject, []byte(`{"name":"`+request.stream+`","subjects":["x.>"]}`), 3*time.Second)
		})
	}
	asked.Wait()
	for i, request := range controls {
		require.Error(t, refusals[i], "control: the released grant was answered on %s", request.subject)
	}
	released.Close()

	measure, err := nats.Connect(h.s.Cluster.URL(), nats.UserInfo("service", holdtest.MeasureToken), nats.CustomInboxPrefix(natsgrant.MeasureInbox), nats.Timeout(10*time.Second))
	require.NoError(t, err, "the measure entry was refused")
	checked := streams.Check(ctx, measure, settings)
	measure.Close()
	require.Contains(t, strings.Join(checked.Lines(), "\n"), bucket, "check did not report %s at 2 copies", bucket)
	require.Equal(t, 1, checked.ExitCode(), "check: %v", checked.Lines())

	code, stdout, _ := h.streamsRun(nil, "update")
	require.Zero(t, code, "streams update")
	require.Contains(t, stdout, "streams update done in hold")
	require.Equal(t, 3, h.streamReplicas(bucket), "the update did not bring %s to 3 copies", bucket)
	require.Equal(t, 3, h.streamReplicas(streamset.MeasureStream), "the update did not make %s", streamset.MeasureStream)
	id := h.row().HoldID
	require.Equal(t, []string{"hold set intent", "hold set done", "streams update intent", "streams update done"}, h.journalCommands(id))
	require.True(t, h.journal(id).Complete)
	code, _, _ = h.run(actionRelease, "--hold", id, "--reason", "the update is done")
	require.Zero(t, code)
}

// `streams update` makes no copied bucket (streams.Update): in a set
// streams-update hold with KV_envoy_roles gone, the update reports the bucket missing, naming
// `envoy-infra buckets create`, the one command that makes a copied bucket, and exits 1, its stop
// recorded; the bucket stays absent. The control is the same update once the bucket is back, as
// envoy-infra buckets create makes it (bus.CreateCopiedBucket): it is done. An update whose
// open-only ensure refuses the bucket through a failed STREAM.INFO ("bucket is missing; only
// `envoy-infra buckets` creates it") makes no bucket either, and this row fails there at the
// finding's text.
func TestHoldTheUpdateMakesNoCopiedBucket(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	ctx := context.Background()
	roles := kvStreamPrefix + bus.RoleClaimBucket
	id := h.s.Prepare(t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(t, id)
	operator := func(do func(nc *nats.Conn, js jetstream.JetStream)) {
		t.Helper()
		nc, err := h.s.ConnectOperator(ctx)
		require.NoError(t, err)
		defer nc.Close()
		js, err := jetstream.New(nc)
		require.NoError(t, err)
		do(nc, js)
	}
	operator(func(_ *nats.Conn, js jetstream.JetStream) { require.NoError(t, js.DeleteStream(ctx, roles)) })

	code, stdout, stderr := h.streamsRun(nil, "update", "--hold", id)
	require.Equal(t, 1, code, "an update with a copied bucket missing")
	require.Contains(t, stdout+stderr, roles)
	require.Contains(t, stdout+stderr, "only `envoy-infra buckets create` makes")
	h.requireStreamAbsent(roles)
	ops := h.journal(id).Ops
	last := ops[len(ops)-1]
	require.Equal(t, CommandStreamsUpdate+" stop", last.Command+" "+last.State, "the update's last entry")

	operator(func(nc *nats.Conn, _ jetstream.JetStream) {
		legacy, err := nc.JetStream(nats.MaxWait(time.Minute))
		require.NoError(t, err)
		_, err = bus.CreateCopiedBucket(ctx, nc, legacy, bus.RoleClaimBucket, 3)
		require.NoError(t, err, "make %s again as envoy-infra buckets create makes it", roles)
	})
	h.awaitStreamLeaders()
	code, stdout, _ = h.streamsRun(nil, "update", "--hold", id)
	require.Zero(t, code, "control: the update with every copied bucket there")
	require.Contains(t, stdout, "streams update done in hold")
}

// Each streams word runs only in a hold whose workflow names it: `streams update --hold` of a
// buckets-restore hold is refused naming the workflow, and so is `streams census --hold` of a
// streams-update hold, the table admitting it in none but streams-census, the cutover and
// hub-restore; each writes nothing to that hold's journal. The control is each in its own hold,
// which writes its intent and then its done entry (TestHoldTheStreamsCommands for update,
// TestHoldReleaseAfterAStreamsCensus for the census).
func TestHoldTheStreamsWordsRunOnlyInTheirHolds(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	ctx := context.Background()

	id := h.s.Prepare(t, holdrecord.WorkflowBucketsRestore)
	h.s.HoldWithoutTheSteps(t, id)
	before := h.journalCommands(id)
	code, _, stderr := h.streamsRun(nil, "update", "--hold", id)
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "runs only in a streams-update hold")
	require.Equal(t, before, h.journalCommands(id), "the refused update wrote to the journal")
	_, err := h.s.Records.Admit(ctx, id, holdrecord.Request{Command: "buckets restore"}, nil)
	require.NoError(t, err)
	require.NoError(t, h.s.Records.AppendDone(ctx, id, "buckets restore", nil))
	h.s.Release(t, id)

	id = h.s.Prepare(t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(t, id)
	before = h.journalCommands(id)
	code, _, stderr = h.streamsRunWith(func(context.Context, *nats.Conn) ([]streams.ConsumerShape, error) { return nil, nil }, noStores,
		"census", "--hold", id)
	require.Equal(t, 1, code)
	require.Contains(t, stderr, "streams census")
	require.Equal(t, before, h.journalCommands(id), "the refused census wrote to the journal")
}

// `hold release` succeeds after a streams-census hold: the census, its only command, writes its
// intent and its done entry, which completes the record. The census runs with the stack's every
// family converted (each cutover row done) and a stub reader of the recorded session consumers.
// A census whose reader fails is UNKNOWN (exit 2) and, as every command can, writes a stop entry,
// whose record is the UNKNOWN's account with this hold's barrier key, which the census put before
// its reader, never `unchanged` (a census with no reader at all sets no hold:
// TestHoldACensusThatCannotRunSetsNoHold). The control is a census killed after its intent, with no
// stop: release is refused while that intent is pending.
func TestHoldReleaseAfterAStreamsCensus(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	ctx := context.Background()
	stub := func(context.Context, *nats.Conn) ([]streams.ConsumerShape, error) { return nil, nil }
	failing := func(context.Context, *nats.Conn) ([]streams.ConsumerShape, error) {
		return nil, errors.New("the recorded session consumers cannot be read")
	}

	// The first census sets its hold and stops at its convert check; the session family's cutover
	// row is then written done under that hold.
	code, _, _ := h.streamsRunWith(stub, noStores, "census")
	require.Equal(t, 1, code, "the census before the family is converted")
	id := h.row().HoldID
	_, err := h.s.Records.PutCutover(ctx, "session", "done", id)
	require.NoError(t, err)

	// A reader that fails: UNKNOWN, and a stop entry naming the barrier key it left.
	code, _, stderr := h.streamsRunWith(failing, noStores, "census", "--hold", id, "--family", "session")
	require.Equal(t, 2, code, "a census whose reader fails")
	require.Contains(t, stderr, "the recorded session consumers cannot be read")
	last := h.journal(id).Ops[len(h.journal(id).Ops)-1]
	require.Equal(t, CommandStreamsCensus+" "+holdrecord.StateStop, last.Command+" "+last.State)
	require.True(t, strings.HasPrefix(last.Outputs["left"], "unknown: read "), "the stop's left: %q", last.Outputs["left"])
	require.Contains(t, last.Outputs["left"], "unread postcheck")
	require.Contains(t, last.Outputs["left"], kvrecords.HoldBarrierKey+" (hold "+id+") in KV_"+bus.SessionConsumersBucket)

	// The control: the census run again and killed after its intent, with no stop.
	_, err = h.s.Records.Admit(ctx, id, holdrecord.Request{Command: CommandStreamsCensus}, nil)
	require.NoError(t, err)
	code, _, stderr = h.run(actionRelease, "--hold", id, "--reason", "over a census killed after its intent")
	require.Equal(t, 1, code, "control: release over a pending census intent")
	require.Contains(t, stderr, holdrecord.ErrBusy.Error())

	code, stdout, _ := h.streamsRunWith(stub, noStores, "census", "--hold", id, "--family", "session")
	require.Zero(t, code, "the census with a reader")
	require.Contains(t, stdout, "streams census done in hold")
	require.Contains(t, h.journalCommands(id), "streams census done")
	require.True(t, h.journal(id).Complete, "the census did not complete the record")
	code, _, _ = h.run(actionRelease, "--hold", id, "--reason", "the census is done")
	require.Zero(t, code, "release after the census")
	require.Equal(t, natsgrant.OperatorPhaseReleased, h.row().Phase)
}

// The census reads the recorded fresh consumer names (CensusReaders.FreshNames; envoy-infra
// consumer-names' reader, which this build does not carry) before it reports anything, and
// passes them to streams.Census as RecordedFreshNames. It gives the reader its --family values,
// --dispatch-database-file and each --daemon-database entry. With no reader, or a reader that
// cannot read a store, the census is UNKNOWN (exit 2) and writes no done entry. The control is the
// same census with a reader, which is done. That an unrecorded fresh-form consumer is named and a
// recorded one is not is streams.Census's own rule, which its package's tests show.
func TestHoldTheCensusReadsTheRecordedFreshNames(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	ctx := context.Background()
	stub := func(context.Context, *nats.Conn) ([]streams.ConsumerShape, error) { return nil, nil }
	args := []string{"census", "--dispatch-database-file", "/run/dispatch-db", "--daemon-database", "P=/run/daemon-db"}

	// The first census sets its hold and stops at its convert check, which streams.Census refuses
	// with a zero report, so it prints none; the session family's cutover row is then written done
	// under that hold.
	code, stdout, _ := h.streamsRunWith(stub, noStores, args...)
	require.Equal(t, 1, code, "the census before the family is converted")
	require.NotContains(t, stdout, "CLEAN", "a census refused at its convert check printed a clean report")
	id := h.row().HoldID
	_, err := h.s.Records.PutCutover(ctx, "session", "done", id)
	require.NoError(t, err)
	held := append([]string{"census", "--hold", id}, args[1:]...)

	// A census that stops before streams.Census answers prints no report: no "CLEAN" beside its
	// UNKNOWN.
	code, stdout, stderr := h.streamsRunReaders(CensusReaders{Recorded: stub, Stores: noStores}, held...)
	require.Equal(t, 2, code, "a census with no reader of the fresh names")
	require.Contains(t, stderr, ErrNoFreshNamesReader.Error())
	require.NotContains(t, stdout, "CLEAN", "an UNKNOWN census printed a clean report")
	failing := func(context.Context, *nats.Conn, DaemonDeployments, []string, string, []string) (FreshNamesRead, error) {
		return FreshNamesRead{}, errors.New("the dispatch store cannot be read")
	}
	code, stdout, stderr = h.streamsRunReaders(CensusReaders{Recorded: stub, FreshNames: failing, Stores: noStores}, held...)
	require.Equal(t, 2, code, "a census whose fresh-names reader fails")
	require.Contains(t, stderr, "the dispatch store cannot be read")
	require.NotContains(t, stdout, "CLEAN", "an UNKNOWN census printed a clean report")
	require.NotContains(t, h.journalCommands(id), CommandStreamsCensus+" done")

	_, err = h.s.Kube.Client.AppsV1().Deployments(DaemonNamespace).Create(ctx, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		Name: "legion-daemon-p", Namespace: DaemonNamespace, Annotations: map[string]string{DaemonProjectAnnotation: "P"},
	}}, metav1.CreateOptions{})
	require.NoError(t, err)
	var gotFamilies, gotDaemons, gotDeployments []string
	var gotDispatch string
	reader := func(ctx context.Context, _ *nats.Conn, deployments DaemonDeployments, families []string, dispatch string, daemons []string) (FreshNamesRead, error) {
		gotFamilies, gotDispatch, gotDaemons = families, dispatch, daemons
		listed, err := deployments(ctx)
		if err != nil {
			return FreshNamesRead{}, err
		}
		for _, d := range listed {
			gotDeployments = append(gotDeployments, d.Name+" "+d.Annotations[DaemonProjectAnnotation])
		}
		return FreshNamesRead{Names: map[string][]string{"session": {}}}, nil
	}
	code, stdout, _ = h.streamsRunReaders(CensusReaders{Recorded: stub, FreshNames: reader, Stores: noStores}, held...)
	require.Zero(t, code, "the census with a reader of the fresh names")
	require.Contains(t, stdout, "CLEAN", "control: the census that ran prints its report")
	require.Equal(t, []string{"session"}, gotFamilies)
	require.Equal(t, "/run/dispatch-db", gotDispatch)
	require.Equal(t, []string{"P=/run/daemon-db"}, gotDaemons)
	require.Equal(t, []string{"legion-daemon-p P"}, gotDeployments, "the reader was not handed the hold's own Deployments")
	require.Contains(t, h.journalCommands(id), CommandStreamsCensus+" done")
}

// The census judges a stream's age against the row under which hold set is done, whatever later entry
// a later signing carries, and a journal with no such row leaves it UNKNOWN.
func TestTheCensusTakesTheHoldsBeginFromItsSetEntry(t *testing.T) {
	began := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	set := holdrecord.Operation{Command: holdrecord.CommandSet, State: holdrecord.StateDone, Row: &holdrecord.RowRef{Gen: 2, SignedAt: began}}
	prove := holdrecord.Operation{Command: holdrecord.CommandProve, State: holdrecord.StateDone, Row: &holdrecord.RowRef{Gen: 3, SignedAt: began.Add(time.Hour)}}
	since, err := heldSince(holdrecord.Done{Ops: []holdrecord.Operation{set, prove}})
	require.NoError(t, err)
	require.Equal(t, began, since)

	intent, rowless := set, set
	intent.State, rowless.Row = holdrecord.StateIntent, nil
	for _, ops := range [][]holdrecord.Operation{{prove}, {intent}, {rowless}} {
		_, err := heldSince(holdrecord.Done{Ops: ops})
		var unknown *Unknown
		require.ErrorAs(t, err, &unknown, "a journal of %v", ops)
	}
}

// A streams run's changes reach the postcheck for the hold's protected streams alone
// (streamset.HoldStreams): a made protected stream is recreated, and the made ENVOY_MEASURE, the one
// declared stream the hold does not protect (streamset.MeasureStream), and the made Legion task
// bucket (legiontasks.Bucket), a declared bucket outside the hold's list, are left out. The
// postcheck compares only what step 1 read, so a change it is handed to either stops every update
// that makes it UNKNOWN. A raised stream is not a made one.
func TestHoldTheMeasureStreamIsNotPostchecked(t *testing.T) {
	roles := kvStreamPrefix + bus.RoleClaimBucket
	changes := streamChanges(streams.Report{Changes: []streams.Finding{
		{Stream: streamset.MeasureStream, What: streams.Made},
		{Stream: kvStreamPrefix + legiontasks.Bucket, What: streams.Made},
		{Stream: roles, What: streams.Made},
		{Stream: bus.Stream, What: "raised"},
	}})
	require.Equal(t, map[string]Change{roles: {Kind: ChangeRecreated}}, changes)
}

// KubeDaemonDeployments lists the Deployments of namespace legion alone, each by its name with its
// annotations, and answers a list the API server refuses as its error. Control: a Deployment of
// another namespace is not listed.
func TestKubeDaemonDeploymentsListsTheDaemonsNamespace(t *testing.T) {
	ctx := context.Background()
	client := fake.NewClientset(
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "legion-daemon-a", Namespace: DaemonNamespace,
			Annotations: map[string]string{DaemonProjectAnnotation: "A", DaemonStoreDatabaseAnnotation: "daemon_a"}}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "elsewhere", Namespace: "envoy",
			Annotations: map[string]string{DaemonProjectAnnotation: "B"}}},
	)
	listed, err := KubeDaemonDeployments(client)(ctx)
	require.NoError(t, err)
	require.Equal(t, []DaemonDeployment{{Name: "legion-daemon-a",
		Annotations: map[string]string{DaemonProjectAnnotation: "A", DaemonStoreDatabaseAnnotation: "daemon_a"}}}, listed)
	client.PrependReactor("list", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("deployments is forbidden")
	})
	_, err = KubeDaemonDeployments(client)(ctx)
	require.ErrorContains(t, err, "deployments is forbidden")
	require.ErrorContains(t, err, "namespace legion")
}

package streams_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestMain(m *testing.M) { os.Exit(testwait.Run(m)) }

// hubConfig is the authorization of a test hub: an admin, every connection with no credential,
// and one user, subject, held to grant.
func hubConfig(grant natsgrant.Permissions) string {
	quote := func(subjects []string) string {
		quoted := make([]string, len(subjects))
		for index, subject := range subjects {
			quoted[index] = fmt.Sprintf("%q", subject)
		}
		return strings.Join(quoted, ", ")
	}
	return fmt.Sprintf(`authorization {
  users = [
    { user: "admin", password: "admin" },
    { user: "subject", password: "subject", permissions: { publish: { allow: [%s] }, subscribe: { allow: [%s] } } }
  ]
}
no_auth_user: "admin"
`, quote(grant.Publish), quote(grant.Subscribe))
}

// hub is a hub to run a command against: its URL, an admin connection that sets the scene and reads
// what the command left, the record of every stream create and update asked of it, and its cluster,
// nil for a lone server.
type hub struct {
	url     string
	admin   *natsgo.Conn
	js      natsgo.JetStreamContext
	writes  *testnats.StreamWrites
	cluster *testnats.Cluster
}

// startHub starts a lone server, or a cluster of n members when n > 1, whose user subject holds
// grant, each taking testnats.LargeFileStoreLimit, which holds the topology table's byte limits.
func startHub(t *testing.T, n int, grant natsgrant.Permissions) *hub {
	t.Helper()
	var url string
	var cluster *testnats.Cluster
	if n > 1 {
		cluster = testnats.LargeFileStoreLimit.StartClusterConfig(t, n, hubConfig(grant))
		url = cluster.URL()
	} else {
		_, url = testnats.LargeFileStoreLimit.StartConfig(t, hubConfig(grant), []string{"-js"}, true)
	}
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(natsgo.MaxWait(30 * time.Second))
	require.NoError(t, err)
	return &hub{url: url, admin: admin, js: js, writes: testnats.WatchStreamWrites(t, url), cluster: cluster}
}

// connect connects as subject, asking on inbox, and hands every asynchronous error to errs.
func (h *hub) connect(t *testing.T, inbox string, errs chan<- error) *natsgo.Conn {
	t.Helper()
	options := []natsgo.Option{natsgo.UserInfo("subject", "subject"), natsgo.CustomInboxPrefix(inbox)}
	if errs != nil {
		options = append(options, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			select {
			case errs <- err:
			default:
			}
		}))
	}
	conn, err := natsgo.Connect(h.url, options...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

// makeDeclared makes every protected stream of the declared set under settings as the admin
// (makeDeclaredOn).
func (h *hub) makeDeclared(t *testing.T, settings streamset.Settings) {
	t.Helper()
	makeDeclaredOn(t, h.admin, h.js, settings)
}

// makeDeclaredOn makes every protected stream of the declared set under settings on admin. A copied
// bucket (streamset.Stream.Copied) it creates directly, with admin's own KV create through js, as
// the writer hold's bucket workflows do: no program of a deployment creates one, so
// streamset.EnsureStreams, which opens it, is never what creates it. A store that carries an identity
// (topology.Store.CarriesStreamID) it makes with one, by the topology service's rules, since an
// update gives a store that lacks one its identity only a minute after its leader's election.
// EnsureStreams then makes the rest and opens these as they are.
func makeDeclaredOn(t *testing.T, admin *natsgo.Conn, js natsgo.JetStreamContext, settings streamset.Settings) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	for _, stream := range streamset.Declared(settings) {
		switch {
		case stream.Copied:
			_, err := js.CreateKeyValue(stream.Bucket)
			require.NoError(t, err, "create the copied bucket %s", stream.Name)
		case stream.Row != nil && stream.Row.CarriesStreamID():
			row := *stream.Row
			row.Consumers = nil
			_, err := reconcile.Apply(ctx, admin, []topology.Store{row})
			require.NoError(t, err, "make %s with its identity", stream.Name)
		}
	}
	require.NoError(t, streamset.EnsureStreams(ctx, admin, settings))
}

// awaitReadable waits until the cluster can answer every read check sends: a meta leader that
// counts the running members, for the stream names (Cluster.AwaitReady), and, for each declared
// stream but the transient barrier and the missing ones, a leader other than not, the server_name
// of a member the test stopped, for that stream's info (awaitLeader). check bounds each read by a
// fixed wait (streams.RequestWait), the bound a deploy's run wants, and a read sent while an election runs
// draws no answer within it and is UNKNOWN; so the row waits the election out first, rather than
// leave a read to land in it.
func (h *hub) awaitReadable(t *testing.T, settings streamset.Settings, not string, missing ...string) {
	t.Helper()
	h.cluster.AwaitReady(t)
	for _, stream := range streamset.Declared(settings) {
		if stream.Transient || slices.Contains(missing, stream.Name) {
			continue
		}
		h.awaitLeader(t, stream.Name, not)
	}
}

// leaderRead bounds one read of awaitLeader's, which reads again until its own bound.
const leaderRead = 5 * time.Second

// awaitLeader waits until stream has a leader other than not, bounded by the test's own deadline
// (go test -timeout, less a minute for the test to fail by name), not by a fixed wait: under load
// the elections a stopped member and held routes leave run past any fixed bound short enough to
// mean anything. It fails naming the stream and the last thing it read.
func (h *hub) awaitLeader(t *testing.T, stream, not string) {
	t.Helper()
	ctx := testwait.Context(t)
	last := "no info was read"
	for {
		read, cancelRead := context.WithTimeout(ctx, leaderRead)
		info, err := h.js.StreamInfo(stream, natsgo.Context(read))
		cancelRead()
		switch {
		case err != nil:
			last = err.Error()
		case info.Cluster == nil:
			last = "no cluster info"
		case info.Cluster.Leader == "" || info.Cluster.Leader == not:
			last = fmt.Sprintf("leader %q", info.Cluster.Leader)
		default:
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("stream %s had no leader other than %q by the test's deadline; last read: %s", stream, not, last)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// redialTo connects the hub's admin and its stream-write watch again, both to the member at url:
// testnats connects without reconnecting, so a test that stops a member first moves both to one
// it keeps running.
func (h *hub) redialTo(t *testing.T, url string) {
	t.Helper()
	h.admin = testnats.Connect(t, url)
	t.Cleanup(h.admin.Close)
	js, err := h.admin.JetStream(natsgo.MaxWait(30 * time.Second))
	require.NoError(t, err)
	h.js = js
	h.writes = testnats.WatchStreamWrites(t, url)
}

// checkWait is how long TestStreamsCheckChangesNothing's check waits for each read's answer, in
// place of streams.RequestWait.
const checkWait = 3 * time.Second

// electionHold is how long TestStreamsCheckChangesNothing holds the routes between the members it
// keeps running after it stops the notification stream's leader, so that stream's election cannot
// finish sooner: a slow election, as a loaded box makes one. It outlasts the wait check gives each
// read, so a check sent inside the election loses one.
const electionHold = checkWait + 2*time.Second

// phase is a hold row that reads p.
func phase(p natsgrant.OperatorPhase) streams.Phase {
	return func(context.Context) (natsgrant.OperatorPhase, error) { return p, nil }
}

// measureInbox and operatorInbox are the inbox prefixes the measurement job's and the operator's
// grants subscribe.
const (
	measureInbox  = natsgrant.MeasureInbox
	operatorInbox = natsgrant.OperatorInbox
)

// requireFinding fails unless findings, a report's Failures or Changes, holds one of stream and
// consumer, empty for the stream's own finding, whose text holds what.
func requireFinding(t *testing.T, findings []streams.Finding, stream, consumer, what string) {
	t.Helper()
	for _, finding := range findings {
		if finding.Stream == stream && finding.Consumer == consumer && strings.Contains(finding.What, what) {
			return
		}
	}
	t.Fatalf("no finding names %s consumer %q %q: %v", stream, consumer, what, findings)
}

// check, run unattended as the measurement job's user under the answer the auth service gives it
// (natsgrant.ForCallout of Measure), reports a missing KV_envoy_roles and exits 1, then a
// KV_envoy_roles at fewer copies than the deployment's three, and an ENVOY_MEASURE whose byte
// limit was changed, each named; and the server is asked for no stream create and no update. The
// member leading the notification stream, the first stream check reads, is stopped first, as one is
// when its pod restarts, and the routes between the other two are held for electionHold, so that
// stream's election runs slow; the row waits it out before check runs (awaitReadable), since check
// bounds each read by a fixed wait and a read sent inside the election is UNKNOWN.
func TestStreamsCheckChangesNothing(t *testing.T) {
	h := startHub(t, 3, natsgrant.ForCallout(natsgrant.Measure()))
	settings := streamset.Settings{Replicas: 3}
	h.makeDeclared(t, settings)
	measure, _ := streamset.Find(streamset.Declared(settings), streamset.MeasureStream)
	changed := measure.Config
	changed.MaxBytes = 2 << 20
	_, err := h.js.AddStream(&changed)
	require.NoError(t, err)
	require.NoError(t, h.js.DeleteKeyValue(bus.RoleClaimBucket))
	leading, err := h.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	stopped := h.cluster.Member(leading.Cluster.Leader)
	require.NotEqual(t, -1, stopped, "no member is named %q, the notification stream's leader", leading.Cluster.Leader)
	h.redialTo(t, h.cluster.Servers[(stopped+1)%len(h.cluster.Servers)].URL())
	h.cluster.Servers[stopped].Stop(t)
	thaw := h.cluster.FreezeRoutes(t)
	t.Cleanup(thaw)
	time.AfterFunc(electionHold, thaw)
	h.awaitReadable(t, settings, h.cluster.Name(stopped), "KV_"+bus.RoleClaimBucket)

	errs := make(chan error, 64)
	conn := h.connect(t, measureInbox, errs)
	report := streams.Check(t.Context(), briefly{conn, checkWait}, settings)
	require.Empty(t, report.Unknown)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Failures, "KV_"+bus.RoleClaimBucket, "", "missing")
	requireFinding(t, report.Failures, streamset.MeasureStream, "", "max_bytes")
	require.Empty(t, h.writes.Take(t), "check asked for a stream write")

	_, err = h.js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage, Replicas: 1})
	require.NoError(t, err)
	h.awaitReadable(t, settings, h.cluster.Name(stopped))
	h.writes.Take(t)
	report = streams.Check(t.Context(), briefly{conn, checkWait}, settings)
	requireFinding(t, report.Failures, "KV_"+bus.RoleClaimBucket, "", "num_replicas is 1, want 3")
	require.Empty(t, h.writes.Take(t), "check asked for a stream write")
	info, err := h.js.StreamInfo("KV_" + bus.RoleClaimBucket)
	require.NoError(t, err)
	require.Equal(t, 1, info.Config.Replicas, "check raised the bucket")
	// A write the grant refuses never reaches the watch above, so the connection's own refusals are
	// read too: check sent no write at all, refused or not.
	require.NoError(t, conn.Flush())
	for {
		select {
		case err := <-errs:
			require.NotContains(t, err.Error(), "$JS.API.STREAM.", "check sent a stream write: %v", err)
			continue
		default:
		}
		break
	}
}

// check's STREAM.INFO requests carry no body, so no subjects_filter: it never asks for
// ENVOY_NOTIFICATIONS' stored subjects, where a private issue key appears.
func TestStreamsCheckListsNoSubjects(t *testing.T) {
	h := startHub(t, 1, natsgrant.ForCallout(natsgrant.Measure()))
	h.makeDeclared(t, streamset.Settings{})
	requests, err := h.admin.SubscribeSync("$JS.API.STREAM.INFO.>")
	require.NoError(t, err)
	require.NoError(t, h.admin.Flush())

	streams.Check(t.Context(), h.connect(t, measureInbox, nil), streamset.Settings{})
	require.NoError(t, h.admin.Flush())
	seen := 0
	for {
		msg, err := requests.NextMsg(200 * time.Millisecond)
		if err != nil {
			break
		}
		seen++
		var body map[string]any
		if len(msg.Data) > 0 {
			require.NoError(t, json.Unmarshal(msg.Data, &body), "%s", msg.Subject)
		}
		require.NotContains(t, body, "subjects_filter", "check's %s asked for the stream's stored subjects", msg.Subject)
	}
	require.Positive(t, seen, "no STREAM.INFO request was seen, so the check above read nothing")
}

// update, as the operator inside a hold, makes the topology table's missing ENVOY_MEASURE and
// Legion task bucket by the table's rows (internal/topology.Apply), each with its one create, at
// the deployment's three copies: ENVOY_MEASURE with the table's configuration, the task bucket
// with one entry of history, on file, with no age limit. ENVOY_MEASURE found at one copy on a hub
// whose deployment keeps three it raises to three with that one write, after which check reports
// nothing of it. A second update finds nothing to make or change and sends nothing.
func TestStreamsUpdateMakesAndRaisesTheMeasureStream(t *testing.T) {
	h := startHub(t, 3, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	settings := streamset.Settings{Replicas: 3}
	h.makeDeclared(t, settings)
	measure, _ := streamset.Find(streamset.Declared(settings), streamset.MeasureStream)
	// Whether or not the fixture made it, the task bucket is missing before the first update.
	if err := h.js.DeleteKeyValue(legiontasks.Bucket); err != nil {
		require.ErrorIs(t, err, natsgo.ErrStreamNotFound)
	}
	h.writes.Take(t)
	conn := h.connect(t, operatorInbox, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	report, err := streams.Update(ctx, conn, settings, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Equal(t, []string{"$JS.API.STREAM.CREATE." + streamset.MeasureStream, "$JS.API.STREAM.CREATE.KV_" + legiontasks.Bucket}, h.writes.Take(t))
	info := testnats.AwaitStreamCopies(t, h.js, streamset.MeasureStream, 3)
	require.Empty(t, streamset.Drift(measure, streamset.Info{StreamInfo: *info}), "update made ENVOY_MEASURE unlike the build's configuration")
	tasks := testnats.AwaitStreamCopies(t, h.js, "KV_"+legiontasks.Bucket, 3)
	require.Equal(t, int64(1), tasks.Config.MaxMsgsPerSubject, "the task bucket's history")
	require.Equal(t, natsgo.FileStorage, tasks.Config.Storage, "the task bucket's storage")
	require.Zero(t, tasks.Config.MaxAge, "the task bucket's age limit")
	declaredTasks, ok := streamset.Find(streamset.Declared(settings), "KV_"+legiontasks.Bucket)
	require.True(t, ok, "the task bucket is not declared")
	require.Empty(t, streamset.Drift(declaredTasks, streamset.Info{StreamInfo: *tasks}), "update made the task bucket unlike its configuration")

	require.NoError(t, h.js.DeleteStream(streamset.MeasureStream))
	oneCopy := measure.Config
	oneCopy.Replicas = 1
	_, err = h.js.AddStream(&oneCopy)
	require.NoError(t, err)
	h.writes.Take(t)
	report, err = streams.Update(ctx, conn, settings, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Equal(t, []string{"$JS.API.STREAM.UPDATE." + streamset.MeasureStream}, h.writes.Take(t))
	info = testnats.AwaitStreamCopies(t, h.js, streamset.MeasureStream, 3)
	require.Equal(t, 3, info.Config.Replicas, "update left ENVOY_MEASURE below the deployment's copies")

	report, err = streams.Update(ctx, conn, settings, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, []string{"CLEAN"}, report.Lines())
	require.Empty(t, h.writes.Take(t), "a second update sent a write")
}

// update applies a topology table stream's byte limit by the topology service's own rules
// (internal/topology.Apply): ENVOY_MEASURE held at 512 KiB, below the table's 1 MiB, it raises
// with that one write and Apply's change line, and a second update sends nothing. A limit above
// the table's, which a lower value would cut, Apply refuses: update then stops with Apply's
// Refusal, after the one write that sets the duplicate window, which Apply may set, back to the
// table's, and the limit stays as the hub holds it.
func TestStreamsUpdateAppliesATableStreamsByteLimit(t *testing.T) {
	h := startHub(t, 1, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	settings := streamset.Settings{}
	h.makeDeclared(t, settings)
	measure, ok := streamset.Find(streamset.Declared(settings), streamset.MeasureStream)
	require.True(t, ok)
	lowered := measure.Config
	lowered.MaxBytes = 512 << 10
	_, err := h.js.AddStream(&lowered)
	require.NoError(t, err)
	h.writes.Take(t)
	conn := h.connect(t, operatorInbox, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	report, err := streams.Update(ctx, conn, settings, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Contains(t, report.Lines(), "CHANGED ENVOY_MEASURE: stream ENVOY_MEASURE: set max_bytes from 524288 to 1048576")
	require.Equal(t, []string{"$JS.API.STREAM.UPDATE." + streamset.MeasureStream}, h.writes.Take(t))
	info, err := h.js.StreamInfo(streamset.MeasureStream)
	require.NoError(t, err)
	require.Equal(t, int64(1<<20), info.Config.MaxBytes)
	window := info.Config.Duplicates

	report, err = streams.Update(ctx, conn, settings, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, []string{"CLEAN"}, report.Lines())
	require.Empty(t, h.writes.Take(t), "a second update sent a write")

	above := info.Config
	above.MaxBytes = 2 << 20
	above.Duplicates = time.Minute
	_, err = h.js.UpdateStream(&above)
	require.NoError(t, err)
	h.writes.Take(t)
	report, err = streams.Update(ctx, conn, settings, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	require.Equal(t, []string{"$JS.API.STREAM.UPDATE." + streamset.MeasureStream}, h.writes.Take(t))
	requireFinding(t, report.Changes, streamset.MeasureStream, "", "set duplicate_window")
	requireFinding(t, report.Failures, streamset.MeasureStream, "", "max_bytes")
	var refusal *reconcile.Refusal
	require.ErrorAs(t, report.Failures[0].Err, &refusal, "the stop holds no refusal of Apply's: %v", report.Lines())
	info, err = h.js.StreamInfo(streamset.MeasureStream)
	require.NoError(t, err)
	require.Equal(t, int64(2<<20), info.Config.MaxBytes, "update lowered a byte limit")
	require.Equal(t, window, info.Config.Duplicates, "update left the duplicate window it may set")
}

// update applies a topology table stream's subjects by the topology service's own rules:
// ENVOY_CI_COPIES held with a subject the table does not declare it sets back to the table's
// subjects, with that one write and Apply's change line, and a second update sends nothing. It
// makes no consumer of the table, which the census keeps: Dispatch's dispatch-ci, which the hub
// lacks, it sends no consumer request for, leaves missing and names nowhere.
func TestStreamsUpdateAppliesATableStreamsSubjects(t *testing.T) {
	h := startHub(t, 1, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	settings := streamset.Settings{}
	h.makeDeclared(t, settings)
	measure, ok := streamset.Find(streamset.Declared(settings), streamset.MeasureStream)
	require.True(t, ok)
	_, err := h.js.AddStream(&measure.Config)
	require.NoError(t, err)
	copies, ok := streamset.Find(streamset.Declared(settings), topology.CICopiesStream)
	require.True(t, ok)
	widened := copies.Config
	widened.Subjects = append(slices.Clone(widened.Subjects), "envoy.ci.old.>")
	_, err = h.js.UpdateStream(&widened)
	require.NoError(t, err)
	_, err = h.js.ConsumerInfo(topology.CICopiesStream, cievidence.CopiesDurable)
	require.ErrorIs(t, err, natsgo.ErrConsumerNotFound, "the fixture made Dispatch's durable")
	consumerCalls, err := h.admin.SubscribeSync("$JS.API.CONSUMER.>")
	require.NoError(t, err)
	require.NoError(t, h.admin.Flush())
	h.writes.Take(t)
	conn := h.connect(t, operatorInbox, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	report, err := streams.Update(ctx, conn, settings, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Changes, topology.CICopiesStream, "", "set subjects")
	require.Equal(t, []string{"$JS.API.STREAM.UPDATE." + topology.CICopiesStream}, h.writes.Take(t))
	info, err := h.js.StreamInfo(topology.CICopiesStream)
	require.NoError(t, err)
	require.Equal(t, copies.Config.Subjects, info.Config.Subjects)

	require.NoError(t, h.admin.Flush())
	call, err := consumerCalls.NextMsg(200 * time.Millisecond)
	require.ErrorIs(t, err, natsgo.ErrTimeout, "update sent a consumer request: %v", call)
	_, err = h.js.ConsumerInfo(topology.CICopiesStream, cievidence.CopiesDurable)
	require.ErrorIs(t, err, natsgo.ErrConsumerNotFound, "update made Dispatch's durable")
	for _, line := range report.Lines() {
		require.NotContains(t, line, cievidence.CopiesDurable)
	}

	report, err = streams.Update(ctx, conn, settings, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, []string{"CLEAN"}, report.Lines())
	require.Empty(t, h.writes.Take(t), "a second update sent a write")
}

// without is the held operator's grant less the publish of subject, so the hub answers that
// request with nothing.
func without(subject string) natsgrant.Permissions {
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	held.Publish = slices.DeleteFunc(slices.Clone(held.Publish), func(entry string) bool { return entry == subject })
	return held
}

// A write update sends that draws no answer makes the run UNKNOWN, exit 2, naming the stream, and
// never a failure, since the write may have landed: under a hold a failure records the stream left
// unchanged. The row of the topology table, ENVOY_MEASURE at 512 KiB, whose update the grant lacks,
// is named with no change line; so is the spent-proof bucket, missing, whose create the grant
// lacks, which update makes by a start's own rules (streamset.Ensure).
func TestStreamsUpdateIsUnknownWhenAWriteDrawsNoAnswer(t *testing.T) {
	for _, row := range []struct {
		name, stream, refused string
		setUp                 func(t *testing.T, h *hub)
	}{
		{"the topology table's update", streamset.MeasureStream, "$JS.API.STREAM.UPDATE." + streamset.MeasureStream, func(t *testing.T, h *hub) {
			measure, ok := streamset.Find(streamset.Declared(streamset.Settings{}), streamset.MeasureStream)
			require.True(t, ok)
			lowered := measure.Config
			lowered.MaxBytes = 512 << 10
			_, err := h.js.AddStream(&lowered)
			require.NoError(t, err)
		}},
		{"a start's create", "KV_" + bus.DPoPProofBucket, "$JS.API.STREAM.CREATE.KV_" + bus.DPoPProofBucket, func(t *testing.T, h *hub) {
			require.NoError(t, h.js.DeleteKeyValue(bus.DPoPProofBucket))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t, 1, without(row.refused))
			h.makeDeclared(t, streamset.Settings{})
			row.setUp(t, h)
			// The deadline is how long the unanswered write waits; the reads before it are answered.
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()

			report, err := streams.Update(ctx, h.connect(t, operatorInbox, nil), streamset.Settings{}, phase(natsgrant.OperatorPhaseHeld))
			require.NoError(t, err)
			require.Equal(t, 2, report.ExitCode(), "%v", report.Lines())
			require.True(t, slices.ContainsFunc(report.Unknown, func(unknown string) bool { return strings.HasPrefix(unknown, row.stream+": ") }), "no UNKNOWN names %s: %v", row.stream, report.Lines())
			require.Empty(t, report.Failures, "a write that drew no answer is a failure: %v", report.Lines())
			for _, change := range report.Changes {
				require.NotEqual(t, row.stream, change.Stream, "update reported a change of %s, whose write drew no answer", row.stream)
			}
		})
	}
}

// update, as the operator inside a hold (natsgrant.Operator of OperatorPhaseHeld), makes a missing
// KV_envoy_roles at the deployment's three copies, raises a bucket found at one copy to three, and
// stops, naming the stream and the setting, at KV_envoy_ci_state, whose subjects differ from the
// build's: their subjects are left as they are, and no stream after it is touched. It refuses to
// run outside a hold.
func TestStreamsUpdateChangesOnlyReplicas(t *testing.T) {
	h := startHub(t, 3, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	h.makeDeclared(t, streamset.Settings{Replicas: 1})
	require.NoError(t, h.js.DeleteKeyValue(bus.RoleClaimBucket))
	ciState := "KV_" + bus.CIStateBucket
	declaredCI, _ := streamset.Find(streamset.Declared(streamset.Settings{}), ciState)
	require.NoError(t, h.js.DeleteStream(ciState))
	odd := declaredCI.Config
	odd.Subjects = append(slices.Clone(odd.Subjects), "odd.>")
	_, err := h.js.AddStream(&odd)
	require.NoError(t, err)
	h.writes.Take(t)
	conn := h.connect(t, operatorInbox, nil)
	settings := streamset.Settings{Replicas: 3}

	_, err = streams.Update(t.Context(), conn, settings, phase(natsgrant.OperatorPhaseReleased))
	require.ErrorIs(t, err, streams.ErrWrongPhase)
	require.Empty(t, h.writes.Take(t), "update outside a hold asked for a write")

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	report, err := streams.Update(ctx, conn, settings, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Failures, ciState, "", "subjects is")
	requireFinding(t, report.Failures, "KV_"+bus.RoleClaimBucket, "", "envoy-infra buckets create")
	for _, bucket := range []string{bus.InterestBucket, bus.SessionBucket} {
		info := testnats.AwaitStreamCopies(t, h.js, "KV_"+bucket, 3)
		require.Equal(t, 3, info.Config.Replicas, "KV_%s", bucket)
	}
	_, err = h.js.StreamInfo("KV_" + bus.RoleClaimBucket)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "update made the copied bucket KV_envoy_roles")
	info, err := h.js.StreamInfo(ciState)
	require.NoError(t, err)
	require.Equal(t, odd.Subjects, info.Config.Subjects, "update changed the subjects of a stream it stops at")
	require.Equal(t, 1, info.Config.Replicas, "update raised the stream it stops at")
	dpop, err := h.js.StreamInfo("KV_" + bus.DPoPProofBucket)
	require.NoError(t, err)
	require.Equal(t, 1, dpop.Config.Replicas, "update went on past the stream it stopped at")
	for _, write := range h.writes.Take(t) {
		require.False(t, strings.HasSuffix(write, "."+ciState), "update wrote %s", write)
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	return raw
}

// update makes no copied bucket: with every copied bucket deleted, and the spent-proof bucket, which
// is not copied, deleted too, it reports each copied bucket missing, naming envoy-infra buckets
// create, sends no create of any, and makes the spent-proof bucket, and ENVOY_MEASURE, which the
// fixture leaves to update, each with its one create.
func TestStreamsUpdateMakesNoCopiedBucket(t *testing.T) {
	h := startHub(t, 1, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	h.makeDeclared(t, streamset.Settings{})
	for _, bucket := range append(bus.CopiedBuckets(), bus.DPoPProofBucket) {
		require.NoError(t, h.js.DeleteKeyValue(bucket))
	}
	h.writes.Take(t)

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	report, err := streams.Update(ctx, h.connect(t, operatorInbox, nil), streamset.Settings{}, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	for _, bucket := range bus.CopiedBuckets() {
		requireFinding(t, report.Failures, "KV_"+bucket, "", "envoy-infra buckets create")
		_, err := h.js.StreamInfo("KV_" + bucket)
		require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "update made the copied bucket KV_%s", bucket)
	}
	require.Equal(t, []string{"$JS.API.STREAM.CREATE.KV_" + bus.DPoPProofBucket, "$JS.API.STREAM.CREATE." + streamset.MeasureStream}, h.writes.Take(t))
}

// Under ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL update allows per-message TTL on a notification stream
// made without it, keeping its Limits retention, and on no other stream than fan-out's rows store,
// whose row declares it; a second update under the
// setting finds the notification stream as declared. Control: an update whose settings leave it
// off then stops on the notification stream, naming allow_msg_ttl, a setting it cannot turn off.
func TestStreamsUpdateAllowsMessageTTLOnTheNotificationStreamOnlyUnderTheSetting(t *testing.T) {
	h := startHub(t, 1, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	h.makeDeclared(t, streamset.Settings{})
	conn := h.connect(t, operatorInbox, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	on := streamset.Settings{NotificationsAllowMsgTTL: true}

	report, err := streams.Update(ctx, conn, on, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	require.Empty(t, report.Failures, "%v", report.Lines())
	requireFinding(t, report.Changes, bus.Stream, "", "")
	for _, stream := range streamset.Declared(on) {
		if stream.Transient {
			continue
		}
		info, err := h.js.StreamInfo(stream.Name)
		require.NoError(t, err, "%s", stream.Name)
		require.Equal(t, stream.Name == bus.Stream || stream.Name == "KV_envoy_fanout", info.Config.AllowMsgTTL, "%s's allow_msg_ttl after the update", stream.Name)
		if stream.Name == bus.Stream {
			require.Equal(t, natsgo.LimitsPolicy, info.Config.Retention)
		}
	}

	report, err = streams.Update(ctx, conn, on, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	require.Empty(t, report.Failures, "%v", report.Lines())
	for _, change := range report.Changes {
		require.NotEqual(t, bus.Stream, change.Stream, "the second update changed the notification stream: %v", report.Lines())
	}

	report, err = streams.Update(ctx, conn, streamset.Settings{}, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Failures, bus.Stream, "", "allow_msg_ttl is true, want false: streams update does not change this setting")
}

// check reports a missing stream from the account's stream names, without asking that stream's
// info: in a cluster only the meta leader answers an info of a stream that does not exist, so during
// a meta election such an ask draws no answer until its wait ends. A copied bucket's missing line
// names envoy-infra buckets create; the spent-proof bucket's names no such command.
func TestStreamsCheckAsksNoInfoOfAMissingStream(t *testing.T) {
	h := startHub(t, 1, natsgrant.ForCallout(natsgrant.Measure()))
	h.makeDeclared(t, streamset.Settings{})
	require.NoError(t, h.js.DeleteKeyValue(bus.RoleClaimBucket))
	require.NoError(t, h.js.DeleteKeyValue(bus.DPoPProofBucket))
	infos, err := h.admin.SubscribeSync("$JS.API.STREAM.INFO.>")
	require.NoError(t, err)
	require.NoError(t, h.admin.Flush())

	report := streams.Check(t.Context(), h.connect(t, measureInbox, nil), streamset.Settings{})
	require.Empty(t, report.Unknown)
	requireFinding(t, report.Failures, "KV_"+bus.RoleClaimBucket, "", "missing")
	requireFinding(t, report.Failures, "KV_"+bus.RoleClaimBucket, "", "envoy-infra buckets create")
	requireFinding(t, report.Failures, "KV_"+bus.DPoPProofBucket, "", "missing")
	for _, failure := range report.Failures {
		if failure.Stream == "KV_"+bus.DPoPProofBucket {
			require.NotContains(t, failure.What, "envoy-infra buckets", "a bucket that is not copied named the buckets command")
		}
	}
	require.NoError(t, h.admin.Flush())
	asked := 0
	for {
		msg, err := infos.NextMsg(200 * time.Millisecond)
		if err != nil {
			break
		}
		asked++
		for _, missing := range []string{bus.RoleClaimBucket, bus.DPoPProofBucket} {
			require.NotEqual(t, "$JS.API.STREAM.INFO.KV_"+missing, msg.Subject, "check asked the info of a missing stream")
		}
	}
	require.Positive(t, asked, "check asked no info at all, so the rule above read nothing")
}

// The topology Job alone makes the webhook repeat guard's bucket, which a hub holds only where its
// operator asked for it, and the three stores that wait for the hub's accounts: the session records
// and fan-out's two. On a hub with no accounts and without the four, check is clean and update sends
// no write. Where the hub holds them, check reports each one's lowered byte limit, and update raises
// each with one write.
func TestStreamsMakeNoOptInStoreAndUpdateOneTheHubHolds(t *testing.T) {
	optIn := []string{"KV_" + topology.WebhookHandledBucket, "KV_" + topology.SessionRecordsBucket, "KV_envoy_fanout", "KV_" + topology.FanoutLivenessBucket}
	check, update := natsgrant.ForCallout(natsgrant.Measure()), natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	setUp := func(t *testing.T, grant natsgrant.Permissions, held bool) *hub {
		t.Helper()
		h := startHub(t, 1, grant)
		h.makeDeclared(t, streamset.Settings{})
		measure, ok := streamset.Find(streamset.Declared(streamset.Settings{}), streamset.MeasureStream)
		require.True(t, ok)
		_, err := h.js.AddStream(&measure.Config)
		require.NoError(t, err)
		for _, name := range optIn {
			if !held {
				require.NoError(t, h.js.DeleteStream(name))
				continue
			}
			info, err := h.js.StreamInfo(name)
			require.NoError(t, err)
			lowered := info.Config
			lowered.MaxBytes /= 2
			_, err = h.js.UpdateStream(&lowered)
			require.NoError(t, err, "lower the byte limit of %s", name)
		}
		h.writes.Take(t)
		return h
	}
	t.Run("check of a hub without them", func(t *testing.T) {
		t.Parallel()
		h := setUp(t, check, false)
		report := streams.Check(t.Context(), h.connect(t, measureInbox, nil), streamset.Settings{})
		require.Equal(t, []string{"CLEAN"}, report.Lines())
	})
	t.Run("check of a hub with them", func(t *testing.T) {
		t.Parallel()
		h := setUp(t, check, true)
		report := streams.Check(t.Context(), h.connect(t, measureInbox, nil), streamset.Settings{})
		require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
		require.Len(t, report.Failures, len(optIn), "%v", report.Lines())
		for _, name := range optIn {
			requireFinding(t, report.Failures, name, "", "max_bytes")
		}
	})
	t.Run("update of a hub without them", func(t *testing.T) {
		t.Parallel()
		h := setUp(t, update, false)
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		report, err := streams.Update(ctx, h.connect(t, operatorInbox, nil), streamset.Settings{}, phase(natsgrant.OperatorPhaseHeld))
		require.NoError(t, err)
		require.Equal(t, []string{"CLEAN"}, report.Lines())
		require.Empty(t, h.writes.Take(t))
		for _, name := range optIn {
			_, err = h.js.StreamInfo(name)
			require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "update made %s", name)
		}
	})
	t.Run("update of a hub with them", func(t *testing.T) {
		t.Parallel()
		h := setUp(t, update, true)
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		report, err := streams.Update(ctx, h.connect(t, operatorInbox, nil), streamset.Settings{}, phase(natsgrant.OperatorPhaseHeld))
		require.NoError(t, err)
		require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
		var updates []string
		for _, name := range optIn {
			updates = append(updates, "$JS.API.STREAM.UPDATE."+name)
			declared, ok := streamset.Find(streamset.Declared(streamset.Settings{}), name)
			require.True(t, ok)
			info, err := h.js.StreamInfo(name)
			require.NoError(t, err)
			require.Equal(t, declared.Config.MaxBytes, info.Config.MaxBytes, "%s's byte limit after the update", name)
		}
		require.Equal(t, updates, h.writes.Take(t))
	})
}

// A create that update sends and the server refuses keeps the server's own error in its finding: on
// a three-member cluster a five-copy create of ENVOY_NOTIFICATIONS finds too few peers and is
// refused with code 10005, and the failure naming the stream carries Err, which errors.As reads as
// the API error with that code, beside its unchanged text. A caller retries on the code, not the
// text. The refusal the code is kept for, a three-copy create while the meta leader still counts a
// restarted member offline, draws the same code; it cannot be made on purpose, since nats-server
// places a three-copy stream on an offline member while two of three are online
// (server/jetstream_cluster.go:10862-10881), so the test makes the code by too few members.
func TestStreamsUpdateKeepsARefusedCreatesCode(t *testing.T) {
	h := startHub(t, 3, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	conn := h.connect(t, operatorInbox, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	report, err := streams.Update(ctx, conn, streamset.Settings{Replicas: 5}, phase(natsgrant.OperatorPhaseHeld))
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	failure := report.Failures[len(report.Failures)-1]
	require.Equal(t, bus.Stream, failure.Stream, "%v", report.Lines())
	require.Error(t, failure.Err, "the refused create's finding holds no error, only its text: %s", failure.What)
	require.Equal(t, failure.Err.Error(), failure.What, "the finding's text changed")
	var api *natsgo.APIError
	require.ErrorAs(t, failure.Err, &api, "the refused create's finding lost the server's error: %s", failure.What)
	require.Equal(t, natsgo.ErrorCode(streams.PlacementCode), api.ErrorCode, "%s", failure.What)
}

// landedAPI is a server with no JetStream whose JetStream API the test answers as a hub would
// answer a write of the notification stream that lands before a read after it is answered with an
// error: STREAM.NAMES lists the stream while it exists, a create or an update sets its
// configuration to the one sent, and STREAM.INFO answers stream not found while it does not
// exist, a leaderless group's error (10008) to the first read after a write, as a group just
// restarted does, and its configuration otherwise. Every request is recorded.
type landedAPI struct {
	mu      sync.Mutex
	stream  *natsgo.StreamConfig
	written bool
	failed  bool
	asked   []string
}

func startLandedAPI(t *testing.T, stream *natsgo.StreamConfig) (*landedAPI, string) {
	t.Helper()
	_, url := testnats.StartConfig(t, "", nil, true)
	api := &landedAPI{stream: stream}
	responder := connectPlain(t, url)
	_, err := responder.Subscribe("$JS.API.>", func(msg *natsgo.Msg) {
		api.mu.Lock()
		defer api.mu.Unlock()
		api.asked = append(api.asked, msg.Subject)
		var answer any
		switch msg.Subject {
		case "$JS.API.STREAM.NAMES":
			names := []string{}
			if api.stream != nil {
				names = append(names, bus.Stream)
			}
			answer = map[string]any{"total": len(names), "offset": 0, "limit": 1024, "streams": names}
		case "$JS.API.STREAM.CREATE." + bus.Stream, "$JS.API.STREAM.UPDATE." + bus.Stream:
			var config natsgo.StreamConfig
			_ = json.Unmarshal(msg.Data, &config)
			api.stream, api.written = &config, true
			answer = natsgo.StreamInfo{Config: config}
		case "$JS.API.STREAM.INFO." + bus.Stream:
			switch {
			case api.stream == nil:
				answer = map[string]any{"error": map[string]any{"code": 404, "err_code": 10059, "description": "stream not found"}}
			case api.written && !api.failed:
				api.failed = true
				answer = map[string]any{"error": map[string]any{"code": 503, "err_code": 10008, "description": "JetStream system temporarily unavailable"}}
			default:
				answer = natsgo.StreamInfo{Config: *api.stream}
			}
		default:
			answer = map[string]any{"error": map[string]any{"code": 400, "err_code": 10003, "description": "not answered by this test"}}
		}
		raw, err := json.Marshal(answer)
		if err == nil {
			_ = msg.Respond(raw)
		}
	})
	require.NoError(t, err)
	require.NoError(t, responder.Flush())
	return api, url
}

// A write of the notification stream that lands, after which the hub answers the read for its
// leader with an error, is no failure of update: update reads the stream again (readAgain), finds
// it changed, records the change (made where it was missing, raised where its copies were too
// few) and stops UNKNOWN (exit 2), so the hold records the stream changed rather than left
// unchanged. Control: an Update that reads nothing again after an answered error (stop given no
// write) fails the stop (exit 1).
func TestStreamsUpdateRecordsAWriteThatLandedBeforeAnAnsweredRead(t *testing.T) {
	settings := streamset.Settings{Replicas: 3}
	notifications, ok := streamset.Find(streamset.Declared(settings), bus.Stream)
	require.True(t, ok)
	oneCopy := notifications.Config
	oneCopy.Replicas = 1
	for _, row := range []struct {
		name   string
		stream *natsgo.StreamConfig
		write  string
		change string
	}{
		{"a create", nil, "$JS.API.STREAM.CREATE." + bus.Stream, streams.Made},
		{"a raise of its copies", &oneCopy, "$JS.API.STREAM.UPDATE." + bus.Stream, "raised: num_replicas is 1, want 3"},
	} {
		t.Run(row.name, func(t *testing.T) {
			api, url := startLandedAPI(t, row.stream)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			report, err := streams.Update(ctx, connectPlain(t, url), settings, phase(natsgrant.OperatorPhaseHeld))
			require.NoError(t, err)
			api.mu.Lock()
			asked := slices.Clone(api.asked)
			api.mu.Unlock()
			require.True(t, slices.Contains(asked, row.write), "update sent no %s: %v", row.write, asked)
			require.Equal(t, 2, report.ExitCode(), "%v (asked %v)", report.Lines(), asked)
			require.Empty(t, report.Failures, "a write that landed is a failure: %v", report.Lines())
			require.Len(t, report.Changes, 1, "%v", report.Lines())
			require.Equal(t, bus.Stream, report.Changes[0].Stream)
			require.True(t, strings.HasPrefix(report.Changes[0].What, row.change), "the change is %q, want %q", report.Changes[0].What, row.change)
			require.Len(t, report.Unknown, 1)
			require.Contains(t, report.Unknown[0], "JetStream system temporarily unavailable", "the UNKNOWN does not name the answer that stopped update")
		})
	}
}

package streams_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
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
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestMain(m *testing.M) { testnats.Main(m) }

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
		start := testnats.LargeFileStoreLimit.StartClusterConfig
		if runtime.GOOS == "linux" {
			start = testnats.LargeFileStoreLimit.StartClusterConfigOnMemoryFilesystem
		}
		cluster = start(t, n, hubConfig(grant))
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
	makeDeclaredOn(t, h.admin, settings)
}

// makeDeclaredOn makes every protected stream of the declared set under settings on admin
// (streamset.EnsureStreams).
func makeDeclaredOn(t *testing.T, admin *natsgo.Conn, settings streamset.Settings) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	require.NoError(t, streamset.EnsureStreams(ctx, admin, settings))
}

// awaitReadable waits until the cluster can answer every read check sends: a meta leader that
// counts the running members, for the stream names (Cluster.AwaitReady), and, for each declared
// stream a fixture can make (streamset.Stream.Makeable) but the missing ones, a leader other than
// not, the server_name of a member the test stopped, for that stream's info (awaitLeader). check bounds each read by a
// fixed wait (streams.RequestWait), the bound a deploy's run wants, and a read sent while an election runs
// draws no answer within it and is UNKNOWN; so the row waits the election out first, rather than
// leave a read to land in it.
func (h *hub) awaitReadable(t *testing.T, settings streamset.Settings, not string, missing ...string) {
	t.Helper()
	h.cluster.AwaitReady(t)
	for _, stream := range streamset.Declared(settings) {
		if !stream.Makeable() || slices.Contains(missing, stream.Name) {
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

// requireUnchanged fails unless report is a clean run that changed nothing.
func requireUnchanged(t *testing.T, report streams.Report) {
	t.Helper()
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	require.Empty(t, report.Changes, "%v", report.Lines())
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
	requireFinding(t, report.Failures, "KV_"+bus.RoleClaimBucket, "", "num_replicas is 1, declared 3")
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
	h.makeDeclared(t, streamset.Settings{Replicas: 1})
	requests, err := h.admin.SubscribeSync("$JS.API.STREAM.INFO.>")
	require.NoError(t, err)
	require.NoError(t, h.admin.Flush())

	streams.Check(t.Context(), h.connect(t, measureInbox, nil), streamset.Settings{Replicas: 1})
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
// Legion task bucket by the table's rows (internal/topology.Apply), each with its one create and
// its row's configuration at the deployment's three copies. ENVOY_MEASURE found at one copy on a hub
// whose deployment keeps three it raises to three with that one write. A second update finds
// nothing to make or change and sends nothing.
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

	report, err := heldUpdate(ctx, conn, streamset.Declared(settings))
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.ElementsMatch(t, []string{"$JS.API.STREAM.CREATE." + streamset.MeasureStream, "$JS.API.STREAM.CREATE.KV_" + legiontasks.Bucket}, h.writes.Take(t))
	for _, name := range []string{streamset.MeasureStream, "KV_" + legiontasks.Bucket} {
		testnats.AwaitStreamCopies(t, h.js, name, 3)
		declared, ok := streamset.Find(streamset.Declared(settings), name)
		require.True(t, ok, "%s is not declared", name)
		differences, err := reconcile.Check(ctx, h.admin, []topology.Store{*declared.Row})
		require.NoError(t, err)
		require.Empty(t, differences, "update made %s unlike its row", name)
	}

	require.NoError(t, h.js.DeleteStream(streamset.MeasureStream))
	oneCopy := measure.Config
	oneCopy.Replicas = 1
	_, err = h.js.AddStream(&oneCopy)
	require.NoError(t, err)
	h.writes.Take(t)
	report, err = heldUpdate(ctx, conn, streamset.Declared(settings))
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Equal(t, []string{"$JS.API.STREAM.UPDATE." + streamset.MeasureStream}, h.writes.Take(t))
	info := testnats.AwaitStreamCopies(t, h.js, streamset.MeasureStream, 3)
	require.Equal(t, 3, info.Config.Replicas, "update left ENVOY_MEASURE below the deployment's copies")

	report, err = heldUpdate(ctx, conn, streamset.Declared(settings))
	require.NoError(t, err)
	requireUnchanged(t, report)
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
	settings := streamset.Settings{Replicas: 1}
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

	report, err := heldUpdate(ctx, conn, streamset.Declared(settings))
	require.NoError(t, err)
	require.Equal(t, 0, report.ExitCode(), "%v", report.Lines())
	require.Contains(t, report.Lines(), "CHANGED ENVOY_MEASURE: stream ENVOY_MEASURE: set max_bytes from 524288 to 1048576")
	require.Equal(t, []string{"$JS.API.STREAM.UPDATE." + streamset.MeasureStream}, h.writes.Take(t))
	info, err := h.js.StreamInfo(streamset.MeasureStream)
	require.NoError(t, err)
	require.Equal(t, int64(1<<20), info.Config.MaxBytes)
	window := info.Config.Duplicates

	report, err = heldUpdate(ctx, conn, streamset.Declared(settings))
	require.NoError(t, err)
	requireUnchanged(t, report)
	require.Empty(t, h.writes.Take(t), "a second update sent a write")

	above := info.Config
	above.MaxBytes = 2 << 20
	above.Duplicates = time.Minute
	_, err = h.js.UpdateStream(&above)
	require.NoError(t, err)
	h.writes.Take(t)
	report, err = heldUpdate(ctx, conn, streamset.Declared(settings))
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
	settings := streamset.Settings{Replicas: 1}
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

	report, err := heldUpdate(ctx, conn, streamset.Declared(settings))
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

	report, err = heldUpdate(ctx, conn, streamset.Declared(settings))
	require.NoError(t, err)
	requireUnchanged(t, report)
	require.Empty(t, h.writes.Take(t), "a second update sent a write")
}

// update compares each declared limit with the larger of the last its hold journals record as applied
// and any intended after it, never with what the hub answers: where that is higher, or no apply is
// recorded, it refuses the run before any write, naming the store, the limit and `streams lower`,
// though the hub answers the declared limit already. A store the hub lacks has nothing to lower. An
// update it lets through records each store applied at its declared limits.
//
// Controls: an update that compares with the hub's configuration; one that reads the applied limits
// alone.
func TestStreamsUpdateComparesItsLimitsWithTheJournals(t *testing.T) {
	h := startHub(t, 1, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	settings := streamset.Settings{Replicas: 1}
	h.makeDeclared(t, settings)
	h.writes.Take(t)
	conn := h.connect(t, operatorInbox, nil)
	declared := streamset.Declared(settings)
	store := "KV_" + bus.InterestBucket
	stream, ok := streamset.Find(declared, store)
	require.True(t, ok)
	limits := streams.DeclaredLimits(stream)
	higher := limits
	higher.MaxBytes *= 2
	run := func(ledger *memoryLedger) streams.Report {
		t.Helper()
		report, err := streams.Update(t.Context(), conn, declared, phase(natsgrant.OperatorPhaseHeld), ledger)
		require.NoError(t, err)
		return report
	}
	for _, c := range []struct {
		name   string
		record holdrecord.StoreLimits
		want   string
	}{
		{"a higher limit applied", holdrecord.StoreLimits{Applied: &higher}, fmt.Sprintf("the last the hold journals record is %d", higher.MaxBytes)},
		{"a higher limit intended after the applied one", holdrecord.StoreLimits{Applied: &limits, Intended: &higher}, fmt.Sprintf("the last the hold journals record is %d", higher.MaxBytes)},
		{"no limit applied", holdrecord.StoreLimits{Intended: &limits}, "the hold journals record no applied limit of this store"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ledger := asDeclared(declared)
			ledger.set(store, c.record)
			report := run(ledger)
			require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
			requireFinding(t, report.Failures, store, "", fmt.Sprintf("max_bytes: its declaration sets %d, and %s", limits.MaxBytes, c.want))
			requireFinding(t, report.Failures, store, "", "streams lower")
			require.Empty(t, h.writes.Take(t), "a refused update sent a write")
			require.Equal(t, c.record, ledger.limits[store])
		})
	}

	require.NoError(t, h.js.DeleteStream("KV_"+bus.DPoPProofBucket))
	h.writes.Take(t)
	ledger := asDeclared(declared)
	delete(ledger.limits, "KV_"+bus.DPoPProofBucket)
	report := run(ledger)
	require.Zero(t, report.ExitCode(), "%v", report.Lines())
	require.Equal(t, []string{"$JS.API.STREAM.CREATE.KV_" + bus.DPoPProofBucket, "$JS.API.STREAM.CREATE." + streamset.MeasureStream}, h.writes.Take(t))
	proofs, ok := streamset.Find(declared, "KV_"+bus.DPoPProofBucket)
	require.True(t, ok)
	made := streams.DeclaredLimits(proofs)
	require.Equal(t, holdrecord.StoreLimits{Applied: &made}, ledger.limits["KV_"+bus.DPoPProofBucket])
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
// is named with no change line; so is the merge-state bucket, missing, whose create the grant
// lacks, which update makes by its program's own open (streamset.Ensure).
func TestStreamsUpdateIsUnknownWhenAWriteDrawsNoAnswer(t *testing.T) {
	for _, row := range []struct {
		name, stream, refused string
		setUp                 func(t *testing.T, h *hub)
	}{
		{"the topology table's update", streamset.MeasureStream, "$JS.API.STREAM.UPDATE." + streamset.MeasureStream, func(t *testing.T, h *hub) {
			measure, ok := streamset.Find(streamset.Declared(streamset.Settings{Replicas: 1}), streamset.MeasureStream)
			require.True(t, ok)
			lowered := measure.Config
			lowered.MaxBytes = 512 << 10
			_, err := h.js.AddStream(&lowered)
			require.NoError(t, err)
		}},
		{"a start's create", "KV_" + bus.MergeStateBucket, "$JS.API.STREAM.CREATE.KV_" + bus.MergeStateBucket, func(t *testing.T, h *hub) {
			require.NoError(t, h.js.DeleteKeyValue(bus.MergeStateBucket))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t, 1, without(row.refused))
			h.makeDeclared(t, streamset.Settings{Replicas: 1})
			row.setUp(t, h)
			// The deadline is how long the unanswered write waits; the reads before it are answered.
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()

			report, err := heldUpdate(ctx, h.connect(t, operatorInbox, nil), streamset.Declared(streamset.Settings{Replicas: 1}))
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

// update, as the operator inside a hold (natsgrant.Operator of OperatorPhaseHeld), raises each
// bucket found at one copy to the deployment's three, and stops, naming the stream and the setting,
// at KV_envoy_ci_state, whose age is above its row's: the age stays, and no stream after it is
// touched. A missing KV_envoy_roles, which no update makes, it names and passes. It refuses to run
// outside a hold.
func TestStreamsUpdateStopsAtALimitAboveItsRow(t *testing.T) {
	h := startHub(t, 3, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	h.makeDeclared(t, streamset.Settings{Replicas: 1})
	require.NoError(t, h.js.DeleteKeyValue(bus.RoleClaimBucket))
	settings := streamset.Settings{Replicas: 3}
	declared := streamset.Declared(settings)
	index := func(name string) int {
		return slices.IndexFunc(declared, func(stream streamset.Stream) bool { return stream.Name == name })
	}
	ciState, after := "KV_"+bus.CIStateBucket, "KV_"+bus.WebhookRedeliveryBucket
	require.Less(t, index("KV_"+bus.InterestBucket), index("KV_"+bus.RoleClaimBucket))
	require.Less(t, index("KV_"+bus.RoleClaimBucket), index(ciState))
	require.Less(t, index(ciState), index(after))
	info, err := h.js.StreamInfo(ciState)
	require.NoError(t, err)
	above := info.Config
	above.MaxAge += time.Hour
	_, err = h.js.UpdateStream(&above)
	require.NoError(t, err)
	h.writes.Take(t)
	conn := h.connect(t, operatorInbox, nil)

	_, err = streams.Update(t.Context(), conn, declared, phase(natsgrant.OperatorPhaseReleased), asDeclared(declared))
	require.ErrorIs(t, err, streams.ErrWrongPhase)
	require.Empty(t, h.writes.Take(t), "update outside a hold asked for a write")

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	report, err := heldUpdate(ctx, conn, declared)
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Failures, ciState, "", "max_age")
	requireFinding(t, report.Failures, "KV_"+bus.RoleClaimBucket, "", "envoy-infra buckets create")
	for _, bucket := range []string{bus.InterestBucket, bus.SessionBucket} {
		info := testnats.AwaitStreamCopies(t, h.js, "KV_"+bucket, 3)
		require.Equal(t, 3, info.Config.Replicas, "KV_%s", bucket)
	}
	_, err = h.js.StreamInfo("KV_" + bus.RoleClaimBucket)
	require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "update made the copied bucket KV_envoy_roles")
	info, err = h.js.StreamInfo(ciState)
	require.NoError(t, err)
	require.Equal(t, above.MaxAge, info.Config.MaxAge, "update lowered an age")
	info, err = h.js.StreamInfo(after)
	require.NoError(t, err)
	require.Equal(t, 1, info.Config.Replicas, "update went on past the stream it stopped at")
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
	h.makeDeclared(t, streamset.Settings{Replicas: 1})
	for _, bucket := range append(bus.CopiedBuckets(), bus.DPoPProofBucket) {
		require.NoError(t, h.js.DeleteKeyValue(bucket))
	}
	h.writes.Take(t)

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	report, err := heldUpdate(ctx, h.connect(t, operatorInbox, nil), streamset.Declared(streamset.Settings{Replicas: 1}))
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
// made without it, keeping its Limits retention, and leaves every other stream as its row declares
// it; a second update under the setting finds the notification stream as declared. Control: an
// update whose settings leave it off then stops on the notification stream, naming allow_msg_ttl, a
// setting it cannot turn off.
func TestStreamsUpdateAllowsMessageTTLOnTheNotificationStreamOnlyUnderTheSetting(t *testing.T) {
	h := startHub(t, 1, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	h.makeDeclared(t, streamset.Settings{Replicas: 1})
	conn := h.connect(t, operatorInbox, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	on := streamset.Settings{Replicas: 1, NotificationsAllowMsgTTL: true}

	report, err := heldUpdate(ctx, conn, streamset.Declared(on))
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	require.Empty(t, report.Failures, "%v", report.Lines())
	requireFinding(t, report.Changes, bus.Stream, "", "")
	for _, stream := range streamset.Declared(on) {
		if !stream.Makeable() {
			continue
		}
		info, err := h.js.StreamInfo(stream.Name)
		require.NoError(t, err, "%s", stream.Name)
		require.Equal(t, stream.Config.AllowMsgTTL, info.Config.AllowMsgTTL, "%s's allow_msg_ttl after the update", stream.Name)
		if stream.Name == bus.Stream {
			require.True(t, info.Config.AllowMsgTTL)
			require.Equal(t, natsgo.LimitsPolicy, info.Config.Retention)
		}
	}

	report, err = heldUpdate(ctx, conn, streamset.Declared(on))
	require.NoError(t, err)
	require.Empty(t, report.Unknown)
	require.Empty(t, report.Failures, "%v", report.Lines())
	for _, change := range report.Changes {
		require.NotEqual(t, bus.Stream, change.Stream, "the second update changed the notification stream: %v", report.Lines())
	}

	report, err = heldUpdate(ctx, conn, streamset.Declared(streamset.Settings{Replicas: 1}))
	require.NoError(t, err)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	requireFinding(t, report.Failures, bus.Stream, "", "allow_msg_ttl")
}

// check reports a missing stream from the account's stream names, without asking that stream's
// info: in a cluster only the meta leader answers an info of a stream that does not exist, so during
// a meta election such an ask draws no answer until its wait ends. A copied bucket's missing line
// names envoy-infra buckets create; the spent-proof bucket's names no such command.
func TestStreamsCheckAsksNoInfoOfAMissingStream(t *testing.T) {
	h := startHub(t, 1, natsgrant.ForCallout(natsgrant.Measure()))
	h.makeDeclared(t, streamset.Settings{Replicas: 1})
	require.NoError(t, h.js.DeleteKeyValue(bus.RoleClaimBucket))
	require.NoError(t, h.js.DeleteKeyValue(bus.DPoPProofBucket))
	infos, err := h.admin.SubscribeSync("$JS.API.STREAM.INFO.>")
	require.NoError(t, err)
	require.NoError(t, h.admin.Flush())

	report := streams.Check(t.Context(), h.connect(t, measureInbox, nil), streamset.Settings{Replicas: 1})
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

// A create that update sends and the server refuses keeps the server's own error in its finding: on
// a three-member cluster a five-copy create finds too few peers and is refused with code 10005, and
// the failure naming the stream carries Err, which errors.As reads as the API error with that code,
// beside its unchanged text: the topology package's own for a row of the table, and nats.go's for a
// bucket outside it. A caller retries on the code, not the text. The refusal the code is kept for, a
// three-copy create while the meta leader still counts a restarted member offline, draws the same
// code; it cannot be made on purpose, since nats-server places a three-copy stream on an offline
// member while two of three are online (server/jetstream_cluster.go:10862-10881), so the test makes
// the code by too few members.
func TestStreamsUpdateKeepsARefusedCreatesCode(t *testing.T) {
	h := startHub(t, 3, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	conn := h.connect(t, operatorInbox, nil)
	for _, row := range []struct {
		stream string
		code   func(err error) (int, bool)
	}{
		{streamset.MeasureStream, func(err error) (int, bool) {
			var api *reconcile.APIError
			ok := errors.As(err, &api)
			return int(api.ErrCode), ok
		}},
		{"KV_" + bus.MergeStateBucket, func(err error) (int, bool) {
			var api *natsgo.APIError
			ok := errors.As(err, &api)
			return int(api.ErrorCode), ok
		}},
	} {
		t.Run(row.stream, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			defer cancel()
			declared, ok := streamset.Find(streamset.Declared(streamset.Settings{Replicas: 5}), row.stream)
			require.True(t, ok)
			report, err := heldUpdate(ctx, conn, []streamset.Stream{declared})
			require.NoError(t, err)
			require.Empty(t, report.Unknown)
			require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
			failure := report.Failures[len(report.Failures)-1]
			require.Equal(t, row.stream, failure.Stream, "%v", report.Lines())
			require.Error(t, failure.Err, "the refused create's finding holds no error, only its text: %s", failure.What)
			require.Equal(t, failure.Err.Error(), failure.What, "the finding's text changed")
			code, ok := row.code(failure.Err)
			require.True(t, ok, "the refused create's finding lost the server's error: %s", failure.What)
			require.Equal(t, streams.PlacementCode, code, "%s", failure.What)
		})
	}
}

// landedAPI is a server with no JetStream whose JetStream API the test answers as a hub would
// answer a write of one stream that lands before a read after it is answered with an error:
// STREAM.NAMES lists the stream while it exists, a create or an update sets its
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

func startLandedAPI(t *testing.T, name string, stream *natsgo.StreamConfig) (*landedAPI, string) {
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
		case "$JS.API.INFO":
			answer = natsgo.AccountInfo{}
		case "$JS.API.STREAM.NAMES":
			names := []string{}
			if api.stream != nil {
				names = append(names, name)
			}
			answer = map[string]any{"total": len(names), "offset": 0, "limit": 1024, "streams": names}
		case "$JS.API.STREAM.CREATE." + name, "$JS.API.STREAM.UPDATE." + name:
			var config natsgo.StreamConfig
			_ = json.Unmarshal(msg.Data, &config)
			api.stream, api.written = &config, true
			answer = natsgo.StreamInfo{Config: config}
		case "$JS.API.STREAM.INFO." + name:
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

// A write that lands, after which the hub answers the read behind it with an error, is no failure
// of update: it records the change and stops UNKNOWN (exit 2), so the hold records the stream
// changed rather than left unchanged. A reserved row's create it knows landed, since Apply reads
// the stream back only after its create's own answer. A bucket outside the table it reads again
// (readAgain), and finds changed. Control: an Update that fails every answered error (exit 1).
func TestStreamsUpdateRecordsAWriteThatLandedBeforeAnAnsweredRead(t *testing.T) {
	settings := streamset.Settings{Replicas: 3}
	reserved, ok := streamset.Find(streamset.Declared(settings), bus.Stream)
	require.True(t, ok)
	ungated := *reserved.Row.Stream
	ungated.Subjects = []string{"notifications.session.>"}
	reserved.Row.Stream, reserved.Row.HeldSubjects, reserved.Row.CreateOnlySubjects, reserved.Row.MaxMsgSizeOwed = &ungated, nil, nil, nil
	bucket, ok := streamset.Find(streamset.Declared(settings), "KV_"+bus.MergeStateBucket)
	require.True(t, ok)
	oneCopy := bucket.Config
	oneCopy.Replicas = 1
	for _, row := range []struct {
		name     string
		declared streamset.Stream
		stream   *natsgo.StreamConfig
		action   string
		change   string
	}{
		{"a reserved row's create", reserved, nil, "CREATE", streams.Made},
		{"a bucket's create", bucket, nil, "CREATE", streams.Made},
		{"a raise of a bucket's copies", bucket, &oneCopy, "UPDATE", "raised: num_replicas is 1, want 3"},
	} {
		t.Run(row.name, func(t *testing.T) {
			name := row.declared.Name
			api, url := startLandedAPI(t, name, row.stream)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			report, err := heldUpdate(ctx, connectPlain(t, url), []streamset.Stream{row.declared})
			require.NoError(t, err)
			api.mu.Lock()
			asked := slices.Clone(api.asked)
			api.mu.Unlock()
			require.True(t, slices.Contains(asked, "$JS.API.STREAM."+row.action+"."+name), "update sent no %s: %v", row.action, asked)
			require.Equal(t, 2, report.ExitCode(), "%v (asked %v)", report.Lines(), asked)
			require.Empty(t, report.Failures, "a write that landed is a failure: %v", report.Lines())
			require.Len(t, report.Changes, 1, "%v", report.Lines())
			require.Equal(t, name, report.Changes[0].Stream)
			require.True(t, strings.HasPrefix(report.Changes[0].What, row.change), "the change is %q, want %q", report.Changes[0].What, row.change)
			require.Len(t, report.Unknown, 1)
			require.Contains(t, report.Unknown[0], "JetStream system temporarily unavailable", "the UNKNOWN does not name the answer that stopped update")
		})
	}
}

// check and update fail on a missing notification stream, though its row waits for an input and so
// no apply makes it, and leave the missing mailbox stream, which no hub holds before its row has its
// limits, as owed. update sends no create of either.
func TestStreamsNameALostStreamItsRowLeavesOwed(t *testing.T) {
	h := startHub(t, 1, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	settings := streamset.Settings{Replicas: 1}
	h.makeDeclared(t, settings)
	require.NoError(t, h.js.DeleteStream(bus.Stream))
	h.writes.Take(t)
	conn := h.connect(t, operatorInbox, nil)
	updated, err := heldUpdate(t.Context(), conn, streamset.Declared(settings))
	require.NoError(t, err)
	require.NotContains(t, h.writes.Take(t), "$JS.API.STREAM.CREATE."+bus.Stream)
	for name, report := range map[string]streams.Report{"check": streams.Check(t.Context(), conn, settings), "update": updated} {
		require.Equal(t, 1, report.ExitCode(), "%s: %v", name, report.Lines())
		require.Len(t, report.Failures, 1, "%s: %v", name, report.Lines())
		requireFinding(t, report.Failures, bus.Stream, "", "max_msg_size waits for")
		requireFinding(t, report.Left, topology.MailboxStream, "", "byte limit waits for")
	}
}

// update adds no capture of a protected family, whose deny it does not read: with ENVOY_NOTIFICATIONS
// lacking the hold barrier's subject, which its row captures, it names the stream and the family and
// sends no create or update at all, neither that stream's nor the one of ENVOY_MEASURE, which is
// missing and captures no such family.
func TestStreamsUpdateAddsNoGatedCapture(t *testing.T) {
	const barrier = "notifications.envoy.hold.barrier"
	h := startHub(t, 1, natsgrant.Operator(natsgrant.OperatorPhaseHeld))
	h.makeDeclared(t, streamset.Settings{Replicas: 1})
	info, err := h.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	without := info.Config
	without.Subjects = slices.DeleteFunc(slices.Clone(without.Subjects), func(subject string) bool { return subject == barrier })
	require.Less(t, len(without.Subjects), len(info.Config.Subjects), "the fixture's stream does not capture %s", barrier)
	_, err = h.js.UpdateStream(&without)
	require.NoError(t, err)
	h.writes.Take(t)

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	report, err := heldUpdate(ctx, h.connect(t, operatorInbox, nil), streamset.Declared(streamset.Settings{Replicas: 1}))
	require.NoError(t, err)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	require.Len(t, report.Failures, 1)
	requireFinding(t, report.Failures, bus.Stream, "", barrier)
	require.Empty(t, h.writes.Take(t), "update sent a stream write past the capture it refuses")
}

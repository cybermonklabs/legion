package streams_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/operatorname"
	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestMain(m *testing.M) { testnats.Main(m) }

// hubConfig is the configuration of a test hub: a file store limit above ENVOY_CI_REVISIONS'
// reservation at three copies (testnats.LargeFileStoreLimit), since nats-server places no stream
// whose byte limit a member's max_file_store lacks room for, and by default that is 75% of the
// machine's free disk; and its authorization: an admin, every connection with no credential, and
// two users held to grant: subject, a test's own connection (hub.connect), and service with
// serviceToken as its password, the identity a command run through its words connects as
// (--token-file, as natscred.Service sends it). A cluster member's own `jetstream {}` comes before
// it, and this block, the later, is the one the server takes.
func hubConfig(grant natsgrant.Permissions) string {
	quote := func(subjects []string) string {
		quoted := make([]string, len(subjects))
		for index, subject := range subjects {
			quoted[index] = fmt.Sprintf("%q", subject)
		}
		return strings.Join(quoted, ", ")
	}
	return fmt.Sprintf(`jetstream { max_file_store: %[1]d }
authorization {
  users = [
    { user: "admin", password: "admin" },
    { user: "subject", password: "subject", permissions: { publish: { allow: [%[2]s] }, subscribe: { allow: [%[3]s] } } },
    { user: %[4]q, password: %[5]q, permissions: { publish: { allow: [%[2]s] }, subscribe: { allow: [%[3]s] } } }
  ]
}
no_auth_user: "admin"
`, int64(testnats.LargeFileStoreLimit), quote(grant.Publish), quote(grant.Subscribe), natscred.ServiceUser, serviceToken)
}

// serviceToken is the platform token of the hub's service user (hubConfig), which a command run
// through its words reads from its --token-file.
const serviceToken = "service-token"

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
// grant.
func startHub(t *testing.T, n int, grant natsgrant.Permissions) *hub {
	t.Helper()
	var url string
	var cluster *testnats.Cluster
	if n > 1 {
		cluster = testnats.StartClusterConfig(t, n, hubConfig(grant))
		url = cluster.URL()
	} else {
		_, url = testnats.StartConfig(t, hubConfig(grant), []string{"-js"}, true)
	}
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(natsgo.MaxWait(30 * time.Second))
	require.NoError(t, err)
	return &hub{url: url, admin: admin, js: js, writes: testnats.WatchStreamWrites(t, url), cluster: cluster}
}

// connect connects as subject, asking on inbox, and hands every asynchronous error to errs. On the
// operator's inbox it connects as the operator, under the client name every connection of the
// hold's commands presents (operatorname.Name).
func (h *hub) connect(t *testing.T, inbox string, errs chan<- error) *natsgo.Conn {
	t.Helper()
	options := []natsgo.Option{natsgo.UserInfo("subject", "subject"), natsgo.CustomInboxPrefix(inbox)}
	if inbox == operatorInbox {
		options = append(options, natsgo.Name(operatorname.Name()))
	}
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

// makeDeclaredOn makes every declared store under settings on admin but ENVOY_MEASURE, which each
// test makes or leaves to update itself. A copied bucket (streamset.Stream.Copied) it creates
// directly, with admin's own KV create through js, as the writer hold's bucket workflows do: no
// program of a deployment creates one, so streamset.EnsureStreams, which opens it, is never what
// creates it. EnsureStreams then makes the rest of the protected streams and opens the copied
// buckets as they are, and each other row of topology.Declared, ENVOY_CI_REVISIONS and the
// listener state bucket, which EnsureStreams leaves to the operator's update, is made with its
// row's configuration. Then each store it made carries the topology stamps an update under
// settings applies (stampDeclared), as an earlier update left them, so a test's update stamps only
// what the test changed.
func makeDeclaredOn(t *testing.T, admin *natsgo.Conn, js natsgo.JetStreamContext, settings streamset.Settings) {
	t.Helper()
	for _, stream := range streamset.Declared(settings) {
		if stream.Copied {
			_, err := js.CreateKeyValue(stream.Bucket)
			require.NoError(t, err, "create the copied bucket %s", stream.Name)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	require.NoError(t, streamset.EnsureStreams(ctx, admin, settings))
	for _, stream := range streamset.Declared(settings) {
		if stream.Protected || stream.Transient || stream.Name == streamset.MeasureStream {
			continue
		}
		config := stream.Config
		_, err := js.AddStream(&config)
		require.NoError(t, err, "make %s", stream.Name)
	}
	stampDeclared(t, js, settings)
}

// stampDeclared sets on each declared store under settings that is there the topology stamps an
// update under settings applies (streams.Update): topology.Version and topology.InputsDigest of
// its session age and copies, and on the notification stream topology.StreamGeneration, every
// other metadata key kept.
func stampDeclared(t *testing.T, js natsgo.JetStreamContext, settings streamset.Settings) {
	t.Helper()
	inputs := topology.InputsDigest(topology.Inputs{SessionMaxAge: settings.SessionMaxAge, Replicas: settings.Replicas})
	for _, stream := range streamset.Declared(settings) {
		if stream.Transient {
			continue
		}
		info, err := js.StreamInfo(stream.Name)
		if err != nil {
			continue
		}
		want := map[string]string{topology.VersionMetadataKey: topology.Version, topology.InputsMetadataKey: inputs}
		if stream.Name == topology.Stream {
			want[topology.StreamGenerationMetadataKey] = topology.StreamGeneration
		}
		config := info.Config
		stamped := true
		for key, value := range want {
			stamped = stamped && config.Metadata[key] == value
		}
		if stamped {
			continue
		}
		config.Metadata = maps.Clone(config.Metadata)
		if config.Metadata == nil {
			config.Metadata = map[string]string{}
		}
		maps.Copy(config.Metadata, want)
		_, err = js.UpdateStream(&config)
		require.NoError(t, err, "stamp %s's topology", stream.Name)
	}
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
	deadline, ok := t.Deadline()
	if !ok {
		deadline = time.Now().Add(10 * time.Minute)
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline.Add(-time.Minute))
	defer cancel()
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

// electionHold is how long TestStreamsCheckChangesNothing holds the routes between the members it
// keeps running after it stops the notification stream's leader, so that stream's election cannot
// finish sooner: a slow election, as a loaded box makes one.
const electionHold = 20 * time.Second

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

func failures(report streams.Report) []string {
	var lines []string
	for _, failure := range report.Failures {
		lines = append(lines, failure.String())
	}
	return lines
}

func requireFailureNaming(t *testing.T, report streams.Report, stream, what string) {
	t.Helper()
	for _, failure := range report.Failures {
		if failure.Stream == stream && strings.Contains(failure.What, what) {
			return
		}
	}
	t.Fatalf("no failure names %s %q: %v", stream, what, failures(report))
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
	report := streams.Check(t.Context(), conn, settings)
	require.Empty(t, report.Unknown)
	require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
	requireFailureNaming(t, report, "KV_"+bus.RoleClaimBucket, "missing")
	requireFailureNaming(t, report, streamset.MeasureStream, "max_bytes")
	require.Empty(t, h.writes.Take(t), "check asked for a stream write")

	_, err = h.js.CreateKeyValue(streamset.BucketConfig(bus.RoleClaimBucket, streamset.Settings{Replicas: 1}))
	require.NoError(t, err)
	h.awaitReadable(t, settings, h.cluster.Name(stopped))
	h.writes.Take(t)
	report = streams.Check(t.Context(), conn, settings)
	requireFailureNaming(t, report, "KV_"+bus.RoleClaimBucket, "num_replicas is 1, want 3")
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

// update, as the operator inside a hold, makes and raises ENVOY_MEASURE too, its one maker now
// that no grant outside a hold holds its create or update: a missing one is made with the build's
// configuration, and one found at one copy on a hub whose deployment keeps three is raised to
// three, each with that one write of ENVOY_MEASURE, after which check reports nothing of it. A
// missing Legion task bucket, a declared bucket no listener copies, it makes in the same run with
// the bucket's one configuration (legiontasks.Config): one entry of history, on file, at the
// deployment's three copies, with no age limit. A second update finds nothing to make or raise and
// sends nothing.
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
	require.Equal(t, []string{"$JS.API.STREAM.CREATE." + legiontasks.Stream, "$JS.API.STREAM.CREATE." + streamset.MeasureStream}, h.writes.Take(t))
	info := testnats.AwaitStreamCopies(t, h.js, streamset.MeasureStream, 3)
	require.Empty(t, streamset.Drift(measure, streamset.Info{StreamInfo: *info}), "update made ENVOY_MEASURE unlike the build's configuration")
	tasks := testnats.AwaitStreamCopies(t, h.js, legiontasks.Stream, 3)
	require.Equal(t, int64(1), tasks.Config.MaxMsgsPerSubject, "the task bucket's history")
	require.Equal(t, natsgo.FileStorage, tasks.Config.Storage, "the task bucket's storage")
	require.Zero(t, tasks.Config.MaxAge, "the task bucket's age limit")
	declaredTasks, ok := streamset.Find(streamset.Declared(settings), legiontasks.Stream)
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
	requireFailureNaming(t, report, ciState, "subjects is")
	requireFailureNaming(t, report, "KV_"+bus.RoleClaimBucket, "envoy-infra buckets create")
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
		requireFailureNaming(t, report, "KV_"+bucket, "envoy-infra buckets create")
		_, err := h.js.StreamInfo("KV_" + bucket)
		require.ErrorIs(t, err, natsgo.ErrStreamNotFound, "update made the copied bucket KV_%s", bucket)
	}
	require.Equal(t, []string{"$JS.API.STREAM.CREATE.KV_" + bus.DPoPProofBucket, "$JS.API.STREAM.CREATE." + streamset.MeasureStream}, h.writes.Take(t))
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
	requireFailureNaming(t, report, "KV_"+bus.RoleClaimBucket, "missing")
	requireFailureNaming(t, report, "KV_"+bus.RoleClaimBucket, "envoy-infra buckets create")
	requireFailureNaming(t, report, "KV_"+bus.DPoPProofBucket, "missing")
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

// jsClusterNoPeers is JetStream's code for a create no set of peers can place (nats-server's
// JSClusterNoPeersErrF, "no suitable peers for placement"), which nats.go names no constant for: what
// a three-copy create draws while the meta leader counts a restarted member offline.
const jsClusterNoPeers natsgo.ErrorCode = 10005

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
	require.Equal(t, jsClusterNoPeers, api.ErrorCode, "%s", failure.What)
}

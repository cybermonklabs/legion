//go:build e2e

package main

// The running-server proofs of Dispatch's copy of intake's CI evidence revisions, each on the real
// envoy-dispatch binary of this checkout, on a Postgres database of its own and a local NATS server
// whose users hold real per-connection grants.

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

// revisionsMachine is the machine id of the rows' grants: Dispatch's (natsgrant.Dispatch) names the
// listener beside envoy-dispatch by it, and the host user's (testnats.HostGrant) is that machine's.
const revisionsMachine = "box-a"

// revisionsRebindAfter is the reader's wait after a failed bind in the rows' processes, in place of
// the minute a deployment waits.
const revisionsRebindAfter = time.Second

// revisionsRig is one row's server: a NATS server of its own whose users hold real grants
// (dispatchGrant, testnats.HostGrant), its admin's JetStream context, which makes the stream and the
// durables, publishes and reads them, a Postgres database of its own, and, once started
// (startDispatch), the envoy-dispatch process and the file that names the durable its reader binds.
// binary is the envoy-dispatch build startDispatch runs, and empty runs the command's own unstamped
// build (dispatchOptions.Binary).
type revisionsRig struct {
	nats                   *testnats.Granted
	admin                  natsgo.JetStreamContext
	database               *store.Store
	dispatchSeed, hostSeed string
	binary                 string
	lookup                 string
	process                *dispatchProcess
}

// startRevisionsRig starts the row's NATS server, with the Dispatch user under dispatchGrant of
// replacements and a host user under the host grant, makes the stream from topology.Declared()
// with one replica for the fixture's single server and no durable, and opens the row's database.
// The server's file store limit covers the declared stream's unchanged byte reservation.
func startRevisionsRig(t *testing.T, replacements ...string) *revisionsRig {
	t.Helper()
	dispatchSeed, dispatchPublic := testnats.User(t)
	hostSeed, hostPublic := testnats.User(t)
	server := testnats.LargeFileStoreLimit.StartGranted(t,
		testnats.GrantedUser{Public: dispatchPublic, Grant: dispatchGrant(replacements...)},
		testnats.GrantedUser{Public: hostPublic, Grant: testnats.HostGrant(t, revisionsMachine)},
	)
	bustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{})
	conn := testnats.Connect(t, server.AdminURL)
	t.Cleanup(conn.Close)
	admin, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}
	stream, _ := testnats.CIRevisions(t)
	if _, err := admin.AddStream(&stream); err != nil {
		t.Fatalf("make the revisions stream: %v", err)
	}
	return &revisionsRig{nats: server, admin: admin, database: storetest.Open(t), dispatchSeed: dispatchSeed, hostSeed: hostSeed}
}

// dispatchGrant is Dispatch's grant (natsgrant.Dispatch) as a user of the test server holds it, with
// the reader's three calls on each of replacements beside those on its own durable: the info its
// bind reads, the pull and the acknowledgements. The grant of the fixed consumer-name mode names
// dispatch-ci-revisions alone, and natsgrant.Dispatch grants no generation of the fresh mode, whose
// names a replacement would take, so the rebind row grants the one replacement it makes here.
func dispatchGrant(replacements ...string) testnats.Grant {
	permissions := natsgrant.Dispatch(revisionsMachine)
	publish := slices.Clone(permissions.Publish)
	for _, durable := range replacements {
		publish = append(publish,
			"$JS.API.CONSUMER.INFO."+cievidence.RevisionsStream+"."+durable,
			"$JS.API.CONSUMER.MSG.NEXT."+cievidence.RevisionsStream+"."+durable,
			"$JS.ACK."+cievidence.RevisionsStream+"."+durable+".>",
		)
	}
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: publish, Deny: permissions.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: permissions.Subscribe, Deny: permissions.SubscribeDeny},
	}
}

// startDispatch writes selected into the file the reader reads at each bind, and starts
// envoy-dispatch on the row's database and NATS server as the Dispatch user, with the test hooks,
// that file as its lookup, revisionsRebindAfter as its wait after a failed bind and settings beside
// them; it returns once the process serves. A failed row logs the process's output.
func (rig *revisionsRig) startDispatch(t *testing.T, selected string, settings map[string]string) {
	t.Helper()
	rig.lookup = writeFile(t, "ci-revisions-durable", selected+"\n")
	seed := writeFile(t, "dispatch-seed", rig.dispatchSeed+"\n")
	env := map[string]string{
		"NATS_NKEY_SEED_FILE":                     seed,
		"DISPATCH_TEST_HOOKS":                     "1",
		"DISPATCH_TEST_CI_REVISIONS_DURABLE_FILE": rig.lookup,
		"DISPATCH_TEST_CI_REVISIONS_REBIND_AFTER": revisionsRebindAfter.String(),
	}
	maps.Copy(env, settings)
	rig.process = startDispatchProcessWith(t, rig.database.Pool.Config().ConnString(), dispatchOptions{Binary: rig.binary, NATSURL: rig.nats.URL(), SkipProvision: true, Env: env})
	process := rig.process
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	process.waitHealthy(t)
}

// selectDurable makes name the durable the reader's lookup gives, by a rename over the file, so no
// bind reads it half written.
func (rig *revisionsRig) selectDurable(t *testing.T, name string) {
	t.Helper()
	next := rig.lookup + ".next"
	if err := os.WriteFile(next, []byte(name+"\n"), 0o600); err != nil {
		t.Fatalf("write the durable's name %s: %v", name, err)
	}
	if err := os.Rename(next, rig.lookup); err != nil {
		t.Fatalf("select the durable %s: %v", name, err)
	}
}

// addDurable takes Dispatch's durable from topology.Declared(), with one replica for the fixture's
// single server, names it name, and starts it at sequence from, or at the stream's start when from is 0.
func (rig *revisionsRig) addDurable(t *testing.T, name string, from uint64) {
	t.Helper()
	_, durable := testnats.CIRevisions(t)
	durable.Durable = name
	if from > 0 {
		durable.DeliverPolicy = natsgo.DeliverByStartSequencePolicy
		durable.OptStartSeq = from
	}
	if _, err := rig.admin.AddConsumer(cievidence.RevisionsStream, &durable); err != nil {
		t.Fatalf("make the durable %s: %v", name, err)
	}
}

// publish publishes rev as intake does, its contract's text on its head's subject, and answers its
// stream sequence.
func (rig *revisionsRig) publish(t *testing.T, rev cievidence.Revision) uint64 {
	t.Helper()
	data, err := cievidence.EncodeRevision(rev)
	if err != nil {
		t.Fatalf("encode revision %d of %s: %v", rev.Seq, rev.Head(), err)
	}
	ack, err := rig.admin.Publish(cievidence.HeadSubject(rev.Head()), data)
	if err != nil {
		t.Fatalf("publish revision %d of %s: %v", rev.Seq, rev.Head(), err)
	}
	return ack.Sequence
}

func (rig *revisionsRig) durable(t *testing.T, name string) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := rig.admin.ConsumerInfo(cievidence.RevisionsStream, name)
	if err != nil {
		t.Fatalf("read the durable %s: %v", name, err)
	}
	return info
}

// awaitDurable waits until the durable name holds what holds reports, which what says.
func (rig *revisionsRig) awaitDurable(t *testing.T, name, what string, holds func(*natsgo.ConsumerInfo) bool) {
	t.Helper()
	testwait.Until(t, "the durable "+name+" "+what, func() (withOutput[string], bool) {
		rig.requireRunning(t)
		info := rig.durable(t, name)
		return readWith(describeDurable(info), rig.process.Output), holds(info)
	})
}

// settled reports whether a durable holds nothing pending and nothing awaiting its acknowledgement.
func settled(info *natsgo.ConsumerInfo) bool { return info.NumPending == 0 && info.NumAckPending == 0 }

// describeDurable is what a wait on a durable reads of it.
func describeDurable(info *natsgo.ConsumerInfo) string {
	return fmt.Sprintf("%d pending, %d awaiting acknowledgement, delivered to stream sequence %d, acknowledged to %d",
		info.NumPending, info.NumAckPending, info.Delivered.Stream, info.AckFloor.Stream)
}

// copied is what the copy holds of head and of its check runs named go-checks.
func (rig *revisionsRig) copied(t *testing.T, head cievidence.Head) delivery.CopiedHead {
	t.Helper()
	key := delivery.CIHeadOf(head.Owner+"/"+head.Repo, head.SHA)
	copies, err := delivery.ReadCIHeadCopies(t.Context(), rig.database.Pool, []delivery.CIHead{key}, []string{revisionRunName})
	if err != nil {
		t.Fatalf("read the copy of %s: %v", head, err)
	}
	return copies[key]
}

// awaitHeadAt waits until the copy holds head at revision, failing at once where the process has
// exited, and answers what the copy holds of it.
func (rig *revisionsRig) awaitHeadAt(t *testing.T, head cievidence.Head, revision int64) delivery.CopiedHead {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("Postgres to hold revision %d of %s (what the copy holds)", revision, head), func() (withOutput[delivery.CopiedHead], bool) {
		rig.requireRunning(t)
		copied := rig.copied(t, head)
		return readWith(copied, rig.process.Output), copied.Held && copied.Revision == revision
	}).read
}

// statuses is each commit status the copy holds of key, by its context.
func (rig *revisionsRig) statuses(t *testing.T, key delivery.CIHead) map[string]delivery.CopiedStatus {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `
		select context, state, target_url, description, created_at, status_id, creator_login, coalesce(creator_id, 0), revision
		from ci_head_statuses where repo = $1 and head_sha = $2`, key.Repo, key.HeadSHA)
	if err != nil {
		t.Fatalf("read the statuses of %s@%s: %v", key.Repo, key.HeadSHA, err)
	}
	defer rows.Close()
	statuses := map[string]delivery.CopiedStatus{}
	for rows.Next() {
		var status delivery.CopiedStatus
		if err := rows.Scan(&status.Context, &status.State, &status.TargetURL, &status.Description, &status.CreatedAt,
			&status.ID, &status.CreatorLogin, &status.CreatorID, &status.Revision); err != nil {
			t.Fatalf("read the statuses of %s@%s: %v", key.Repo, key.HeadSHA, err)
		}
		statuses[status.Context] = status
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the statuses of %s@%s: %v", key.Repo, key.HeadSHA, err)
	}
	return statuses
}

// copiedField is one field of a row of the copy, got, beside want, that field of the revision's
// check run or status the row copies, under the field's name.
type copiedField struct {
	name      string
	got, want any
}

// copiedRunFields is each field of check, a check run the copy holds, beside that field of run, the
// check run of a revision it copies, every field but the revision that wrote the row.
func copiedRunFields(check delivery.CopiedCheck, run cievidence.CheckRun) []copiedField {
	return []copiedField{
		{"app id", check.AppID, run.AppID},
		{"check-run id", check.ID, run.ID},
		{"app slug", check.AppSlug, run.AppSlug},
		{"check-suite id", check.CheckSuiteID, run.CheckSuiteID},
		{"workflow event", check.WorkflowEvent, run.WorkflowEvent},
		{"name", check.Name, run.Name},
		{"status", check.Status, run.Status},
		{"conclusion", check.Conclusion, run.Conclusion},
		{"started at", copiedAt(check.StartedAt), copiedAt(run.StartedAt)},
		{"completed at", copiedAt(check.CompletedAt), copiedAt(run.CompletedAt)},
		{"url", check.URL, run.URL},
		{"output title", check.Output.Title, run.Output.Title},
		{"output summary", check.Output.Summary, run.Output.Summary},
		{"unresolved", check.Unresolved, run.Unresolved},
		{"seq", check.Seq, run.Seq},
	}
}

// copiedStatusFields is each field of got, a commit status the copy holds, beside that field of
// status, the status of a revision it copies, every field but the revision that wrote the row.
func copiedStatusFields(got delivery.CopiedStatus, status cievidence.Status) []copiedField {
	return []copiedField{
		{"state", got.State, status.State},
		{"target url", got.TargetURL, status.TargetURL},
		{"description", got.Description, status.Description},
		{"created at", copiedAt(got.CreatedAt), copiedAt(status.CreatedAt)},
		{"status id", got.ID, status.ID},
		{"creator login", got.CreatorLogin, status.CreatorLogin},
		{"creator id", got.CreatorID, status.CreatorID},
	}
}

// copiedAt is moment as the field tables compare it: RFC 3339 with nanoseconds, in UTC.
func copiedAt(moment time.Time) string { return moment.UTC().Format(time.RFC3339Nano) }

func (rig *revisionsRig) requireRunning(t *testing.T) {
	t.Helper()
	select {
	case <-rig.process.Exited:
		t.Fatalf("Dispatch exited (%s):\n%s", rig.process.Cmd.ProcessState, rig.process.Output.String())
	default:
	}
}

// readerLines is each line of the process's log whose message is msg and whose durable is durable,
// as its attributes (logAttributes).
func (rig *revisionsRig) readerLines(msg, durable string) []map[string]string {
	var matched []map[string]string
	for _, line := range rig.process.logLines(`msg="` + msg + `"`) {
		if attributes := logAttributes(line); attributes["durable"] == durable {
			matched = append(matched, attributes)
		}
	}
	return matched
}

// awaitReaderLines waits until the process has logged at least n lines readerLines matches, failing
// at once where it has exited, and answers them.
func (rig *revisionsRig) awaitReaderLines(t *testing.T, msg, durable string, n int) []map[string]string {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("Dispatch to log %d lines %q naming the durable %s", n, msg, durable), func() (withOutput[[]map[string]string], bool) {
		rig.requireRunning(t)
		lines := rig.readerLines(msg, durable)
		return readWith(lines, rig.process.Output), len(lines) >= n
	}).read
}

// refusedConsumerChanges is each create, update or delete of a consumer on the revisions stream the
// NATS server refused a client, as its log records the refusal: a reader that tried to make its
// durable is refused there, since no grant of the rows holds such a call.
func (rig *revisionsRig) refusedConsumerChanges() []string {
	var refused []string
	for line := range strings.Lines(rig.nats.Log()) {
		if !strings.Contains(line, "Publish Violation") {
			continue
		}
		for _, call := range []string{"CONSUMER.CREATE.", "CONSUMER.DURABLE.CREATE.", "CONSUMER.DELETE."} {
			if strings.Contains(line, `"$JS.API.`+call+cievidence.RevisionsStream) {
				refused = append(refused, strings.TrimSpace(line))
			}
		}
	}
	return refused
}

// revisionRunName is the name of each revision's one check run.
const revisionRunName = "go-checks"

// revisionHead is the head of acme/widgets whose commit is n, written as 40 hex digits.
func revisionHead(n int) cievidence.Head {
	return cievidence.Head{Owner: "acme", Repo: "widgets", SHA: fmt.Sprintf("%040x", n)}
}

// rebindRevisions is revisions 1, 2 and 3 of head, each carrying the head's whole record: its check
// run go-checks queued, then in progress beside a pending status of deploy/preview, then completed
// with success beside that context's success, the record settled.
func rebindRevisions(head cievidence.Head) (first, second, third cievidence.Revision) {
	start := time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)
	run := func(seq uint64, status cievidence.RunStatus) cievidence.CheckRun {
		return cievidence.CheckRun{
			ID: 4101, AppID: 15368, AppSlug: "github-actions", Name: revisionRunName, Status: status,
			URL: "https://github.com/acme/widgets/runs/4101", CheckSuiteID: 9100, WorkflowEvent: "pull_request", Seq: seq,
		}
	}
	status := func(id int64, state cievidence.StatusState, createdAt time.Time) cievidence.Status {
		return cievidence.Status{
			ID: id, Context: "deploy/preview", State: state, CreatedAt: createdAt,
			TargetURL: fmt.Sprintf("https://preview.example/%d", id), Description: "Preview " + string(state),
			CreatorLogin: "deploy-bot", CreatorID: 49699333,
		}
	}
	revision := func(seq uint64, settled bool, runs []cievidence.CheckRun, statuses ...cievidence.Status) cievidence.Revision {
		return cievidence.Revision{
			Seq: seq, LowestSeq: seq, Settled: settled, Complete: true,
			Record: cievidence.Record{Head: head, CheckRuns: runs, Statuses: statuses},
		}
	}
	inProgress := run(2, cievidence.RunInProgress)
	inProgress.StartedAt = start.Add(time.Minute)
	completed := run(3, cievidence.RunCompleted)
	completed.Conclusion = cievidence.ConclusionSuccess
	completed.StartedAt, completed.CompletedAt = start.Add(time.Minute), start.Add(5*time.Minute)
	completed.Output = cievidence.Output{Title: "go-checks passed", Summary: "412 tests, 0 failures"}
	return revision(1, false, []cievidence.CheckRun{run(1, cievidence.RunQueued)}),
		revision(2, false, []cievidence.CheckRun{inProgress}, status(7301, cievidence.StatePending, start.Add(time.Minute))),
		revision(3, true, []cievidence.CheckRun{completed}, status(7302, cievidence.StateSuccess, start.Add(6*time.Minute)))
}

//go:build e2e

package main

// The real consumer replaces copied suites, rejects malformed wire revisions, preserves revision
// ordering and deletes suites with their retained head. A pre-suite reader accepts revisions with
// no suites and rejects suite-bearing revisions without changing its copy.

import (
	"bytes"
	"compress/flate"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const preSuiteDispatchCommit = "c302434c097c2ad58d442d9a214982466dee941c"

const suiteNotARevisionMetric = "envoy_dispatch_ci_not_a_revision_total"
const suiteNotARevisionLine = "dispatch: CI revisions: a message on the durable is no revision; it is acknowledged and writes nothing"

// TestTheCopyKeepsEachCheckSuiteOfARevision runs the eight ordered compatibility steps on real
// binaries, granted NATS servers and isolated Postgres databases. Only the running consumers
// write the copy, apart from aging head C so the real backfill's retention can delete it.
func TestTheCopyKeepsEachCheckSuiteOfARevision(t *testing.T) {
	rig := startRevisionsRig(t)
	rig.addDurable(t, cievidence.DispatchDurable, 0)
	makeCIStore(t, rig)
	releaseBackfillLease := holdLease(t, rig.database, ciHeadBackfillLease)
	headCommit := defectsCheckoutCommit(t)
	rig.binary = cmdtest.BuildStamped(t, "envoy-dispatch", headCommit)
	rig.startDispatch(t, cievidence.DispatchDurable, nil)
	if got := defectsServerCommit(t, rig.process); got != headCommit {
		t.Fatalf("head process reports build SHA %q, want %s", got, headCommit)
	}
	rig.awaitReaderLines(t, revisionsBoundLine, cievidence.DispatchDurable, 1)
	refusals := testwait.Until(t, "the CI head backfill to find its lease held before publishing", func() (withOutput[[]string], bool) {
		rig.requireRunning(t)
		lines := backfillLeaseRefusals(rig.process)
		return readWith(lines, rig.process.Output), len(lines) > 0
	}).read
	t.Logf("the CI head backfill found its lease held: %s", refusals[0])
	t.Logf("head checkout build SHA=%s; running head reports commit=%q", headCommit, headCommit)

	headA, headB, headC := revisionHead(740101), revisionHead(740102), revisionHead(740103)
	start := time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)
	revision := func(head cievidence.Head, seq uint64, suites ...cievidence.CheckSuite) cievidence.Revision {
		return cievidence.Revision{
			Seq: seq, LowestSeq: seq, Settled: true, Complete: true,
			Record: cievidence.Record{Head: head, CheckSuites: suites},
		}
	}

	// Step 1: suites arrive without any check or status to carry them.
	first := revision(headA, 1,
		cievidence.CheckSuite{ID: 1, WorkflowPath: ".github/workflows/ci.yaml", WorkflowRunID: 101,
			Attempts: []cievidence.WorkflowAttempt{{Number: 1, StartedAt: start}}},
		cievidence.CheckSuite{ID: 2, WorkflowPath: ".github/workflows/release.yaml", WorkflowRunID: 202,
			Attempts: []cievidence.WorkflowAttempt{{Number: 1, StartedAt: start.Add(time.Minute)}}},
	)
	sequence := rig.publish(t, first)
	rig.awaitHeadAt(t, headA, 1)
	rig.awaitDurableSettled(t, sequence)
	wantCopiedSuites(t, rig, headA, first.Record.CheckSuites, 1)
	var checks, statuses int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select (select count(*) from ci_head_checks where repo = $1 and head_sha = $2),
		       (select count(*) from ci_head_statuses where repo = $1 and head_sha = $2)`,
		headA.Owner+"/"+headA.Repo, headA.SHA).Scan(&checks, &statuses); err != nil {
		t.Fatalf("count head A's checks and statuses after its suite-only revision: %v", err)
	}
	if checks != 0 || statuses != 0 {
		t.Fatalf("suite-only head A has %d checks and %d statuses, want none", checks, statuses)
	}

	// Step 2: replacement removes suite 2, updates suite 1 and stores id-only suite 3 as [].
	updated := first.Record.CheckSuites[0]
	updated.Attempts = []cievidence.WorkflowAttempt{updated.Attempts[0], {Number: 2, StartedAt: start.Add(time.Hour)}}
	second := revision(headA, 2, updated, cievidence.CheckSuite{ID: 3})
	sequence = rig.publish(t, second)
	rig.awaitHeadAt(t, headA, 2)
	rig.awaitDurableSettled(t, sequence)
	wantCopiedSuites(t, rig, headA, second.Record.CheckSuites, 2)
	written := suiteCopySnapshot(t, rig)

	// Step 3: neither a redelivery nor an older revision rewrites even a row's xmin.
	for _, again := range []cievidence.Revision{second, first} {
		sequence = rig.publish(t, again)
		rig.awaitDurableSettled(t, sequence)
		if got := suiteCopySnapshot(t, rig); got != written {
			t.Fatalf("redelivered revision %d changed the copy:\ngot %v\nwant %v", again.Seq, got, written)
		}
		wantCopiedSuites(t, rig, headA, second.Record.CheckSuites, 2)
	}

	// Step 4: each malformed suite crosses the real wire in an otherwise canonical revision.
	attempts := func(numbers ...int) []cievidence.WorkflowAttempt {
		result := make([]cievidence.WorkflowAttempt, len(numbers))
		for i, number := range numbers {
			result[i] = cievidence.WorkflowAttempt{Number: number, StartedAt: start.Add(time.Duration(i) * time.Minute)}
		}
		return result
	}
	tooMany := make([]cievidence.WorkflowAttempt, 101)
	for i := range tooMany {
		tooMany[i] = cievidence.WorkflowAttempt{Number: i + 1, StartedAt: start.Add(time.Duration(i) * time.Minute)}
	}
	breaches := []struct {
		name, reason string
		suites       []cievidence.CheckSuite
	}{
		{"zero suite id", "a check suite has the id 0", []cievidence.CheckSuite{{ID: 0}}},
		{"1001-byte workflow path", "workflow path is 1001 bytes, above 1000", []cievidence.CheckSuite{{ID: 1, WorkflowPath: strings.Repeat("a", 1001)}}},
		{"U+0000 in workflow path", "workflow path holds U+0000", []cievidence.CheckSuite{{ID: 1, WorkflowPath: "a\x00b"}}},
		{"negative workflow run id", "workflow run id -1", []cievidence.CheckSuite{{ID: 1, WorkflowRunID: -1}}},
		{"unordered suite ids", "record's suites are not in ascending order", []cievidence.CheckSuite{{ID: 2}, {ID: 1}}},
		{"duplicate suite ids", "check suite 1 is in the record twice", []cievidence.CheckSuite{{ID: 1}, {ID: 1}}},
		{"101 attempts", "holds 101 attempts, above 100", []cievidence.CheckSuite{{ID: 1, Attempts: tooMany}}},
		{"unordered attempts", "attempts are not in ascending order", []cievidence.CheckSuite{{ID: 1, Attempts: attempts(2, 1)}}},
		{"duplicate attempts", "attempt 1 of check suite 1 is in it twice", []cievidence.CheckSuite{{ID: 1, Attempts: attempts(1, 1)}}},
		{"zero attempt number", "has an attempt numbered 0", []cievidence.CheckSuite{{ID: 1, Attempts: attempts(0)}}},
		{"zero attempt start", "attempt 1 of check suite 1 has no start time", []cievidence.CheckSuite{{ID: 1, Attempts: []cievidence.WorkflowAttempt{{Number: 1}}}}},
	}
	counted := suiteNotRevisions(t, rig.process)
	for i, breach := range breaches {
		invalid := revision(headA, uint64(i+3), breach.suites...)
		data := suiteWireRevision(t, invalid)
		ack, err := rig.admin.Publish(cievidence.HeadSubject(headA), data)
		if err != nil {
			t.Fatalf("publish %s at revision %d: %v", breach.name, invalid.Seq, err)
		}
		requireSuiteRejection(t, rig, headA, ack.Sequence, counted+uint64(i+1), breach.reason)
		if got := suiteCopySnapshot(t, rig); got != written {
			t.Fatalf("%s at revision %d changed ci_heads or ci_head_suites:\ngot %v\nwant %v", breach.name, invalid.Seq, got, written)
		}
		t.Logf("step 4: %s, revision %d at stream sequence %d acknowledged, copy unchanged", breach.name, invalid.Seq, ack.Sequence)
	}
	if got := suiteNotRevisions(t, rig.process) - counted; got != uint64(len(breaches)) {
		t.Fatalf("step 4 counted %d messages that are not revisions, want %d", got, len(breaches))
	}

	// Step 5: the new reader still accepts the old no-suites shape and copies its check run.
	oldStyle, _, _ := rebindRevisions(headB)
	sequence = rig.publish(t, oldStyle)
	copiedB := rig.awaitHeadAt(t, headB, 1)
	rig.awaitDurableSettled(t, sequence)
	wantSuiteCompatibilityCheck(t, copiedB, oldStyle.Record.CheckRuns[0], 1)
	wantCopiedSuites(t, rig, headB, nil, 1)

	// Step 6: sequence 100 is strictly above the rejected revisions (3 through len(breaches)+2).
	empty := revision(headA, 100)
	sequence = rig.publish(t, empty)
	rig.awaitHeadAt(t, headA, 100)
	rig.awaitDurableSettled(t, sequence)
	wantCopiedSuites(t, rig, headA, nil, 100)
	if passes := rig.process.logLines(ciHeadBackfillPassLine); len(passes) != 0 {
		t.Fatalf("backfill ran while the test held its lease through steps 1–6: %v", passes)
	}

	// Step 7: release the lease only after normal shutdown, then let the restarted backfill prune C.
	unreferenced := revision(headC, 1, first.Record.CheckSuites[0])
	sequence = rig.publish(t, unreferenced)
	rig.awaitHeadAt(t, headC, 1)
	rig.awaitDurableSettled(t, sequence)
	wantCopiedSuites(t, rig, headC, unreferenced.Record.CheckSuites, 1)
	tag, err := rig.database.Pool.Exec(t.Context(), `
		update ci_heads set revision_at = now() - interval '8 days' where repo = $1 and head_sha = $2`,
		headC.Owner+"/"+headC.Repo, headC.SHA)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age head C's revision: changed %d rows, want 1: %v", tag.RowsAffected(), err)
	}
	rig.process.stopCleanly(t)
	releaseBackfillLease()
	testwait.Until(t, "the backfill lease to be released before restart", func() (bool, bool) {
		held, err := duty.LeaseHeld(t.Context(), rig.database.Pool, ciHeadBackfillLease)
		if err != nil {
			t.Fatalf("read the backfill lease after shutdown and release: %v", err)
		}
		return held, !held
	})
	rig.startDispatch(t, cievidence.DispatchDurable, nil)
	if got := defectsServerCommit(t, rig.process); got != headCommit {
		t.Fatalf("restarted head process reports build SHA %q, want %s", got, headCommit)
	}
	rig.awaitReaderLines(t, revisionsBoundLine, cievidence.DispatchDurable, 1)
	rig.process.awaitLog(t, ciHeadBackfillPassLine)
	var heads, suites int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select (select count(*) from ci_heads where repo = $1 and head_sha = $2),
		       (select count(*) from ci_head_suites where repo = $1 and head_sha = $2)`,
		headC.Owner+"/"+headC.Repo, headC.SHA).Scan(&heads, &suites); err != nil {
		t.Fatalf("read head C and its suites after the restarted backfill's pass: %v", err)
	}
	if heads != 0 || suites != 0 {
		t.Fatalf("retention left head C in %d ci_heads rows and %d ci_head_suites rows, want 0 and 0", heads, suites)
	}
	t.Logf("step 7: normal shutdown, lease released, restarted backfill deleted head C and its suites: heads=%d suites=%d", heads, suites)
	rig.process.stopCleanly(t)

	// Step 8: the frozen pre-member binary gets its own stream, durable and initially empty DB.
	// A prebuilt DISPATCH_PRE_SUITE_BINARY must be stamped with preSuiteDispatchCommit.
	binary := strings.TrimSpace(os.Getenv("DISPATCH_PRE_SUITE_BINARY"))
	if binary == "" {
		binary = baseBuildOf(t, preSuiteDispatchCommit, "DISPATCH_PRE_SUITE_BINARY")
	}
	// The process starts in its own home, so a prebuilt relative path must be resolved here.
	binary, err = filepath.Abs(binary)
	if err != nil {
		t.Fatalf("resolve the pre-suite binary path: %v", err)
	}
	older := startPreSuiteRevisionsRig(t, binary)
	if got := defectsServerCommit(t, older.process); got != preSuiteDispatchCommit {
		t.Fatalf("pre-suite process reports build SHA %q, want %s", got, preSuiteDispatchCommit)
	}
	t.Logf("pre-suite build SHA=%s, binary=%s", preSuiteDispatchCommit, binary)
	for _, rev := range []cievidence.Revision{oldStyle, empty} {
		sequence = older.publish(t, rev) // The head's EncodeRevision, not the old binary's encoder.
		copied := older.awaitHeadAt(t, rev.Head(), int64(rev.Seq))
		older.awaitDurableSettled(t, sequence)
		if rev.Head() == headB {
			wantSuiteCompatibilityCheck(t, copied, oldStyle.Record.CheckRuns[0], 1)
		}
		t.Logf("step 8: pre-suite consumer applied %s at revision %d: %+v", rev.Head(), rev.Seq, copied)
	}
	before := suiteHeadRows(t, older)
	counted = suiteNotRevisions(t, older.process)
	withSuite := revision(headA, 101, first.Record.CheckSuites[0])
	sequence = older.publish(t, withSuite)
	requireSuiteRejection(t, older, headA, sequence, counted+1, "check_suites")
	older.awaitHeadAt(t, headA, 100)
	if got := suiteHeadRows(t, older); got != before {
		t.Fatalf("pre-suite consumer changed ci_heads on the suite-bearing revision:\ngot %s\nwant %s", got, before)
	}
	wantSuiteCompatibilityCheck(t, older.copied(t, headB), oldStyle.Record.CheckRuns[0], 1)
	t.Logf("step 8: pre-suite consumer acknowledged suite-bearing revision 101 without applying it; ci_heads=%s", before)
}

// copiedSuiteRow retains the SQL representation of attempts as well as their decoded values.
// Reading both distinguishes JSON null, an array and the exact empty array [].
type copiedSuiteRow struct {
	cievidence.CheckSuite
	revision     int64
	attemptsType string
	attemptsJSON string
}

func wantCopiedSuites(t *testing.T, rig *revisionsRig, head cievidence.Head, want []cievidence.CheckSuite, revision int64) {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `
		select check_suite_id, workflow_path, workflow_run_id, revision,
		       jsonb_typeof(attempts), attempts::text
		from ci_head_suites where repo = $1 and head_sha = $2 order by check_suite_id`, head.Owner+"/"+head.Repo, head.SHA)
	if err != nil {
		t.Fatalf("read the copied suites of %s: %v", head, err)
	}
	defer rows.Close()
	var got []copiedSuiteRow
	for rows.Next() {
		var suite copiedSuiteRow
		if err := rows.Scan(&suite.ID, &suite.WorkflowPath, &suite.WorkflowRunID, &suite.revision,
			&suite.attemptsType, &suite.attemptsJSON); err != nil {
			t.Fatalf("read a copied suite of %s: %v", head, err)
		}
		if suite.attemptsType != "array" {
			t.Fatalf("suite %d of %s has attempts JSON type=%q, value=%q; want an array",
				suite.ID, head, suite.attemptsType, suite.attemptsJSON)
		}
		if err := json.Unmarshal([]byte(suite.attemptsJSON), &suite.Attempts); err != nil {
			t.Fatalf("decode suite %d's copied attempts: %v", suite.ID, err)
		}
		if len(suite.Attempts) == 0 && suite.attemptsJSON != "[]" {
			t.Fatalf("suite %d's empty attempts are %q, want []", suite.ID, suite.attemptsJSON)
		}
		got = append(got, suite)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the copied suites of %s: %v", head, err)
	}
	if len(got) != len(want) {
		t.Fatalf("%s has suites %+v, want exactly %+v at revision %d", head, got, want, revision)
	}
	for i, suite := range got {
		if suite.ID != want[i].ID || suite.WorkflowPath != want[i].WorkflowPath || suite.WorkflowRunID != want[i].WorkflowRunID ||
			!slices.Equal(suite.Attempts, want[i].Attempts) || suite.revision != revision {
			t.Fatalf("suite %d of %s = %+v, want %+v at revision %d", i, head, suite, want[i], revision)
		}
	}
	t.Logf("ci_head_suites for %s at revision %d: %+v", head, revision, got)
}

// suiteHeadRows includes every column and xmin, in stable key order, so a no-op cannot hide a
// rewritten row. It also works on the pre-suite schema, where ci_head_suites does not exist.
func suiteHeadRows(t *testing.T, rig *revisionsRig) string {
	t.Helper()
	var heads string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select coalesce(jsonb_agg(jsonb_build_object('row', to_jsonb(h), 'xmin', h.xmin::text)
			order by repo, head_sha), '[]'::jsonb)::text from ci_heads h`).Scan(&heads); err != nil {
		t.Fatalf("snapshot ci_heads: %v", err)
	}
	return heads
}

func suiteCopySnapshot(t *testing.T, rig *revisionsRig) [2]string {
	t.Helper()
	var suites string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select coalesce(jsonb_agg(jsonb_build_object('row', to_jsonb(s), 'xmin', s.xmin::text)
			order by repo, head_sha, check_suite_id), '[]'::jsonb)::text from ci_head_suites s`).Scan(&suites); err != nil {
		t.Fatalf("snapshot ci_head_suites: %v", err)
	}
	return [2]string{suiteHeadRows(t, rig), suites}
}

func wantSuiteCompatibilityCheck(t *testing.T, copied delivery.CopiedHead, run cievidence.CheckRun, revision int64) {
	t.Helper()
	if len(copied.Checks) != 1 {
		t.Fatalf("copied head holds checks %+v, want exactly run %d", copied.Checks, run.ID)
	}
	check := copied.Checks[0]
	for _, field := range copiedRunFields(check, run) {
		if !reflect.DeepEqual(field.got, field.want) {
			t.Errorf("copied check %d's %s = %v, want %v", run.ID, field.name, field.got, field.want)
		}
	}
	if check.Revision != revision {
		t.Errorf("copied check %d's revision = %d, want %d", run.ID, check.Revision, revision)
	}
	t.Logf("ci_head_checks holds %+v", check)
}

// suiteWireRevision writes the same canonical JSON envelope and deflate level as EncodeRevision,
// but deliberately bypasses its validation. Every invalid suite must reach the running reader.
func suiteWireRevision(t *testing.T, revision cievidence.Revision) []byte {
	t.Helper()
	text, err := json.Marshal(struct {
		Kind string `json:"kind"`
		cievidence.Revision
	}{Kind: "ci-revision", Revision: revision})
	if err != nil {
		t.Fatalf("marshal a malformed suite revision: %v", err)
	}
	var compressed bytes.Buffer
	writer, err := flate.NewWriter(&compressed, 6)
	if err != nil {
		t.Fatalf("make the revision's deflater: %v", err)
	}
	if _, err := writer.Write(text); err != nil {
		t.Fatalf("deflate a malformed suite revision: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("finish a malformed suite revision's deflate stream: %v", err)
	}
	return compressed.Bytes()
}

// awaitDurableSettled includes the publication's stream sequence in its barrier: an empty durable
// observed before delivery of that publication is not an acknowledgement of it.
func (rig *revisionsRig) awaitDurableSettled(t *testing.T, through uint64) {
	t.Helper()
	rig.awaitDurable(t, cievidence.DispatchDurable, fmt.Sprintf("to acknowledge through stream sequence %d and settle", through), func(info *natsgo.ConsumerInfo) bool {
		return settled(info) && info.Delivered.Stream >= through && info.AckFloor.Stream >= through
	})
	t.Logf("durable %s acknowledged publication %d: %s", cievidence.DispatchDurable, through, describeDurable(rig.durable(t, cievidence.DispatchDurable)))
}

func suiteNotRevisions(t *testing.T, process *dispatchProcess) uint64 {
	t.Helper()
	body := process.call(t, http.MethodGet, "/metrics", "", http.StatusOK)
	declared := false
	for line := range strings.Lines(string(body)) {
		line = strings.TrimSpace(line)
		if line == "# TYPE "+suiteNotARevisionMetric+" counter" {
			declared = true
			continue
		}
		if value, found := strings.CutPrefix(line, suiteNotARevisionMetric+" "); found {
			count, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
			if err != nil {
				t.Fatalf("read %s from /metrics: %v", suiteNotARevisionMetric, err)
			}
			return count
		}
	}
	if declared {
		return 0
	}
	t.Fatalf("/metrics does not declare %s: %s", suiteNotARevisionMetric, body)
	return 0
}

func requireSuiteRejection(t *testing.T, rig *revisionsRig, head cievidence.Head, sequence, wantCount uint64, reason string) {
	t.Helper()
	rig.awaitDurableSettled(t, sequence)
	parts := []string{`msg="` + suiteNotARevisionLine + `"`, fmt.Sprintf("stream_seq=%d ", sequence)}
	rig.process.awaitLog(t, parts...)
	matched := false
	for _, line := range rig.process.logLines(parts...) {
		fields := logAttributes(line)
		if fields["level"] == "ERROR" && fields["subject"] == cievidence.HeadSubject(head) && strings.Contains(fields["error"], reason) {
			matched = true
			t.Logf("rejected stream sequence %d: %s", sequence, line)
		}
	}
	if !matched {
		t.Fatalf("stream sequence %d has no not-a-revision ERROR for %s naming %q: %v", sequence, head, reason, rig.process.logLines(parts...))
	}
	if got := suiteNotRevisions(t, rig.process); got != wantCount {
		t.Fatalf("%s after stream sequence %d = %d, want %d", suiteNotARevisionMetric, sequence, got, wantCount)
	}
}

// startPreSuiteRevisionsRig starts with defectsDatabase's empty database, not a clone of the
// migrated template. store.Open only connects, and the old binary runs its own migrations.
// NATS, the stream, the durable, credentials and process home are separate too.
func startPreSuiteRevisionsRig(t *testing.T, binary string) *revisionsRig {
	t.Helper()
	databaseURL := defectsDatabase(t)
	database, err := store.Open(t.Context(), databaseURL)
	if err != nil {
		t.Fatalf("connect to the pre-suite binary's empty database: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	var tables int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from information_schema.tables where table_schema = 'public'`).Scan(&tables); err != nil {
		t.Fatalf("inspect the pre-suite binary's empty database: %v", err)
	}
	if tables != 0 {
		t.Fatalf("pre-suite database starts with %d public tables, want 0 before its own migrations", tables)
	}
	t.Logf("pre-suite database %s starts empty (%d public tables); only build %s migrates it", database.Pool.Config().ConnConfig.Database, tables, preSuiteDispatchCommit)

	dispatchSeed, dispatchPublic := testnats.User(t)
	// Build preSuiteDispatchCommit predates the server that owns no stream of the bus, and
	// provisions ENVOY_NOTIFICATIONS itself at its start, so its user holds that stream's create and
	// update beside today's grant; the stream is provisioned by the admin before it starts all the
	// same, as the head's rig does.
	grant := dispatchGrant()
	grant.Publish.Allow = append(grant.Publish.Allow, "$JS.API.STREAM.CREATE."+bus.Stream, "$JS.API.STREAM.UPDATE."+bus.Stream)
	natsServer := testnats.StartGranted(t, testnats.GrantedUser{Public: dispatchPublic, Grant: grant})
	bustest.ProvisionStream(t, []string{natsServer.AdminURL}, testnatsstream.Settings{})
	conn := testnats.Connect(t, natsServer.AdminURL)
	t.Cleanup(conn.Close)
	admin, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the pre-suite NATS admin's JetStream: %v", err)
	}
	stream, _ := testnats.CIRevisions(t)
	if _, err := admin.AddStream(&stream); err != nil {
		t.Fatalf("make the pre-suite revisions stream: %v", err)
	}
	rig := &revisionsRig{nats: natsServer, admin: admin, database: database, dispatchSeed: dispatchSeed}
	rig.addDurable(t, cievidence.DispatchDurable, 0)
	makeCIStore(t, rig)
	holdLease(t, database, ciHeadBackfillLease)
	rig.process = startDispatchProcessWith(t, databaseURL, dispatchOptions{
		Binary: binary, NATSURL: natsServer.URL(), SkipProvision: true,
		Env: map[string]string{"NATS_NKEY_SEED_FILE": writeFile(t, "pre-suite-dispatch-seed", dispatchSeed+"\n")},
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("pre-suite Dispatch's output:\n%s", rig.process.Output.String())
		}
	})
	rig.process.waitHealthy(t)
	rig.awaitReaderLines(t, revisionsBoundLine, cievidence.DispatchDurable, 1)
	var noSuiteTable bool
	if err := database.Pool.QueryRow(t.Context(), `select to_regclass('public.ci_head_suites') is null`).Scan(&noSuiteTable); err != nil || !noSuiteTable {
		t.Fatalf("the pre-suite binary's own migrations left ci_head_suites absent=%t, want true: %v", noSuiteTable, err)
	}
	return rig
}

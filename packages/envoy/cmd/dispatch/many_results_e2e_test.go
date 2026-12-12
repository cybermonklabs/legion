//go:build e2e

package main

// The results read of an issue with many results, on the real envoy-dispatch process and the
// real dispatch command. The test restores one issue's record, captured from production read-only
// by scripts/many-results-capture.sh, into a database of its own, starts the server on it with a
// local NATS server and a GitHub stand-in that answers each pull request head the capture holds at
// the read latency the capture measured, and times `dispatch results --issue <key>` and the same
// read at the commit of the newest result (`--at`) against the command's own deadline.
//
// The capture is production data: it is never committed and never staged in a shared build input.
// The test reads it from the file manyResultsFixture names, and skips without it, as
// TestNearCopyRefusalReplay reads the corpus scripts/near-copy-replay.sh writes.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// manyResultsFixture names the capture's file.
	manyResultsFixture = "DISPATCH_MANY_RESULTS_FIXTURE"
	// manyResultsBinary names a prebuilt envoy-dispatch the test serves in place of this
	// checkout's build, for the negative control's older build; unset, the test builds this
	// checkout's.
	manyResultsBinary = "DISPATCH_MANY_RESULTS_BINARY"
)

// manyResultsFixtureVersion is the version of the capture's shape this test reads (fixture_version).
const manyResultsFixtureVersion = 1

// The size of the largest issue whose results read ran out the command's deadline in production,
// below which a capture proves nothing of a read that large: its checks, its recorded results and
// the distinct commits those results name.
const (
	manyResultsChecksFloor  = 7
	manyResultsResultsFloor = 2271
	manyResultsCommitsFloor = 1109
)

// manyResultsDeadline is the dispatch command's own deadline (DISPATCH_TOOL_DEADLINE_MS in
// packages/envoy-client/src/dispatch-http.ts), within which each read must answer.
const manyResultsDeadline = 60 * time.Second

// manyResultsCommandBound is how long the test lets a read's command run before it kills it: past
// the command's own deadline, so a read that misses it ends in the command's own words.
const manyResultsCommandBound = 90 * time.Second

// manyResultsOutputLines is how many of the server's last lines a failed run prints: its whole
// output holds a line for each GitHub request a slow read makes, thousands of them.
const manyResultsOutputLines = 200

// TestAResultsReadOfAnIssueWithManyResultsAnswersWithinTheDeadline reads the capture
// DISPATCH_MANY_RESULTS_FIXTURE names, and fails on one below the floors (manyResultsChecksFloor
// checks, manyResultsResultsFloor recorded results at manyResultsCommitsFloor distinct commits),
// naming each floor it missed. The server, this checkout's
// build or the one DISPATCH_MANY_RESULTS_BINARY names, migrates an empty database of its own and
// stops; the test restores the capture into it
// (restore) and, for this checkout's build, seeds the copy of intake's record with each head
// (seedCopyOfEachHead), logs the file and the counts it seeded, and starts the server again, since
// it reads the rename pairs once, at its start. `dispatch results --issue <key>`, and the same
// read at the commit of the newest result, each exit 0 within the command's deadline. Each read
// logs its time and the bytes it printed, the server's line of it and what the GitHub stand-in
// served while it ran. The delivery reconcile's interval is a day and its first pass falls at a
// random moment within that day, so a pass beside the reads is unlikely.
//
// Not parallel: it times two reads against a deadline, which another test's load would stretch.
func TestAResultsReadOfAnIssueWithManyResultsAnswersWithinTheDeadline(t *testing.T) {
	file := os.Getenv(manyResultsFixture)
	if file == "" {
		t.Skipf("%s is unset: it names the capture of an issue's recorded results that scripts/many-results-capture.sh writes, the one input this test reads", manyResultsFixture)
	}
	capture := readManyResultsCapture(t, file)
	binary := os.Getenv(manyResultsBinary)
	if binary != "" {
		if info, err := os.Stat(binary); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			t.Fatalf("%s=%s names no executable envoy-dispatch (%v)", manyResultsBinary, binary, err)
		}
		t.Logf("serving %s (%s) in place of this checkout's build", binary, manyResultsBinary)
	}
	ctx := t.Context()
	databaseURL := storetest.Empty(t)
	_, natsURL := testnats.Start(t)
	_, pemText := githubapptest.Key(t)
	stand := newManyResultsGitHub(capture)
	github, requests := startRecordedGitHub(t, stand.answer)
	t.Logf("the GitHub stand-in answers a repository's read after %s and every other read after %s (%s)",
		stand.repositoryLatency, stand.readLatency, capture.latencySource)
	options := dispatchOptions{Binary: binary, NATSURL: natsURL, Env: map[string]string{
		"DISPATCH_APP_CLIENT_ID":                    "Iv1.manyresults",
		"DISPATCH_APP_PEM_B64":                      pemText,
		"DISPATCH_GITHUB_API_BASE":                  github,
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": (24 * time.Hour).String(),
	}}

	migrating := startDispatchProcessWith(t, databaseURL, options)
	migrating.waitHealthy(t)
	migrating.Terminate(t)
	migrating.WaitExit(t, "SIGTERM")

	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the test's database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	seeded := capture.restore(t, ctx, conn)
	t.Logf("loaded %s: %s", file, seeded)
	if binary == "" {
		t.Logf("the copy of intake's record holds %d heads", seedCopyOfEachHead(t, ctx, conn, capture.heads))
	}

	process := startDispatchProcessWith(t, databaseURL, options)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's last %d lines:\n%s", manyResultsOutputLines, lastLines(process.Output.String(), manyResultsOutputLines))
		}
	})
	process.waitHealthy(t)
	t.Logf("the GitHub stand-in took %d requests while the server migrated and started", len(requests.within(time.Time{}, time.Time{})))

	t.Run("with no commit", func(t *testing.T) {
		requireReadWithinDeadline(t, process, stand, capture.issue)
	})
	t.Run("at the commit of the newest result", func(t *testing.T) {
		requireReadWithinDeadline(t, process, stand, capture.issue, "--at", capture.newestResultCommit())
	})
}

// requireReadWithinDeadline runs `dispatch results --issue <issue>` with narrowing after it against
// process and requires it to exit 0 within manyResultsDeadline. It logs the read's time and the
// bytes it printed with what the GitHub stand-in served while it ran, then waits for the server's
// line of the read (its time, bytes and database time) and logs it with what the stand-in had
// served by then: a read that missed the deadline is measured to the moment the server gave it up.
func requireReadWithinDeadline(t *testing.T, process *dispatchProcess, stand *manyResultsGitHub, issue string, narrowing ...string) {
	t.Helper()
	args := append([]string{"results", "--issue", issue}, narrowing...)
	command := "dispatch " + strings.Join(args, " ")
	requestLine := []string{`msg="dispatch: request"`, "path=/api/v1/issues/" + issue + "/results "}
	answered := len(process.logLines(requestLine...))
	before := stand.served()
	read := runDispatchCLI(t, process, manyResultsCommandBound, args...)
	t.Logf("%s: exit %d in %s, %d bytes; the GitHub stand-in served %s while it ran",
		command, read.code, read.took.Round(time.Millisecond), len(read.stdout), stand.served().since(before))
	lines := testwait.Until(t, "the server's line of "+command, func() ([]string, bool) {
		lines := process.logLines(requestLine...)
		return lines, len(lines) > answered
	})
	t.Logf("the server's line of it: %s; the GitHub stand-in had served %s by then", lines[answered], stand.served().since(before))
	if read.code != 0 || read.took >= manyResultsDeadline {
		t.Errorf("%s exited %d after %s, want 0 within the command's deadline of %s; it ended:\n%s\n%s",
			command, read.code, read.took.Round(time.Millisecond), manyResultsDeadline, lastLines(read.stdout, 5), lastLines(read.stderr, 20))
	}
}

// manyResultsCapture is the capture's file: each member as the capture wrote it, which the restore
// hands to Postgres as it is, and the members the test reads itself, decoded.
type manyResultsCapture struct {
	members       map[string]json.RawMessage
	issue         string
	verification  manyResultsVerification
	artifact      manyResultsArtifact
	checks        int
	results       []manyResultsResult
	heads         []manyResultsHead
	latency       map[string]time.Duration
	latencySource string
}

// manyResultsVerification is the newest version of the issue's Verification document.
type manyResultsVerification struct {
	Version  int    `json:"version"`
	Markdown string `json:"markdown"`
}

// manyResultsArtifact is what the test reads of the Verification document's artifacts row: its
// id, and the ref_key its trigger computed in production, which the restore compares.
type manyResultsArtifact struct {
	ID     string  `json:"id"`
	RefKey *string `json:"ref_key"`
}

// manyResultsResult is what the test reads of a recorded result.
type manyResultsResult struct {
	CommitSHA string    `json:"commit_sha"`
	CreatedAt time.Time `json:"created_at"`
}

// manyResultsHead is what the GitHub stand-in and the copy's seed read of a pull request head.
type manyResultsHead struct {
	Repo           string     `json:"repo"`
	Number         int        `json:"number"`
	HeadSHA        string     `json:"head_sha"`
	HeadRef        string     `json:"head_ref"`
	BaseRef        string     `json:"base_ref"`
	State          string     `json:"state"`
	Title          string     `json:"title"`
	URL            string     `json:"url"`
	EventAt        *time.Time `json:"event_at"`
	MergedAt       *time.Time `json:"merged_at"`
	MergeCommitSHA *string    `json:"merge_commit_sha"`
}

// readManyResultsCapture reads file, a capture of version manyResultsFixtureVersion, and fails on
// one below the floors (manyResultsChecksFloor and the two beside it), naming each floor it missed.
func readManyResultsCapture(t *testing.T, file string) *manyResultsCapture {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read the capture %s names: %v", manyResultsFixture, err)
	}
	capture := &manyResultsCapture{}
	if err := json.Unmarshal(data, &capture.members); err != nil {
		t.Fatalf("decode %s: %v", file, err)
	}
	member := func(name string, into any) {
		t.Helper()
		raw, held := capture.members[name]
		if !held {
			t.Fatalf("%s holds no member %s, which a capture of version %d holds", file, name, manyResultsFixtureVersion)
		}
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatalf("decode the member %s of %s: %v", name, file, err)
		}
	}
	var version int
	member("fixture_version", &version)
	if version != manyResultsFixtureVersion {
		t.Fatalf("%s is a capture of version %d; this test reads version %d", file, version, manyResultsFixtureVersion)
	}
	var checks []json.RawMessage
	var latency struct {
		Source  string `json:"source"`
		Samples []struct {
			Endpoint     string `json:"endpoint"`
			HTTPStatus   int    `json:"http_status"`
			TotalSeconds string `json:"total_seconds"`
		} `json:"samples"`
	}
	member("issue", &capture.issue)
	member("verification", &capture.verification)
	member("artifact", &capture.artifact)
	member("checks", &checks)
	member("check_results", &capture.results)
	member("heads", &capture.heads)
	member("github_latency", &latency)
	capture.checks = len(checks)

	commits := map[string]bool{}
	for _, result := range capture.results {
		commits[result.CommitSHA] = true
	}
	var missed []string
	for _, floor := range []struct {
		what        string
		held, floor int
	}{
		{"checks", capture.checks, manyResultsChecksFloor},
		{"recorded results", len(capture.results), manyResultsResultsFloor},
		{"distinct commits among its results", len(commits), manyResultsCommitsFloor},
	} {
		if floor.held < floor.floor {
			missed = append(missed, fmt.Sprintf("%d %s, below the floor of %d", floor.held, floor.what, floor.floor))
		}
	}
	if len(missed) > 0 {
		t.Fatalf("%s holds %s: a smaller capture proves nothing of a read of an issue with %d checks and %d recorded results at %d commits; capture an issue at least that large with scripts/many-results-capture.sh",
			file, strings.Join(missed, "; "), manyResultsChecksFloor, manyResultsResultsFloor, manyResultsCommitsFloor)
	}

	seconds := map[string][]float64{}
	for _, sample := range latency.Samples {
		if sample.HTTPStatus != http.StatusOK {
			continue
		}
		total, err := strconv.ParseFloat(sample.TotalSeconds, 64)
		if err != nil {
			t.Fatalf("the %s sample of %s's GitHub latency reads %q: %v", sample.Endpoint, file, sample.TotalSeconds, err)
		}
		seconds[sample.Endpoint] = append(seconds[sample.Endpoint], total)
	}
	capture.latency = map[string]time.Duration{}
	for _, endpoint := range []string{"repository", "commit_pulls"} {
		samples := seconds[endpoint]
		if len(samples) == 0 {
			t.Fatalf("%s holds no answered GitHub latency sample of %s, which the GitHub stand-in answers at", file, endpoint)
		}
		slices.Sort(samples)
		capture.latency[endpoint] = time.Duration(samples[len(samples)/2] * float64(time.Second))
	}
	capture.latencySource = latency.Source
	return capture
}

// newestResultCommit is the commit of the newest recorded result, the later of two of one time.
func (c *manyResultsCapture) newestResultCommit() string {
	newest := c.results[0]
	for _, result := range c.results[1:] {
		if !result.CreatedAt.Before(newest.CreatedAt) {
			newest = result
		}
	}
	return newest.CommitSHA
}

// restoredRelation is one table the restore writes from the capture: member, the capture's member
// holding its rows, a JSON array, or one row where single is set; required, every column the
// capture reads of the table, which each row must hold; and computed, the columns a trigger of the
// table writes, which the restore never writes.
type restoredRelation struct {
	table, member string
	single        bool
	required      []string
	computed      []string
}

// The tables the restore writes, in the order their foreign keys need. The Verification document's
// live state and version are written between the two lists (restoreVerification), after its
// artifacts row and before its blocks.
var (
	manyResultsBeforeDocument = []restoredRelation{
		{table: "projects", member: "projects", required: []string{"key", "name", "next_number", "created_at", "last_seq",
			"default_assignee", "default_repo", "owner", "visibility", "gated_steps", "proven_sessions", "slack_channels",
			"slack_channels_changed_at"}},
		{table: "repo_projects", member: "renames", required: []string{"repo", "project", "created_by", "created_at", "is_default", "renamed_to"}},
		{table: "issues", member: "issues", required: []string{"key", "project_key", "number", "title", "status", "labels", "parent_key",
			"route", "created_by", "created_at", "updated_at", "closed_at", "last_seq", "rank", "priority", "assignee", "claimed_by",
			"claimed_at", "repo", "tasks_done", "tasks_total", "tasks_version", "last_event_at", "last_event_at_seq", "due_date"},
			computed: []string{"search", "title_lexemes"}},
		{table: "issue_links", member: "links", required: []string{"issue_key", "target_key", "kind", "created_at"}},
		{table: "artifacts", member: "artifact", single: true, required: []string{"id", "issue_key", "project_key", "session_id",
			"slug", "name", "kind", "is_primary", "role", "created_by", "created_at", "last_seq"}, computed: []string{"ref_key"}},
	}
	manyResultsAfterDocument = []restoredRelation{
		{table: "graph_nodes", member: "graph_nodes", required: []string{"kind", "id", "supertag", "visibility", "state",
			"attributes", "made_at", "made_by", "source_event"}},
		{table: "document_blocks", member: "blocks", required: []string{"artifact_id", "block_id", "node_id", "type", "text_sha256",
			"excerpt", "changed_version", "changed_at", "created_at", "node_kind", "node_address", "parent_block_id"}},
		{table: "pull_request_heads", member: "heads", required: []string{"repo", "number", "head_sha", "head_ref", "base_ref",
			"state", "issue_key", "attribution_source", "attribution_rule", "title", "url", "event_at", "checked_at",
			"merge_commit_sha", "merged_at", "ci_read_sha", "github_read_at", "github_read_order", "attribution_refused_at",
			"attribution_absent_at"}},
		{table: "check_results", member: "check_results", required: []string{"id", "issue_key", "check_issue_key",
			"check_artifact_id", "check_block_id", "check_version", "check_sha256", "role", "surface", "run", "observed",
			"commit_sha", "commit_repo", "negative_control", "failed", "skipped", "excluded", "verdict", "screenshots", "session",
			"actor", "created_at", "event_seq", "check_subject", "check_program"}},
		{table: "check_result_retractions", member: "retractions", required: []string{"result_id", "reason", "session", "actor",
			"created_at", "event_seq"}},
		{table: "branch_commits", member: "branch_commits", required: []string{"repo", "branch", "sha", "on_branch", "checked_at"}},
		{table: "commit_holds", member: "commit_holds", required: []string{"repo", "commit_sha", "merge_sha", "holds", "checked_at"}},
	}
)

// manyResultsCounts is what the restore wrote, by the names the capture script prints its counts
// under, so the line that logs it reads beside the script's.
type manyResultsCounts struct {
	checks, results, commits, retractions, heads, issues, projects, blocks, graphNodes int64
}

func (c manyResultsCounts) String() string {
	return fmt.Sprintf("checks: %d, results: %d, distinct commits: %d, retractions: %d, heads: %d, issues: %d, projects: %d, blocks: %d, graph nodes: %d",
		c.checks, c.results, c.commits, c.retractions, c.heads, c.issues, c.projects, c.blocks, c.graphNodes)
}

// restore writes the capture into the database conn holds, which its server migrated and left,
// row by row as production stored it, with each row's ids, versions, digests, times and actors
// unchanged, and answers what it wrote. The Verification document's artifacts row's ref_key, which
// its trigger computes, must come out as the capture's.
func (c *manyResultsCapture) restore(t *testing.T, ctx context.Context, conn *pgx.Conn) manyResultsCounts {
	t.Helper()
	written := map[string]int64{}
	for _, relation := range manyResultsBeforeDocument {
		written[relation.member] = restoreRelation(t, ctx, conn, relation, c.members[relation.member])
	}
	var refKey *string
	if err := conn.QueryRow(ctx, `select ref_key from artifacts where id = $1`, c.artifact.ID).Scan(&refKey); err != nil {
		t.Fatalf("read the restored Verification document's ref_key: %v", err)
	}
	if deref(refKey) != deref(c.artifact.RefKey) {
		t.Fatalf("the restored Verification document's trigger computed the ref_key %s, and the capture's is %s", deref(refKey), deref(c.artifact.RefKey))
	}
	restoreVerification(t, ctx, conn, c.artifact.ID, c.verification)
	for _, relation := range manyResultsAfterDocument {
		written[relation.member] = restoreRelation(t, ctx, conn, relation, c.members[relation.member])
	}
	counts := manyResultsCounts{
		results: written["check_results"], retractions: written["retractions"], heads: written["heads"],
		issues: written["issues"], projects: written["projects"], blocks: written["blocks"], graphNodes: written["graph_nodes"],
	}
	if err := conn.QueryRow(ctx, `
		select (select count(*) from document_blocks where artifact_id = $1 and type = 'check'),
			(select count(distinct commit_sha) from check_results where check_artifact_id = $1)`,
		c.artifact.ID).Scan(&counts.checks, &counts.commits); err != nil {
		t.Fatalf("count the restored checks and their results' commits: %v", err)
	}
	return counts
}

// deref is the text a nullable column holds, or null.
func deref(text *string) string {
	if text == nil {
		return "null"
	}
	return strconv.Quote(*text)
}

// restoreRelation writes rows, the capture's member of relation, into its table in one statement,
// and answers how many it wrote, which must be every row. Each row must hold each of relation's
// required fields, or the test fails before anything is written. It writes each column the rows
// carry that the table holds, less the columns the table computes: a column the table does not
// hold, as an older build's schema may not, is left out and named in the log, and a column the
// capture does not carry takes the table's default. Postgres checks a foreign key at the end of
// the statement, so rows that refer to each other, an issue and its parent, need no order.
func restoreRelation(t *testing.T, ctx context.Context, conn *pgx.Conn, relation restoredRelation, rows json.RawMessage) int64 {
	t.Helper()
	if rows == nil {
		t.Fatalf("the capture holds no member %s, the rows of %s", relation.member, relation.table)
	}
	if relation.single {
		rows = json.RawMessage("[" + string(rows) + "]")
	}
	var decoded []map[string]json.RawMessage
	if err := json.Unmarshal(rows, &decoded); err != nil {
		t.Fatalf("decode the capture's %s: %v", relation.member, err)
	}
	if len(decoded) == 0 {
		return 0
	}
	for i, row := range decoded {
		for _, field := range relation.required {
			if _, held := row[field]; !held {
				t.Fatalf("row %d of the capture's %s holds no %s, which the restore of %s needs", i, relation.member, field, relation.table)
			}
		}
	}
	held := tableColumns(t, ctx, conn, relation.table)
	var columns, dropped []string
	for _, field := range slices.Sorted(maps.Keys(decoded[0])) {
		switch {
		case slices.Contains(relation.computed, field):
		case held[field]:
			columns = append(columns, pgx.Identifier{field}.Sanitize())
		default:
			dropped = append(dropped, field)
		}
	}
	if len(dropped) > 0 {
		t.Logf("%s holds no column %s of the capture's %s; the restore leaves them out", relation.table, strings.Join(dropped, ", "), relation.member)
	}
	table, list := pgx.Identifier{relation.table}.Sanitize(), strings.Join(columns, ", ")
	written, err := conn.Exec(ctx, fmt.Sprintf(`insert into %s (%s) select %s from jsonb_populate_recordset(null::%s, $1::jsonb)`, table, list, list, table), rows)
	if err != nil {
		t.Fatalf("restore the capture's %d rows of %s: %v", len(decoded), relation.table, err)
	}
	if written.RowsAffected() != int64(len(decoded)) {
		t.Fatalf("the restore of %s wrote %d rows of the capture's %d", relation.table, written.RowsAffected(), len(decoded))
	}
	return written.RowsAffected()
}

// tableColumns is each column of table a statement can write: every column of it that Postgres
// does not generate.
func tableColumns(t *testing.T, ctx context.Context, conn *pgx.Conn, table string) map[string]bool {
	t.Helper()
	rows, err := conn.Query(ctx, `
		select column_name from information_schema.columns
		where table_schema = current_schema() and table_name = $1 and is_generated = 'NEVER'`, table)
	if err != nil {
		t.Fatalf("read the columns of %s: %v", table, err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the columns of %s: %v", table, err)
	}
	if len(names) == 0 {
		t.Fatalf("the database holds no table %s", table)
	}
	columns := make(map[string]bool, len(names))
	for _, name := range names {
		columns[name] = true
	}
	return columns
}

// restoreVerification writes the Verification document's live state and its one version: the
// captured markdown, parsed as Dispatch reads a rendering (pmdoc.ParseRendering), as one update
// of the document's CRDT, which is the whole live state the document's room folds; and the version
// the capture names, holding that markdown byte for byte, made of that update. No earlier version
// is written: the check version a result keeps is a number, which names no version's row.
func restoreVerification(t *testing.T, ctx context.Context, conn *pgx.Conn, artifactID string, verification manyResultsVerification) {
	t.Helper()
	tree, err := pmdoc.ParseRendering(verification.Markdown)
	if err != nil {
		t.Fatalf("parse the captured Verification document: %v", err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return pmdoc.UpdateHolding(txn, fragment, tree, tree)
	}); err != nil {
		t.Fatalf("write the captured Verification document as its live state: %v", err)
	}
	if _, err := conn.Exec(ctx, `insert into doc_updates (artifact_id, version, update, content_changed) values ($1, 1, $2, true)`,
		artifactID, crdt.EncodeStateAsUpdateV1(doc, nil)); err != nil {
		t.Fatalf("restore the Verification document's live state: %v", err)
	}
	if _, err := conn.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, doc_update_version) values ($1, $2, $3, 1)`,
		artifactID, verification.Version, verification.Markdown); err != nil {
		t.Fatalf("restore version %d of the Verification document: %v", verification.Version, err)
	}
}

// seedCopyOfEachHead applies one revision of each pull request head of heads through the copy's
// writer (delivery.ApplyCIHeadRevision), as the revisions' consumer applies intake's, in one
// transaction, and answers how many it applied: a head two pull requests share takes the first.
// Each revision is settled and complete, its one check run completed with success at the head's
// event time. The capture's checks are none that CI proves, so no read answers from these runs:
// they make the copy hold every head, as a deployment's copy holds the heads intake published.
func seedCopyOfEachHead(t *testing.T, ctx context.Context, conn *pgx.Conn, heads []manyResultsHead) int {
	t.Helper()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the copy's seed: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	applied := 0
	for i, head := range heads {
		if head.HeadSHA == "" {
			continue
		}
		at := time.Now()
		if head.EventAt != nil {
			at = *head.EventAt
		}
		result, err := delivery.ApplyCIHeadRevision(ctx, tx, delivery.CIHeadRevision{
			Head: delivery.CIHeadOf(refs.Renames{}, head.Repo, head.HeadSHA), Revision: 1, Settled: true, Complete: true, RevisionAt: at,
			Checks: []delivery.CopiedCheck{{CheckRun: cievidence.CheckRun{
				AppID: 15368, ID: int64(i + 1), AppSlug: "github-actions", WorkflowEvent: "pull_request",
				Name: "checks", Status: "completed", Conclusion: "success", StartedAt: at.Add(-time.Minute), CompletedAt: at,
				URL: head.URL + "/checks",
			}}},
		}, eachObservationWritten[delivery.CopiedCheck], eachObservationWritten[delivery.CopiedStatus])
		if err != nil {
			t.Fatalf("apply the copy's revision of %s@%s: %v", head.Repo, head.HeadSHA, err)
		}
		if result.Applied {
			applied++
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the copy's seed: %v", err)
	}
	return applied
}

// eachObservationWritten is the copy's decision for an observation of a key the head already
// holds: write it. Each seeded head takes one revision naming each key once, so it never decides.
func eachObservationWritten[T any](_, incoming T) (T, bool) { return incoming, true }

// manyResultsGitHub answers GitHub's reads of the capture's pull requests as the capture holds
// them, each after the read latency the capture measured: a repository's read after the median of
// its repository samples, and every other read after the median of its commit_pulls samples. A
// commit's pull requests (GET /repos/{owner}/{repo}/commits/{sha}/pulls) are the captured heads of
// that repository whose head or merge is that commit; a pull request and its commits are those of
// its captured head; a repository is its name and the default branch main; every other read
// answers 404. It counts what it served by endpoint, with the time each request waited.
type manyResultsGitHub struct {
	byCommit                       map[string][]manyResultsHead
	byNumber                       map[string]manyResultsHead
	repositoryLatency, readLatency time.Duration
	mu                             sync.Mutex
	count                          gitHubServed
}

// newManyResultsGitHub indexes the capture's heads by their repository, lower-cased as GitHub
// compares it, and their commits and numbers.
func newManyResultsGitHub(capture *manyResultsCapture) *manyResultsGitHub {
	g := &manyResultsGitHub{
		byCommit: map[string][]manyResultsHead{}, byNumber: map[string]manyResultsHead{},
		repositoryLatency: capture.latency["repository"], readLatency: capture.latency["commit_pulls"],
		count: gitHubServed{},
	}
	for _, head := range capture.heads {
		repo := strings.ToLower(head.Repo)
		g.byNumber[repo+"#"+strconv.Itoa(head.Number)] = head
		if head.HeadSHA != "" {
			g.byCommit[repo+"@"+head.HeadSHA] = append(g.byCommit[repo+"@"+head.HeadSHA], head)
		}
		if head.MergeCommitSHA != nil && *head.MergeCommitSHA != "" && *head.MergeCommitSHA != head.HeadSHA {
			g.byCommit[repo+"@"+*head.MergeCommitSHA] = append(g.byCommit[repo+"@"+*head.MergeCommitSHA], head)
		}
	}
	return g
}

// answer answers every GET under /repos/{owner}/{repo}/ (startRecordedGitHub's answer), and false
// for any other request.
func (g *manyResultsGitHub) answer(w http.ResponseWriter, r *http.Request) bool {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if r.Method != http.MethodGet || len(parts) < 3 || parts[0] != "repos" {
		return false
	}
	repo, rest := strings.ToLower(parts[1]+"/"+parts[2]), parts[3:]
	endpoint, latency := "other "+pathShape(rest), g.readLatency
	var body any
	switch {
	case len(rest) == 0:
		endpoint, latency = "repository", g.repositoryLatency
		body = map[string]any{"full_name": parts[1] + "/" + parts[2], "default_branch": "main", "archived": false, "private": false}
	case len(rest) == 3 && rest[0] == "commits" && rest[2] == "pulls":
		endpoint = "commit_pulls"
		pulls := []map[string]any{}
		for _, head := range g.byCommit[repo+"@"+rest[1]] {
			pulls = append(pulls, head.pullRequest())
		}
		body = pulls
	case len(rest) == 2 && rest[0] == "pulls":
		endpoint = "pull"
		if head, held := g.byNumber[repo+"#"+rest[1]]; held {
			body = head.pullRequest()
		}
	case len(rest) == 3 && rest[0] == "pulls" && rest[2] == "commits":
		endpoint = "pull_commits"
		if head, held := g.byNumber[repo+"#"+rest[1]]; held {
			body = []map[string]any{head.commit()}
		}
	case rest[0] == "compare":
		endpoint = "compare"
	}
	waited := waitOut(r.Context(), latency)
	g.mu.Lock()
	served := g.count[endpoint]
	served.requests++
	served.waited += waited
	g.count[endpoint] = served
	g.mu.Unlock()
	if body == nil {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		return true
	}
	_ = json.NewEncoder(w).Encode(body)
	return true
}

// pullRequest is the head's pull request as GitHub's REST API answers one: its number, title, URL,
// state (merged and closed pull requests are closed, a merged one with its merge), its head and
// its base.
func (h manyResultsHead) pullRequest() map[string]any {
	var at time.Time
	if h.EventAt != nil {
		at = *h.EventAt
	}
	state := "open"
	if h.State != "open" {
		state = "closed"
	}
	return map[string]any{
		"number": h.Number, "title": h.Title, "html_url": h.URL, "state": state, "merged": h.State == "merged",
		"body": "", "user": map[string]string{"login": "dispatch-e2e"}, "labels": []any{},
		"created_at": at, "updated_at": at, "merged_at": h.MergedAt, "merge_commit_sha": h.MergeCommitSHA,
		"head": map[string]any{"ref": h.HeadRef, "sha": h.HeadSHA, "repo": map[string]string{"full_name": h.Repo}},
		"base": map[string]any{"ref": h.BaseRef, "repo": map[string]any{"archived": false}},
	}
}

// commit is the head's commit as an element of GitHub's listing of a pull request's commits.
func (h manyResultsHead) commit() map[string]any {
	var at time.Time
	if h.EventAt != nil {
		at = *h.EventAt
	}
	return map[string]any{"sha": h.HeadSHA, "commit": map[string]any{
		"message": h.Title, "author": map[string]any{"date": at}, "committer": map[string]any{"date": at},
	}}
}

// pathShape is the path segments of a read the stand-in does not answer, with each number and each
// commit written as a placeholder, so the count of such reads names their endpoint and not each
// read.
func pathShape(segments []string) string {
	shaped := make([]string, len(segments))
	for i, segment := range segments {
		switch {
		case segment != "" && strings.Trim(segment, "0123456789") == "":
			shaped[i] = "{n}"
		case len(segment) == 40 && strings.Trim(segment, "0123456789abcdef") == "":
			shaped[i] = "{sha}"
		default:
			shaped[i] = segment
		}
	}
	return "/" + strings.Join(shaped, "/")
}

// waitOut waits d, or until ctx ends, and answers how long it waited.
func waitOut(ctx context.Context, d time.Duration) time.Duration {
	started := time.Now()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
	return time.Since(started)
}

// served is what the stand-in has served so far.
func (g *manyResultsGitHub) served() gitHubServed {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.count)
}

// gitHubServed is what a GitHub stand-in served, by endpoint.
type gitHubServed map[string]gitHubEndpoint

// gitHubEndpoint is how many requests of one endpoint a stand-in served and the time they waited.
type gitHubEndpoint struct {
	requests int
	waited   time.Duration
}

// since is what was served after before, a reading of the same stand-in.
func (s gitHubServed) since(before gitHubServed) gitHubServed {
	after := gitHubServed{}
	for endpoint, served := range s {
		served.requests -= before[endpoint].requests
		served.waited -= before[endpoint].waited
		if served.requests > 0 {
			after[endpoint] = served
		}
	}
	return after
}

func (s gitHubServed) String() string {
	if len(s) == 0 {
		return "no request"
	}
	var parts []string
	for _, endpoint := range slices.Sorted(maps.Keys(s)) {
		parts = append(parts, fmt.Sprintf("%s %d requests waiting %s", endpoint, s[endpoint].requests, s[endpoint].waited.Round(time.Millisecond)))
	}
	return strings.Join(parts, ", ")
}

// lastLines is the last n lines of text.
func lastLines(text string, n int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

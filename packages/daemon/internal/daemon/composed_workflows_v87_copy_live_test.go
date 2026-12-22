//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/testnatsstream"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// The seed switch of v-in-flight's early cohort (scripts/e2e/composed-workflows.sh --seed). The
// default, writers, is the database the pinned earlier writers write; real-copy restores a copy of a
// real project's database off production, which a private Job names in v87CopyEnv, and takes the
// gated documents of that project's issues from a dump of production's Dispatch database, which it
// names in v87CopyDispatchEnv. Neither ever reaches a tracked file, a public run or a GitHub
// comment.
const (
	v87SeedEnv         = "LEGION_E2E_COMPOSED_V87_SEED"
	v87SeedCopy        = "real-copy"
	v87CopyEnv         = "LEGION_E2E_COMPOSED_V87_COPY"
	v87CopyDispatchEnv = "LEGION_E2E_COMPOSED_V87_COPY_DISPATCH"
	v87PrivateEnv      = "LEGION_E2E_COMPOSED_V87_PRIVATE"
	v87CopyProjectEnv  = "LEGION_E2E_COMPOSED_V87_COPY_PROJECT"
	v87CopyNoTitle     = "Issue of the copy with no title in the daemon's records"
	// v87CopyPrePlanWriter is the writer the merged pre-plan receipt names on the real copy; the
	// census (v87-copy-writers.json) names the commit that wrote each of its issues.
	v87CopyPrePlanWriter = "real-copy"
	// v87FromCopy is the writer of a case the copy itself holds: the production releases that
	// wrote the copy.
	v87FromCopy = "copy"
	// The pinned writers of the two forms legion-v28.13.1 does not write: the pre-plan writer and the
	// planner before cybermonklabs/legion#6097.
	preplanV87Writer = "0031d91331fc7f175b75e08c1b4aee00248d3620"
	plannerV87Writer = "a1d9a8204b6e00dbafd5e29ffbadbadb6c6b7de9"
)

// v87CaseWriter is one case v-in-flight names, the commit whose own writer put it into the copy
// (v87FromCopy for a case the copy holds), and, for a case the copy holds, its key, which stays in
// the private census.
type v87CaseWriter struct {
	Case   string `json:"case"`
	Writer string `json:"writer"`
	Key    string `json:"-"`
}

// captureV87Copy is the real-copy seed, in the order the owner ruled: it restores the copy and
// has the oldest release's Dispatch import the copy's project's issues at their stored statuses;
// each named case the copy cannot carry is written by the oldest release whose own writer produced
// it in production (0031d913 the four pre-plan forms, a1d9a820 the planner's blocks with no parent,
// into the plan document of the scratch Dispatch's copy of that issue); legion-v28.13.1's own
// Store.Migrate then brings the copy to that release's schema, and its Dispatch the scratch
// Dispatch's database; the gated documents of the copy's own issues then come from the dump of
// production's Dispatch, each with the rows that hold its stored approval (importV87CopyDocuments);
// and that release's own writers add what it produces: the two unattested plans, and each boundary
// issue and claim state the copy lacks. No statement of the harness writes a row of the daemon's
// database, and its only writes to Dispatch's copy the dump's own rows of those documents. The
// census names the writer of each case.
func captureV87Copy(t *testing.T) earlyV87Databases {
	t.Helper()
	if os.Getenv(v87PrivateEnv) != "1" {
		t.Fatalf("the real-copy seed runs only where the run's evidence stays private (%s=1)", v87PrivateEnv)
	}
	t.Setenv("LEGION_E2E_COMPOSED_EARLY_PRIVATE", t.TempDir())
	dir := composedEvidence(t)
	dump, documentsDump := v87CopyPath(t, v87CopyEnv), v87CopyPath(t, v87CopyDispatchEnv)
	out := earlyV87Databases{
		daemon:   testdb.PlainDatabase(t, "legion_v87_copy"),
		dispatch: testdb.PlainDatabase(t, "dispatch_v87_copy"),
	}
	config, err := pgconn.ParseConfig(out.daemon)
	if err != nil || config.Database == "" {
		t.Fatal("the copy's isolated database has no name")
	}
	// The copy's own records, as the releases that wrote them stored them.
	composedPostgresTool(t, "pg_restore", out.daemon, "--no-owner", "--no-acl", "--no-comments", "--exit-on-error",
		"--dbname", config.Database, dump)
	out.project = v87CopyProject(t, out.daemon)
	t.Setenv(v87CopyProjectEnv, out.project)
	carried := v87CopyInFlight(t, out)
	imported := importV87Copy(t, out, "PREPLAN")

	// 1. The oldest releases' own writers. The harness walks each pre-plan form to done on its
	// stand-in GitHub, which serves the walk's own repository alone, so no issue of the copy, whose
	// repositories are real, can be one of them: 0031d913 writes all four into the copy's project.
	// The copy's own issues in those phases are carried through every step and their records and
	// claims checked, but not walked (v87-copy-census.json counts them).
	forms := []string{"legacy-implementing", "legacy-reviewing", "legacy-parent", "held-early"}
	v87Archive(t, "PREPLAN", "TestComposedWorkflowsCapturePrePlan", out.daemon, out.dispatch, strings.Join(forms, ","), "", "v87-01-copy-preplan.log")
	var pre struct {
		Writer   string            `json:"writer"`
		Project  string            `json:"project"`
		Issues   []json.RawMessage `json:"issues"`
		Complete bool              `json:"complete"`
	}
	readV87Receipt(t, filepath.Join(dir, "v87-preplan-writer.json"), &pre)
	if !pre.Complete || pre.Writer != preplanV87Writer || pre.Project != out.project || len(pre.Issues) != len(forms) {
		t.Fatal("0031d913 did not write the four pre-plan forms into the copy's project")
	}
	v87Archive(t, "PLANNER", "TestComposedWorkflowsCaptureV87Plan", out.daemon, out.dispatch, "planner-blocks", "", "v87-02-copy-planner.log")

	// The four forms, from the oldest writer's receipt, are the merged receipt every later writer
	// of the copy reads (readV87PrePlan); only its writer names the copy's route.
	if err := os.WriteFile(filepath.Join(dir, "v87-preplan-writer.json"), v87JSON(t, map[string]any{
		"writer": v87CopyPrePlanWriter, "project": out.project, "issues": pre.Issues, "complete": true,
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(v87JSON(t, pre.Issues), &out.issues); err != nil {
		t.Fatal(err)
	}

	// 2. legion-v28.13.1's own Store.Migrate.
	v87Archive(t, "UNATTESTED", "TestComposedWorkflowsSealV87", out.daemon, out.dispatch, "", "migrate", "v87-03-copy-migrate.log")
	var migrated struct {
		Writer   string `json:"writer"`
		Newest   int64  `json:"newest"`
		Complete bool   `json:"complete"`
	}
	readV87Receipt(t, filepath.Join(dir, "v87-early-migrate.json"), &migrated)
	if !migrated.Complete || migrated.Writer != pausedV87Predecessor || migrated.Newest != 20261214234842 {
		t.Fatalf("legion-v28.13.1's own Store.Migrate did not bring the copy to its schema (newest %d)", migrated.Newest)
	}

	// 2b. The gated documents of the copy's own issues, at the schema the latest earlier Dispatch
	// has just migrated the scratch Dispatch's database to, so every later Dispatch reads them.
	documents := importV87CopyDocuments(t, out, imported, documentsDump)

	// 3. legion-v28.13.1's own writers, for what it produces and the copy lacks.
	v87Archive(t, "UNATTESTED", "TestComposedWorkflowsCaptureV87Plan", out.daemon, out.dispatch, "grandfathered-plan", "", "v87-04-copy-grandfathered.log")
	v87Archive(t, "UNATTESTED", "TestComposedWorkflowsCaptureV87Plan", out.daemon, out.dispatch, "later-unattested", "", "v87-05-copy-later-version.log")
	present, states := v87CopyBoundaries(t, out)
	t.Setenv("LEGION_E2E_COMPOSED_V87_PRESENT", string(v87JSON(t, present)))
	t.Setenv("LEGION_E2E_COMPOSED_V87_PRESENT_STATES", strings.Join(states, ","))
	v87Archive(t, "UNATTESTED", "TestComposedWorkflowsSealV87", out.daemon, out.dispatch, "", "unpaused", "v87-06-copy-unpaused.log")
	var unpaused earlyV87Seal
	readV87Receipt(t, filepath.Join(dir, "v87-early-unpaused.json"), &unpaused)
	if !unpaused.Complete || unpaused.Writer != pausedV87Predecessor || unpaused.Project != out.project || len(unpaused.Settled) != 4 {
		t.Fatal("v28.13.1 did not settle the copy's four named boundaries")
	}
	out.settled = unpaused.Settled
	claims := assertV87EarlyRows(t, out)

	writers := []v87CaseWriter{}
	for _, form := range forms {
		writers = append(writers, v87CaseWriter{Case: form, Writer: preplanV87Writer})
	}
	writers = append(writers, v87CaseWriter{Case: "planner-blocks", Writer: plannerV87Writer},
		v87CaseWriter{Case: "grandfathered-plan", Writer: pausedV87Predecessor},
		v87CaseWriter{Case: "later-unattested", Writer: pausedV87Predecessor})
	for _, boundary := range []string{"open-child", "already-done", "admitted", "waiting-person"} {
		writer := pausedV87Predecessor
		if present[boundary] != "" {
			writer = v87FromCopy
		}
		writers = append(writers, v87CaseWriter{Case: boundary, Writer: writer, Key: present[boundary]})
	}
	for _, state := range []string{"queued", "launch_uncertain", "launching", "shim_connected", "registered", "ready", "working", "idle", "suspended", "failed", "retired"} {
		writer := pausedV87Predecessor
		if slices.Contains(states, state) {
			writer = v87FromCopy
		}
		writers = append(writers, v87CaseWriter{Case: "claim " + state, Writer: writer})
	}
	writers = append(writers, v87CaseWriter{Case: "controller pause", Writer: pausedV87Predecessor})
	// The case and its writer alone: no key, title or row of the copy, so the list may be quoted.
	composedCapture(t, "v87-copy-writers.json", map[string]any{"route": v87SeedCopy, "writers": writers})
	keys := map[string]string{}
	for _, writer := range writers {
		keys[writer.Case] = writer.Key
	}
	composedCapture(t, "v87-copy-census.json", map[string]any{"project": out.project, "imported": len(imported),
		"gated_documents": documents, "copy_issues_carried_not_walked": carried, "present": keys, "claim_states": states,
		"claims": claims, "private": true})

	out.pausedDaemon = cloneV87Database(t, out.daemon, "legion_v87_copy_paused")
	out.pausedDispatch = cloneV87Database(t, out.dispatch, "dispatch_v87_copy_paused")
	v87Archive(t, "UNATTESTED", "TestComposedWorkflowsSealV87", out.pausedDaemon, out.pausedDispatch, "", "paused", "v87-07-copy-paused.log")
	var paused earlyV87Seal
	readV87Receipt(t, filepath.Join(dir, "v87-early-paused.json"), &paused)
	if !paused.Complete || paused.Writer != unpaused.Writer || paused.Project != out.project || paused.Pause <= 0 || paused.PauseSession == "" {
		t.Fatal("the earlier controller did not pause the copy of the real project")
	}
	out.pause, out.pauseSession = paused.Pause, paused.PauseSession
	return out
}

func v87JSON(t *testing.T, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// v87CopyPath is the file the environment variable env names, a path or a file URI, as an
// absolute path to a readable file: the copy (v87CopyEnv) or the Dispatch dump
// (v87CopyDispatchEnv). The name itself is never written to the evidence.
func v87CopyPath(t *testing.T, env string) string {
	t.Helper()
	named := os.Getenv(env)
	if parsed, err := url.Parse(named); err == nil && parsed.Scheme == "file" {
		named = parsed.Path
	}
	if !filepath.IsAbs(named) {
		t.Fatalf("%s must name its file by an absolute path or a file URI", env)
	}
	if info, err := os.Stat(named); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		t.Fatalf("%s names no readable file: %v", env, err)
	}
	return named
}

// v87CopyProject is the one project whose issues the copy holds.
func v87CopyProject(t *testing.T, dsn string) string {
	t.Helper()
	conn, err := connectV87Database(t, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var projects []string
	if err := conn.QueryRow(t.Context(), `select coalesce(array_agg(distinct project order by project), '{}') from issues`).Scan(&projects); err != nil {
		t.Fatalf("read the copy's projects: %v", err)
	}
	if len(projects) != 1 || projects[0] == "" {
		t.Fatalf("the copy holds the issues of %d projects, want one", len(projects))
	}
	return projects[0]
}

// v87CopyInFlight counts the copy's own issues by phase, as restored.
func v87CopyInFlight(t *testing.T, out earlyV87Databases) map[string]int {
	t.Helper()
	conn, err := connectV87Database(t, out.daemon, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	rows, err := conn.Query(t.Context(), `select phase, count(*) from issues where project = $1 group by phase`, out.project)
	if err != nil {
		t.Fatalf("count the copy's issues by phase: %v", err)
	}
	counts := map[string]int{}
	for rows.Next() {
		var phase string
		var n int
		if err := rows.Scan(&phase, &n); err != nil {
			t.Fatal(err)
		}
		counts[phase] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return counts
}

// v87CopyIssue is one issue of the copy's project as the daemon's records hold it: its key, its
// number, its title where the daemon holds the issue, the status and parent of the daemon's copy of
// Dispatch's issues, and whether the daemon holds it (so Legion does).
type v87CopyIssue struct {
	Key, Title, Status, Parent string
	Number                     int
	Legion                     bool
}

// importV87Copy starts the Dispatch of the oldest release that serves the copy (role names its
// archive) on the copy's Dispatch database, and gives it each issue of the copy's project at the
// status the copy stores, through Dispatch's own routes as a person, in key order. Dispatch numbers
// each issue of a project in turn, so a number the copy holds no issue at is an issue of its own,
// which the import closes; it answers the copy's issues it gave Dispatch.
func importV87Copy(t *testing.T, out earlyV87Databases, role string) []v87CopyIssue {
	t.Helper()
	issues := v87CopyIssues(t, out)
	board := startV87CopyDispatch(t, out, role)
	defer board.stop()
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": out.project, "name": out.project}, nil)
	byNumber := map[int]v87CopyIssue{}
	last := 0
	for _, issue := range issues {
		byNumber[issue.Number] = issue
		last = max(last, issue.Number)
	}
	created, parented := map[string]bool{}, map[string]bool{}
	for number := 1; number <= last; number++ {
		issue, held := byNumber[number]
		want := fmt.Sprintf("%s-%d", out.project, number)
		body := map[string]any{"project": out.project, "title": "Not in the copy: " + want}
		if held {
			body["title"] = issue.Title
			if issue.Parent != "" && created[issue.Parent] {
				body["parent"] = issue.Parent
				parented[want] = true
			}
		}
		var made createdIssue
		dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues", body, &made)
		if made.Key != want {
			t.Fatalf("Dispatch numbered the import's issue %s as %s", want, made.Key)
		}
		created[want] = true
		patch := map[string]any{"status": "done"}
		if held {
			patch["status"] = issue.Status
			if issue.Legion {
				patch["labels"] = []string{"legion"}
			}
		}
		dispatchCall(t, board.base, http.MethodPatch, "/api/v1/issues/"+want, patch, nil)
	}
	for _, issue := range issues {
		if issue.Parent == "" || parented[issue.Key] {
			continue
		}
		if !created[issue.Parent] {
			t.Fatalf("the copy's %s names a parent the copy's project does not hold", issue.Key)
		}
		// A parent numbered after its child exists only once its own number is reached.
		dispatchCall(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"parent": issue.Parent}, nil)
	}
	for _, issue := range issues {
		var read scratchIssue
		dispatchCall(t, board.base, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, &read)
		if read.Status != issue.Status {
			t.Fatalf("the imported %s stands %q in Dispatch, want the copy's %q", issue.Key, read.Status, issue.Status)
		}
	}
	return issues
}

// startV87CopyDispatch starts the Dispatch of the archive role names on the copy's Dispatch
// database, on the run's broker, and answers it serving; the caller stops it.
func startV87CopyDispatch(t *testing.T, out earlyV87Databases, role string) *scratchDispatch {
	t.Helper()
	prefix := "LEGION_E2E_COMPOSED_" + role
	root, driver := os.Getenv(prefix+"_ROOT"), os.Getenv(prefix+"_DRIVER")
	if !filepath.IsAbs(root) || !filepath.IsAbs(driver) {
		t.Fatalf("the copy's Dispatch needs the %s archive's Dispatch", role)
	}
	nats := os.Getenv(liveNATSURLEnv)
	board := newScratchDispatch(t, root, filepath.Join(filepath.Dir(driver), "bin", "dispatch"), out.dispatch, t.TempDir())
	board.natsURL, board.env = nats, sharedScratchBroker().dispatchEnv()
	if _, err := testnatsstream.Provision([]string{nats}, testnatsstream.Settings{Environment: environLookup(board.env)}); err != nil {
		t.Fatalf("provision the copy's Dispatch bus: %v", err)
	}
	t.Cleanup(func() { board.stop() })
	board.start()
	return board
}

// v87CopyDocumentsSchema is the scratch schema the Dispatch dump's document tables stand in, in a
// database of the Job's own, while the copy reads them; it is dropped once the copy commits.
const v87CopyDocumentsSchema = "v87_dispatch_dump"

// v87CopyDocumentTables is each table of the Dispatch dump the copy restores and takes rows from,
// in the order the scratch Dispatch's own foreign keys take them, with which of its rows the copy
// takes: those of the documents the selection kept (the temporary table v87_documents).
var v87CopyDocumentTables = []struct{ name, rows string }{
	{"artifacts", "id in (select id from v87_documents)"},
	{"artifact_versions", "artifact_id in (select id from v87_documents)"},
	{"artifact_reviews", "artifact_id in (select id from v87_documents)"},
}

// v87CopyDocumentLimits is what the owner ruled of the copy of the gated documents. The run writes
// it into its own log before it restores anything, so the Job's record shows it.
var v87CopyDocumentLimits = []string{
	"restore only the document tables artifacts, artifact_versions and artifact_reviews from the Dispatch dump, with pg_restore -t for each table, never the whole dump, into a scratch schema in this Job",
	"copy only the copied project's issues' rows, keeping their ids, into the scratch Dispatch, after that Dispatch's own migrations",
	"drop the scratch schema as soon as the copy is done",
	"refuse on any column mismatch, and adapt no column",
	"nothing leaves the Job, and the daemon's database is not written",
}

// importV87CopyDocuments gives the scratch Dispatch each gated document of the copy's own issues
// (copied, the issues importV87Copy gave it) at its stored approval and under its own id, which
// the copy's design gates name. Dispatch draws each new document's id itself, so no route can give
// it a document under the id a gate names; as the owner ruled, the copy takes the dump's own rows
// instead, within the limits v87CopyDocumentLimits states, which it logs first.
//
// pg_restore restores each document table (v87CopyDocumentTables) alone into a database of the
// Job's own, where it then stands in the scratch schema (v87CopyDocumentsSchema). Each table's
// columns must be the scratch Dispatch's (v87DocumentColumns). Of each document a design gate of the
// copy's issues names, and the dump holds on one of those issues, the document, every version and
// every review is copied into the scratch Dispatch's database in one transaction, whose own
// constraints and triggers judge every row: a row naming a row the copy does not take, such as the
// approval ask a review answered, fails the run. The scratch schema is then dropped, and the latest
// earlier Dispatch serves each document to a person under its id at the version the dump stores.
// It answers the census of what it took. It only reads the daemon's database.
func importV87CopyDocuments(t *testing.T, out earlyV87Databases, copied []v87CopyIssue, dump string) map[string]int {
	t.Helper()
	for _, limit := range v87CopyDocumentLimits {
		t.Logf("real-copy gated documents, the owner's limit: %s", limit)
	}
	ctx := t.Context()
	keys := make([]string, len(copied))
	for i, issue := range copied {
		keys[i] = issue.Key
	}
	daemon, err := connectV87Database(t, out.daemon, "")
	if err != nil {
		t.Fatal(err)
	}
	var gated []string
	err = daemon.QueryRow(ctx, `select coalesce(array_agg(distinct artifact_id::text order by artifact_id::text), '{}')
		from design_gates where issue = any($1)`, keys).Scan(&gated)
	_ = daemon.Close(context.Background())
	if err != nil {
		t.Fatalf("read the documents the copy's design gates name: %v", err)
	}
	census := map[string]int{"gated": len(gated)}
	if len(gated) == 0 {
		t.Log("real-copy gated documents: no design gate of the copy's issues names a document, so nothing is restored")
		return census
	}

	restore := testdb.PlainDatabase(t, "dispatch_v87_copy_documents")
	restored, err := pgconn.ParseConfig(restore)
	if err != nil || restored.Database == "" {
		t.Fatal("the documents' isolated database has no name")
	}
	args := []string{"--no-owner", "--no-acl", "--no-comments", "--exit-on-error", "--dbname", restored.Database}
	for _, table := range v87CopyDocumentTables {
		args = append(args, "--table", table.name)
	}
	composedPostgresTool(t, "pg_restore", restore, append(args, dump)...)
	src, err := connectV87Database(t, restore, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close(context.Background()) }()
	scratch := pgx.Identifier{v87CopyDocumentsSchema}.Sanitize()
	// pg_restore restores a table into the schema the dump names, and renames none, so each table
	// moves from there into the scratch schema.
	if _, err := src.Exec(ctx, "create schema "+scratch); err != nil {
		t.Fatalf("make the scratch schema: %v", err)
	}
	for _, table := range v87CopyDocumentTables {
		if _, err := src.Exec(ctx, "alter table "+pgx.Identifier{"public", table.name}.Sanitize()+" set schema "+scratch); err != nil {
			t.Fatalf("move the Dispatch dump's %s into the scratch schema: %v", table.name, err)
		}
	}
	t.Logf("real-copy gated documents: pg_restore restored %d tables alone into the scratch schema %s", len(v87CopyDocumentTables), v87CopyDocumentsSchema)
	dst, err := connectV87Database(t, out.dispatch, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dst.Close(context.Background()) }()
	columns := map[string][]string{}
	for _, table := range v87CopyDocumentTables {
		columns[table.name] = v87DocumentColumns(t, src, dst, table.name)
	}
	// A statement that makes a table takes no parameter, so the documents' table is made first.
	if _, err := src.Exec(ctx, `create temporary table v87_documents (id uuid primary key)`); err != nil {
		t.Fatal(err)
	}
	tag, err := src.Exec(ctx, `insert into v87_documents select id from `+scratch+`.artifacts
		where id::text = any($1) and issue_key = any($2)`, gated, keys)
	if err != nil {
		t.Fatalf("select the copy's documents in the Dispatch dump: %v", err)
	}
	documents := int(tag.RowsAffected())
	census["documents"], census["not_in_dump"] = documents, len(gated)-documents
	if documents == 0 {
		t.Fatalf("the Dispatch dump holds none of the %d documents the copy's design gates name on the copy's issues", len(gated))
	}
	latest := map[string]int{}
	rows, err := src.Query(ctx, `select artifact_id::text, max(number) from `+scratch+`.artifact_versions
		where artifact_id in (select id from v87_documents) group by artifact_id`)
	if err != nil {
		t.Fatalf("read the newest version of each copied document: %v", err)
	}
	for rows.Next() {
		var id string
		var number int
		if err := rows.Scan(&id, &number); err != nil {
			t.Fatal(err)
		}
		latest[id] = number
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(latest) != documents {
		t.Fatalf("%d of the %d copied documents have a version in the Dispatch dump", len(latest), documents)
	}

	tx, err := dst.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, table := range v87CopyDocumentTables {
		list := make([]string, len(columns[table.name]))
		for i, column := range columns[table.name] {
			list[i] = pgx.Identifier{column}.Sanitize()
		}
		names := strings.Join(list, ", ")
		var copiedRows bytes.Buffer
		if _, err := src.PgConn().CopyTo(ctx, &copiedRows, "copy (select "+names+" from "+scratch+"."+pgx.Identifier{table.name}.Sanitize()+
			" where "+table.rows+") to stdout"); err != nil {
			t.Fatalf("read the copy's rows of %s from the scratch schema: %v", table.name, err)
		}
		written, err := tx.Conn().PgConn().CopyFrom(ctx, &copiedRows, "copy "+pgx.Identifier{"public", table.name}.Sanitize()+" ("+names+") from stdin")
		if err != nil {
			t.Fatalf("the scratch Dispatch refused the copy's rows of %s: %v", table.name, err)
		}
		census[table.name] = int(written.RowsAffected())
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("the scratch Dispatch refused the copy's document rows at commit: %v", err)
	}
	if _, err := src.Exec(ctx, "drop schema "+scratch+" cascade"); err != nil {
		t.Fatalf("drop the scratch schema: %v", err)
	}
	t.Logf("real-copy gated documents: copied %d documents, %d versions and %d reviews into the scratch Dispatch and dropped the scratch schema %s",
		census["artifacts"], census["artifact_versions"], census["artifact_reviews"], v87CopyDocumentsSchema)

	board := startV87CopyDispatch(t, out, "UNATTESTED")
	defer board.stop()
	for id, newest := range latest {
		var read struct {
			ID       string `json:"id"`
			Versions []struct {
				Number int `json:"number"`
			} `json:"versions"`
			Approval *struct {
				State string `json:"state"`
			} `json:"approval"`
		}
		dispatchCall(t, board.base, http.MethodGet, "/api/v1/artifacts/"+id, nil, &read)
		served := 0
		for _, version := range read.Versions {
			served = max(served, version.Number)
		}
		if read.ID != id || served != newest {
			t.Fatalf("the latest earlier Dispatch serves a copied document at version %d, want its id and the dump's version %d", served, newest)
		}
		state := "none"
		if read.Approval != nil {
			state = read.Approval.State
		}
		census["approval "+state]++
	}
	return census
}

// v87DocumentColumns is the columns of table a copy writes, in the dump's order: every column of
// the dump's table in the scratch schema but a generated one, which Postgres computes, where the
// scratch Dispatch's table has exactly the same columns, each of the same type and generated
// alike. It fails the run naming both where they differ, or where the dump holds no such table:
// the dump is then of a Dispatch at another schema than the latest earlier release's, and the copy
// adapts no column.
func v87DocumentColumns(t *testing.T, dump, scratch *pgx.Conn, table string) []string {
	t.Helper()
	read := func(conn *pgx.Conn, schema, of string) ([]string, map[string]string) {
		t.Helper()
		rows, err := conn.Query(t.Context(), `select a.attname, format_type(a.atttypid, a.atttypmod), a.attgenerated <> ''
			from pg_attribute a where a.attrelid = to_regclass($1) and a.attnum > 0 and not a.attisdropped
			order by a.attnum`, pgx.Identifier{schema, table}.Sanitize())
		if err != nil {
			t.Fatalf("read the columns of %s's %s: %v", of, table, err)
		}
		defer rows.Close()
		var written []string
		shape := map[string]string{}
		for rows.Next() {
			var name, kind string
			var generated bool
			if err := rows.Scan(&name, &kind, &generated); err != nil {
				t.Fatal(err)
			}
			if generated {
				kind += " generated"
			} else {
				written = append(written, name)
			}
			shape[name] = kind
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return written, shape
	}
	written, dumped := read(dump, v87CopyDocumentsSchema, "the Dispatch dump")
	_, served := read(scratch, "public", "the scratch Dispatch")
	if len(dumped) == 0 {
		t.Fatalf("the Dispatch dump holds no table %s", table)
	}
	if !maps.Equal(dumped, served) {
		t.Fatalf("the Dispatch dump's %s has the columns %v and the scratch Dispatch's has %v; the copy adapts no column", table, dumped, served)
	}
	return written
}

// v87CopyIssues is each issue of the copy's project, by the daemon's copy of Dispatch's issues and
// the daemon's own issues, in number order.
func v87CopyIssues(t *testing.T, out earlyV87Databases) []v87CopyIssue {
	t.Helper()
	conn, err := connectV87Database(t, out.daemon, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	rows, err := conn.Query(t.Context(), `select coalesce(d.key, i.key), coalesce(i.title, ''), coalesce(d.status, i.dispatch_status, ''),
		coalesce(d.parent, i.parent, ''), i.key is not null
		from dispatch_issues d full join issues i on i.key = d.key
		where coalesce(d.project, i.project) = $1`, out.project)
	if err != nil {
		t.Fatalf("read the copy's issues: %v", err)
	}
	issues, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (v87CopyIssue, error) {
		var issue v87CopyIssue
		err := row.Scan(&issue.Key, &issue.Title, &issue.Status, &issue.Parent, &issue.Legion)
		return issue, err
	})
	if err != nil || len(issues) == 0 {
		t.Fatalf("the copy holds no issue of %s: %v", out.project, err)
	}
	for i := range issues {
		project, number, ok := strings.Cut(issues[i].Key, "-")
		n, err := strconv.Atoi(number)
		if !ok || project != out.project || err != nil || n <= 0 || issues[i].Status == "" {
			t.Fatalf("the copy holds an issue of %s with no key of its project or no status", out.project)
		}
		issues[i].Number = n
		if issues[i].Title == "" {
			issues[i].Title = v87CopyNoTitle
		}
	}
	slices.SortFunc(issues, func(a, b v87CopyIssue) int { return a.Number - b.Number })
	return issues
}

// v87CopyBoundaries reads, at legion-v28.13.1's schema, each boundary case the copy holds as the
// checks read a boundary issue (assertV87BoundaryIssue: its phase, generation 1, no plan and no
// step start), and each claim state the copy's project holds. The open child belongs to the
// legacy parent, which 0031d913 wrote, so the copy never holds it.
func v87CopyBoundaries(t *testing.T, out earlyV87Databases) (map[string]string, []string) {
	t.Helper()
	conn, err := connectV87Database(t, out.daemon, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	ctx := t.Context()
	var written []string
	for _, issue := range out.issues {
		written = append(written, issue.Issue)
	}
	var plans int
	if err := conn.QueryRow(ctx, `select count(*) from issue_plans p join issues i on i.key = p.issue
		where i.project = $1 and not (i.key = any($2))`, out.project, written).Scan(&plans); err != nil {
		t.Fatalf("read the copy's stored plans: %v", err)
	}
	if plans != 0 {
		t.Fatalf("the copy stores %d plans of its own, which this census cannot sort into the two unattested-plan cases", plans)
	}
	present := map[string]string{"open-child": ""}
	for name, phase := range map[string]string{"already-done": "done", "admitted": "admitted", "waiting-person": "awaiting_person"} {
		var key string
		if err := conn.QueryRow(ctx, `select coalesce(min(i.key), '') from issues i where i.project = $1 and i.phase = $2
			and i.generation = 1 and not (i.key = any($3))
			and not exists (select 1 from issue_plans p where p.issue = i.key)
			and not exists (select 1 from step_starts s where s.issue = i.key and s.generation = i.generation)`,
			out.project, phase, written).Scan(&key); err != nil {
			t.Fatalf("read the copy's %s issue: %v", phase, err)
		}
		present[name] = key
	}
	var states []string
	if err := conn.QueryRow(ctx, `select coalesce(array_agg(distinct state order by state), '{}') from claims where lower(project) = lower($1)`,
		out.project).Scan(&states); err != nil {
		t.Fatalf("read the copy's claim states: %v", err)
	}
	return present, states
}

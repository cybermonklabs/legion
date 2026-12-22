//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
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
// real project's database off production, which a private Job names in v87CopyEnv and which never
// reaches a tracked file, a public run or a GitHub comment.
const (
	v87SeedEnv        = "LEGION_E2E_COMPOSED_V87_SEED"
	v87SeedCopy       = "real-copy"
	v87CopyEnv        = "LEGION_E2E_COMPOSED_V87_COPY"
	v87PrivateEnv     = "LEGION_E2E_COMPOSED_V87_PRIVATE"
	v87CopyProjectEnv = "LEGION_E2E_COMPOSED_V87_COPY_PROJECT"
	v87CopyNoTitle    = "Issue of the copy with no title in the daemon's records"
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
// Store.Migrate then brings the copy to that release's schema; and that release's own writers add
// what it produces: the two unattested plans, and each boundary issue and claim state the copy
// lacks. No statement of the harness writes a row. The census names the writer of each case.
func captureV87Copy(t *testing.T) earlyV87Databases {
	t.Helper()
	if os.Getenv(v87PrivateEnv) != "1" {
		t.Fatalf("the real-copy seed runs only where the run's evidence stays private (%s=1)", v87PrivateEnv)
	}
	t.Setenv("LEGION_E2E_COMPOSED_EARLY_PRIVATE", t.TempDir())
	dir := composedEvidence(t)
	dump := v87CopyPath(t)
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
	composedCapture(t, "v87-copy-census.json", map[string]any{"project": out.project, "imported": imported,
		"copy_issues_carried_not_walked": carried, "present": keys, "claim_states": states, "claims": claims, "private": true})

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

// v87CopyPath is the copy the environment names, a path or a file URI, as an absolute path to a
// readable file. The name itself is never written to the evidence.
func v87CopyPath(t *testing.T) string {
	t.Helper()
	named := os.Getenv(v87CopyEnv)
	if parsed, err := url.Parse(named); err == nil && parsed.Scheme == "file" {
		named = parsed.Path
	}
	if !filepath.IsAbs(named) {
		t.Fatalf("%s must name the copy by an absolute path or a file URI", v87CopyEnv)
	}
	if info, err := os.Stat(named); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		t.Fatalf("%s names no readable copy: %v", v87CopyEnv, err)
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
// which the import closes; it answers the number of the copy's issues it gave Dispatch.
func importV87Copy(t *testing.T, out earlyV87Databases, role string) int {
	t.Helper()
	issues := v87CopyIssues(t, out)
	prefix := "LEGION_E2E_COMPOSED_" + role
	root, driver := os.Getenv(prefix+"_ROOT"), os.Getenv(prefix+"_DRIVER")
	if !filepath.IsAbs(root) || !filepath.IsAbs(driver) {
		t.Fatalf("the copy's import needs the %s archive's Dispatch", role)
	}
	nats := os.Getenv(liveNATSURLEnv)
	board := newScratchDispatch(t, root, filepath.Join(filepath.Dir(driver), "bin", "dispatch"), out.dispatch, t.TempDir())
	board.natsURL, board.env = nats, sharedScratchBroker().dispatchEnv()
	if _, err := testnatsstream.Provision([]string{nats}, testnatsstream.Settings{Environment: environLookup(board.env)}); err != nil {
		t.Fatalf("provision the copy's Dispatch bus: %v", err)
	}
	t.Cleanup(func() { board.stop() })
	board.start()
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
	return len(issues)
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

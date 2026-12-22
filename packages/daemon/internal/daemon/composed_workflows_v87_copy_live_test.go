//go:build e2e

package daemon

import (
	"context"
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

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// The seed switch of v-in-flight's early cohort (scripts/e2e/composed-workflows.sh --seed). The
// default, writers, is the database the pinned earlier writers write; real-copy restores a copy of a
// real project's database off production, which a private Job names in v87CopyEnv and which never
// reaches a tracked file, a public run or a GitHub comment.
const (
	v87SeedEnv     = "LEGION_E2E_COMPOSED_V87_SEED"
	v87SeedCopy    = "real-copy"
	v87CopyEnv     = "LEGION_E2E_COMPOSED_V87_COPY"
	v87PrivateEnv  = "LEGION_E2E_COMPOSED_V87_PRIVATE"
	v87CopyNoTitle = "Issue of the copy with no title in the daemon's records"
)

// v87NamedCase is one case v-in-flight names, whether the copy holds it, and the writer that makes
// it where the copy does not.
type v87NamedCase struct {
	Case   string `json:"case"`
	Key    string `json:"key,omitempty"`
	Writer string `json:"writer"`
	// ByEarlier is whether legion-v28.13.1, the release the copy is brought to first, has the writer.
	ByEarlier bool `json:"by_v28_13_1"`
}

// captureV87Copy is the real-copy seed: it restores the copy into an isolated database, brings it
// to legion-v28.13.1's schema with that release's own Store.Migrate, has the archived v28.13.1
// Dispatch import the copy's project's issues at their stored statuses, and reads which of the
// named cases the copy holds. A named case the copy lacks is added only by a writer of the earlier
// release; a case no writer of legion-v28.13.1 makes is refused, naming it and its writer.
func captureV87Copy(t *testing.T) earlyV87Databases {
	t.Helper()
	if os.Getenv(v87PrivateEnv) != "1" {
		t.Fatalf("the real-copy seed runs only where the run's evidence stays private (%s=1)", v87PrivateEnv)
	}
	t.Setenv("LEGION_E2E_COMPOSED_EARLY_PRIVATE", t.TempDir())
	dump := v87CopyPath(t)
	out := earlyV87Databases{
		daemon:   testdb.PlainDatabase(t, "legion_v87_copy"),
		dispatch: testdb.PlainDatabase(t, "dispatch_v87_copy"),
	}
	config, err := pgconn.ParseConfig(out.daemon)
	if err != nil || config.Database == "" {
		t.Fatal("the copy's isolated database has no name")
	}
	// The copy's own records, as the release that wrote them stored them: no statement of the
	// harness writes a row of it.
	composedPostgresTool(t, "pg_restore", out.daemon, "--no-owner", "--no-acl", "--no-comments", "--exit-on-error",
		"--dbname", config.Database, dump)
	v87Archive(t, "UNATTESTED", "TestComposedWorkflowsSealV87", out.daemon, out.dispatch, "", "migrate", "v87-00-copy-migrate.log")
	var migrated struct {
		Writer   string `json:"writer"`
		Newest   int64  `json:"newest"`
		Complete bool   `json:"complete"`
	}
	readV87Receipt(t, filepath.Join(composedEvidence(t), "v87-early-migrate.json"), &migrated)
	if !migrated.Complete || migrated.Writer != pausedV87Predecessor || migrated.Newest != 20261214234842 {
		t.Fatalf("legion-v28.13.1's own Store.Migrate did not bring the copy to its schema (newest %d)", migrated.Newest)
	}
	out.project = v87CopyProject(t, out.daemon)
	imported := importV87Copy(t, out)
	cases, states := v87CopyCensus(t, out)
	composedCapture(t, "v87-copy-census.json", map[string]any{"project": out.project, "imported": imported,
		"cases": cases, "claim_states": states, "private": true})
	var refused []string
	for _, named := range cases {
		if named.Key == "" && !named.ByEarlier {
			refused = append(refused, named.Case+" (written by "+named.Writer+")")
		}
	}
	// A copy of the daemon's database holds no planner's blocks (v87CopyCensus), and only the
	// planner before cybermonklabs/legion#6097 writes them, a release older than the schema the copy
	// is brought to first; so the list holds that case at least, and the route stops here until the
	// owner lets that writer into the copy.
	t.Fatalf("the real copy lacks named cases that no writer of legion-v28.13.1 makes: %s; see v87-copy-census.json", strings.Join(refused, ", "))
	return out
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

// v87CopyIssue is one issue of the copy's project as the daemon's records hold it: its key, its
// number, its title where the daemon holds the issue, the status and parent of the daemon's copy of
// Dispatch's issues, and whether the daemon holds it (so Legion does).
type v87CopyIssue struct {
	Key, Title, Status, Parent string
	Number                     int
	Legion                     bool
}

// importV87Copy starts the archived v28.13.1 Dispatch on the copy's Dispatch database, which that
// release's migrate created, and gives it each issue of the copy's project at the status the copy
// stores, through Dispatch's own routes as a person, in key order. Dispatch numbers each issue of a
// project in turn, so a number the copy holds no issue at is an issue of its own, which the import
// closes; it answers the number of issues it gave Dispatch.
func importV87Copy(t *testing.T, out earlyV87Databases) int {
	t.Helper()
	issues := v87CopyIssues(t, out)
	root, driver := os.Getenv("LEGION_E2E_COMPOSED_UNATTESTED_ROOT"), os.Getenv("LEGION_E2E_COMPOSED_UNATTESTED_DRIVER")
	board := newScratchDispatch(t, root, filepath.Join(filepath.Dir(driver), "bin", "dispatch"), out.dispatch, t.TempDir())
	board.natsURL, board.env = os.Getenv(liveNATSURLEnv), sharedScratchBroker().dispatchEnv()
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
		body := map[string]any{"project": out.project, "title": "Not in the copy", "spec": "Not in the copy.", "force": true}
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

// v87CopyCensus reads which named case of v-in-flight the copy holds, and the claim states it
// holds. A case of the early writers' forms is an issue of its phase whose current generation has
// runs and no plan rows; the two unattested plans and the planner's blocks are plans no record of a
// pre-plan copy holds.
func v87CopyCensus(t *testing.T, out earlyV87Databases) ([]v87NamedCase, []string) {
	t.Helper()
	conn, err := connectV87Database(t, out.daemon, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	ctx := t.Context()
	noPlan := func(phase, role string) string {
		var key string
		query := `select coalesce(min(i.key), '') from issues i where i.project = $1 and i.phase = $2
			and not exists (select 1 from issue_plans p where p.issue = i.key and p.generation = i.generation)`
		args := []any{out.project, phase}
		if role != "" {
			query += ` and exists (select 1 from claims c where c.issue = i.key and c.role = $3 and coalesce(c.session, '') <> '')
				and exists (select 1 from phases x where x.issue = i.key and x.role = $3 and x.entry > 0)`
			args = append(args, role)
		}
		if err := conn.QueryRow(ctx, query, args...).Scan(&key); err != nil {
			t.Fatalf("read the copy's %s issue: %v", phase, err)
		}
		return key
	}
	parent := noPlan("awaiting_children", "implementer")
	var child string
	if parent != "" {
		if err := conn.QueryRow(ctx, `select coalesce(min(key), '') from dispatch_issues where parent = $1 and status <> 'done'`, parent).Scan(&child); err != nil {
			t.Fatalf("read the copy's open child: %v", err)
		}
	}
	var plans int
	if err := conn.QueryRow(ctx, `select count(*) from issue_plans p join issues i on i.key = p.issue where i.project = $1`, out.project).Scan(&plans); err != nil {
		t.Fatalf("read the copy's stored plans: %v", err)
	}
	cases := []v87NamedCase{
		{Case: "legacy-implementing", Key: noPlan("implementing", "implementer"), Writer: preplanV87Writer},
		{Case: "legacy-reviewing", Key: noPlan("reviewing", "reviewer"), Writer: preplanV87Writer},
		{Case: "legacy-parent", Key: parent, Writer: preplanV87Writer},
		{Case: "held-early", Key: noPlan("held", "implementer"), Writer: preplanV87Writer},
		{Case: "open-child", Key: child, Writer: pausedV87Predecessor, ByEarlier: true},
		{Case: "already-done", Key: noPlan("done", ""), Writer: pausedV87Predecessor, ByEarlier: true},
		{Case: "admitted", Key: noPlan("admitted", ""), Writer: pausedV87Predecessor, ByEarlier: true},
		{Case: "waiting-person", Key: noPlan("awaiting_person", ""), Writer: pausedV87Predecessor, ByEarlier: true},
		{Case: "grandfathered-plan", Writer: pausedV87Predecessor, ByEarlier: true},
		{Case: "later-unattested", Writer: pausedV87Predecessor, ByEarlier: true},
		// The planner writes its blocks into the plan document, which Dispatch holds; a copy of the
		// daemon's database holds none.
		{Case: "planner-blocks", Writer: plannerV87Writer},
	}
	if plans != 0 {
		t.Fatalf("the copy stores %d plans, which this census cannot sort into the two unattested-plan cases", plans)
	}
	var states []string
	if err := conn.QueryRow(ctx, `select coalesce(array_agg(distinct state order by state), '{}') from claims where lower(project) = lower($1)`,
		out.project).Scan(&states); err != nil {
		t.Fatalf("read the copy's claim states: %v", err)
	}
	return cases, states
}

// The pinned writers of the two forms legion-v28.13.1 cannot write: the pre-plan writer and the
// planner before cybermonklabs/legion#6097.
const (
	preplanV87Writer = "0031d91331fc7f175b75e08c1b4aee00248d3620"
	plannerV87Writer = "a1d9a8204b6e00dbafd5e29ffbadbadb6c6b7de9"
)

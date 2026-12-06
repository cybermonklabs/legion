package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// mainIssueChildrenQuery is the children statement main runs, held here letter for letter as
// the oracle of the comparison below. It is a copy of the text this change replaced, not text
// built from the package's own constant: a statement built from that would move with it, and
// the two sides would agree however the rollup changed. parentDepthCap is written as the 32
// main spliced into it for the same reason.
const mainIssueChildrenQuery = `
		with recursive subtree as (
			select key as root, key, 1 as depth from issues where parent_key = $1
			union
			select s.root, i.key, s.depth + 1
			from issues i join subtree s on i.parent_key = s.key
			where s.depth < 32
		), rollup as (
			select s.root,
			       count(distinct s.key) as total,
			       count(distinct s.key) filter (where i.status = 'done') as done,
			       max(i.updated_at) as active_at
			from subtree s join issues i on i.key = s.key
			group by s.root
		)
		select c.key, c.title, c.status, r.done, r.total, r.active_at,
		       coalesce((select json_agg(json_build_object('url', l.url, 'kind', l.kind) order by l.url)
		                 from issue_external_links l where l.issue_key = c.key), '[]')
		from issues c join rollup r on r.root = c.key
		where c.parent_key = $1 order by c.key
	`

// issueChildrenFixture is a root with two children, one of which carries a subtree three levels
// deep holding a done issue and an issue with external links: the rollup counts, the newest
// updated_at and the links are each decided by a different row, so a wrong rollup shows. One
// child waits on two issues and holds no claim, the other is claimed and waits on nothing, so
// each of the two values a child now carries is decided by a different row as well.
type issueChildrenFixture struct {
	database *store.Store
	handler  http.Handler
	root     string
	// branch is the claimed child, with the subtree and the external links; leaf is the child
	// waiting on blockers, whose keys are blockers, sorted as the read answers them.
	branch   string
	leaf     string
	blockers []string
}

func newIssueChildrenFixture(t *testing.T) issueChildrenFixture {
	t.Helper()
	handler, database := newTestHandlerWithStore(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(title string, fields map[string]any) model.Issue {
		t.Helper()
		body := map[string]any{"project": "CORE", "title": title, "force": true}
		for name, value := range fields {
			body[name] = value
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[model.Issue](t, response)
	}
	root := create("Root", nil)
	branch := create("Branch", map[string]any{"parent": root.Key})
	grandchild := create("Grandchild", map[string]any{"parent": branch.Key})
	create("Great-grandchild", map[string]any{"parent": grandchild.Key})
	leaf := create("Leaf", map[string]any{"parent": root.Key})
	blockers := []string{create("First blocker", nil).Key, create("Second blocker", nil).Key}
	slices.Sort(blockers)
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+leaf.Key, map[string]any{
		"blocked_by": blockers,
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("block the leaf: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+branch.Key+"/claim",
		map[string]any{}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("claim the branch: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+branch.Key, map[string]any{
		"external_links": []map[string]string{
			{"url": "https://github.com/owner/repo/pull/12", "kind": "github_pr"},
			{"url": "https://github.com/owner/repo/pull/7", "kind": "github_pr"},
		},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("link the branch: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+grandchild.Key, map[string]string{
		"status": "done",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close the grandchild: status=%d body=%s", response.Code, response.Body.String())
	}
	return issueChildrenFixture{
		database: database, handler: handler, root: root.Key,
		branch: branch.Key, leaf: leaf.Key, blockers: blockers,
	}
}

// issueChildrenRows runs one children statement and returns the values of the first columns of
// each row as text, one string per row in the order the statement gave them, which is how the
// two statements' answers are compared here. The children statement answers three columns
// main's did not — the child's needs, the array of the keys it waits on, and the two of its
// claim, claimed_by and claimed_at — so the comparison takes the columns both answer and the
// test below checks the new ones against the read itself.
func issueChildrenRows(t *testing.T, database *store.Store, statement, key string, columns int) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, key)
	if err != nil {
		t.Fatalf("run the children statement: %v", err)
	}
	defer rows.Close()
	read := []string{}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("read a child row: %v", err)
		}
		if len(values) < columns {
			t.Fatalf("a child row answered %d columns, fewer than the %d compared: %v", len(values), columns, values)
		}
		read = append(read, fmt.Sprint(values[:columns]...))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the children: %v", err)
	}
	return read
}

// The children statement answers, row for row and in the same order, what main's statement
// answered over the same issues: the same subtree counts, the same newest updated_at and the
// same external links. A leaf with no descendant is read as well as a branch with a subtree,
// because the walk now carries the columns the rollup counts. The needs and the claim this
// statement adds are the three columns past main's seven, the needs array and the claim's two,
// which the issue read's own test checks.
func TestTheIssueChildrenAnswerWhatMainsStatementDid(t *testing.T) {
	t.Parallel()
	fixture := newIssueChildrenFixture(t)
	const mainColumns = 7
	want := issueChildrenRows(t, fixture.database, mainIssueChildrenQuery, fixture.root, mainColumns)
	if len(want) != 2 {
		t.Fatalf("main's children statement answered %v; want the branch and the leaf", want)
	}
	if got := issueChildrenRows(t, fixture.database, issueChildrenStatement, fixture.root, mainColumns); !slices.Equal(got, want) {
		t.Fatalf("the children statement answered\n%v\nwant main's rows\n%v", got, want)
	}
}

// Every read the children statement makes is keyed, each issue it reads is reached through
// issues_parent_key, and no read of an issue goes by its own key. Joining the walk's keys back
// to issues for their status and updated_at is that second read: on a database with issues in
// it the planner has no estimate of a recursive CTE's size, so it hashes the whole table under
// a node that carries no index condition rather than key one issues_pkey lookup per walked
// key, and on a fixture this small it keys them and the whole-table read hides. Naming the
// index holds the statement to one read of each issue either way.
func TestTheIssueChildrenReadEveryIssueThroughTheParentIndex(t *testing.T) {
	t.Parallel()
	fixture := newIssueChildrenFixture(t)
	plan := planWithoutSeqScans(t, fixture.database, issueChildrenStatement, fixture.root)
	if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
		t.Errorf("the children statement reads %v, which no index serves:\n%s", unkeyed, plan)
	}
	// Every scan of the plan reads through an index that leads with the column the scan is
	// keyed on; a scan carrying no condition at all is the check above's to name.
	explaintest.NewIndexKeys(fixture.database.Pool).RequireIndexKeyed(t, plan,
		explaintest.AnyIndex, "the children statement", explaintest.CondOptional)
	const index = "issues_parent_key"
	walked := false
	for _, scan := range explaintest.IndexScans(t, plan) {
		switch scan.Index {
		case index:
			walked = true
		case "issues_pkey":
			t.Errorf("the children statement reads %s, a second read of an issue the walk already read:\n%s", scan, plan)
		}
	}
	if !walked {
		t.Errorf("the children statement reads no issue through %s:\n%s", index, plan)
	}
}

// At a cut, issues is the view asof.Bind puts in the table's place, which builds each issue from
// its events, and no index serves the view's parent_key. The children statement at a cut
// computes that view at most once for each level of its walk, never once for each issue it walks,
// and answers what the statement at the present answers, since nothing is written after the cut.
// The fixture gets nine more issues under the branch, so the walk reads thirteen issues over
// three levels; the present statement bound to the same cut, whose fenced lookup computes the
// view once for each walked issue, is the control the check must fail.
func TestTheIssueChildrenAtACutComputeTheIssuesViewOnceALevel(t *testing.T) {
	t.Parallel()
	fixture := newIssueChildrenFixture(t)
	for number := 1; number <= 9; number++ {
		if response := dispatchRequest(t, fixture.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "CORE", "title": fmt.Sprintf("Sibling %d of the grandchild", number), "parent": fixture.branch, "force": true,
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create sibling %d of the grandchild: status=%d body=%s", number, response.Code, response.Body.String())
		}
	}
	// Each write above answered before the cut is read, and each event's created_at is the start
	// of its write's transaction, so the cut is after every event; no write follows the cut, so
	// the test waits for no clock to pass it.
	cut := databaseCut(t, fixture.database)
	ctx := t.Context()
	bind := func(name, statement string) string {
		t.Helper()
		bound, err := asof.Bind(statement, cut)
		if err != nil {
			t.Fatalf("bind %s to the cut %s: %v", name, cut, err)
		}
		return bound
	}
	atCut := bind("the children statement at a cut", issueChildrenStatementAt(asof.WithCut(ctx, cut)))
	control := bind("the present children statement", issueChildrenStatement)

	const mainColumns = 7
	want := issueChildrenRows(t, fixture.database, issueChildrenStatement, fixture.root, mainColumns)
	if len(want) != 2 {
		t.Fatalf("the present children statement answered %v; want the branch and the leaf", want)
	}
	if got := issueChildrenRows(t, fixture.database, atCut, fixture.root, mainColumns); !slices.Equal(got, want) {
		t.Fatalf("the children statement at the cut answered\n%v\nwant the present statement's rows\n%v", got, want)
	}

	const subject, controlSubject = "the children statement at the cut", "the present children statement bound to the cut"
	plan := explaintest.AnalyzedPlanUnder(t, ctx, fixture.database.Pool, atCut, nil, fixture.root)
	t.Logf("%s, each node's loops and its rows a loop:\n%s", subject, issueChildrenPlanLines(explaintest.Nodes(t, plan)))
	requireIssuesComputedOnceALevel(t, subject, plan)

	controlPlan := explaintest.AnalyzedPlanUnder(t, ctx, fixture.database.Pool, control, nil, fixture.root)
	t.Logf("%s, each node's loops and its rows a loop:\n%s", controlSubject, issueChildrenPlanLines(explaintest.Nodes(t, controlPlan)))
	explaintest.RequireControlFails(t, controlSubject, "the control",
		"a view computed once for each walked issue from one computed once a level", controlPlan,
		func(tb testing.TB) { requireIssuesComputedOnceALevel(tb, controlSubject, controlPlan) })
}

// requireIssuesComputedOnceALevel holds plan, the explained children statement that subject
// names, to computing issues at most once for each level of its walk. Bound to a cut, issues is
// the view asof.Bind puts in the table's place, which reads the table issues and builds each of
// its rows from that issue's events, so each run of a scan of the table is one computation of the
// view. The walk's levels are the runs of its recursive term, the second child of its Recursive
// Union: PostgreSQL runs the term once over each level the walk has reached, the last run finding
// no next level, and the term's own loops count those runs wherever the plan puts the work table
// under it. No scan of issues under the term may run more times than the term does; a scan that
// runs once for each walked issue runs as many times as the walk holds issues, which a walk with
// more issues than levels shows. A plan with no recursive walk, or with none that reads issues
// under its term, fails as well, since the check would hold nothing of it.
func requireIssuesComputedOnceALevel(t testing.TB, subject string, plan json.RawMessage) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	children := explaintest.Children(nodes)
	lines := issueChildrenPlanLines(nodes)
	walks := 0
	for at, node := range nodes {
		if node.Type != "Recursive Union" {
			continue
		}
		walks++
		if len(children[at]) != 2 {
			t.Errorf("%s runs a Recursive Union of %d children, want its two terms:\n%s", subject, len(children[at]), lines)
			continue
		}
		term := children[at][1]
		levels := nodes[term].Loops
		reads := 0
		for _, under := range explaintest.Subtree(nodes, term) {
			scan := nodes[under]
			if scan.Relation != "issues" {
				continue
			}
			reads++
			if scan.Loops > levels {
				t.Errorf("%s computes issues at %s (%s) %g times over a walk of %g levels, more than once a level:\n%s",
					subject, scan, scan.Alias, scan.Loops, levels, lines)
			}
		}
		if reads == 0 {
			t.Errorf("%s reads no issue under its walk's recursive term:\n%s", subject, lines)
		}
	}
	if walks != 1 {
		t.Errorf("%s runs %d recursive walks, want the one of the subtree:\n%s", subject, walks, lines)
	}
}

// issueChildrenPlanLines is nodes, explaintest.Nodes' answer, one a line, each indented under the
// node it is directly under: its type, its kind of join, the relation, index or CTE it reads under
// the name the statement gives it, the subplan it begins, how many times it ran and the rows each
// run answered on average. It is what a test of how often a node runs logs, the loops being what
// explaintest.Outline leaves out.
func issueChildrenPlanLines(nodes []explaintest.Node) string {
	depths := make([]int, len(nodes))
	lines := make([]string, len(nodes))
	for at, node := range nodes {
		if node.Parent >= 0 {
			depths[at] = depths[node.Parent] + 1
		}
		line := strings.Repeat("  ", depths[at]) + node.String()
		if node.JoinType != "" {
			line += " (" + node.JoinType + " join)"
		}
		if node.Alias != "" {
			line += " " + node.Alias
		}
		if node.SubplanName != "" {
			line += " [" + node.SubplanName + "]"
		}
		lines[at] = line + fmt.Sprintf(": %g loops, %g rows a loop", node.Loops, node.Rows)
	}
	return strings.Join(lines, "\n")
}

// Each child of the issue read carries what it waits on and who holds it: the child waiting on
// two issues answers their keys sorted as `needs` and no claim, the claimed child answers the
// claim and no `needs`, and both answers are what that child's own issue read gives — the
// elements of its `blocked_by` and its `claim` — so the page reads a child as it reads an issue.
// A child with nothing to say for either leaves the field out rather than sending it empty.
func TestTheIssueChildrenCarryWhatBlocksThemAndWhoHoldsThem(t *testing.T) {
	t.Parallel()
	fixture := newIssueChildrenFixture(t)
	children := map[string]model.IssueChild{}
	for _, child := range readIssueChildren(t, fixture.handler, fixture.root) {
		children[child.Key] = child
	}
	if len(children) != 2 {
		t.Fatalf("the root answered %d children, want the branch and the leaf", len(children))
	}

	blocked := children[fixture.leaf]
	if !slices.Equal(blocked.Needs, fixture.blockers) {
		t.Errorf("the blocked child's needs = %v, want %v", blocked.Needs, fixture.blockers)
	}
	if blocked.Claim != nil {
		t.Errorf("the blocked child's claim = %#v, want none: nobody claimed it", blocked.Claim)
	}

	claimed := children[fixture.branch]
	if claimed.Needs != nil {
		t.Errorf("the claimed child's needs = %v, want none: it waits on nothing", claimed.Needs)
	}
	if claimed.Claim == nil || claimed.Claim.Actor.Kind != "user" || claimed.Claim.Actor.ID != "alice" {
		t.Fatalf("the claimed child's claim = %#v, want alice's", claimed.Claim)
	}

	for _, child := range []model.IssueChild{blocked, claimed} {
		own := readTestIssue(t, fixture.handler, child.Key)
		if !slices.Equal(child.Needs, own.BlockedBy) {
			t.Errorf("%s needs %v as a child and is blocked by %v as an issue", child.Key, child.Needs, own.BlockedBy)
		}
		if !reflect.DeepEqual(child.Claim, own.Claim) {
			t.Errorf("%s is claimed by %#v as a child and %#v as an issue", child.Key, child.Claim, own.Claim)
		}
	}

	response := dispatchRequest(t, fixture.handler, http.MethodGet, "/api/v1/issues/"+fixture.root, nil, "alice")
	fields := map[string]map[string]json.RawMessage{}
	for _, child := range decodeBody[struct {
		Children []map[string]json.RawMessage `json:"children"`
	}](t, response).Children {
		var key string
		if err := json.Unmarshal(child["key"], &key); err != nil {
			t.Fatalf("read a child's key: %v", err)
		}
		fields[key] = child
	}
	if _, sent := fields[fixture.leaf]["claim"]; sent {
		t.Errorf("the unclaimed child sends claim %s, want the field left out", fields[fixture.leaf]["claim"])
	}
	if _, sent := fields[fixture.branch]["needs"]; sent {
		t.Errorf("the child waiting on nothing sends needs %s, want the field left out", fields[fixture.branch]["needs"])
	}
	if _, sent := fields[fixture.leaf]["blocked_by"]; sent {
		t.Errorf("a child sends blocked_by %s, which is the issue's own name and no child's", fields[fixture.leaf]["blocked_by"])
	}
}

// readIssueChildren is the children of key's issue read.
func readIssueChildren(t *testing.T, handler http.Handler, key string) []model.IssueChild {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Children []model.IssueChild `json:"children"`
	}](t, response).Children
}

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

	"github.com/sjawhar/envoy/internal/dispatch/access"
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
func issueChildrenRows(t *testing.T, database *store.Store, statement string, columns int, args ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, args...)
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
	want := issueChildrenRows(t, fixture.database, mainIssueChildrenQuery, mainColumns, fixture.root)
	if len(want) != 2 {
		t.Fatalf("main's children statement answered %v; want the branch and the leaf", want)
	}
	if got := issueChildrenRows(t, fixture.database, issueChildrenForViewer, mainColumns, fixture.root, coreChildViewer()); !slices.Equal(got, want) {
		t.Fatalf("the children statement answered\n%v\nwant main's rows\n%v", got, want)
	}
}

// The walk must use the parent index without reading a walked child again by key. The one
// issues_pkey lookup permitted here is for a blocker named by an issue_links target.
func TestTheIssueChildrenReadEveryIssueThroughTheParentIndex(t *testing.T) {
	t.Parallel()
	fixture := newIssueChildrenFixture(t)
	plan := planWithoutSeqScans(t, fixture.database, issueChildrenForViewer, fixture.root, coreChildViewer())
	if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
		t.Errorf("the children statement reads %v, which no index serves:\n%s", unkeyed, plan)
	}
	// Every scan of the plan reads through an index that leads with the column the scan is
	// keyed on; a scan carrying no condition at all is the check above's to name.
	explaintest.NewIndexKeys(fixture.database.Pool).RequireIndexKeyed(t, plan,
		explaintest.AnyIndex, "the children statement", explaintest.CondOptional)
	requireChildrenIssueScans(t, plan)

	const answer = `issues i join rollup r on r.root = i.key`
	control := strings.Replace(issueChildrenForViewer, answer, answer+`
		join lateral (select key from issues walked where walked.key = i.key offset 0) second_read on true`, 1)
	if control == issueChildrenForViewer {
		t.Fatal("the control did not add a second read of a walked child")
	}
	controlPlan := planWithoutSeqScans(t, fixture.database, control, fixture.root, coreChildViewer())
	explaintest.RequireControlFails(t, "a second read of a walked child", "the control",
		"the blocker lookup from a second read of a walked child", controlPlan,
		func(tb testing.TB) { requireChildrenIssueScans(tb, controlPlan) })
}

func requireChildrenIssueScans(t testing.TB, plan json.RawMessage) {
	t.Helper()
	const index = "issues_parent_key"
	walked, blocker := false, false
	for _, scan := range explaintest.IndexScans(t, plan) {
		switch scan.Index {
		case index:
			walked = true
		case "issues_pkey":
			if strings.Contains(scan.Cond, "l.target_key") {
				blocker = true
			} else {
				t.Errorf("the children statement reads %s by %s, not a blocker target:\n%s", scan, scan.Cond, plan)
			}
		}
	}
	if !walked {
		t.Errorf("the children statement reads no issue through %s:\n%s", index, plan)
	}
	if !blocker {
		t.Errorf("the children statement reads no blocker through issues_pkey keyed by l.target_key:\n%s", plan)
	}
}

func coreChildViewer() []byte {
	return access.VisibilityArgument(model.Viewer{Sees: []string{"CORE"}})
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

func TestIssueChildrenHidePrivateBlockerDetails(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	root := createInteractionIssue(t, handler, "OPEN", "Public parent", "Parent notes")
	private := createInteractionIssue(t, handler, "VAULT", "Private blocker title", "Private notes")
	post := func(body map[string]any) model.Issue {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue: %d %s", response.Code, response.Body.String())
		}
		return decodeBody[model.Issue](t, response)
	}
	public := post(map[string]any{"project": "OPEN", "title": "Public blocker title"})
	child := post(map[string]any{"project": "OPEN", "title": "Public child", "parent": root.Key,
		"blocked_by": []string{private.Key, public.Key}})
	seedExec(t, database, "make blocker project private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	privateRow := readTestIssue(t, handler, private.Key)
	visible := model.IssueBlocker{Key: public.Key, Title: "Public blocker title", Status: public.Status}
	hidden := model.IssueBlocker{Key: private.Key, Title: "Private blocker title", Status: privateRow.Status}
	cut := databaseCut(t, database)
	v1 := "/api/v1/issues/" + root.Key
	v2 := "/api/v2/issues/" + root.Key + "?include=children"
	for _, path := range []string{v1, withAsOf(t, v1, cut), v2} {
		for _, viewer := range []struct {
			login string
			want  []model.IssueBlocker
		}{
			{"alice", []model.IssueBlocker{visible, hidden}},
			{"bob", []model.IssueBlocker{visible}},
		} {
			t.Run(path+"/"+viewer.login, func(t *testing.T) {
				response := dispatchRequest(t, handler, http.MethodGet, path, nil, viewer.login)
				if response.Code != http.StatusOK {
					t.Fatalf("read issue: %d %s", response.Code, response.Body.String())
				}
				got := decodeBody[struct {
					Children []model.IssueChild `json:"children"`
				}](t, response).Children
				if len(got) != 1 || got[0].Key != child.Key {
					t.Fatalf("children = %+v, want only %s", got, child.Key)
				}
				if want := []string{public.Key, private.Key}; !slices.Equal(got[0].Needs, want) {
					t.Errorf("child needs = %v, want %v", got[0].Needs, want)
				}
				if !slices.Equal(got[0].Blockers, viewer.want) {
					t.Errorf("child blocker details = %+v, want %+v", got[0].Blockers, viewer.want)
				}
			})
		}
	}
	t.Run("historical oracle requires blocker sight", func(t *testing.T) {
		// The reference walk may differ, but the common blocker lookup must never be unscoped.
		query := boundAtCut(t, mainCutIssueChildren, cut)
		viewer := access.VisibilityArgument(model.Viewer{Sees: []string{"OPEN"}})
		rows, err := database.Pool.Query(t.Context(), query, root.Key, viewer)
		if err != nil {
			t.Fatalf("read historical child oracle with project sight: %v", err)
		}
		defer rows.Close()
		got, err := scanIssueChildren(rows)
		if err != nil {
			t.Fatalf("scan historical child oracle: %v", err)
		}
		if len(got) != 1 || !slices.Equal(got[0].Blockers, []model.IssueBlocker{visible}) {
			t.Errorf("historical child oracle returned %+v, want only public blocker details", got)
		}
	})
	// V2 detail has no historical contract; the historical child statement is exercised via V1.
	for _, login := range []string{"alice", "bob"} {
		response := dispatchRequest(t, handler, http.MethodGet, withAsOf(t, v2, cut), nil, login)
		if response.Code != http.StatusBadRequest || strings.Contains(response.Body.String(), hidden.Title) {
			t.Errorf("v2 historical read as %s: %d %s, want a refusal without blocker details", login, response.Code, response.Body.String())
		}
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

package api

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func TestNodeReadDescendantPlanIntegration(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "TPLN")
	root := createAtCutIssue(t, handler, "TPLN", "Root plan", nil)
	child := createAtCutIssue(t, handler, "TPLN", "Child plan", map[string]any{"parent": root})
	grand := createAtCutIssue(t, handler, "TPLN", "Grandchild plan", map[string]any{"parent": child})
	closed := createAtCutIssue(t, handler, "TPLN", "Closed plan", map[string]any{"parent": root})

	parentLink := func(issue, id string) string { return "dispatch://" + issue + "/artifact/plan-md#b-" + id }
	grandPlan := createIssueDocument(t, handler, grand, "plan.md", fmt.Sprintf(`:::plan_task{#same}
Grandchild's shared task.
:::

:::plan_task{#cycle-a needs=%q}
One end of the cycle.
:::

:::plan_task{#cycle-b needs=%q}
The other end of the cycle.
:::
`, parentLink(grand, "cycle-b"), parentLink(grand, "cycle-a")))
	childPlan := createIssueDocument(t, handler, child, "plan.md", `:::plan_task{#same}
Child's shared task.
:::

:::plan_task{#overtaken}
This branch of work is overtaken.
:::
`)
	var rootWords strings.Builder
	rootWords.WriteString(`:::plan_task{#same}
Root's shared task.
:::

:::plan_role{#prober type="testing" model="test-model"}
Probe the Plan.
:::
`)
	for n := range 52 {
		fmt.Fprintf(&rootWords, "\n:::plan_task{#padding-%02d}\nIndependent task %d.\n:::\n", n, n)
	}
	rootPlan := createIssueDocument(t, handler, root, "plan.md", rootWords.String())
	closedPlan := createIssueDocument(t, handler, closed, "plan.md", ":::plan_task{#done-task}\nFinished descendant task.\n:::\n")
	seedExec(t, database, "close the finished issue", `update issues set status='done',closed_at=statement_timestamp() where key=$1`, closed)
	rootRef := qmArtifactRefKey(t, database, rootPlan.ID)
	childRef := qmArtifactRefKey(t, database, childPlan.ID)
	grandRef := qmArtifactRefKey(t, database, grandPlan.ID)
	closedRef := qmArtifactRefKey(t, database, closedPlan.ID)
	seedExec(t, database, "record two schema-24 cross-issue plan links", `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		values ($1::uuid, 'same', $2, 'block', $3, 'needs', 1),
		       ($4::uuid, 'same', $3, 'block', $5, 'needs', 1)`,
		rootPlan.ID, rootRef+"#same", childRef+"#same", childPlan.ID, grandRef+"#same")
	seedExec(t, database, "mark the superseded task overtaken", `update graph_nodes set state='overtaken' where kind='block' and id=$1`, childRef+"#overtaken")

	type projectedNode struct {
		ID           string   `json:"id"`
		Issue        string   `json:"issue"`
		BlockID      string   `json:"block_id"`
		Supertag     string   `json:"supertag"`
		State        string   `json:"state"`
		PlanPosition *int     `json:"plan_position"`
		PlanStart    *int     `json:"plan_start"`
		PlanDone     *int     `json:"plan_done"`
		PlanCycle    []string `json:"plan_cycle"`
		Document     *struct {
			ArtifactID string `json:"artifact_id"`
			Version    int    `json:"version"`
		} `json:"document"`
	}
	type projectedPage struct {
		View   string                        `json:"view"`
		Nodes  []projectedNode               `json:"nodes"`
		Tuples []displaymodel.IssueTreeTuple `json:"tuples"`
		Cursor *string                       `json:"cursor"`
	}
	base := "/api/v2/issues/" + root + "/tree?"
	q := url.Values{"view": {"plan"}}
	var all []projectedNode
	var needs []displaymodel.IssueTreeTuple
	for page := 0; ; page++ {
		if page >= 5 {
			t.Fatal("the fixture's Plan cursor did not end")
		}
		read, _ := readAsAlice[projectedPage](t, handler, base+q.Encode())
		if read.View != "plan" {
			t.Fatalf("tree returned the wrong view: %q", read.View)
		}
		all = append(all, read.Nodes...)
		needs = append(needs, read.Tuples...)
		if read.Cursor == nil {
			if page == 0 {
				t.Fatal("the Plan fixture has more than one page but returned no cursor")
			}
			break
		}
		q.Set("cursor", *read.Cursor)
	}
	byID := make(map[string]projectedNode, len(all))
	var shared []string
	for _, node := range all {
		if _, dup := byID[node.ID]; dup {
			t.Fatalf("Plan returned node %q twice", node.ID)
		}
		byID[node.ID] = node
		if node.BlockID == "same" {
			shared = append(shared, node.ID)
		}
	}
	wantShared := []string{grandRef + "#same", childRef + "#same", rootRef + "#same"}
	if !slices.Equal(shared, wantShared) {
		t.Fatalf("Plan's shared IDs are %v, want needs-first %v", shared, wantShared)
	}
	for n := 1; n < len(wantShared); n++ {
		from, to := wantShared[n], wantShared[n-1]
		if !slices.ContainsFunc(needs, func(link displaymodel.IssueTreeTuple) bool {
			return link.Kind == "needs" && link.From.ID == from && link.To.ID == to
		}) {
			t.Errorf("Plan omitted the cross-issue needs edge from %s to %s", from, to)
		}
	}
	for _, want := range []struct{ id, owner, doc string }{
		{wantShared[0], grand, grandPlan.ID}, {wantShared[1], child, childPlan.ID}, {wantShared[2], root, rootPlan.ID},
	} {
		node := byID[want.id]
		if node.Issue != want.owner || node.Document == nil || node.Document.ArtifactID != want.doc || node.Document.Version != 1 || node.PlanPosition == nil {
			t.Errorf("task %s lost its own issue, plan document, version or position: %+v", want.id, node)
		}
	}
	for _, key := range []string{child, grand} {
		node := byID[key]
		if node.PlanStart == nil || node.PlanDone == nil || *node.PlanStart >= *node.PlanDone {
			t.Errorf("issue %s does not have distinct ordered plan halves: %+v", key, node)
		}
	}
	cycle := []string{grandRef + "#cycle-a", grandRef + "#cycle-b"}
	for _, id := range cycle {
		node := byID[id]
		if !slices.Equal(node.PlanCycle, cycle) {
			t.Errorf("task %s cycle=%v, want %v", id, node.PlanCycle, cycle)
		}
	}
	for _, id := range []string{rootRef + "#prober", childRef + "#overtaken", closedRef + "#done-task"} {
		node, found := byID[id]
		if !found || node.PlanPosition != nil {
			t.Errorf("Plan must keep %s without scheduling it: %+v", id, node)
		}
	}

	served := httptest.NewServer(handler)
	t.Cleanup(served.Close)
	cli := runDispatchCLI(t, served.URL, "read", "--issue", root, "--view", "plan")
	if cli.code != 0 {
		t.Fatalf("read Plan from the CLI: %s", cli)
	}
	var wantTasks, gotTasks []string
	for _, node := range all {
		if node.BlockID != "" {
			wantTasks = append(wantTasks, node.Issue+" · "+node.BlockID)
		}
	}
	for line := range strings.SplitSeq(cli.stdout, "\n") {
		before, after, ok := strings.Cut(line, " · ")
		if !ok {
			continue
		}
		_, owner, ok := strings.Cut(before, " ")
		if !ok || owner == "" {
			t.Fatalf("CLI has no owning issue on task line %q", line)
		}
		id := strings.FieldsFunc(after, func(r rune) bool { return r == ':' || r == ' ' })
		if len(id) == 0 {
			t.Fatalf("CLI has no block id on task line %q", line)
		}
		gotTasks = append(gotTasks, owner+" · "+id[0])
	}
	if !slices.Equal(gotTasks, wantTasks) {
		t.Errorf("CLI and HTTP task order differ:\nCLI  %v\nHTTP %v\n%s", gotTasks, wantTasks, cli)
	}
}

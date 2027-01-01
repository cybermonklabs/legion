package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestTheCapCountsIssuesAndAParentWaitsForItsChildrenLive(t *testing.T) {
	t.Parallel()
	const cap = 2
	const consumer = "join"
	ctx := t.Context()
	natsURL := testnats.URL(t)
	github := blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.AdmissionCap = cap
	cfg.Gates.Design = config.DesignGateOff.Steps()
	listener := httptest.NewServer(newNoticeListener())
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatchCall(t, board.base, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": cfg.Project, "name": "Issue capacity and delegation"}, nil)
	dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/"+cfg.Project,
		map[string]string{"default_repository": liveRepo}, nil)
	root := createBlockersIssue(t, board.base, cfg.Project, "Parent of two delegated tasks", "", nil)
	first := createBlockersIssue(t, board.base, cfg.Project, "First child", root, nil)
	second := createBlockersIssue(t, board.base, cfg.Project, "Second child", root, nil)
	returning := createBlockersIssue(t, board.base, cfg.Project, "Returning task", "", []string{first})
	for _, child := range []string{first, second} {
		setDispatchStatus(t, board.base, child, "backlog")
	}
	for _, key := range []string{root, returning} {
		setDispatchStatus(t, board.base, key, "in_progress")
	}

	client := typedPlanDispatchClient(t, cfg)
	check := func(id string, needs ...string) dispatch.WorkflowTask {
		return dispatch.WorkflowTask{ID: id, Type: "testing", Role: "tester", Agent: "tester",
			Needs: append([]string{}, needs...), Merges: new(false)}
	}
	delegate := func(id, child string) dispatch.WorkflowTask {
		return dispatch.WorkflowTask{ID: id, Type: "implementation", Role: "implementer",
			ChildIssue: child, Needs: []string{}, Merges: new(false)}
	}
	selectPlan := func(key string, tasks ...dispatch.WorkflowTask) {
		t.Helper()
		if _, err := client.PutTaskPlan(ctx, key, workflow.PlanID(key, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
		}); err != nil {
			t.Fatalf("select native plan for %s: %v", key, err)
		}
	}
	selectPlan(root, delegate("first", first), delegate("second", second), check(consumer, "first", "second"))
	for _, key := range []string{first, second, returning} {
		selectPlan(key, check("check"))
	}

	// Both architects already have a session. A first architect launch itself needs an admission slot.
	var previous previousRun
	for _, key := range []string{root, returning} {
		row, err := client.IssueRow(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		issue := runningRoot(key, phase.Testing)
		issue.Title, issue.Rank, issue.LastDispatchSeq = row.Title, row.Rank, row.LastSeq
		issue.Status, issue.DispatchStatus = row.Status, row.Status
		previous.issues = append(previous.issues, issue)
		architect := previousClaim(t, cfg, key, key, claim.RoleArchitect, supervise.StateQueued)
		architect.ServingGeneration = issue.Generation
		previous.claims = append(previous.claims, architect)
	}
	putPreviousRun(t, cfg, previous)
	local, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(local.Close)
	// Child admission uses the retained root's approved spec even with design prompts disabled.
	if err := store.Transact(ctx, local.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutGate(ctx, tx, record.DesignGate{
			Issue: root, ArtifactID: "previously-approved-spec", LatestVersion: 1,
			ApprovedVersion: new(1), EverOpened: true,
		})
	}); err != nil {
		t.Fatalf("seed the parent's approved gate: %v", err)
	}

	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.githubAPI, o.workflowTokens = github, &workflowTokenRecorder{}
	d := startDaemon(t, cfg, o)
	launched := func(key string) bool {
		return slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool {
			return call.Spec.Issue == key && call.Spec.Role == claim.RoleTester
		})
	}
	requireWaitingParent := func(when string) {
		t.Helper()
		join := typedPlanSlot(t, readTypedPlan(t, client, root), consumer)
		if join.Ready || join.LaunchReady || join.Attempt != "" || launched(root) {
			t.Fatalf("parent task can run %s, before both verified child closes: %+v", when, join)
		}
	}

	t.Log("two live trees without slot holders")
	state, _ := settled(t, d, "show both retained trees", func(s api.State) bool {
		return slices.Contains(s.Admission.Trees, root) && slices.Contains(s.Admission.Trees, returning)
	})
	trees := slices.Sorted(slices.Values([]string{root, returning}))
	if state.Admission.Cap != cap || !slices.Equal(slices.Sorted(slices.Values(state.Admission.Trees)), trees) ||
		len(holders(state)) != 0 || state.Issues[root].Tree != root || state.Issues[returning].Tree != returning {
		t.Fatalf("initial admission = %+v, want the two live trees %v with no slots and cap %d", state.Admission, trees, cap)
	}
	requireWaitingParent("with both children in backlog")

	t.Log("two children in one tree fill the cap")
	for _, key := range []string{first, second} {
		setDispatchStatus(t, board.base, key, "todo")
	}
	state, _ = settled(t, d, "start both children's own tasks", func(s api.State) bool {
		return launched(first) && launched(second) && s.Issues[first].Slot != nil && s.Issues[second].Slot != nil
	})
	children := slices.Sorted(slices.Values([]string{first, second}))
	if !slices.Equal(holders(state), children) || !slices.Equal(slices.Sorted(slices.Values(state.Admission.Trees)), trees) ||
		state.Issues[first].Tree != root || state.Issues[second].Tree != root || state.Issues[root].Slot != nil {
		t.Fatalf("admission = %+v, want %v occupying distinct slots in %s's tree and the same two live trees %v",
			state.Admission, children, root, trees)
	}
	if state.Issues[first].Slot.Index == state.Issues[second].Slot.Index {
		t.Fatalf("both children have slot %d", state.Issues[first].Slot.Index)
	}
	requireWaitingParent("with both children running")

	t.Log("an eligible returning task waits while the two children hold the cap")
	dispatchCall(t, board.base, http.MethodPatch, "/api/v1/issues/"+returning,
		map[string]any{"blocked_by": []string{}}, nil)
	view := readTypedPlan(t, client, returning)
	if view.Status != "in_progress" || !view.Admission.Eligible || !typedPlanSlot(t, view, "check").Ready {
		t.Fatalf("returning work never became eligible: status=%s admission=%+v tasks=%+v", view.Status, view.Admission, view.Tasks)
	}
	state, _ = settled(t, d, "judge the returned issue after its blocker was removed", func(s api.State) bool {
		return blockedBy(s, returning) == nil &&
			(s.Issues[returning].Slot != nil ||
				s.Admission.Rank != nil && s.Admission.Rank.Unread == nil && slices.Contains(s.Admission.Waiting, returning))
	})
	var takesSlot bool
	if err := local.Pool().QueryRow(ctx, `select
		exists (select 1 from admission_slot_reservations where issue = $1) or
		exists (select 1 from slots where issue = $1)`, returning).Scan(&takesSlot); err != nil {
		t.Fatalf("read the returning issue's slot and reservation: %v", err)
	}
	if takesSlot || state.Issues[returning].Slot != nil || launched(returning) || !slices.Equal(holders(state), children) {
		t.Fatalf("returning %s started at a full cap: admission = %+v, has slot or reservation = %t, want only %v active",
			returning, state.Admission, takesSlot, children)
	}
	if line := state.Issues[returning].WaitingLine; line == nil || line.Kind != "returning" {
		t.Fatalf("returning %s has no returning place in /state: %+v", returning, line)
	}

	t.Log("backlog frees a slot, and the parent starts only after both verified closes")
	setDispatchStatus(t, board.base, first, "backlog")
	state, _ = settled(t, d, "give the parked child's slot to the returned task", func(s api.State) bool {
		return s.Issues[first].Status == "backlog" && s.Issues[first].Slot == nil &&
			s.Issues[returning].Slot != nil && launched(returning)
	})
	if state.Issues[root].Slot != nil || state.Issues[second].Slot == nil || slices.Contains(state.Admission.Waiting, returning) {
		t.Fatalf("unexpected admission after parking %s: %+v", first, state.Admission)
	}
	requireWaitingParent("after the first child gave its slot back")
	setDispatchStatus(t, board.base, second, "backlog")
	state, _ = settled(t, d, "free the second parked child's slot", func(s api.State) bool {
		return s.Issues[second].Status == "backlog" && s.Issues[second].Slot == nil
	})
	if !slices.Equal(holders(state), []string{returning}) {
		t.Fatalf("admission after both children parked = %+v, want %s alone", state.Admission, returning)
	}
	requireWaitingParent("with both slots released by the parked children")

	merges := make([]scratchProtectedMerge, 0, len(children))
	for _, key := range children {
		task := typedPlanSlot(t, readTypedPlan(t, client, key), "check")
		if task.Key == "" {
			t.Fatalf("native check of %s has no task key for its delivery", key)
		}
		merges = append(merges, scratchProtectedMerge{issue: key, taskKey: task.Key})
	}
	recordScratchProtectedMerges(t, board.database, merges...)
	closeChild := func(key string) {
		t.Helper()
		testwait.Eventually(t, "verified close of "+key, func() bool {
			before := readTypedPlan(t, client, key)
			record, err := client.RequestClose(ctx, key, dispatch.CloseRequest{
				RequestID: uuid.NewString(), ExpectedRevision: before.Revision,
			})
			var refusal *dispatch.Error
			if errors.As(err, &refusal) && refusal.Code == dispatch.CloseRevisionStale {
				return false
			}
			if err != nil || record.Outcome != "closed" && record.Outcome != "already_closed" {
				t.Fatalf("close %s: %+v, %v", key, record, err)
			}
			return true
		})
		closed, err := client.ReadCloseState(ctx, key)
		if err != nil || closed.State != "closed" || closed.Disposition != "verified" {
			t.Fatalf("Dispatch close of %s = %+v, %v, want verified", key, closed, err)
		}
		settled(t, d, "apply the verified close of "+key, func(s api.State) bool {
			return s.Issues[key].Status == "done" && s.Issues[key].Slot == nil
		})
	}
	closeChild(first)
	requireWaitingParent("after only the first verified close")
	setDispatchStatus(t, board.base, second, "done")
	ordinary, err := client.ReadCloseState(ctx, second)
	if err != nil || ordinary.State != "closed" || ordinary.Disposition != "ordinary" {
		t.Fatalf("Dispatch close of %s = %+v, %v, want ordinary", second, ordinary, err)
	}
	requireWaitingParent("after the second child closed without verification")

	setDispatchStatus(t, board.base, second, "backlog")
	closeChild(second)
	state, _ = settled(t, d, "start the parent's dependent task", func(s api.State) bool {
		return s.Issues[root].Slot != nil && launched(root)
	})
	want := slices.Sorted(slices.Values([]string{root, returning}))
	if !slices.Equal(holders(state), want) || blockedBy(state, root) != nil {
		t.Fatalf("admission after both verified closes = %+v, want %v active and no parent blocker", state.Admission, want)
	}
	view = readTypedPlan(t, client, root)
	join := typedPlanSlot(t, view, consumer)
	for _, attempt := range view.Attempts {
		if join.Attempt == "" || attempt.ID != join.Attempt {
			continue
		}
		inputs := attempt.Definition.DependencyInputs
		var evidence []string
		for _, input := range inputs {
			if input.Evidence == "" {
				t.Fatalf("parent attempt has an input without verified close evidence: %+v", input)
			}
			evidence = append(evidence, input.Issue)
		}
		slices.Sort(evidence)
		if !slices.Equal(evidence, children) {
			t.Fatalf("parent attempt has close evidence for %v, want both children %v", evidence, children)
		}
		return
	}
	t.Fatalf("parent process started with no native attempt for %s: %+v", consumer, join)
}

func admissionIssuesGitHub(t *testing.T) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
		parts := strings.Split(rest, "/")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
		case r.Method == http.MethodGet && isRepository && len(parts) == 2:
			_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"main"}`)
		case r.Method == http.MethodGet && isRepository && strings.HasSuffix(rest, "/git/ref/heads/main"):
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"base-main"}}`)
		case r.Method == http.MethodPost && isRepository && strings.HasSuffix(rest, "/git/refs"):
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})
}

func slotOf(issue api.Issue) string {
	if issue.Slot == nil {
		return "none"
	}
	return fmt.Sprintf("index %d taken %s", issue.Slot.Index, issue.Slot.AdmittedAt.UTC().Format(time.RFC3339))
}
func holders(state api.State) []string {
	return slices.Sorted(slices.Values(state.Admission.Active))
}

func blockedBy(state api.State, key string) []string {
	for _, row := range state.Admission.Blocked {
		if row.Issue == key {
			return row.BlockedBy
		}
	}
	return nil
}

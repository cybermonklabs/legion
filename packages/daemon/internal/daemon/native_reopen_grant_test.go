package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/credential"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
	"github.com/cybermonklabs/legion/packages/envoy/cipherclient"
)

func TestANativeReopenGrantsOnlyTheRequestedImplementation(t *testing.T) {
	t.Parallel()
	for _, door := range []string{"live then boot", "boot then live", "admission after parking", "controller todo"} {
		t.Run(door, func(t *testing.T) {
			t.Parallel()
			checkNativeReopenGrant(t, door)
		})
	}
}

func checkNativeReopenGrant(t *testing.T, door string) {
	t.Helper()
	ctx := t.Context()
	var options scratchDispatchOptions
	if door == "live then boot" {
		options.github = blockersGitHubWithDelivery(t, true)
	}
	board := startScratchDispatchOn(t, options)
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": "LEGION", "name": "Scratch Legion"}, nil, asPerson)
	if door == "controller todo" {
		if !board.stop() {
			t.Fatal("stop scratch Dispatch before enabling the project's status rule")
		}
		board.env = append(board.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS=LEGION")
		board.start()
	}
	const specText = "# Spec\n\nHandle widgets, including an empty widget in the next change.\n"
	var created scratchIssue
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LEGION", "title": "Widget work", "labels": []string{"legion"}, "spec": specText, "repo": "acme/widgets",
	}, &created, asPerson)
	issue, spec := created.Key, created.PrimaryArtifactID
	setDispatchStatus(t, board.base, issue, "in_progress")
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	documents := &personHandoverRig{t: t, baseURL: board.base}
	if spec == "" {
		t.Fatal("Dispatch created no primary document")
	}
	approved := documents.approve(spec).Version
	var unrelated scratchIssue
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "LEGION", "title": "Unrelated work", "labels": []string{"legion"}}, &unrelated, asPerson)
	setDispatchStatus(t, board.base, unrelated.Key, "in_progress")
	unrelatedPlan, err := client.PutTaskPlan(ctx, unrelated.Key, uuid.NewString(), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Tasks: []dispatch.WorkflowTask{
			{ID: "check", Role: "tester", Needs: []string{}, Merges: new(false)},
		},
	})
	if err != nil {
		t.Fatalf("select the unrelated task: %v", err)
	}
	otherBefore := readTypedPlan(t, client, unrelated.Key)
	const priorGeneration, nextGeneration = 3, 4
	const delivered = ":::plan_task{#a merges=\"true\"}\nBuild the widget.\n:::\n"
	needA := dispatch.DocumentRef(issue, false, "plan-md") + "#b-a"
	successor := "\n:::plan_task{#x needs=\"" + needA + "\"}\nHandle the empty widget.\n:::\n"
	artifact := documents.writeDocument(issue, "plan.md", delivered)
	a := dispatch.WorkflowTask{ID: "a", Role: "implementer", Merges: new(true), Needs: []string{}, Text: "Build the widget."}
	selectPlan := func(generation uint64, version int, tasks ...dispatch.WorkflowTask) dispatch.WorkflowPlan {
		t.Helper()
		plan, err := client.PutTaskPlan(ctx, issue, uuid.NewString(), dispatch.TaskPlanWrite{Generation: generation,
			Source: record.PlanSourceOwner, PlanDocument: &dispatch.PlanDocument{ArtifactID: artifact, Version: version}, Tasks: tasks})
		if err != nil {
			t.Fatalf("select plan version %d for %s: %v", version, issue, err)
		}
		return plan
	}
	first := selectPlan(priorGeneration, 1, a)
	aKey := typedPlanSlot(t, readTypedPlan(t, client, issue), "a").Key
	attempt, receipt := uuid.NewString(), uuid.NewString()
	const repo, base = "acme/widgets", "main"
	merge := record.Merge{Number: 42, Head: fmt.Sprintf("%040x", 42), SHA: fmt.Sprintf("%040x", 1000),
		Base: base, Repo: repo, MergedAt: time.Now().UTC().Truncate(time.Microsecond)}
	var layout *fixturegit.IssueLayout
	var baseHead string
	if door == "live then boot" {
		branch := claim.IssueBranch(issue)
		layout = fixturegit.NewIssueLayout(t, branch, strings.ToLower(issue))
		merge.Head = layout.Push(layout.Commit(branch, map[string]string{"widget.txt": "widget\n"}, "implement the widget"), branch)
		merge.SHA = layout.SquashMerge(branch, base)
		baseHead = layout.Push(layout.Commit(base, map[string]string{"base-next.txt": "later base change\n"}, "advance main"), base)
		layout.Do(layout.Origin, "git", "update-ref", "-d", "refs/heads/"+branch)
	}
	recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: issue, commit: merge.SHA})
	seedReopenDelivery(t, board, issue, first.ID, aKey, attempt, receipt, merge.Head)
	beforeClose := readTypedPlan(t, client, issue)

	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		local := record.Issue{Key: issue, Tree: issue, Project: "LEGION", Title: issue,
			Repo: repo, GitHubRepo: repo, DefaultBranch: base, Rank: "U", HandedOver: true,
			Generation: priorGeneration, Phase: phase.Verifying, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: beforeClose.Revision}
		if err := recordtest.WriteIssue(ctx, tx, records, local); err != nil {
			return err
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: issue, Step: record.DesignStepSpec,
			ArtifactID: spec, LatestVersion: approved, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		_, err := records.PutMergeSnapshot(ctx, tx, issue, merge)
		return err
	}); err != nil {
		t.Fatalf("seed %s before its verified close: %v", issue, err)
	}
	restart := func() *taskIssueQueue {
		t.Helper()
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
		admission := admit.New(records, engine, 1, "LEGION", quietLogger())
		work := &workflowRuntime{pool: pool, dispatch: client, dispatchProject: "LEGION", records: records, engine: engine, log: quietLogger(), now: time.Now}
		queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		queue.lifecycleHandlers = admit.Handlers(records, "LEGION", engine, admission)
		return queue
	}
	queue := restart()
	reconcile := func(hint intake.IssueHint) {
		t.Helper()
		if err := queue.reconcile(ctx, hint); err != nil {
			t.Fatalf("reconcile %s at revision %d: %v", issue, hint.Revision, err)
		}
	}
	eventAfter := func(typ string, after int64) intake.IssueHint {
		t.Helper()
		var hint intake.IssueHint
		for _, event := range scratchEventsOf(t, board.base, issue) {
			if event.Type != typ || event.Seq <= after {
				continue
			}
			if hint.Event != 0 {
				t.Fatalf("expected one %s for %s after %d, found events %d and %d", typ, issue, after, hint.Event, event.ID)
			}
			hint = intake.IssueHint{Issue: issue, Revision: event.Seq, Kind: event.Type, Event: event.ID}
		}
		if hint.Event == 0 {
			t.Fatalf("Dispatch recorded no %s for %s after %d", typ, issue, after)
		}
		return hint
	}
	closed, err := client.RequestClose(ctx, issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: beforeClose.Revision})
	if err != nil || closed.Outcome != closedOutcome {
		t.Fatalf("verified close with a delivered a = %+v, %v", closed, err)
	}
	closeHint := eventAfter("issue.closed", beforeClose.Revision)
	reconcile(closeHint)
	reconcile(closeHint)
	if local := recordOf(t, pool, records, issue); !local.VerifiedClosedRoot() || local.Generation != priorGeneration || local.Readmitted() != nil {
		t.Fatalf("a verified close and its replay changed admission of %s: %+v", issue, local)
	}
	after := closeHint.Revision
	if door == "admission after parking" {
		setDispatchStatus(t, board.base, issue, "backlog")
		park := eventAfter("issue.updated", after)
		park.Lifecycle = true
		reconcile(park)
		if local := recordOf(t, pool, records, issue); local.Generation != priorGeneration || local.NextChanges != 0 {
			t.Fatalf("the parked reopen started a change before admission: %+v", local)
		}
		after = park.Revision
	}

	if door == "controller todo" {
		reopenByScratchController(t, board, client, issue)
	} else {
		setDispatchStatus(t, board.base, issue, "todo")
	}
	todo := eventAfter("issue.updated", after)
	todo.Lifecycle = true
	if updated := documents.writeDocument(issue, "plan.md", delivered+successor); updated != artifact {
		t.Fatalf("the new plan is on document %s, want the original document %s", updated, artifact)
	}
	x := dispatch.WorkflowTask{ID: "x", Role: "implementer", Needs: []string{needA}, Text: "Handle the empty widget."}
	selected := selectPlan(nextGeneration, 2, a, x)
	waiting := typedPlanSlot(t, readTypedPlan(t, client, issue), "x")
	if waiting.Attempt != "" || waiting.LaunchReady || waiting.Cancelled {
		t.Fatalf("the requested task took a run before admission: %+v", waiting)
	}
	boot := intake.IssueHint{Issue: issue, Revision: readTypedPlan(t, client, issue).Revision, Reload: true}
	if door == "live then boot" || door == "controller todo" {
		reconcile(todo)
		queue = restart()
		reconcile(boot)
	} else {
		queue = restart()
		reconcile(boot)
		reconcile(todo)
	}
	started := recordOf(t, pool, records, issue)
	if started.Generation != nextGeneration || started.NextChange != nextGeneration || started.NextChanges != 1 {
		t.Fatalf("the authorized reopen of %s left %+v, want one change at generation %d", issue, started, nextGeneration)
	}
	if started.Tree != issue || started.Parent != nil || started.LingerUntil != nil ||
		started.NextChangeFollows != merge.Number || started.NextChangeFollowsRepo != repo {
		t.Fatalf("the change left issue, merge or tree coordinates %+v, want the same root following %s#%d", started, repo, merge.Number)
	}
	var gate record.DesignGate
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		gates, err := records.GatesOf(ctx, tx, issue)
		gate = gates[record.DesignStepSpec]
		return err
	}); err != nil || gate.ArtifactID != spec || gate.ApprovedVersion == nil || *gate.ApprovedVersion != approved ||
		documents.approvedLatest(spec) != approved {
		t.Fatalf("the approved document did not survive the change: gate %+v, error %v, want %s at version %d", gate, err, spec, approved)
	}
	if move := started.Readmitted(); move == nil || move.Issue != issue || move.Seq != todo.Revision {
		t.Fatalf("the change of %s recorded readmission %+v, want its authorized move at %d", issue, move, todo.Revision)
	}
	current := readTypedPlan(t, client, issue)
	if current.Plan == nil || current.Plan.ID != selected.ID || current.Plan.Generation != nextGeneration ||
		current.Plan.Source != record.PlanSourceOwner || current.Plan.ArtifactID == nil || *current.Plan.ArtifactID != artifact ||
		current.Plan.Version == nil || *current.Plan.Version != 2 || len(current.Plan.Tasks) != 2 {
		t.Fatalf("the reopen changed the owner's generation-%d plan: %+v", nextGeneration, current.Plan)
	}
	if i := slices.IndexFunc(current.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == "x" }); i < 0 || !slices.Equal(current.Plan.Tasks[i].Needs, []string{needA}) {
		t.Fatalf("the selected plan of %s lost x's dependency on a: %+v", issue, current.Plan.Tasks)
	}
	if got := typedPlanSlot(t, current, "a"); got.Key != aKey || got.Attempt != attempt || got.Ready || got.LaunchReady || got.Cancelled {
		t.Fatalf("the reopen restarted a or replaced its settled slot: %+v", got)
	}
	if got, found := taskAttemptOf(current, attempt); !found || !got.Delivered || got.Report == nil || got.Report.ID != receipt || len(got.Launches) != 1 {
		t.Fatalf("the reopen lost a's completed attempt or report %s: %+v", receipt, got)
	}
	if old, _ := taskAttemptOf(beforeClose, attempt); old.Report == nil || old.Report.PullRequest == nil || old.Report.PullRequest.Number != merge.Number {
		t.Fatalf("the original delivered attempt does not name %s#%d: %+v", repo, merge.Number, old)
	}
	branch := claim.IssueBranch(issue)
	if got := started.Merge; got.Repo != repo || got.Base != base || got.Head != merge.Head {
		t.Fatalf("the next change for %s lost the prior merge's repository, base or head: %+v", branch, got)
	}
	if other := readTypedPlan(t, client, unrelated.Key); other.Revision != otherBefore.Revision ||
		other.Status != otherBefore.Status || other.Plan == nil || other.Plan.ID != unrelatedPlan.ID ||
		!reflect.DeepEqual(other.Tasks, otherBefore.Tasks) || !reflect.DeepEqual(other.Attempts, otherBefore.Attempts) {
		t.Fatalf("the reopen changed unrelated work: before %+v, after %+v", otherBefore, other)
	}
	if got := typedPlanSlot(t, current, "x"); got.Key != waiting.Key || got.Attempt != "" || got.LaunchReady || got.Cancelled {
		t.Fatalf("the new change holds x at %+v, want the same waiting task", got)
	}
	if door == "controller todo" {
		checkScratchRequestWithdrawal(t, pool, records, queue.work.engine, started, claim.RoleController)
		return
	}
	if door == "live then boot" {
		checkScratchRequestWithdrawal(t, pool, records, queue.work.engine, started, record.RequesterPerson)
	}
	setDispatchStatus(t, board.base, issue, "in_progress")
	runnable := readTypedPlan(t, client, issue)
	done, requested := typedPlanSlot(t, runnable, "a"), typedPlanSlot(t, runnable, "x")
	if done.Ready || done.LaunchReady || !requested.Ready || requested.Attempt != "" || len(requested.DependencyInputs) != 0 {
		t.Fatalf("after admission, want a still complete and x ready with no external dependency evidence: a %+v, x %+v", done, requested)
	}
	for _, slot := range runnable.Tasks {
		if slot.Key == requested.Key || !slot.Ready && !slot.LaunchReady {
			continue
		}
		// Dispatch may offer a retrospective for a's completed delivery.
		if slot.Role != "retro" || slot.Serves == nil || *slot.Serves != aKey {
			t.Fatalf("after admission, Dispatch offered work besides x and a's retrospective: %+v", slot)
		}
	}
	var process *issueRig
	if layout != nil {
		process = newIssueRig(t)
		work := queue.work
		work.bootStore = openOutboxStore(t, pool)
		work.projectID = process.project
		work.outbox = &outbox{supervisor: process.sup}
		work.taskIssues = queue
		process.sup.store, process.sup.deps.Store, process.sup.deps.Specs = work.bootStore, work.bootStore, custodyPlacementSpecs{}
		process.sup.deps.TaskClaim = work.bootStore.HasTaskClaim
		if err := work.launchSelectedTask(ctx, runnable, requested); err != nil {
			t.Fatalf("take the requested task through the daemon: %v", err)
		}
	} else {
		grant, err := client.TakeTask(ctx, issue, requested.Key, dispatch.TaskTake{TeamRun: uuid.NewString(),
			RequestID: uuid.NewString(), ReadinessRevision: requested.ReadinessRevision, DependencyInputs: requested.DependencyInputs})
		if err != nil || grant.Task != requested.Key || grant.Attempt == "" {
			t.Fatalf("take of the requested task x = %+v, %v", grant, err)
		}
	}
	taken := readTypedPlan(t, client, issue)
	wantInputs := []dispatch.WorkflowInput{{Attempt: attempt}}
	takenSlot := typedPlanSlot(t, taken, "x")
	if got, found := taskAttemptOf(taken, takenSlot.Attempt); !found || got.Task != "x" || got.TaskKey != waiting.Key ||
		!slices.Equal(got.Inputs, wantInputs) {
		t.Fatalf("the granted x = %+v, want exactly a's original attempt as input: %+v", got, wantInputs)
	}
	if got := typedPlanSlot(t, taken, "a"); got.Attempt != attempt || got.Ready || got.LaunchReady {
		t.Fatalf("taking x brought back completed a: %+v", got)
	}
	if process != nil {
		checkContinuedWorkerBranch(t, queue.work, process, client, taken, takenSlot, layout, baseHead)
	}
}

func checkContinuedWorkerBranch(t *testing.T, work *workflowRuntime, process *issueRig, client *dispatch.HTTPClient,
	snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, layout *fixturegit.IssueLayout, baseHead string,
) {
	t.Helper()
	ctx := t.Context()
	if err := work.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatalf("launch the continued task: %v", err)
	}
	launch, found, err := work.bootStore.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, slot.Attempt)
	spawns := process.rt.CallsOf("Spawn")
	if err != nil || !found || len(spawns) != 1 || spawns[0].Spec.Claim != launch.Claim {
		t.Fatalf("continued task start = %+v, %v with %d worker spawns, want one worker for %s", launch, err, len(spawns), slot.Attempt)
	}
	m, unpin, found, err := process.sup.MachineOf(ctx, launch.Claim)
	if err != nil || !found {
		t.Fatalf("load the continued worker: found=%t, %v", found, err)
	}
	defer unpin()
	conn := fake.NewConn()
	process.conns.Register(launch.Claim, conn)
	process.sayReady(launch.Claim, m)
	fresh := readTypedPlan(t, client, snapshot.Issue)
	if err := work.launchSelectedTask(ctx, fresh, typedPlanSlot(t, fresh, slot.ID)); err != nil {
		t.Fatalf("give the continued worker its task: %v", err)
	}
	testwait.Returns(t, "the continued worker's first delivery", m.Wait)
	prompts := conn.Prompts()
	if len(prompts) != 1 || prompts[0].DeliveryID != launch.BindingID {
		t.Fatalf("the continued worker received %+v, want one prompt for binding %s", prompts, launch.BindingID)
	}
	_, rest, found := strings.Cut(prompts[0].Message, "`\"$(which legion)\" working-copy ")
	command, _, closed := strings.Cut(rest, "`")
	if !found || !closed {
		t.Fatalf("continued worker prompt gives no working-copy command: %q", prompts[0].Message)
	}

	originURL := "https://github.com/acme/widgets"
	layout.Do(layout.Clone, "git", "remote", "set-url", "origin", originURL)
	layout.Do(layout.Clone, "git", "config", "url."+layout.Origin+".insteadOf", originURL)
	bin := filepath.Join(layout.Root, "bin")
	git := "#!/bin/sh\nGIT_ALLOW_PROTOCOL=\"${GIT_ALLOW_PROTOCOL-}:file\" exec \"$CONTINUATION_GIT\" \"$@\"\n"
	if err := execfile.Write(filepath.Join(bin, "git"), []byte(git), 0o700); err != nil {
		t.Fatal(err)
	}
	gh := `#!/bin/sh
set -eu
[ "$1 $2 $3 $4 $5 $7" = "api -X POST repos/acme/widgets/git/refs -f -f" ]
exec git --git-dir="$CONTINUATION_ORIGIN" update-ref "${6#ref=}" "${8#sha=}" 0000000000000000000000000000000000000000
`
	if err := execfile.Write(filepath.Join(bin, "gh"), []byte(gh), 0o700); err != nil {
		t.Fatal(err)
	}
	worker := fixturegit.Isolated(t, filepath.Join(layout.Root, "home")).With(
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "LEGION_WORKSPACE="+layout.Issue,
		"CONTINUATION_ORIGIN="+layout.Origin, "CONTINUATION_GIT="+fixturegit.CompiledGit(t))
	branch := claim.TaskBranchOfGive(snapshot.Issue, slot.ID, int(snapshot.Plan.Generation))
	wantDir, err := workspace.TaskDir(layout.Issue, branch)
	if err != nil {
		t.Fatal(err)
	}
	ref := "refs/heads/" + branch
	if tip := layout.Do(layout.Origin, "git", "for-each-ref", "--format=%(objectname)", ref); tip != "" {
		t.Fatalf("origin already has %s at %s before the continued worker prepares it", ref, tip)
	}
	args := append([]string{buildLegion(t), "working-copy"}, strings.Fields(command)...)
	dir := strings.TrimSpace(worker.Out(layout.Issue, args...))
	local := layout.Do(dir, layout.JJ, "log", "-r", "@-", "--no-graph", "-T", "commit_id")
	if remote := layout.Do(layout.Origin, "git", "for-each-ref", "--format=%(objectname)", ref); remote != baseHead || local != baseHead || dir != wantDir {
		t.Fatalf("continued worker started in %s at %s, origin %s at %s; want %s and origin at main's head %s",
			dir, local, branch, remote, wantDir, baseHead)
	}
}

func reopenByScratchController(t *testing.T, board *scratchDispatch, daemon *dispatch.HTTPClient, issue string) {
	t.Helper()
	session := uuid.NewString()
	proof, err := daemon.PutProjectController(t.Context(), "LEGION", dispatch.ProjectControllerPublication{StatusSession: &session, Revision: 1})
	if err != nil || proof.StatusSession == nil || *proof.StatusSession != session {
		t.Fatalf("publish the controller's session: %+v, %v", proof, err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(session, "LEGION", false, keyThumbprint(t, key))
	client := &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	status, body := dispatchAnswerWithClient(t, client, board.base, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"status": "todo", "expected_sequence": scratchIssueOf(t, board.base, issue).LastSeq}, func(request *http.Request) {
			request.Header.Set("Authorization", "DPoP "+token)
		})
	if status != http.StatusOK {
		t.Fatalf("the controller's todo returned %d %s, want 200", status, body)
	}
}

func checkScratchRequestWithdrawal(t *testing.T, pool *store.Pool, records record.Store, engine *workflow.Engine, started record.Issue, requester claim.Role) {
	t.Helper()
	ctx := t.Context()
	requestsOf := func() []record.Defect {
		t.Helper()
		var defects []record.Defect
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			defects, err = records.Defects(ctx, tx, started.Key)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return defects
	}
	before := requestsOf()
	if len(before) != 1 || before[0].Role != requester || before[0].CarriedBy != started.Generation || !before[0].Open() {
		t.Fatalf("the change carries %+v, want one open request from the %s", before, requester)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	grants := credential.New(nil)
	grant := noticeGrant(t, ctx, sup, grants, started, claim.RoleArchitect)
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		Pool: pool, Record: records, Handlers: []intake.Handler{engine}, Grants: grants, Log: quietLogger()}).Handler
	const reason = "The earlier delivery already handles this case."
	body, err := json.Marshal(api.DefectWithdrawRequest{GrantID: grant, Issue: started.Key,
		Defect: strconv.FormatInt(before[0].ID, 10), Reason: reason})
	if err != nil {
		t.Fatal(err)
	}
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, httptest.NewRequestWithContext(ctx, http.MethodPost, "/legion/v1/defects/withdraw", bytes.NewReader(body)))
	after := requestsOf()
	if requester == record.RequesterPerson {
		var refusal api.Failure
		if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || answer.Code != http.StatusConflict ||
			refusal.Code != "DEFECT_REQUEST_OF_A_PERSON" || !reflect.DeepEqual(after, before) {
			t.Fatalf("withdrawing the person's request: HTTP %d %s, requests %+v, want refusal with the request still open", answer.Code, answer.Body, after)
		}
		if got := recordOf(t, pool, records, started.Key); got.NextChange != started.NextChange {
			t.Fatalf("the refused withdrawal closed the person's change: %+v", got)
		}
		return
	}
	var response api.DefectWithdrawResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &response); err != nil || answer.Code != http.StatusOK || response.State != "withdrawn" ||
		len(after) != 1 || after[0].ID != before[0].ID || after[0].WithdrawnAt == nil || after[0].WithdrawReason != reason {
		t.Fatalf("withdrawing the controller's request: HTTP %d %s, requests %+v, want withdrawal of %d with its reason",
			answer.Code, answer.Body, after, before[0].ID)
	}
}

func seedReopenDelivery(t *testing.T, board *scratchDispatch, issue, plan, key, attempt, receipt, head string) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, board.database)
	if err != nil {
		t.Fatalf("read scratch Dispatch database: %v", err)
	}
	defer conn.Close(ctx)
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		var repositoryID, pullID int64
		if err := tx.QueryRow(ctx, `update pull_request_heads set head_sha = $2, verified_repository_head_sha = $2
			where issue_key = $1 and repo = 'acme/widgets' and number = 42 returning pull_repository_id, pull_request_id`,
			issue, head).Scan(&repositoryID, &pullID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ($1, $2, $3, 'a', gen_random_uuid(), 'LEGION', $4, 1, '{"id":"a","role":"implementer"}')`, issue, attempt, key, plan); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at)
			values ($1, $2::uuid, 1, $2::uuid::text, 'task', 0, 1, 'widget-worker', gen_random_uuid(), now())`, issue, attempt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into workflow_run_reports
			(id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, result_pull_request, pull_repository_id, pull_request_id)
			values ($1, $2, $3, 1, 'Built the widget.', 'pass', $4, '{}', '{"repository":"acme/widgets","number":42}', $5, $6)`,
			receipt, issue, attempt, head, repositoryID, pullID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `update workflow_task_slots set attempt = $3
			where issue_key = $1 and task_key = $2 returning task_key`, issue, key, attempt).Scan(&key)
	}); err != nil {
		t.Fatalf("seed a's delivered attempt of %s: %v", issue, err)
	}
}

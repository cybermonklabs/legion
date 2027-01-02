//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var operatorScenarioTasks = []string{"a", "m", "c1", "c2", "review-a", "review-c1", "review-c2"}

type operatorMergeForm struct {
	mergeOf string
}

//nolint:paralleltest // The live rig sets process environment while constructing the isolated services.
func TestComposedOperatorScenarioLive(t *testing.T) {
	if os.Getenv("LEGION_E2E_OPERATOR_SUBJECT") == "" {
		if os.Getenv("LEGION_E2E_COMPOSED_CASES") == "operator-scenario" {
			t.Setenv("LEGION_E2E_OPERATOR_SUBJECT", "bazel")
		} else {
			t.Skip("run scripts/e2e/operator-scenario.sh or the composed operator scenario Bazel target")
		}
	}
	for _, order := range []struct{ early, late string }{{"c1", "c2"}, {"c2", "c1"}} {
		t.Run(order.early+"-needs-a", func(t *testing.T) {
			composedOperatorScenario(t, order.early, order.late)
		})
	}
	for _, order := range []string{"signed-event-first", "report-first"} {
		t.Run(order, func(t *testing.T) {
			composedOperatorReportOrder(t, order)
		})
	}
}

type operatorTransition struct {
	at     time.Time
	source string
	detail string
}

type operatorScenario struct {
	t      *testing.T
	f      *composedOutside
	board  *pgx.Conn
	issue  string
	stage  string
	rows   []operatorTransition
	closes int
	first  string
	form   operatorMergeForm
	extra  []string
	tasks  []string
	writes *operatorWrites
}

func composedOperatorScenario(t *testing.T, early, late string) {
	form := operatorMergeForm{}
	if os.Getenv("LEGION_E2E_OPERATOR_MERGE_FORM") == "named" {
		form.mergeOf = "a"
	}
	r := &operatorScenario{t: t, form: form, tasks: operatorScenarioTasks, stage: "boot the isolated Dispatch and daemon rig"}
	defer r.timeline(early+"-needs-a", fmt.Sprintf("%s depends on A's report and %s depends on M's protected delivery.", early, late))
	r.bootRig("DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s")
	f := r.f
	if form.mergeOf != "" {
		r.activateNamedMerges()
	}
	issue := f.issue(f.home, "Operator scenario: "+early+" needs A and "+late+" needs M", "backlog", "")
	r.issue = issue.Key
	f.sourceApp(f.home)
	listener := f.deliveryListener()

	r.stage = "record the issue's first pull as already merged"
	first := f.openDeliveryPull(listener, issue.Key, claim.IssueBranch(issue.Key), "main")
	r.awaitPull(first)
	r.merge(f.landDeliveryPull(listener, "issue-first-pull", first, true))

	r.stage = "select the plan with a report dependency on A and a delivery dependency on M"
	needs := map[string]string{early: "a", late: "m"}
	var markdown strings.Builder
	var tasks []map[string]any
	for _, id := range []string{"a", "m", "c1", "c2"} {
		attributes := ` role="implementer"`
		task := composedOutsideTask(id)
		switch id {
		case "m":
			task["needs"] = []string{"review-a"}
			if form.mergeOf == "" {
				attributes += ` needs="review-a" merges="true"`
				task["merges"] = true
			} else {
				attributes = fmt.Sprintf(` role="merger" needs="review-a" merge_of=%q`, form.mergeOf)
			}
		default:
			attributes += ` workspace="worktree"`
			task["workspace"] = "worktree"
			if need := needs[id]; need != "" {
				attributes += fmt.Sprintf(" needs=%q", need)
				task["needs"] = []string{need}
			}
		}
		fmt.Fprintf(&markdown, ":::plan_task{#%s%s}\nPerform task %s.\n:::\n\n", id, attributes, id)
		tasks = append(tasks, task)
	}
	reviews := []string{"a", "c1", "c2"}
	if form.mergeOf == "" {
		reviews = append(reviews, "m")
		r.extra = append(r.extra, "review-m")
	}
	for _, id := range reviews {
		fmt.Fprintf(&markdown, ":::plan_task{#review-%s role=\"reviewer\" attests=%q}\nReview %s independently.\n:::\n\n", id, id, id)
		review := composedTaskAs("review-"+id, "reviewer")
		review["attests"] = []string{id}
		tasks = append(tasks, review)
	}
	doc := f.home.uploadDocument(issue.Key, "plan.md", markdown.String())
	planID := uuid.NewString()
	plan := composedPlanBody("owner", doc, 1, tasks...)
	if form.mergeOf != "" {
		delete(plan, "tasks")
		plan["tasks_from_document"] = true
		plan["merge_mode"] = "explicit"
	}
	team := composedTeam{rig: f.home, issue: issue.Key}
	request := f.planRequest("operator-plan", team, issue.Key, planID, plan)
	answer := make(chan composedPlanResponse, 1)
	request.send(answer)
	selection := <-answer
	r.note(r.now(), "Dispatch response", "Plan selection returned HTTP %d for `%s`", selection.status, planID)
	if selection.err != nil || selection.status != http.StatusOK {
		r.fail("Dispatch returned HTTP %d %s (%v). Expected HTTP 200 and the selected dependency graph.", selection.status, selection.body, selection.err)
	}
	selected := r.snapshot("selected-plan")
	var observed struct {
		ID        string `json:"id"`
		MergeMode string `json:"merge_mode"`
		Tasks     []struct {
			ID      string   `json:"id"`
			MergeOf string   `json:"merge_of"`
			Merges  *bool    `json:"merges"`
			Needs   []string `json:"needs"`
			Attests []string `json:"attests"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(selection.body, &observed); err != nil || selected.Plan == nil || selected.Plan.ID != planID ||
		observed.ID != planID || (form.mergeOf != "" && observed.MergeMode != "explicit") || len(observed.Tasks) != len(tasks) {
		r.fail("Selected plan omitted the requested task graph. HTTP 200 body `%s`.", selection.body)
	}
	for _, task := range observed.Tasks {
		switch task.ID {
		case "m":
			if task.MergeOf != form.mergeOf || (form.mergeOf == "" && (task.Merges == nil || !*task.Merges)) ||
				!slices.Equal(task.Needs, []string{"review-a"}) {
				r.fail("M omitted its delivery rule or review-a dependency. Selected task `%+v`.", task)
			}
		case "c1", "c2":
			if !slices.Equal(task.Needs, []string{needs[task.ID]}) {
				r.fail("%s has dependencies `%v`. Expected `%s`.", task.ID, task.Needs, needs[task.ID])
			}
		case "review-a", "review-c1", "review-c2", "review-m":
			if !slices.Equal(task.Attests, []string{strings.TrimPrefix(task.ID, "review-")}) {
				r.fail("%s has wrong attestation targets `%v`.", task.ID, task.Attests)
			}
		}
	}
	var selectedAt time.Time
	if err := r.board.QueryRow(t.Context(), `select created_at from events where type = 'plan.recorded' and payload->>'id' = $1`, planID).Scan(&selectedAt); err != nil {
		t.Fatalf("read Dispatch's selection timestamp for plan %s: %v", planID, err)
	}
	r.note(selectedAt, "Dispatch plan event", "Selected plan `%s` with `%s` needing A, `%s` needing M and %d fixed attestation targets", planID, early, late, len(reviews))

	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	a := r.start("a", claim.RoleImplementer, f.gitHome.Head(t, "main"), nil)
	r.held(early, "before A reports")
	r.held(late, "before A reports")

	branch := claim.IssueBranch(issue.Key) + "-a"
	oldA := f.gitHome.Commit(t, branch, map[string]string{"a.txt": "old A\n"}, "Old revision of A")
	pullA := f.openDeliveryPull(listener, issue.Key, branch, "main")
	r.awaitPull(pullA)
	workA := r.report(a, "a", report.Facts{Summary: "A reports its own pull", Commit: pullA.head, Body: `{}`, PullRequest: pullA.result()})
	direct := r.start(early, claim.RoleImplementer, pullA.head, nil)
	r.input(direct, workA, false)
	if form.mergeOf != "" {
		r.requireDependency(direct, "a", workA.Run, workA.Commit, workA.ID)
	}
	stale := r.held(late, "after A reports").ReadinessRevision
	r.held("m", "before A's independent review")
	r.review("a", workA, pullA, oldA)
	mergePull, mergeInput := pullA, workA
	mergerID := "m"
	if form.mergeOf == "" {
		work := r.start("m", claim.RoleImplementer, "", nil)
		branchM := claim.IssueBranch(issue.Key) + "-m"
		f.sourceGitHub("start M's delivery branch at A's report", http.MethodPost, "/git/refs", map[string]string{
			"ref": "refs/heads/" + branchM, "sha": pullA.head,
		}, http.StatusCreated)
		mergePull = f.openDeliveryPull(listener, issue.Key, branchM, "main")
		r.awaitPull(mergePull)
		mergeInput = r.report(work, "m", report.Facts{Summary: "M reports its change for protected delivery", Commit: mergePull.head, Body: `{}`, PullRequest: mergePull.result()})
		r.review("m", mergeInput, mergePull, "")
		view := r.snapshot("generated-merger-slot")
		slot := view.slot(t, "m")
		index := slices.IndexFunc(view.Tasks, func(candidate composedOutsideSlot) bool {
			return strings.HasPrefix(candidate.Key, "generated/merger/") && strings.HasSuffix(candidate.Key, "/"+slot.Key)
		})
		if index < 0 {
			r.fail("Dispatch did not generate a merger for legacy delivery task M. Expected a merger serving `%s`.", slot.Key)
		}
		mergerID = view.Tasks[index].ID
		r.extra = append(r.extra, mergerID)
	}
	merger := r.start(mergerID, claim.RoleMerger, mergePull.head, &mergePull)

	r.stage = "hold the late consumer through an intermediate merge"
	f.gitHome.Commit(t, "integration", map[string]string{"integration.txt": "intermediate\n"}, "Create intermediate branch")
	f.sourceGitHub("create an intermediate pull at the delivery head", http.MethodPost, "/git/refs", map[string]string{
		"ref": "refs/heads/" + branch + "-intermediate", "sha": mergePull.head,
	}, http.StatusCreated)
	intermediate := f.openDeliveryPullAt(listener, issue.Key, branch+"-intermediate", "integration", mergePull.head)
	r.awaitPull(intermediate)
	r.merge(f.landDeliveryPull(listener, "intermediate", intermediate, false))
	r.held(late, "after the intermediate merge")
	r.refuseStale(merger)
	r.held(late, "after the stale confirmation")

	r.stage = "record the protected finalization of M's assigned pull"
	landed := f.landDeliveryPull(listener, "protected", mergePull, true)
	protectedAt := r.merge(landed)
	protected := *mergePull.result()
	protected.MergeCommit = landed.Merge
	receipt := r.report(merger, mergerID, report.Facts{
		Summary: fmt.Sprintf("Merged %s#%d into %s at %s", landed.Repository, landed.Number, landed.Base, landed.Merge),
		Commit:  landed.Head, PullRequest: &protected,
	})
	if receipt.HandoffID != "" {
		r.fail("The bound merger's report unexpectedly created handoff document `%s`.", receipt.HandoffID)
	}
	source := mergeInput.Run
	if form.mergeOf != "" {
		source = workA.Run
	}
	retro := r.startRetro(source, landed, protectedAt)
	delivered := r.start(late, claim.RoleImplementer, landed.Merge, nil)
	if started := r.launchTime(delivered); started.Before(protectedAt) || !r.launchTime(direct).Before(protectedAt) {
		r.fail("The launches did not straddle protected delivery at %s. %s launched at %s and %s at %s.",
			protectedAt.UTC(), early, r.launchTime(direct).UTC(), late, started.UTC())
	}
	if form.mergeOf != "" {
		r.requireDependency(delivered, "m", source, landed.Merge, landed.Evidence)
	} else {
		r.input(delivered, mergeInput, false)
	}
	if now := r.snapshot("late-reads-protected").slot(t, late).ReadinessRevision; stale <= 0 || now == stale {
		r.fail("%s kept pre-delivery readiness revision %d after the protected merge.", late, stale)
	}

	r.stage = "open distinct task pulls at the same head"
	prefix := claim.IssueBranch(issue.Key) + "-"
	one := f.openDeliveryPull(listener, issue.Key, prefix+"c1", "main")
	f.sourceGitHub("create C2 at C1's head", http.MethodPost, "/git/refs", map[string]string{
		"ref": "refs/heads/" + prefix + "c2", "sha": one.head,
	}, http.StatusCreated)
	two := f.openDeliveryPullAt(listener, issue.Key, prefix+"c2", "main", one.head)
	if one.number == two.number || one.head != two.head {
		r.fail("C1 and C2 must have distinct pulls sharing one commit. Observed #%d %s and #%d %s.", one.number, one.head, two.number, two.head)
	}
	r.awaitPull(one)
	r.awaitPull(two)
	workers := map[string]composedWorker{early: direct, late: delivered}
	pulls := map[string]composedPull{"c1": one, "c2": two}
	results := make(map[string]report.Receipt)
	for _, id := range []string{"c1", "c2"} {
		pull := pulls[id]
		results[id] = r.report(workers[id], id, report.Facts{Summary: id + " reports its own pull", Commit: pull.head, Body: `{}`, PullRequest: pull.result()})
	}
	for _, id := range []string{"c1", "c2"} {
		r.review(id, results[id], pulls[id], "")
	}

	r.closeAndReplay(retro, source, landed)
}

func (r *operatorScenario) closeAndReplay(retro composedOutsideSlot, source string, landed composedFinalization) {
	r.t.Helper()
	t, f := r.t, r.f
	closed := r.verifiedClose()
	r.requireRetro(retro, source, landed)
	before := r.counts()
	r.requireCounts(before)

	r.stage = "replay protected delivery, restart the daemon, and check for extra launches"
	r.replay(landed)
	f.home.d.stop()
	rebindHeldPorts(t, &f.home.cfg)
	f.home.boot()
	if count, _ := boots(t, f.home.cfg); count != 2 {
		r.fail("Daemon boot count = %d. Expected 2.", count)
	}
	var bootAt time.Time
	for _, line := range strings.Split(f.home.logs.String(), "\n") {
		var entry struct {
			Time    time.Time `json:"time"`
			Message string    `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Message == "legion daemon started" {
			bootAt = entry.Time
		}
	}
	if bootAt.IsZero() {
		r.fail("The restarted daemon did not log its boot timestamp.")
	}
	r.note(bootAt, "Daemon startup log", "Restart observed with two recorded boots")
	r.replay(landed)
	after := r.counts()
	if !maps.Equal(before, after) {
		r.fail("Replay or restart changed the daemon launch counts from `%v` to `%v`.", before, after)
	}
	r.requireCounts(after)
	r.requireRetro(retro, source, landed)
	if reopened := f.readClose("operator-after-replay", r.issue); reopened.Request == nil || reopened.Request.RequestID != closed.Request.RequestID {
		r.fail("Replay or restart changed the original verified Close: `%+v`.", reopened)
	}
}

func (r *operatorScenario) bootRig(dispatchEnv ...string) {
	r.t.Helper()
	t := r.t
	r.f = newComposedOutsideOn(t, t.Name()[strings.LastIndex(t.Name(), "/")+1:], nil, true, dispatchEnv...)
	r.writes = recordOperatorWrites(t, r.f)
	conn, err := pgx.Connect(t.Context(), r.f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	r.board = conn
	t.Cleanup(func() { _ = conn.Close(t.Context()) })
}

func (r *operatorScenario) verifiedClose() composedCloseState {
	r.t.Helper()
	r.stage = "observe exactly one verified Close from the running daemon"
	var closed composedCloseState
	testwait.WithinPolling(r.t, 25*time.Second, testwait.Poll, r.stage, func() bool {
		closed = r.f.readClose("operator-auto-close", r.issue)
		return closed.State == "closed"
	})
	if closed.Disposition == nil || *closed.Disposition != "verified" || closed.Request == nil || closed.Request.Outcome != "closed" {
		r.fail("Close did not keep a verified receipt. Observed `%+v`.", closed)
	}
	closeID := r.f.verifiedCloseEvent(r.issue, closed.Request.RequestID, scratchActor{Kind: "session", ID: dispatch.DaemonSession(r.f.home.cfg.Project)})
	r.note(closed.Request.AnsweredAt, "Dispatch Close receipt", "Verified Close `%s`, event `%s`", closed.Request.RequestID, closeID)
	return closed
}

func (r *operatorScenario) retroSlot(view composedOutsideWorkflow, source string) composedOutsideSlot {
	r.t.Helper()
	producer := r.attempt(view, source)
	var found []composedOutsideSlot
	for _, slot := range view.Tasks {
		if slot.Role == string(claim.RoleRetro) {
			found = append(found, slot)
		}
	}
	if !producer.Delivered || len(found) != 1 || found[0].Serves == nil || *found[0].Serves != producer.TaskKey ||
		found[0].MergeOccurrence == nil || *found[0].MergeOccurrence == "" {
		r.fail("Delivered source `%s` (%s, delivered %t) has retrospective slots `%+v`. Expected one slot serving the source merge.", source, producer.TaskKey, producer.Delivered, found)
	}
	return found[0]
}

func (r *operatorScenario) startRetro(source string, landed composedFinalization, protectedAt time.Time) composedOutsideSlot {
	r.t.Helper()
	r.stage = "start the retrospective for the original protected merge"
	slot := r.retroSlot(r.snapshot("retro-for-delivery"), source)
	worker := r.f.workerFor(r.f.home, r.issue, claim.RoleRetro, slot.Key)
	slot = r.retroSlot(r.snapshot("retro-started"), source)
	r.extra = append(r.extra, slot.ID)
	r.requireRetro(slot, source, landed)
	started := r.launchTime(worker)
	if started.Before(protectedAt) {
		r.fail("Retrospective `%s` launched at %s before its protected finalization at %s.", slot.Key, started, protectedAt)
	}
	r.note(started, "Daemon retrospective launch", "Retrospective `%s`, attempt `%s`, launch %d, occurrence `%s`, original finalization `%s`",
		slot.Key, worker.start.Attempt, worker.start.Launch, *slot.MergeOccurrence, landed.Evidence)
	return slot
}

func (r *operatorScenario) requireRetro(original composedOutsideSlot, source string, landed composedFinalization) {
	r.t.Helper()
	view := r.snapshot("retro-custody")
	slot := r.retroSlot(view, source)
	producer := r.attempt(view, source)
	if producer.Report == nil || producer.Report.Commit != landed.Head || producer.Report.PullRequest == nil ||
		producer.Report.PullRequest.Repository != landed.Repository || producer.Report.PullRequest.Number != landed.Number {
		r.fail("The retrospective's source report `%+v` is for a different pull than protected finalization `%+v`.", producer.Report, landed)
	}
	if slot.Key != original.Key || *slot.MergeOccurrence != *original.MergeOccurrence || slot.Attempt != original.Attempt || slot.Attempt == "" {
		r.fail("Retrospective custody changed for finalization `%s`: original `%+v`, current `%+v`.", landed.Evidence, original, slot)
	}
	var attempts int
	if err := r.board.QueryRow(r.t.Context(), `select count(*) from workflow_task_attempts where issue_key = $1 and task_key = $2`, r.issue, slot.Key).Scan(&attempts); err != nil {
		r.t.Fatal(err)
	}
	a := r.attempt(view, slot.Attempt)
	if attempts != 1 || len(a.Launches) != 1 || a.Report != nil ||
		len(a.Inputs) != 1 || a.Inputs[0].Attempt != source {
		r.fail("Retrospective for `%s` has %d attempts, launches `%+v`, report `%+v` and inputs `%+v`. Expected one unfinished launch serving `%s`.",
			landed.Evidence, attempts, a.Launches, a.Report, a.Inputs, source)
	}
	composedCapture(r.t, r.f.name+"-retro-custody.json", map[string]any{
		"slot": slot, "source_attempt": source, "finalization": landed, "attempt_count": attempts,
	})
}

func (r *operatorScenario) activateNamedMerges() {
	r.t.Helper()
	var available bool
	if err := r.board.QueryRow(r.t.Context(), `select to_regprocedure('public.begin_named_merge_activation(uuid)') is not null`).Scan(&available); err != nil {
		r.t.Fatal(err)
	}
	if !available {
		return
	}
	token := uuid.NewString()
	var known []string
	if err := r.board.QueryRow(r.t.Context(), `select public.begin_named_merge_activation($1)::text[]`, token).Scan(&known); err != nil || len(known) != 0 {
		r.t.Fatalf("fence the one local Dispatch reader: %v, %v", known, err)
	}
	var active bool
	if err := r.board.QueryRow(r.t.Context(), `select public.finish_named_merge_activation($1, array[]::uuid[])`, token).Scan(&active); err != nil || !active {
		r.t.Fatalf("activate named merges for the compatible local reader: %t, %v", active, err)
	}
}

func (r *operatorScenario) now() time.Time {
	r.t.Helper()
	var at time.Time
	if err := r.board.QueryRow(r.t.Context(), `select clock_timestamp()`).Scan(&at); err != nil {
		r.t.Fatal(err)
	}
	return at
}

func (r *operatorScenario) note(at time.Time, source, format string, args ...any) {
	r.rows = append(r.rows, operatorTransition{at, source, fmt.Sprintf(format, args...)})
}

func (r *operatorScenario) fail(format string, args ...any) {
	r.t.Helper()
	r.first = fmt.Sprintf(format, args...)
	r.note(r.now(), "Dispatch observation", "**First failed transition** while attempting to %s. %s", r.stage, r.first)
	r.t.Fatal(r.first)
}

func (r *operatorScenario) snapshot(label string) composedOutsideWorkflow {
	r.t.Helper()
	return r.f.workflow(label, r.issue)
}

func (r *operatorScenario) awaitPull(pull composedPull) time.Time {
	r.t.Helper()
	want := swapPullIdentity(r.t, pull)
	var observed time.Time
	testwait.WithinPolling(r.t, 12*time.Second, testwait.Poll, fmt.Sprintf("the signed Dispatch observation of pull #%d", want.Number), func() bool {
		var at time.Time
		err := r.board.QueryRow(r.t.Context(), `select created_at from events where issue_key = $1 and type = $4
			and payload->>'repo' = $2 and payload->>'number' = $3 order by id limit 1`, r.issue, want.Repository, fmt.Sprint(want.Number), swapPullAttribution).Scan(&at)
		if err == nil {
			observed = at
			r.note(at, "Dispatch pull attribution", "Pull `%s#%d` (repository ID `%d`, pull ID `%d`, head `%s`)", want.Repository, want.Number, want.RepositoryID, want.PullID, want.Head)
		} else if err != pgx.ErrNoRows {
			r.t.Fatal(err)
		}
		return err == nil
	})
	return observed
}

func (r *operatorScenario) merge(landed composedFinalization) time.Time {
	r.t.Helper()
	var at time.Time
	if err := r.board.QueryRow(r.t.Context(), `select created_at from events where id::text = $1 and issue_key = $2 and type = 'pull_request.finalized'`, landed.Evidence, r.issue).Scan(&at); err != nil {
		r.t.Fatal(err)
	}
	r.note(at, "Dispatch finalization", "Merged `%s#%d` head `%s` into `%s` at `%s` (protected `%t`, event `%s`)", landed.Repository, landed.Number, landed.Head, landed.Base, landed.Merge, landed.Protected, landed.Evidence)
	return at
}

func (r *operatorScenario) start(id string, role claim.Role, head string, pull *composedPull) composedWorker {
	r.t.Helper()
	r.stage = "launch " + id + " on its assigned revision and pull"
	slot := r.snapshot("slot-"+id).slot(r.t, id)
	checkout := role == claim.RoleImplementer
	worker := r.f.workerForTask(r.f.home, r.issue, role, slot.Key, checkout)
	seen := r.snapshot("started-" + id)
	r.f.assertStart(worker, r.issue, seen.slot(r.t, id))
	placement := composedLaunchPlacement(r.t, seen, worker)
	attempt := r.attempt(seen, worker.start.Attempt)
	if attempt.StartedAt == nil {
		r.fail("Dispatch's launch attempt `%s` has no start timestamp.", attempt.ID)
	}
	r.note(r.launchTime(worker), "Daemon launch and Dispatch placement", "%s (%s), launch %d, attempt `%s`, repository `%s` (ID `%d`), pull `%d` (ID `%d`), head `%s`, checkout `%s`",
		id, role, worker.start.Launch, attempt.ID, placement.Repository, placement.RepositoryID, placement.PullRequest, placement.PullID, placement.Revision, worker.start.Checkout)
	var number int
	var pullID int64
	if pull != nil {
		want := swapPullIdentity(r.t, *pull)
		number, pullID = want.Number, want.PullID
	}
	if worker.start.Launch != 1 || placement.Repository != composedSourceRepo ||
		placement.PullRequest != number || placement.PullID != pullID || pull != nil && placement.RepositoryID != 81 ||
		head != "" && (placement.Revision != head || checkout && worker.start.Checkout != head) {
		r.fail("%s launched with placement `%+v`, checkout `%s`. Expected `%s`, pull `%d`, pull ID `%d`, head `%s`.", id, placement, worker.start.Checkout, composedSourceRepo, number, pullID, head)
	}
	return worker
}

func (r *operatorScenario) launchTime(worker composedWorker) time.Time {
	r.t.Helper()
	for _, entry := range r.f.workerRuntimes[r.f.home].launchesFor(r.issue) {
		if entry.attempt == worker.start.Attempt && entry.spec.Claim == worker.start.Claim && entry.spec.Generation == worker.start.Generation {
			return entry.at
		}
	}
	r.fail("The daemon has no launch timestamp for attempt `%s`.", worker.start.Attempt)
	return time.Time{}
}

func (r *operatorScenario) attempt(view composedOutsideWorkflow, id string) dispatch.WorkflowAttempt {
	r.t.Helper()
	for _, raw := range view.Attempts {
		var a dispatch.WorkflowAttempt
		if err := json.Unmarshal(raw, &a); err != nil {
			r.t.Fatal(err)
		}
		if a.ID == id {
			return a
		}
	}
	r.t.Fatalf("Dispatch did not return attempt %s for %s", id, r.issue)
	return dispatch.WorkflowAttempt{}
}

func (r *operatorScenario) held(id, reason string) composedOutsideSlot {
	r.t.Helper()
	r.stage = "keep " + id + " held " + reason
	view := r.snapshot("held-" + id + "-" + strings.ReplaceAll(reason, " ", "-"))
	slot := view.slot(r.t, id)
	if slot.Ready || slot.Attempt != "" || slices.ContainsFunc(r.f.workerRuntimes[r.f.home].launchesFor(r.issue), func(launch composedLaunch) bool { return launch.task == slot.Key }) {
		r.fail("%s became ready or launched %s. Expected no readiness, attempt, or process launch. Observed `%+v`.", id, reason, slot)
	}
	r.note(r.now(), "Dispatch workflow and daemon launch record", "%s remained held %s (readiness revision `%d`)", id, reason, slot.ReadinessRevision)
	return slot
}

func (r *operatorScenario) input(worker composedWorker, result report.Receipt, attests bool) {
	r.t.Helper()
	a := r.attempt(r.snapshot("inputs-"+worker.start.Attempt), worker.start.Attempt)
	if len(a.Inputs) != 1 || a.Inputs[0].Attempt != result.Run || a.Inputs[0].Attests != attests || worker.start.Session == result.Session {
		r.fail("Attempt `%s` has inputs `%+v`. Expected only attempt `%s`, attests `%t`, and an independent session.", a.ID, a.Inputs, result.Run, attests)
	}
}

func (r *operatorScenario) requireDependency(worker composedWorker, task, source, revision, evidence string) {
	r.t.Helper()
	view := r.snapshot("dependency-" + worker.start.Attempt)
	a := r.attempt(view, worker.start.Attempt)
	key := view.slot(r.t, task).Key
	deps := a.Definition.DependencyInputs
	if len(deps) != 1 || deps[0].TaskKey != key || deps[0].Issue != r.issue || deps[0].Attempt != source ||
		deps[0].Repository != composedSourceRepo || deps[0].Revision != revision || deps[0].Evidence != evidence {
		r.fail("Attempt `%s` kept dependency evidence `%+v`. Expected task `%s`, source `%s`, revision `%s` and evidence `%s`.",
			a.ID, deps, key, source, revision, evidence)
	}
	r.note(r.now(), "Dispatch dependency evidence", "Attempt `%s` consumed `%s` at `%s` with evidence `%s`", a.ID, key, revision, evidence)
}

func (r *operatorScenario) report(worker composedWorker, id string, facts report.Facts) report.Receipt {
	r.t.Helper()
	r.stage = "record the report for " + id
	return r.recordReceipt(id, r.f.report(worker, facts))
}

func (r *operatorScenario) recordReceipt(id string, receipt report.Receipt) report.Receipt {
	r.t.Helper()
	a := r.attempt(r.snapshot("report-"+id), receipt.Run)
	if a.Report == nil || a.Report.ID != receipt.ID || a.Report.ReceivedAt == nil {
		r.fail("Dispatch lost report `%s` or its receipt timestamp for %s.", receipt.ID, id)
	}
	pull := "none"
	if p := a.Report.PullRequest; p != nil {
		pull = fmt.Sprintf("`%s#%d` (repository ID `%d`, pull ID `%d`, merge `%s`)", p.Repository, p.Number, p.RepositoryID, p.PullID, p.MergeCommit)
	}
	r.note(*a.Report.ReceivedAt, "Dispatch report receipt", "%s, verdict `%s`, head `%s`, pull %s, receipt `%s`", id, receipt.Verdict, receipt.Commit, pull, receipt.ID)
	return receipt
}

func (r *operatorScenario) review(id string, result report.Receipt, pull composedPull, stale string) {
	r.t.Helper()
	name := "review-" + id
	worker := r.start(name, claim.RoleReviewer, pull.head, &pull)
	r.input(worker, result, true)
	facts := report.Facts{Summary: "Independent review of " + id, Verdict: "pass", Commit: pull.head, Body: `{}`}
	r.stage = "record the independent pass for " + id
	submission := composedWorkerReportInput{Facts: facts}
	if stale != "" {
		r.stage = "refuse the independent pass on A's old head"
		old := facts
		old.Commit = stale
		submission.RefuseFacts = &old
		submission.observeRefusal = func(result composedWorkerRefusal) {
			if result.Status != http.StatusBadRequest || result.Code != "RUN_REPORT_INPUT" {
				r.fail("Old A head `%s` returned HTTP %d `%s`. Expected HTTP 400 RUN_REPORT_INPUT.", stale, result.Status, result.Code)
			}
			r.note(r.now(), "Dispatch response", "Refused A's independent pass for old head `%s` with HTTP %d `%s`", stale, result.Status, result.Code)
			r.stage = "record the independent pass for A on its current head"
		}
	}
	receipt := r.recordReceipt(name, r.f.submitWorkerReport(worker, submission))
	a := r.attempt(r.snapshot("standing-"+name), receipt.Run)
	if !a.PassStands || a.Decision != "pass" || !slices.Contains(a.Independent, r.snapshot("target-"+name).slot(r.t, id).Key) {
		r.fail("%s did not keep an independent standing pass on its assigned input: `%+v`.", name, a)
	}
}

func (r *operatorScenario) refuseStale(worker composedWorker) {
	r.t.Helper()
	r.stage = "refuse M's stale launch confirmation"
	start := worker.start
	path := fmt.Sprintf("/api/v2/issues/%s/runs/%s/launches/%d", start.Issue, start.Attempt, start.Launch)
	writes := r.writes.since(0)
	var original operatorWrite
	var binding report.Binding
	for _, write := range writes {
		if strings.SplitN(write.Route, "?", 2)[0] == path &&
			write.Status == http.StatusOK && json.Unmarshal(write.Body, &binding) == nil &&
			binding.Session == start.Session && binding.BindingID == start.BindingID {
			original = write
			break
		}
	}
	if original.Route == "" || binding.ReadinessRevision < 2 {
		r.fail("No accepted daemon confirmation captured for the exact merger launch `%s/%d`.", start.Attempt, start.Launch)
	}
	stale := binding.ReadinessRevision - 1
	field := []byte(fmt.Sprintf(`"readiness_revision":%d`, binding.ReadinessRevision))
	if bytes.Count(original.Body, field) != 1 {
		r.fail("The captured daemon confirmation has no unique readiness revision field.")
	}
	body := json.RawMessage(bytes.Replace(original.Body, field, []byte(fmt.Sprintf(`"readiness_revision":%d`, stale)), 1))
	client := r.f.clients[r.f.home]
	status, answer := dispatchAnswerWithClient(r.t, client, r.f.origin, http.MethodPut, original.Route, body, func(*http.Request) {})
	var refused struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(answer, &refused); err != nil || status != http.StatusConflict || refused.Code != "RUN_REPORT_CONFLICT" {
		r.fail("Stale confirmation at readiness revision %d returned HTTP %d `%s`. Expected HTTP 409 RUN_REPORT_CONFLICT.", stale, status, answer)
	}
	r.note(r.now(), "Dispatch response", "Refused M's launch confirmation at stale readiness `%d` with HTTP 409 `%s`", stale, refused.Code)
	status, answer = dispatchAnswerWithClient(r.t, client, r.f.origin, http.MethodPut, original.Route, original.Body, func(*http.Request) {})
	if status != http.StatusOK {
		r.fail("The original confirmation at readiness %d returned HTTP %d `%s`. Expected HTTP 200.", binding.ReadinessRevision, status, answer)
	}
	r.note(r.now(), "Dispatch response", "Replayed the unmodified merger confirmation at readiness `%d` with HTTP 200", binding.ReadinessRevision)
}

func (r *operatorScenario) replay(landed composedFinalization) {
	r.t.Helper()
	ctx := testwait.Context(r.t)
	js, err := jetstream.New(testnats.Connect(r.t, r.f.board.natsURL))
	if err != nil {
		r.t.Fatal(err)
	}
	id := int64(0)
	if _, err := fmt.Sscan(landed.Evidence, &id); err != nil {
		r.t.Fatal(err)
	}
	subject := fmt.Sprintf("notifications.dispatch.issue.%s.%s.pull_request.finalized", r.f.home.cfg.Project, r.issue)
	stream, err := js.Stream(ctx, swapPullStream)
	if err != nil {
		r.t.Fatal(err)
	}
	original, err := stream.GetLastMsgForSubject(ctx, subject)
	if err != nil {
		r.t.Fatal(err)
	}
	var envelope struct {
		Source  string `json:"source"`
		Payload string `json:"payload"`
	}
	var event scratchEvent
	if json.Unmarshal(original.Data, &envelope) != nil || envelope.Source != "dispatch" ||
		json.Unmarshal([]byte(envelope.Payload), &event) != nil || event.ID != id || event.Type != "pull_request.finalized" {
		r.fail("JetStream did not return the exact Dispatch finalization `%d` for replay.", id)
	}
	var sequence uint64
	dispatchAcknowledged(r.t, js, r.f.home.cfg.Project, func() uint64 {
		ack, err := js.Publish(ctx, subject, original.Data)
		if err != nil {
			r.t.Fatal(err)
		}
		sequence = ack.Sequence
		return sequence
	})
	r.note(r.now(), "Daemon event acknowledgement", "Replayed Dispatch finalization `%d`, JetStream sequence `%d`", id, sequence)
}

func (r *operatorScenario) counts() map[string]int {
	counts := map[string]int{}
	if r.f == nil || r.issue == "" {
		return counts
	}
	for _, launch := range r.f.workerRuntimes[r.f.home].launchesFor(r.issue) {
		if launch.task != "" {
			counts[launch.task]++
		} else {
			counts["unassigned "+string(launch.spec.Role)]++
		}
		if launch.spec.Role == claim.RoleTester {
			counts["testers"]++
		}
	}
	return counts
}

func (r *operatorScenario) requireCounts(counts map[string]int) {
	r.t.Helper()
	counts = maps.Clone(counts)
	delete(counts, "unassigned architect")
	view := r.snapshot("count-launches")
	for _, id := range slices.Concat(r.tasks, r.extra) {
		key := view.slot(r.t, id).Key
		if counts[key] != 1 {
			r.fail("%s launched %d times. Expected exactly one launch.", id, counts[key])
		}
		delete(counts, key)
	}
	if len(counts) != 0 {
		r.fail("Unexpected additional daemon launches: `%v`.", counts)
	}
	if err := r.board.QueryRow(r.t.Context(), `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, r.issue).Scan(&r.closes); err != nil || r.closes != 1 {
		r.fail("Dispatch recorded %d Close events. Expected one. Query error `%v`.", r.closes, err)
	}
}

func (r *operatorScenario) timeline(leaf, description string) {
	r.t.Helper()
	subject := os.Getenv("LEGION_E2E_OPERATOR_SUBJECT")
	dir := os.Getenv("LEGION_E2E_OPERATOR_TIMELINES")
	if dir == "" {
		dir = composedEvidence(r.t)
	}
	status := "PASS"
	if r.t.Failed() {
		status = "FAIL"
		if r.first == "" && r.board != nil {
			r.note(r.now(), "Dispatch observation", "**First failed transition** while attempting to %s. See the test log for the assertion.", r.stage)
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "# %s · %s · %s\n\n- Subject revision `%s`\n- Dispatch issue `%s`\n- %s\n\n", subject, leaf, status, os.Getenv("LEGION_E2E_OPERATOR_REVISION"), r.issue, description)
	slices.SortStableFunc(r.rows, func(a, b operatorTransition) int { return a.at.Compare(b.at) })
	for _, row := range r.rows {
		fmt.Fprintf(&out, "- `%s` (%s) %s\n", row.at.UTC().Format(time.RFC3339Nano), row.source, row.detail)
	}
	counts := r.counts()
	fmt.Fprintf(&out, "\n## Counts\n\n| Task | Daemon launches |\n| --- | ---: |\n")
	if r.issue != "" && r.board != nil {
		var key, id string
		rows, err := r.board.Query(r.t.Context(), `select distinct task_id, task_key from workflow_task_attempts where issue_key = $1`, r.issue)
		if err == nil {
			defer rows.Close()
			for rows.Next() && rows.Scan(&id, &key) == nil {
				if id != key {
					counts[id] += counts[key]
					delete(counts, key)
				}
			}
			rows.Close()
		}
		_ = r.board.QueryRow(r.t.Context(), `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, r.issue).Scan(&r.closes)
	}
	for _, id := range slices.Concat(r.tasks, r.extra) {
		fmt.Fprintf(&out, "| %s | %d |\n", id, counts[id])
	}
	fmt.Fprintf(&out, "| Tester launches | %d |\n| Close events | %d |\n", counts["testers"], r.closes)
	if err := os.WriteFile(filepath.Join(dir, subject+"-"+leaf+".md"), []byte(out.String()), 0o644); err != nil {
		r.t.Error(err)
	}
}

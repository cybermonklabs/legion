package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type restartedStepStartsMismatch struct {
	issue     string
	got, want []string
}

func (m *restartedStepStartsMismatch) Error() string {
	return fmt.Sprintf("after the restart %s's step starts read %v, want %v", m.issue, m.got, m.want)
}

func (r *ownerStepsRig) restartBetweenStartAndCompletion(between func()) error {
	t := r.t
	t.Helper()
	r.givePlan("implementer", "reviewer")
	r.openGate(phase.Implementing)
	implementer := r.worker(claim.RoleImplementer)
	implementer.take()
	var started stepRecordRead
	r.waitSteps("the start of task a's step 1", func(got stepRecordsRead) error {
		started = got.find("step", 1, 1)
		if started.ID == "" || started.Task != "a" || started.Role != "implementer" || started.StartedAt == nil || started.EndedAt != nil {
			return fmt.Errorf("task a's step 1 reads %+v, want the implementer's run started and not ended", started)
		}
		return nil
	})
	oneStart := []string{"a step 1 starts 1 run open"}
	if launches, starts := r.launchesOfRole(claim.RoleImplementer), r.stepStarts(); len(launches) != 1 || !reflect.DeepEqual(starts, oneStart) {
		t.Fatalf("before the restart %s's implementer was launched %v and its step starts read %v, want one launch and %v", r.key, launches, starts, oneStart)
	}
	runOf := func() record.Run {
		t.Helper()
		var run record.Run
		if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			stored, found, err := r.records.LatestRun(ctx, tx, r.key, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1})
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("task a's first step has no run")
			}
			run = stored
			return nil
		}); err != nil {
			t.Fatalf("read the implementer's stored run: %v", err)
		}
		return run
	}
	beforeRun := runOf()
	if beforeRun.Entry.Entry < 1 || beforeRun.Claim != implementer.token {
		t.Fatalf("before the restart the implementer's run is %+v, want its exact claim and raised entry", beforeRun)
	}

	startedBefore := r.lastStartRows(r.key, claim.RoleImplementer)
	r.restartWith(between)
	r.waitBootsRepaired(2)
	if queued := r.startsQueued(r.key, claim.RoleImplementer); queued != 0 {
		return fmt.Errorf("the second boot queued %d starts of %s's implementer, want none of a step whose run had started", queued, r.key)
	}
	if started := r.lastStartRows(r.key, claim.RoleImplementer); !maps.Equal(started, startedBefore) {
		return fmt.Errorf("the second boot ran a start of %s's implementer (newest start rows %v, before %v), want none of a step whose run had started",
			r.key, started, startedBefore)
	}
	if launches := r.launchesOfRole(claim.RoleImplementer); len(launches) != 0 {
		return fmt.Errorf("the second boot launched %s's implementer again (%v), want no launch of a step whose run had started", r.key, launches)
	}
	if starts := r.stepStarts(); !reflect.DeepEqual(starts, oneStart) {
		return &restartedStepStartsMismatch{issue: r.key, got: starts, want: oneStart}
	}
	if after := runOf(); after.Ref != beforeRun.Ref || after.Entry != beforeRun.Entry || after.Claim != beforeRun.Claim {
		return fmt.Errorf("after the restart %s's implementer run is %+v, want the same reference, claim and entry as %+v", r.key, after, beforeRun)
	}

	r.github.open("legion/"+r.key, r.number)
	if status, body := r.complete(implementer, api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead,
		Report: r.report(implementer.session, "implement")}); status != http.StatusOK {
		t.Fatalf("the implementer's completion after the restart = %d %s, want 200", status, body)
	}
	implementer.endTurn()
	var stands string
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, r.key+" to leave implementing", func() bool {
		stands = string(r.d.state().Issues[r.key].Phase)
		return stands != string(phase.Implementing)
	})
	if stands != string(phase.Reviewing) {
		return fmt.Errorf("after the implementer's completion %s stands in %s, want reviewing, the step after the implementer in its owner's plan", r.key, stands)
	}
	r.awaitLaunch(r.token(claim.RoleReviewer))
	if launches := r.launchesOfRole(claim.RoleReviewer); len(launches) != 1 {
		return fmt.Errorf("%s's reviewer was launched %v, want once", r.key, launches)
	}
	if testers := r.launchesOfRole(claim.RoleTester); len(testers) != 0 {
		return fmt.Errorf("%s's tester was launched %v, want none: the plan names no tester", r.key, testers)
	}
	r.waitSteps("the end of task a's step 1 under the id its start wrote", func(got stepRecordsRead) error {
		if ended := got.find("step", 1, 1); ended.ID != started.ID || ended.EndedAt == nil || ended.Result != "passed" {
			return fmt.Errorf("task a's step 1 reads %+v, want %s ended passed", ended, started.ID)
		}
		return nil
	})
	var keyed int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from processed_events where source = 'api' and event_id like $1`,
		"handoff:"+r.key+":%:implementing:a:0:%").Scan(&keyed); err != nil {
		t.Fatal(err)
	}
	if keyed != 1 {
		return fmt.Errorf("the record holds %d completions of %s's implementing keyed with task a and pass 0, want 1", keyed, r.key)
	}
	return nil
}

func (r *ownerStepsRig) waitBoots(count int) {
	r.t.Helper()
	var applied int
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, fmt.Sprintf("%d boots of the daemon to apply their facts", count), func() bool {
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from processed_events where source = 'daemon' and event_id like $1`,
			"boot:"+r.cfg.Project+":%").Scan(&applied); err != nil {
			r.t.Fatalf("count the boots applied: %v", err)
		}
		return applied >= count
	})
}

func (r *ownerStepsRig) waitBootsRepaired(count int) {
	r.t.Helper()
	var boots, repairs int
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, fmt.Sprintf("%d boots of the daemon to apply their facts", count), func() bool {
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*) filter (where event_id like $1), count(*) filter (where event_id = $2)
			from processed_events where source = 'daemon'`, "boot:"+r.cfg.Project+":%", "owners-acceptance-repair:"+r.cfg.Project).Scan(&boots, &repairs); err != nil {
			r.t.Fatalf("count the boots applied: %v", err)
		}
		return boots >= count && repairs > 0
	})
}

func (r *ownerStepsRig) lastStartRows(key string, role claim.Role) map[string]int64 {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select token, last_start_row from claims
		where issue = $1 and ($2 = '' or role = $2)`, key, string(role))
	if err != nil {
		r.t.Fatalf("read the newest start of each claim of %s: %v", key, err)
	}
	defer rows.Close()
	started := map[string]int64{}
	for rows.Next() {
		var token string
		var row int64
		if err := rows.Scan(&token, &row); err != nil {
			r.t.Fatalf("read the newest start of each claim of %s: %v", key, err)
		}
		started[token] = row
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the newest start of each claim of %s: %v", key, err)
	}
	return started
}

func (r *ownerStepsRig) holds(key string, reason record.HoldReason) {
	r.t.Helper()
	if got := r.d.state().Issues[key]; string(got.Phase) != string(phase.Held) || got.HoldReason != string(reason) {
		r.t.Fatalf("%s stands in %s held for %q, want held for %q", key, got.Phase, got.HoldReason, reason)
	}
}

func (r *ownerStepsRig) issueLaunches(key string) []string {
	var launches []string
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == key {
			launches = append(launches, call.Method+" "+string(call.Spec.Role))
		}
	}
	return slices.Clip(launches)
}

func (r *ownerStepsRig) startsQueued(key string, role claim.Role) int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and ($2 = '' or payload->>'role' = $2)`, key, string(role)).Scan(&count); err != nil {
		r.t.Fatalf("count the starts queued for %s: %v", key, err)
	}
	return count
}

type restartState struct {
	issue   record.Issue
	plan    *record.StoredPlan
	gates   map[record.DesignStep]record.DesignGate
	phases  []record.PhaseRow
	defects []record.Defect
	pull    *record.PullRequest
	retro   *record.RunRetro
}

func (s restartState) defect(id int64) record.Defect {
	for _, defect := range s.defects {
		if defect.ID == id {
			return defect
		}
	}
	return record.Defect{}
}

func (r *ownerStepsRig) restartStateOf(key string) restartState {
	r.t.Helper()
	var got restartState
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("no issue %s", key)
		}
		got.issue = *issue
		if got.plan, err = r.records.Plan(ctx, tx, key, issue.Generation); err != nil {
			return err
		}
		if got.gates, err = r.records.GatesOf(ctx, tx, key); err != nil {
			return err
		}
		if got.phases, err = r.records.Phases(ctx, tx, key); err != nil {
			return err
		}
		if got.defects, err = r.records.Defects(ctx, tx, key); err != nil {
			return err
		}
		if got.retro, err = r.records.RunRetro(ctx, tx, key, issue.Generation); err != nil {
			return err
		}
		got.pull, err = r.records.MergePullRequestRow(ctx, tx, key)
		return err
	}); err != nil {
		r.t.Fatalf("read the restart identity of %s: %v", key, err)
	}
	return got
}

func (r *ownerStepsRig) restartChild(title string) string {
	r.t.Helper()
	var child createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{
		"project": r.cfg.Project, "title": title, "parent": r.key}, http.StatusCreated, &child)
	testwait.Eventually(r.t, "the mirrored open child "+child.Key, func() bool {
		var found bool
		if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			children, err := r.records.DispatchChildren(ctx, tx, []string{r.key})
			for _, got := range children[r.key] {
				found = found || got.Key == child.Key
			}
			return err
		}); err != nil {
			r.t.Fatal(err)
		}
		return found
	})
	return child.Key
}

func (r *ownerStepsRig) newestIssueEventSeq(key string) int64 {
	r.t.Helper()
	client := dispatch.New(r.dispatch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(r.dispatch.token, nil))
	var newest int64
	for _, event := range issueFactsOf(loggedEventsAfter(r.t, client, key, 0)) {
		newest = max(newest, event.Seq)
	}
	return newest
}

<<<<<<< HEAD
||||||| merged common ancestors
func (r *ownerStepsRig) continueRunningChildChange(child string, defect int64, task string, pass int, queuedRead int64) {
	t := r.t
	t.Helper()
	before := r.restartStateOf(child)
	if !before.issue.Merge.Complete() || before.issue.Merge.Number != before.issue.NextChangeFollows || before.pull != nil {
		t.Fatalf("the child's retained merge = %+v, follows %d, pull %+v; want a complete earlier merge and no new pull request",
			before.issue.Merge, before.issue.NextChangeFollows, before.pull)
	}
	starts := r.stepStartsOfGeneration(child, 2)
	if want := []string{fmt.Sprintf("%s step 1 starts 1 run open", task)}; !reflect.DeepEqual(starts, want) {
		t.Fatalf("the child's persistent starts before todo = %v, want %v", starts, want)
	}
	identity := func(when string) {
		t.Helper()
		r.runningChildIdentity(child, before, starts, when)
	}
	todo := func() createdIssue {
		t.Helper()
		was := readIssue(t, r.st.Pool(), child).LastDispatchSeq
		var written createdIssue
		r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "todo"}, http.StatusOK, &written)
		if written.LastSeq <= was {
			t.Fatalf("the child's todo sequence = %d, want strictly newer than %d", written.LastSeq, was)
		}
		return written
	}
	reasserted := func(when string, written createdIssue) {
		t.Helper()
		testwait.Eventually(t, "the child's "+when+" todo to reach the record", func() bool {
			return readIssue(t, r.st.Pool(), child).LastDispatchSeq >= written.LastSeq
		})
		identity("after " + when + " todo")
		testwait.Eventually(t, "the child's "+when+" reassertion and Dispatch echo", func() bool {
			var shown struct {
				Status string `json:"status"`
			}
			if err := r.personRead("/api/v1/issues/"+child, &shown); err != nil {
				t.Fatal(err)
			}
			newest := r.newestIssueEventSeq(child)
			got := readIssue(t, r.st.Pool(), child)
			return shown.Status == "in_progress" && newest > written.LastSeq &&
				got.Status == "in_progress" && got.DispatchStatus == "in_progress" && got.LastDispatchSeq >= newest
		})
		identity("after " + when + " reassertion and echo")
	}
	reasserted("live", todo())
	var offline createdIssue
	var boots int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from processed_events where source = 'daemon' and event_id like $1`,
		"boot:"+r.cfg.Project+":%").Scan(&boots); err != nil {
		t.Fatal(err)
	}
	r.restartWith(func() { offline = todo() })
	r.waitBoots(boots + 1)
	reasserted("boot-recovered", offline)

	status, body := r.d.request(http.MethodPost, "/legion/v1/defects/withdraw", api.DefectWithdrawRequest{
		GrantID: r.worker(claim.RoleArchitect).grant(), Issue: child, Defect: strconv.FormatInt(defect, 10),
		Reason: "The merged fix already prevents the retry from exceeding its budget."}, false)
	var withdrawn api.DefectWithdrawResponse
	if status != http.StatusOK || json.Unmarshal(body, &withdrawn) != nil || withdrawn.State != "withdrawn" {
		t.Fatalf("withdraw the child's last report = %d %s, want 200 withdrawn", status, body)
	}
	stillOpen := func(when string) {
		t.Helper()
		got := r.restartStateOf(child)
		if got.issue.Phase != phase.Implementing || got.issue.Generation != 2 || got.issue.NextChange != 2 ||
			got.pull != nil || got.defect(defect).WithdrawnAt == nil || !reflect.DeepEqual(r.stepStartsOfGeneration(child, 2), starts) ||
			!reflect.DeepEqual(got.plan, before.plan) || !reflect.DeepEqual(got.gates, before.gates) || !reflect.DeepEqual(got.phases, before.phases) {
			t.Fatalf("the child's change ended %s: issue %+v, defect %+v, pull %+v, starts %v; want change 2 still implementing with no new start or pull request",
				when, got.issue, got.defect(defect), got.pull, r.stepStartsOfGeneration(child, 2))
		}
	}
	stillOpen("at withdrawal without a fresh read")
	var queuedReads int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'close_read'`,
		child).Scan(&queuedReads); err != nil || queuedReads != 1 {
		t.Fatalf("the withdrawal's queued close reads = %d, %v, want one", queuedReads, err)
	}
	applyRead := func(id string, fact intake.CloseChecksRead) { r.applyChildCheckRead(child, id, fact) }
	passing := record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child, Checks: []dispatch.CheckBlock{{
		BlockID: "c-after", When: dispatch.CheckAfterMerge, PassStands: dispatch.PassStands{Answer: dispatch.PassStandsYes},
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: before.issue.Merge.SHA}},
	}}}}
	stale := passing
	stale.Results.Checks = slices.Clone(passing.Results.Checks)
	stale.Results.Checks[0].ComparedWith = []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: strings.Repeat("5", 40)}}
	reads := []struct {
		name string
		fact intake.CloseChecksRead
	}{
		{name: "a passing read that names an earlier merge", fact: intake.CloseChecksRead{Issue: child, Generation: 2, Answer: &stale}},
		{name: "a failed read of this generation", fact: intake.CloseChecksRead{Issue: child, Generation: 2,
			Failure: "Dispatch did not answer the check read"}},
	}
	for n, read := range reads {
		applyRead(strconv.Itoa(n), read.fact)
		stillOpen("after " + read.name)
	}
	if queuedRead == 0 {
		applyRead("fresh", intake.CloseChecksRead{Issue: child, Generation: 2, Answer: &passing})
	} else {
		r.finishChildChangeWithQueuedRead(child, queuedRead, before.issue.Generation)
	}
	r.waitPhaseOf(child, phase.Verifying)
	ended := r.restartStateOf(child)
	endedStarts := r.stepStartsOfGeneration(child, 2)
	if ended.issue.Generation != 2 || ended.issue.NextChange != 0 || ended.issue.Status != "testing" || ended.pull != nil ||
		ended.issue.Merge != before.issue.Merge || !reflect.DeepEqual(endedStarts, []string{fmt.Sprintf("%s step 1 starts 1 run ended", task)}) ||
		len(ended.plan.Tasks) != 1 || ended.plan.Tasks[0].Task != task || ended.plan.Tasks[0].Counts.Pass != pass || ended.plan.Tasks[0].State != record.TaskDone {
		t.Fatalf("the fresh read's final transition = %+v, task %+v, pull %+v, starts %v; want verifying at generation 2 with no change or new pull request, "+
			"task %s done at pass %d, its one start ended and no new pull request", ended.issue, ended.plan.Tasks, ended.pull, endedStarts, task, pass)
	}
}

=======
func (r *ownerStepsRig) continueRunningChildChange(child string, defect int64, task string, pass int, queuedRead int64) {
	t := r.t
	t.Helper()
	before := r.restartStateOf(child)
	if !before.issue.Merge.Complete() || before.issue.Merge.Number != before.issue.NextChangeFollows || before.pull != nil {
		t.Fatalf("the child's retained merge = %+v, follows %d, pull %+v; want a complete earlier merge and no new pull request",
			before.issue.Merge, before.issue.NextChangeFollows, before.pull)
	}
	starts := r.stepStartsOfGeneration(child, 2)
	if want := []string{fmt.Sprintf("%s step 1 starts 1 run open", task)}; !reflect.DeepEqual(starts, want) {
		t.Fatalf("the child's persistent starts before todo = %v, want %v", starts, want)
	}
	identity := func(when string) {
		t.Helper()
		r.runningChildIdentity(child, before, starts, when)
	}
	move := func(status string) createdIssue {
		t.Helper()
		was := readIssue(t, r.st.Pool(), child).LastDispatchSeq
		var written createdIssue
		r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": status}, http.StatusOK, &written)
		if written.LastSeq <= was {
			t.Fatalf("the child's %s sequence = %d, want strictly newer than %d", status, written.LastSeq, was)
		}
		return written
	}
	kept := func(when, status string, written createdIssue) {
		t.Helper()
		testwait.Eventually(t, "the child's "+when+" "+status+" to reach the record", func() bool {
			return readIssue(t, r.st.Pool(), child).LastDispatchSeq >= written.LastSeq
		})
		identity("after " + when + " " + status)
		var shown struct {
			Status string `json:"status"`
		}
		if err := r.personRead("/api/v1/issues/"+child, &shown); err != nil {
			t.Fatal(err)
		}
		if got := readIssue(t, r.st.Pool(), child); shown.Status != status || got.DispatchStatus != status {
			t.Fatalf("after the %s %s Dispatch shows %q and the record holds %q, want %q: the daemon writes nothing over a person's status",
				when, status, shown.Status, got.DispatchStatus, status)
		}
	}
	kept("live", "todo", move("todo"))
	var offline createdIssue
	var boots int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from processed_events where source = 'daemon' and event_id like $1`,
		"boot:"+r.cfg.Project+":%").Scan(&boots); err != nil {
		t.Fatal(err)
	}
	r.restartWith(func() { offline = move("in_progress") })
	r.waitBoots(boots + 1)
	kept("boot-recovered", "in_progress", offline)

	status, body := r.d.request(http.MethodPost, "/legion/v1/defects/withdraw", api.DefectWithdrawRequest{
		GrantID: r.worker(claim.RoleArchitect).grant(), Issue: child, Defect: strconv.FormatInt(defect, 10),
		Reason: "The merged fix already prevents the retry from exceeding its budget."}, false)
	var withdrawn api.DefectWithdrawResponse
	if status != http.StatusOK || json.Unmarshal(body, &withdrawn) != nil || withdrawn.State != "withdrawn" {
		t.Fatalf("withdraw the child's last report = %d %s, want 200 withdrawn", status, body)
	}
	stillOpen := func(when string) {
		t.Helper()
		got := r.restartStateOf(child)
		if got.issue.Phase != phase.Implementing || got.issue.Generation != 2 || got.issue.NextChange != 2 ||
			got.pull != nil || got.defect(defect).WithdrawnAt == nil || !reflect.DeepEqual(r.stepStartsOfGeneration(child, 2), starts) ||
			!reflect.DeepEqual(got.plan, before.plan) || !reflect.DeepEqual(got.gates, before.gates) || !reflect.DeepEqual(got.phases, before.phases) {
			t.Fatalf("the child's change ended %s: issue %+v, defect %+v, pull %+v, starts %v; want change 2 still implementing with no new start or pull request",
				when, got.issue, got.defect(defect), got.pull, r.stepStartsOfGeneration(child, 2))
		}
	}
	stillOpen("at withdrawal without a fresh read")
	var queuedReads int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'close_read'`,
		child).Scan(&queuedReads); err != nil || queuedReads != 1 {
		t.Fatalf("the withdrawal's queued close reads = %d, %v, want one", queuedReads, err)
	}
	applyRead := func(id string, fact intake.CloseChecksRead) { r.applyChildCheckRead(child, id, fact) }
	passing := record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child, Checks: []dispatch.CheckBlock{{
		BlockID: "c-after", When: dispatch.CheckAfterMerge, PassStands: dispatch.PassStands{Answer: dispatch.PassStandsYes},
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: before.issue.Merge.SHA}},
	}}}}
	stale := passing
	stale.Results.Checks = slices.Clone(passing.Results.Checks)
	stale.Results.Checks[0].ComparedWith = []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: strings.Repeat("5", 40)}}
	reads := []struct {
		name string
		fact intake.CloseChecksRead
	}{
		{name: "a passing read that names an earlier merge", fact: intake.CloseChecksRead{Issue: child, Generation: 2, Answer: &stale}},
		{name: "a failed read of this generation", fact: intake.CloseChecksRead{Issue: child, Generation: 2,
			Failure: "Dispatch did not answer the check read"}},
	}
	for n, read := range reads {
		applyRead(strconv.Itoa(n), read.fact)
		stillOpen("after " + read.name)
	}
	if queuedRead == 0 {
		applyRead("fresh", intake.CloseChecksRead{Issue: child, Generation: 2, Answer: &passing})
	} else {
		r.finishChildChangeWithQueuedRead(child, queuedRead, before.issue.Generation)
	}
	r.waitPhaseOf(child, phase.Verifying)
	ended := r.restartStateOf(child)
	endedStarts := r.stepStartsOfGeneration(child, 2)
	if ended.issue.Generation != 2 || ended.issue.NextChange != 0 || ended.issue.Status != "testing" || ended.pull != nil ||
		ended.issue.Merge != before.issue.Merge || !reflect.DeepEqual(endedStarts, []string{fmt.Sprintf("%s step 1 starts 1 run ended", task)}) ||
		len(ended.plan.Tasks) != 1 || ended.plan.Tasks[0].Task != task || ended.plan.Tasks[0].Counts.Pass != pass || ended.plan.Tasks[0].State != record.TaskDone {
		t.Fatalf("the fresh read's final transition = %+v, task %+v, pull %+v, starts %v; want verifying at generation 2 with no change or new pull request, "+
			"task %s done at pass %d, its one start ended and no new pull request", ended.issue, ended.plan.Tasks, ended.pull, endedStarts, task, pass)
	}
}

>>>>>>> d4c493a1
func (r *ownerStepsRig) runningChildIdentity(child string, before restartState, starts []string, when string) {
	r.t.Helper()
	got := r.restartStateOf(child)
	if got.issue.Tree != before.issue.Tree || got.issue.Generation != before.issue.Generation ||
		got.issue.NextChange != before.issue.NextChange || got.issue.NextChanges != before.issue.NextChanges ||
		got.issue.NextChangeFollows != before.issue.NextChangeFollows || got.issue.Phase != phase.Implementing ||
		got.issue.Merge != before.issue.Merge || !reflect.DeepEqual(got.plan, before.plan) ||
		!reflect.DeepEqual(got.gates, before.gates) || !reflect.DeepEqual(got.phases, before.phases) ||
		!reflect.DeepEqual(got.defects, before.defects) || got.pull != nil || !reflect.DeepEqual(r.stepStartsOfGeneration(child, before.issue.Generation), starts) {
		task := before.plan.Tasks[0]
		r.t.Fatalf("running-child identity changed %s: issue %+v, plan %+v, gates %+v, phases %+v, defects %+v, starts %v; "+
			"want generation/change %d, original task %s/pass %d, phase entries, gates, carried report and persistent starts",
			when, got.issue, got.plan, got.gates, got.phases, got.defects, r.stepStartsOfGeneration(child, before.issue.Generation),
			before.issue.Generation, task.Task, task.Counts.Pass)
	}
}

func (r *ownerStepsRig) finishChildChangeWithQueuedRead(child string, row int64, generation uint64) {
	t := r.t
	t.Helper()
	var queuedGeneration uint64
	var unleased bool
	if err := r.st.Pool().QueryRow(context.Background(), `select (payload->>'generation')::bigint, lease_until is null
		from outbox where id = $1 and issue = $2 and kind = 'close_read'`, row, child).Scan(&queuedGeneration, &unleased); err != nil {
		t.Fatalf("the original queued close read did not survive to withdrawal: %v", err)
	}
	if queuedGeneration+1 != generation || !unleased {
		t.Fatalf("the retained close read %d names generation %d, unleased %t, want the prior generation %d unleased",
			row, queuedGeneration, unleased, generation-1)
	}
	released := time.Now().UTC().Truncate(time.Microsecond)
	r.heldOutbox.releaseRow(row)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the original queued close read to execute and apply its real reply", func() bool {
		var applied bool
		if err := r.st.Pool().QueryRow(context.Background(), `select exists(select 1 from processed_events
			where source = 'outbox' and event_id like $1)`, fmt.Sprintf("close-read:%s:%d:%%", child, row)).Scan(&applied); err != nil {
			t.Fatal(err)
		}
		return applied
	})
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		read, err := r.records.NewestCheckRead(ctx, tx, child)
		if err != nil {
			return err
		}
		if read == nil || read.Generation != generation || read.ReadAt.Before(released) || read.Failure != "" || len(read.Answer) == 0 {
			return fmt.Errorf("stored read %+v, want generation %d read after release %s with an answer and no failure",
				read, generation, released)
		}
		return nil
	}); err != nil {
		t.Fatalf("queued-read generation capture: %v", err)
	}
}

<<<<<<< HEAD
||||||| merged common ancestors
func (r *ownerStepsRig) createRunningChildChange(held bool) (string, int64, int64) {
	t := r.t
	t.Helper()
	child, defect := r.seedMergedChildForChange()
	prior := r.restartStateOf(child)
	passing := record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child, Checks: []dispatch.CheckBlock{{
		BlockID: "c-after", When: dispatch.CheckAfterMerge, PassStands: dispatch.PassStands{Answer: dispatch.PassStandsYes},
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: prior.issue.Merge.SHA}},
	}}}}
	stale := passing
	stale.Results.Checks = slices.Clone(passing.Results.Checks)
	stale.Results.Checks[0].ComparedWith = []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: strings.Repeat("5", 40)}}
	r.applyChildCheckRead(child, "await-create", intake.CloseChecksRead{Issue: child, Generation: prior.issue.Generation, Answer: &stale})
	var queuedRead int64
	if err := r.st.Pool().QueryRow(context.Background(), `select id from outbox where issue = $1 and kind = 'close_read'
		and (payload->>'generation')::bigint = $2 and lease_until is null`, child, prior.issue.Generation).Scan(&queuedRead); err != nil {
		t.Fatalf("the verifying child's real queued read at generation %d: %v", prior.issue.Generation, err)
	}
	generation, changes := prior.issue.Generation+1, prior.issue.NextChanges+1
	createdIdentity := func(when string) restartState {
		t.Helper()
		got := r.restartStateOf(child)
		if got.issue.Generation != generation || got.issue.NextChange != generation || got.issue.NextChanges != changes ||
			got.issue.Tree != prior.issue.Tree || got.issue.NextChangeFollows != prior.issue.NextChangeFollows ||
			got.issue.Merge != prior.issue.Merge || got.defect(defect).CarriedBy != generation ||
			!got.defect(defect).Open() || !reflect.DeepEqual(got.gates, prior.gates) || got.pull != nil {
			t.Fatalf("created-child responsibility changed %s: issue %+v, defect %+v, gates %+v, pull %+v; "+
				"want generation/change %d, count %d, carried report and retained merge/follows/gates",
				when, got.issue, got.defect(defect), got.gates, got.pull, generation, changes)
		}
		return got
	}
	slots := func() []string {
		t.Helper()
		rows, err := r.st.Pool().Query(context.Background(), `select issue from slots order by issue`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var keys []string
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				t.Fatal(err)
			}
			keys = append(keys, key)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return keys
	}
	var holders []string
	if held {
		holders = []string{r.issues[1].key}
		if got := slots(); r.cfg.AdmissionCap != 1 || !reflect.DeepEqual(got, holders) {
			t.Fatalf("held-capacity setup: cap %d, slots %v, want cap 1 full with %v", r.cfg.AdmissionCap, got, holders)
		}
	}
	r.heldOutbox.hold(child, record.OutboxKindDispatchStatus)
	r.applyChildCheckRead(child, "create", intake.CloseChecksRead{Issue: child, Generation: prior.issue.Generation, Answer: &passing})
	created := createdIdentity("after the creation read")
	var oldReadKept bool
	if err := r.st.Pool().QueryRow(context.Background(), `select exists(select 1 from outbox
		where id = $1 and kind = 'close_read' and (payload->>'generation')::bigint = $2 and lease_until is null)`,
		queuedRead, prior.issue.Generation).Scan(&oldReadKept); err != nil || !oldReadKept {
		t.Fatalf("creation replaced or relabelled the old queued read %d: kept %t, %v", queuedRead, oldReadKept, err)
	}
	var todoRows int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox
		where issue = $1 and kind = 'dispatch_status' and payload->>'status' = 'todo' and lease_until is null`,
		child).Scan(&todoRows); err != nil || todoRows != 1 {
		t.Fatalf("the creation's deferred todo rows = %d, %v, want one unleased real status write", todoRows, err)
	}
	if held {
		if created.issue.Phase != phase.Admitted || len(r.stepStartsOfGeneration(child, generation)) != 0 {
			t.Fatalf("the full-cap creation = %+v, starts %v, want admitted with no implementation start", created.issue, r.stepStartsOfGeneration(child, generation))
		}
		const obsoleteTask = "This obsolete planner start must finish before capacity frees."
		var row int64
		if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if err := workflow.StartOrOwe(ctx, tx, r.records, child, record.SuperviseRequest{Op: "start", Tree: r.key,
				Role: claim.RolePlanner, Generation: generation, Phase: phase.Planning, Task: obsoleteTask, Entry: 1}, time.Now().UTC()); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'
				and payload->>'task' = $2 and payload->>'needsSlot' = 'true' and lease_until is null`, child, obsoleteTask).Scan(&row)
		}); err != nil {
			t.Fatalf("queue the exact unleased slot-held planner start: %v", err)
		}
		result, err := r.apply(context.Background(), "controller", "retire-planner:"+child, intake.ControllerTick{})
		if err != nil || result.Duplicate || result.Unspent || result.Refusal != nil {
			t.Fatalf("the full-cap admission pass = %+v, %v, want an applied controller fact", result, err)
		}
		var remains bool
		if err := r.st.Pool().QueryRow(context.Background(), `select exists(select 1 from outbox where id = $1)`, row).Scan(&remains); err != nil {
			t.Fatal(err)
		}
		if remains {
			t.Fatalf("held-capacity exact-row-finished: obsolete planner row %d remains after the full-cap admission pass, before capacity frees", row)
		}
		after := createdIdentity("after the full-cap admission pass")
		if after.issue.Phase != phase.Admitted || !reflect.DeepEqual(after.plan, created.plan) ||
			!reflect.DeepEqual(after.phases, created.phases) || !reflect.DeepEqual(slots(), holders) || len(r.stepStartsOfGeneration(child, generation)) != 0 {
			t.Fatalf("the fenced-start repair changed admitted work: issue %+v, plan %+v, phases %+v, slots %v, starts %v",
				after.issue, after.plan, after.phases, slots(), r.stepStartsOfGeneration(child, generation))
		}
		r.person(http.MethodPatch, "/api/v1/issues/"+r.issues[1].key, map[string]string{"status": "done"}, http.StatusOK, nil)
	}
	r.waitPhaseOf(child, phase.Implementing)
	promoted := createdIdentity("after gate opening")
	starts := r.stepStartsOfGeneration(child, generation)
	if want := []string{planwords.DefaultTask + " step 1 starts 1 run open"}; !reflect.DeepEqual(starts, want) ||
		promoted.plan == nil || promoted.plan.Version.Source != record.PlanSourceDefault ||
		len(promoted.plan.Tasks) != 1 || promoted.plan.Tasks[0].Task != planwords.DefaultTask ||
		promoted.plan.Tasks[0].Counts.Pass != 0 || promoted.plan.Tasks[0].State != record.TaskRunning ||
		promoted.plan.Tasks[0].Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
		t.Fatalf("the gate opening = %+v, plan %+v, starts %v, want one default implementation at step 1 pass 0",
			promoted.issue, promoted.plan, starts)
	}
	client := dispatch.New(r.dispatch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(r.dispatch.token, nil))
	r.heldOutbox.releaseKind(child, record.OutboxKindDispatchStatus)
	var echo intake.DispatchIssue
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the creation's real delayed todo echo to be consumed after gate opening", func() bool {
		for _, event := range issueFactsOf(loggedEventsAfter(t, client, child, promoted.issue.LastDispatchSeq)) {
			if event.Status == "todo" {
				echo = event
				break
			}
		}
		return echo.Seq > promoted.issue.LastDispatchSeq && readIssue(t, r.st.Pool(), child).LastDispatchSeq >= echo.Seq
	})
	if !echo.DaemonActor || echo.ActorSession != "" {
		t.Fatalf("the delayed creation echo = %+v, want Dispatch's daemon actor with no session", echo)
	}
	r.runningChildIdentity(child, promoted, starts, "after delayed creation todo echo")
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the creation's status work and reassertion echoes to settle", func() bool {
		shown, err := client.IssueRow(context.Background(), child)
		if err != nil {
			t.Fatal(err)
		}
		newest := r.newestIssueEventSeq(child)
		got := readIssue(t, r.st.Pool(), child)
		return shown.Status == "in_progress" && newest > echo.Seq &&
			got.Status == "in_progress" && got.DispatchStatus == "in_progress" && got.LastDispatchSeq >= newest
	})
	r.runningChildIdentity(child, promoted, starts, "after delayed creation reassertion and echo")
	for _, call := range r.rt.Calls() {
		if call.Spec.Issue == child && call.Spec.Role == claim.RolePlanner && (call.Method == "Spawn" || call.Method == "Resume") {
			t.Fatalf("the obsolete planner started: %+v", call)
		}
	}
	return child, defect, queuedRead
}

=======
func (r *ownerStepsRig) createRunningChildChange(held bool) (string, int64, int64) {
	t := r.t
	t.Helper()
	child, defect := r.seedMergedChildForChange()
	prior := r.restartStateOf(child)
	passing := record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child, Checks: []dispatch.CheckBlock{{
		BlockID: "c-after", When: dispatch.CheckAfterMerge, PassStands: dispatch.PassStands{Answer: dispatch.PassStandsYes},
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: prior.issue.Merge.SHA}},
	}}}}
	stale := passing
	stale.Results.Checks = slices.Clone(passing.Results.Checks)
	stale.Results.Checks[0].ComparedWith = []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: strings.Repeat("5", 40)}}
	r.applyChildCheckRead(child, "await-create", intake.CloseChecksRead{Issue: child, Generation: prior.issue.Generation, Answer: &stale})
	var queuedRead int64
	if err := r.st.Pool().QueryRow(context.Background(), `select id from outbox where issue = $1 and kind = 'close_read'
		and (payload->>'generation')::bigint = $2 and lease_until is null`, child, prior.issue.Generation).Scan(&queuedRead); err != nil {
		t.Fatalf("the verifying child's real queued read at generation %d: %v", prior.issue.Generation, err)
	}
	generation, changes := prior.issue.Generation+1, prior.issue.NextChanges+1
	createdIdentity := func(when string) restartState {
		t.Helper()
		got := r.restartStateOf(child)
		if got.issue.Generation != generation || got.issue.NextChange != generation || got.issue.NextChanges != changes ||
			got.issue.Tree != prior.issue.Tree || got.issue.NextChangeFollows != prior.issue.NextChangeFollows ||
			got.issue.Merge != prior.issue.Merge || got.defect(defect).CarriedBy != generation ||
			!got.defect(defect).Open() || !reflect.DeepEqual(got.gates, prior.gates) || got.pull != nil {
			t.Fatalf("created-child responsibility changed %s: issue %+v, defect %+v, gates %+v, pull %+v; "+
				"want generation/change %d, count %d, carried report and retained merge/follows/gates",
				when, got.issue, got.defect(defect), got.gates, got.pull, generation, changes)
		}
		return got
	}
	slots := func() []string {
		t.Helper()
		rows, err := r.st.Pool().Query(context.Background(), `select issue from slots order by issue`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var keys []string
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				t.Fatal(err)
			}
			keys = append(keys, key)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return keys
	}
	var holders []string
	if held {
		holders = []string{r.issues[1].key}
		if got := slots(); r.cfg.AdmissionCap != 1 || !reflect.DeepEqual(got, holders) {
			t.Fatalf("held-capacity setup: cap %d, slots %v, want cap 1 full with %v", r.cfg.AdmissionCap, got, holders)
		}
	}
	r.heldOutbox.hold(child, record.OutboxKindDispatchStatus)
	r.applyChildCheckRead(child, "create", intake.CloseChecksRead{Issue: child, Generation: prior.issue.Generation, Answer: &passing})
	created := createdIdentity("after the creation read")
	var oldReadKept bool
	if err := r.st.Pool().QueryRow(context.Background(), `select exists(select 1 from outbox
		where id = $1 and kind = 'close_read' and (payload->>'generation')::bigint = $2 and lease_until is null)`,
		queuedRead, prior.issue.Generation).Scan(&oldReadKept); err != nil || !oldReadKept {
		t.Fatalf("creation replaced or relabelled the old queued read %d: kept %t, %v", queuedRead, oldReadKept, err)
	}
	var todoRows int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox
		where issue = $1 and kind = 'dispatch_status' and payload->>'status' = 'todo'`,
		child).Scan(&todoRows); err != nil || todoRows != 0 {
		t.Fatalf("the creation's todo writes = %d, %v, want none: the daemon writes no todo for a next change", todoRows, err)
	}
	if held {
		if created.issue.Phase != phase.Admitted || len(r.stepStartsOfGeneration(child, generation)) != 0 {
			t.Fatalf("the full-cap creation = %+v, starts %v, want admitted with no implementation start", created.issue, r.stepStartsOfGeneration(child, generation))
		}
		const obsoleteTask = "This obsolete planner start must finish before capacity frees."
		var row int64
		if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if err := workflow.StartOrOwe(ctx, tx, r.records, child, record.SuperviseRequest{Op: "start", Tree: r.key,
				Role: claim.RolePlanner, Generation: generation, Phase: phase.Planning, Task: obsoleteTask, Entry: 1}, time.Now().UTC()); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'
				and payload->>'task' = $2 and payload->>'needsSlot' = 'true' and lease_until is null`, child, obsoleteTask).Scan(&row)
		}); err != nil {
			t.Fatalf("queue the exact unleased slot-held planner start: %v", err)
		}
		result, err := r.apply(context.Background(), "controller", "retire-planner:"+child, intake.ControllerTick{})
		if err != nil || result.Duplicate || result.Unspent || result.Refusal != nil {
			t.Fatalf("the full-cap admission pass = %+v, %v, want an applied controller fact", result, err)
		}
		var remains bool
		if err := r.st.Pool().QueryRow(context.Background(), `select exists(select 1 from outbox where id = $1)`, row).Scan(&remains); err != nil {
			t.Fatal(err)
		}
		if remains {
			t.Fatalf("held-capacity exact-row-finished: obsolete planner row %d remains after the full-cap admission pass, before capacity frees", row)
		}
		after := createdIdentity("after the full-cap admission pass")
		if after.issue.Phase != phase.Admitted || !reflect.DeepEqual(after.plan, created.plan) ||
			!reflect.DeepEqual(after.phases, created.phases) || !reflect.DeepEqual(slots(), holders) || len(r.stepStartsOfGeneration(child, generation)) != 0 {
			t.Fatalf("the fenced-start repair changed admitted work: issue %+v, plan %+v, phases %+v, slots %v, starts %v",
				after.issue, after.plan, after.phases, slots(), r.stepStartsOfGeneration(child, generation))
		}
		r.person(http.MethodPatch, "/api/v1/issues/"+r.issues[1].key, map[string]string{"status": "done"}, http.StatusOK, nil)
	}
	r.waitPhaseOf(child, phase.Implementing)
	promoted := createdIdentity("after gate opening")
	starts := r.stepStartsOfGeneration(child, generation)
	if want := []string{planwords.DefaultTask + " step 1 starts 1 run open"}; !reflect.DeepEqual(starts, want) ||
		promoted.plan == nil || promoted.plan.Version.Source != record.PlanSourceDefault ||
		len(promoted.plan.Tasks) != 1 || promoted.plan.Tasks[0].Task != planwords.DefaultTask ||
		promoted.plan.Tasks[0].Counts.Pass != 0 || promoted.plan.Tasks[0].State != record.TaskRunning ||
		promoted.plan.Tasks[0].Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
		t.Fatalf("the gate opening = %+v, plan %+v, starts %v, want one default implementation at step 1 pass 0",
			promoted.issue, promoted.plan, starts)
	}
	r.heldOutbox.releaseKind(child, record.OutboxKindDispatchStatus)
	r.runningChildIdentity(child, promoted, starts, "after the release of the held status rows")
	for _, call := range r.rt.Calls() {
		if call.Spec.Issue == child && call.Spec.Role == claim.RolePlanner && (call.Method == "Spawn" || call.Method == "Resume") {
			t.Fatalf("the obsolete planner started: %+v", call)
		}
	}
	return child, defect, queuedRead
}

>>>>>>> d4c493a1
type seededChild struct {
	createdIssue
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

func (r *ownerStepsRig) seededChildOnBoard(title, status string, plan func(key string) string) (seededChild, string) {
	r.t.Helper()
	var child seededChild
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": title,
		"parent": r.key, "spec": "Keep the retry within its budget.\n"}, http.StatusCreated, &child)
	artifact := ""
	if plan != nil {
		artifact = plan(child.Key)
	}
	r.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": status, "labels": []string{"legion"}}, http.StatusOK, &child.createdIssue)
	return child, artifact
}

func (r *ownerStepsRig) putSeededChild(ctx context.Context, tx pgx.Tx, issue record.Issue, gate string, plan record.PlanVersion,
	tasks []record.PlanTask, steps []record.PlanStep, row record.PhaseRow, from phase.Phase, defect record.Defect) (int64, error) {
	if err := recordtest.WriteIssue(ctx, tx, r.records, issue); err != nil {
		return 0, err
	}
	if wrote, err := r.records.PutMergeSnapshot(ctx, tx, issue.Key, issue.Merge); err != nil {
		return 0, err
	} else if !wrote {
		return 0, fmt.Errorf("the retained merge snapshot of %s was not stored", issue.Key)
	}
	approved := 1
	if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: issue.Key, ArtifactID: gate,
		LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true}); err != nil {
		return 0, err
	}
	if err := r.records.PutPlan(ctx, tx, plan, tasks, steps); err != nil {
		return 0, err
	}
	if _, err := recordtest.SeedAt(ctx, tx, r.records, issue, issue.Phase); err != nil {
		return 0, err
	}
	if err := r.records.PutPhase(ctx, tx, row); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `update step_starts set entry = $4, entry_task = $5, entry_from = $6, started_at = $7
		where issue = $1 and generation = $2 and role = $3 and starts = (
			select max(starts) from step_starts where issue = $1 and generation = $2 and role = $3)`,
		issue.Key, issue.Generation, row.Role, row.Entry, row.EntryTask, from, row.EntryRaisedAt); err != nil {
		return 0, err
	}
	return r.records.PutDefect(ctx, tx, defect)
}

func (r *ownerStepsRig) seedMergedChildForChange() (string, int64) {
	t := r.t
	t.Helper()
	const title = "A merged child needing a next change"
	child, _ := r.seededChildOnBoard(title, "testing", nil)
	root, now := r.key, time.Now().UTC().Truncate(time.Microsecond)
	var defect int64
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue := record.Issue{Key: child.Key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: root, Parent: &root,
			Project: r.cfg.Project, Title: title, Phase: phase.Verifying, Generation: 1,
			NextChanges: 0, NextChangeFollows: r.number + 1, NextChangeFollowsRepo: liveRepo, Status: "testing", DispatchStatus: "testing",
			Rank: child.Rank, LastDispatchSeq: child.LastSeq, HandedOver: true, MergerCompletionOwed: false,
			Merge: record.Merge{Repo: liveRepo, Number: r.number + 1, Base: "main", Head: stepRecordsHead,
				SHA: strings.Repeat("6", 40), MergedAt: now}}
		issue.CloseWait, _ = json.Marshal(record.StoredWait{Entered: now, EnteredGeneration: issue.Generation})
		var err error
		defect, err = r.putSeededChild(ctx, tx, issue, child.PrimaryArtifactID,
			record.PlanVersion{Issue: child.Key, Generation: 1, Version: 1, Source: record.PlanSourceOwner, GivenBy: r.token(claim.RoleArchitect), GivenAt: now},
			[]record.PlanTask{{Issue: child.Key, Generation: 1, Task: "old", PlanVersion: 1, BlockText: "The merged work.",
				State: record.TaskDone, Counts: record.ReturnCounts{Pass: 3}, Branch: claim.IssueBranch(child.Key)}},
			[]record.PlanStep{{Issue: child.Key, Generation: 1, Task: "old", Position: 1, Role: "implementer",
				Type: planwords.TypeImplementation, Agent: "implementer"}},
			record.PhaseRow{Issue: child.Key, Role: claim.RoleMerger, Claim: r.tokenOf(child.Key, claim.RoleMerger), Entry: 7,
				EntryTask: "The settled merge.", StepTask: "old", StepPlace: 1, EntryRaisedAt: now}, phase.Merging,
			record.Defect{Issue: child.Key, Generation: 1, Kind: record.DefectKindDefect, Text: "The retry exceeds its budget.",
				Role: claim.RoleMerger, Head: stepRecordsHead, ReportedAt: now})
		return err
	}); err != nil {
		t.Fatalf("seed the merged verifying child: %v", err)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the merged child's verifying status in Dispatch and the record", func() bool {
		var shown struct {
			Status string `json:"status"`
		}
		if err := r.personRead("/api/v1/issues/"+child.Key, &shown); err != nil {
			t.Fatal(err)
		}
		got := readIssue(t, r.st.Pool(), child.Key)
		return shown.Status == "testing" && got.Phase == phase.Verifying && got.LastDispatchSeq >= child.LastSeq
	})
	return child.Key, defect
}

func (r *ownerStepsRig) seedRunningChildChange() (string, int64) {
	r.t.Helper()
	const title = "A child on its next change"
	child, artifact := r.seededChildOnBoard(title, "in_progress", func(key string) string {
		return r.documentOf(key, "plan.md", planOf("implementer", "reviewer"))
	})
	root, now := r.key, time.Now().UTC().Truncate(time.Microsecond)
	var defect int64
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue := record.Issue{Key: child.Key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: root, Parent: &root,
			Project: r.cfg.Project, Title: title, Phase: phase.Implementing, Generation: 2, NextChange: 2,
			NextChanges: 1, NextChangeFollows: r.number + 1, NextChangeFollowsRepo: liveRepo, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: child.Rank, LastDispatchSeq: child.LastSeq, HandedOver: true,
			Merge: record.Merge{Repo: liveRepo, Number: r.number + 1, Base: "main", Head: stepRecordsHead,
				SHA: strings.Repeat("6", 40), MergedAt: now.Add(-time.Hour)}}
		issue.CloseWait, _ = json.Marshal(record.StoredWait{Entered: now, EnteredGeneration: issue.Generation})
		var err error
		defect, err = r.putSeededChild(ctx, tx, issue, child.PrimaryArtifactID,
			record.PlanVersion{Issue: child.Key, Generation: 2, Version: 1, ArtifactID: artifact,
				Source: record.PlanSourceOwner, GivenBy: r.token(claim.RoleArchitect), GivenAt: now},
			[]record.PlanTask{{Issue: child.Key, Generation: 2, Task: "a", PlanVersion: 1, BlockText: "Keep the retry within its budget.",
				State:  record.TaskWaiting,
				Counts: record.ReturnCounts{Pass: 3}, Branch: claim.IssueBranch(child.Key)}},
			[]record.PlanStep{
				{Issue: child.Key, Generation: 2, Task: "a", Position: 1, Role: "implementer", Type: planwords.TypeImplementation, Agent: "implementer"},
				{Issue: child.Key, Generation: 2, Task: "a", Position: 2, Role: "reviewer", Type: planwords.TypeReview, Agent: "reviewer"},
			},
			record.PhaseRow{Issue: child.Key, Role: claim.RoleImplementer, Claim: r.tokenOf(child.Key, claim.RoleImplementer),
				Entry: 7, EntryTask: "Continue the child's existing implementation.", StepTask: "a", StepPlace: 1,
				EntryRaisedAt: now}, phase.Admitted,
			record.Defect{Issue: child.Key, Generation: 1, Kind: record.DefectKindDefect, Text: "The retry exceeds its budget.",
				Role: claim.RoleMerger, Head: stepRecordsHead, ReportedAt: now, CarriedBy: 2})
		return err
	}); err != nil {
		r.t.Fatalf("seed the running child's next change: %v", err)
	}
	return child.Key, defect
}

func issueFactsOf(events []loggedEvent) []intake.DispatchIssue {
	var issues []intake.DispatchIssue
	for _, event := range events {
		if issue, ok := event.fact.(intake.DispatchIssue); ok {
			issues = append(issues, issue)
		}
	}
	return issues
}

func loggedEventsAfter(t *testing.T, client *dispatch.HTTPClient, key string, after int64) []loggedEvent {
	t.Helper()
	raw, err := client.EventsAfter(context.Background(), key, after)
	if err != nil {
		t.Fatalf("read the events of %s after %d: %v", key, after, err)
	}
	project := claim.ProjectOfKey(key)
	entries, err := decodeEventLog(project, key, raw)
	if err != nil {
		t.Fatalf("decode the events of %s after %d: %v", key, after, err)
	}
	events := make([]loggedEvent, len(entries))
	for i, entry := range entries {
		var head struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw[i], &head); err != nil {
			t.Fatalf("read the type of the event %d of %s: %v", entry.seq, key, err)
		}
		events[i] = loggedEvent{seq: entry.seq, kind: head.Type}
		if entry.issue != nil {
			events[i].fact = *entry.issue
			continue
		}
		fact, _, err := intake.DecodeDispatchEvent(project, key, raw[i])
		if err != nil {
			t.Fatalf("decode the event %d of %s (%s) as the consumer does: %v", entry.seq, key, head.Type, err)
		}
		events[i].fact = fact
	}
	return events
}

type loggedEvent struct {
	seq  int64
	kind string
	fact intake.Fact
}

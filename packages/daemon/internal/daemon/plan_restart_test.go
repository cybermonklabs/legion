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

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	planwords "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, r.key+" to leave implementing", r.d.stateMeets(func(s api.State) bool {
		stands = string(s.Issues[r.key].Phase)
		return stands != string(phase.Implementing)
	}))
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
	if _, err := tx.Exec(ctx, `update retained_runs set entry = $4, entry_task = $5, entry_from = $6, started_at = $7
		where issue = $1 and generation = $2 and role = $3 and starts = (
			select max(starts) from retained_runs where issue = $1 and generation = $2 and role = $3)`,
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

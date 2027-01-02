package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type lineFacts struct {
	upgradeFacts
	Stands string
	Runs   []lineRun
	Branch lineBaseFacts
}

type lineRun struct{ ID, Kind, Role, Run, Task, Result, Session, Forgotten string }

const lineLookWaits = 4 * time.Minute

func TestLineLeave(t *testing.T) {
	owner := []string{"implementer", "tester", "reviewer"}
	for _, row := range []struct {
		name, stands, forget, pushed string
		plan                         []string
	}{
		{name: "mergeowner", stands: "merge", plan: owner},
		{name: "mergedefault", stands: "merge"},
		{name: "verifyowner", stands: "verify", plan: owner},
		{name: "verifydefault", stands: "verify"},
		{name: "atstep", stands: "step", plan: owner},
		{name: "returned", stands: "returned", plan: owner},
		{name: "stopped", stands: "stopped", plan: owner},
		{name: "norecord", stands: "merge", forget: "tester", plan: owner},
		{name: "contradicts", stands: "merge", forget: "tester", plan: owner},
		{name: "testerpush", stands: "merge", pushed: "by the tester", plan: owner},
		{name: "testerpushmerged", stands: "verify", pushed: "by the tester", plan: owner},
		{name: "pushbetween", stands: "merge", pushed: "before the review", plan: owner},
		{name: "pushbetweenmerged", stands: "verify", pushed: "before the review", plan: owner},
		{name: "retaken", stands: "retaken", pushed: "by the tester", plan: owner},
		{name: "accepting", stands: "accepting"},
		{name: "lostworker", stands: "lostworker", plan: owner},
		{name: "icebox", stands: "icebox", plan: owner},
		{name: "linger", stands: "linger", plan: owner},
		{name: "stoppedbeside", stands: "stoppedbeside"},
		{name: "returnwaits", stands: "returnwaits"},
		{name: "passedwaits", stands: "passedwaits"},
		{name: "inputreturned", stands: "inputreturned"},
		{name: "signedwaits", stands: "signedwaits", plan: []string{"implementer", "tester", "reviewer", "acceptance:owner"}},
		{name: "mergerwaits", stands: "mergerwaits", plan: owner},
		{name: "twotasks", stands: "twotasks"},
		{name: "retroopen", stands: "retroopen", plan: owner},
		{name: "stoppedmerged", stands: "stoppedmerged", plan: []string{"implementer", "tester", "reviewer", "acceptance:owner"}},
		{name: "planned", stands: "planned"},
		{name: "plannedpaused", stands: "planned"},
		{name: "reviewing", stands: "reviewing"},
		{name: "reviewingpaused", stands: "reviewing"},
		{name: "reviewed", stands: "reviewed"},
		{name: "reviewedpaused", stands: "reviewed"},
		{name: "backlog", stands: "backlog", plan: owner},
		{name: "backlogpaused", stands: "backlog", plan: owner},
		{name: "todountaken", stands: "todountaken", plan: owner},
		{name: "parkedicebox", stands: "verify", plan: owner},
		{name: "parkedbacklog", stands: "verify", plan: owner},
		{name: "releasedicebox", stands: "verify", plan: owner},
		{name: "signedbase", stands: "signedbase"},
		{name: "signedbasegoes", stands: "signedbase"},
		{name: "signedchange", stands: "signedchange"},
		{name: "signedchangegoes", stands: "signedchange"},
		{name: "mergedbase", stands: "mergedbase"},
		{name: "inputreturnedgoes", stands: "inputreturned"},
	} {
		t.Run(row.name, func(t *testing.T) { leaveTheLine(t, row.name, row.stands, row.forget, row.pushed, row.plan) })
	}
}

func lineNATS(t *testing.T) string {
	t.Helper()
	url := testnats.InProcessURL(t)
	js, err := jetstream.New(testnats.Connect(t, url))
	if err != nil {
		t.Fatal(err)
	}
	testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	return url
}

func leaveTheLine(t *testing.T, name, stands, forget, pushed string, steps []string) {
	ctx := context.Background()
	proof := newLiveProofOn(t, lineNATS(t))
	proof.cfg.Models = []string{planProberModel}
	if stands == "lostworker" {
		proof.cfg.LaunchFailureLimit = 1
	}
	if stands == "linger" {
		proof.cfg.Linger = 2 * time.Hour
	}
	parkedAs, parked := strings.CutPrefix(name, "parked")
	paused := strings.HasSuffix(name, "paused")
	if as, released := strings.CutPrefix(name, "released"); released {
		parkedAs, parked, paused = as, true, true
	}
	if paused || parked {
		proof.cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
			Namespace: "legion", Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
			Kubeconfig: writeKubeconfig(t, "https://127.0.0.1:1", "test"), Resources: config.DefaultResources(),
			RepositoryCache: config.DefaultRepositoryCache(),
			IdleRelease:     config.IdleReleaseConfig{IdleMinutes: 60, BackstopMinutes: 120},
		}}
	}
	project := config.Project{}
	scene, goes := lineBaseScene(name)
	if stands == "verify" || scene == "mergedbase" {
		project.ProductionCheck = claim.RoleTester
	}
	var board *scratchDispatch
	if scene == "" {
		board = startScratchDispatchOn(t, scratchDispatchOptions{})
	}
	var two *tasksRig
	var r *ownerStepsRig
	var moved lineBaseFacts
	if scene != "" {
		two = lineBaseRig(t, &proof, project, goes)
		two.boot()
		two.registerArchitects()
		architect := two.worker(claim.RoleArchitect)
		architect.walksSteps.Store(true)
		architect.turnsAtArrival.Store(true)
		two.keepSessionFile(two.key, architect.session)
		r = two.ownerStepsRig
	} else if stands == "twotasks" || stands == "stoppedbeside" || slices.Contains([]string{"returnwaits", "passedwaits", "inputreturned"}, stands) {
		two = newTasksPodRig(t, &proof, false)
		two.ownerStepsRig = seededOwnerStepsRig(t, proof, board, 1, project, nil)
		two.boot()
		two.registerArchitects()
		architect := two.worker(claim.RoleArchitect)
		architect.walksSteps.Store(true)
		architect.turnsAtArrival.Store(true)
		two.keepSessionFile(two.key, architect.session)
		r = two.ownerStepsRig
	} else {
		r = newOwnerStepsRig(t, proof, board, 1, project, func(r *ownerStepsRig) {
			if paused || parked {
				r.tune = func(o *overrides) { o.clock, o.podLoadSettle = nil, tasksRigLoadSettle }
			}
		})
	}
	artifact := ""
	if two != nil {
		steps = []string{"implementer", "reviewer"}
		plan := tasksPlan{order: []string{"a", "b"}, needs: map[string][]string{"a": nil, "b": {"a"}}, steps: map[string]string{"a": "implementer reviewer", "b": "implementer reviewer"}}
		if stands == "stoppedbeside" {
			plan = tasksPlan{order: []string{"a", "b", "c"}, needs: map[string][]string{"a": nil, "b": nil, "c": {"a", "b"}},
				steps: map[string]string{"a": "implementer reviewer", "b": "implementer reviewer", "c": "tester"}}
		}
		if stands == "returnwaits" {
			plan = tasksPlan{order: []string{"a", "b", "c"}, needs: map[string][]string{"a": nil, "b": nil, "c": {"a", "b"}},
				steps: map[string]string{"a": "implementer:k reviewer:ar", "b": "implementer:k reviewer:br", "c": "tester"}}
		}
		if stands == "inputreturned" {
			plan = tasksPlan{order: []string{"a", "b", "c"}, needs: map[string][]string{"a": nil, "b": nil, "c": {"a", "b"}},
				steps: map[string]string{"a": "implementer", "b": "implementer", "c": "tester reviewer"}}
		}
		if scene != "" {
			owned := "implementer tester reviewer acceptance:owner"
			if scene == "mergedbase" {
				owned = "implementer tester reviewer"
			}
			plan = tasksPlan{order: []string{"a"}, needs: map[string][]string{"a": nil}, steps: map[string]string{"a": owned}}
		}
		two.giveTasksPlan(plan)
	} else if steps == nil {
		steps = ownerStepsDefault
	} else {
		artifact = r.givePlan(steps...)
	}
	r.openGate(stepPhase(t, steps[0]))
	idle := func(role claim.Role) *stepClaimant {
		c := r.worker(role)
		c.take()
		c.endTurn()
		return c
	}
	var last *stepClaimant
	subject := r.key
	heads := []string{stepRecordsHead}
	testsAndMoves := func(next phase.Phase) {
		tester := r.worker(claim.RoleTester)
		tester.take()
		head := stepRecordsHead
		if pushed == "by the tester" {
			pushHead(r, lineSecondHead)
			head = lineSecondHead
		}
		r.finish(tester, "test", testCompletion(head), next)
		if pushed == "before the review" {
			pushHead(r, lineSecondHead)
		}
		heads = append(heads, lineSecondHead)
	}
	switch stands {
	case "twotasks":
		starts := two.takeStarts("a")
		step, _ := taskStepOf(starts["a"].prompt)
		two.workStep(starts["a"].agent, step)
		for last == nil {
			c, next := two.nextStep("the next step of the plan of two tasks")
			if next.task == "b" {
				c.endTurn()
				last = c
				break
			}
			two.workStep(c, next)
		}
	case "stoppedbeside":
		starts := two.takeStarts("a", "b")
		step, _ := taskStepOf(starts["a"].prompt)
		two.workStep(starts["a"].agent, step)
		reviewer, _ := two.stepWhere("the review of the first task", func(step taskStep) bool { return step.task == "a" })
		reviewer.endTurn()
		last = starts["b"].agent
		last.endTurn()
		architect := two.worker(claim.RoleArchitect)
		stopTask(t, r, architect, "a")
		testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "the first task to stop beside the second, which runs", func() bool {
			states := two.taskStates()
			return states["a"] == record.TaskStopped && states["b"] == record.TaskRunning
		})
	case "returnwaits":
		first, step := two.stepWhere("the implementer of the first task", func(step taskStep) bool { return step.task == "a" })
		two.workStep(first, step)
		busy, _ := two.stepWhere("the same agent's work on the second task", func(step taskStep) bool { return step.task == "b" })
		busy.endTurn()
		last = busy
		two.changesAsked = map[string]int{"a": 1}
		reviewer, step := two.stepWhere("the review of the first task", func(step taskStep) bool { return step.task == "a" })
		two.workStep(reviewer, step)
		testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "the returned first task to wait at its first place for its busy agent", func() bool {
			var place int
			var waits string
			if err := r.st.Pool().QueryRow(ctx, `select position, step_wait from plan_tasks where issue = $1 and task = 'a'`, r.key).Scan(&place, &waits); err != nil {
				t.Fatal(err)
			}
			return place == 1 && waits == "agent"
		})
	case "signedbase", "signedchange", "mergedbase":
		last, moved = two.movesTheBranch(name, scene)
		if goes {
			two.goesOn(name)
			return
		}
	case "passedwaits":
		onTask := func(task string) func(taskStep) bool { return func(step taskStep) bool { return step.task == task } }
		starts := two.takeStarts("a")
		work, _ := taskStepOf(starts["a"].prompt)
		two.workStep(starts["a"].agent, work)
		two.workStep(two.stepWhere("the review of the first task", onTask("a")))
		two.workStep(two.stepWhere("the work on the second task", onTask("b")))
		reviewer, review := two.stepWhere("the review of the second task", onTask("b"))
		two.inPod(work.dir, "commit", "--quiet", "--allow-empty", "-m", "a later commit, which no check has read")
		two.inPod(work.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+work.branch)
		pull, moved := two.openPullOf(work.branch), two.repo.Head(t, work.branch)
		payload := livePullRequestEvent{action: "synchronize", number: pull, issue: r.key, head: moved, base: "main", title: r.key + ": a", updated: time.Now().UTC()}
		r.waitProcessed(r.publishPullRequest(payload, fmt.Sprintf("pr-%d-synchronize-%.8s", pull, moved)))
		testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "the old daemon to read the later commit", func() bool {
			var head string
			err := r.st.Pool().QueryRow(ctx, `select head_sha from pull_requests where issue = $1 and number = $2`, r.key, pull).Scan(&head)
			return err == nil && head == moved
		})
		two.workStep(reviewer, review)
		last = reviewer
		waits := testwait.Holds(45*time.Second, 100*time.Millisecond, func() bool { return two.taskRows()["b"].wait == record.StepWaitAttestation })
		fmt.Printf("OLD %s the tasks stand at %+v\n", name, two.taskRows())
		if !waits {
			t.Fatalf("the second task passed its last check and does not wait for a check of the first task's later commit: %+v", two.taskRows())
		}
	case "inputreturned":
		starts := two.takeStarts("a", "b")
		for _, id := range []string{"a", "b"} {
			step, _ := taskStepOf(starts[id].prompt)
			two.workStep(starts[id].agent, step)
		}
		tester, tested := two.nextStep("the tester of the last task")
		failed := api.HandoffCompleteRequest{Summary: "A fails; B passes. Repair A only.", Commit: two.repo.Head(t, tested.branch), Verdict: "fail", FailedTasks: []string{"a"}}
		failed.Report = two.report(tester.session, "test")
		if status, body := r.complete(tester, failed); status != http.StatusOK {
			t.Fatalf("the failed report of the last task = %d %s", status, body)
		}
		tester.endTurn()
		two.assertAttestationReturn()
		returned, again := two.nextStep("the returned first task")
		if goes {
			two.workStep(returned, again)
			two.goesOn(name)
			return
		}
		last = returned
		last.endTurn()
		two.assertAttestationReturn()
		fmt.Printf("OLD %s the tasks stand at %+v\n", name, two.taskRows())
	case "signedwaits":
		for i, step := range steps[:len(steps)-1] {
			r.runStep(step, answerPass, stepPhase(t, steps[i+1]))
		}
		pushHead(r, lineSecondHead)
		heads = append(heads, lineSecondHead)
		last = r.worker(claim.RoleArchitect)
		last.ownTurn()
		if status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", api.SignOffRequest{GrantID: last.grant(), Issue: r.key, Task: "a"}, false); status != http.StatusOK {
			t.Fatalf("the sign-off at the later commit = %d %s", status, body)
		}
		testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "the signed acceptance to wait for a check of the later commit", func() bool {
			var waits string
			if err := r.st.Pool().QueryRow(ctx, `select step_wait from plan_tasks where issue = $1 and task = 'a'`, r.key).Scan(&waits); err != nil {
				t.Fatal(err)
			}
			return waits == string(record.StepWaitAttestation)
		})
	case "stoppedmerged":
		for i, step := range steps[:len(steps)-1] {
			r.runStep(step, answerPass, stepPhase(t, steps[i+1]))
		}
		last = r.worker(claim.RoleArchitect)
		stopTask(t, r, last, "a")
		stoppedMerged(r, name)
	case "step", "stopped":
		r.runStep("implementer", answerPass, phase.Testing)
		last = idle(claim.RoleTester)
		if stands == "stopped" {
			last = r.worker(claim.RoleArchitect)
			stopTask(t, r, last, "a")
			time.Sleep(3 * time.Second)
		}
	case "lostworker":
		refuse := func(context.Context) error { return errors.New("the test's runtime starts no process") }
		r.worker(claim.RoleImplementer)
		r.spawnHold.Store(&refuse)
		r.runStep("implementer", answerPass, phase.Testing)
		last = r.worker(claim.RoleArchitect)
		stopped := testwait.Holds(time.Minute, 200*time.Millisecond, func() bool {
			var told bool
			if err := r.st.Pool().QueryRow(ctx, `select exists (select 1 from claims where issue = $1 and role = 'tester' and state = 'failed')`, r.key).Scan(&told); err != nil {
				t.Fatal(err)
			}
			return told
		})
		time.Sleep(5 * time.Second)
		fmt.Printf("OLD %s the tester's claim is %s, and the issue stands in %s\n", name, r.d.claim(r.token(claim.RoleTester)).State, r.d.state().Issues[r.key].Phase)
		if !stopped {
			t.Fatalf("the tester's claim did not fail in a minute of refused launches")
		}
	case "planned", "reviewing", "reviewed":
		r.work(claim.RolePlanner, "plan", api.HandoffCompleteRequest{Summary: "planned", Commit: linePlannerCommit}, phase.Implementing)
		if stands == "planned" {
			last = idle(claim.RoleImplementer)
			break
		}
		r.runStep("implementer", answerPass, phase.Testing)
		r.runStep("tester", answerPass, phase.Reviewing)
		if stands == "reviewing" {
			last = idle(claim.RoleReviewer)
			break
		}
		reviewer := r.worker(claim.RoleReviewer)
		reviewer.take()
		reviewAt(r, reviewer, record.ReviewApprove, stepRecordsHead)
		r.waitPhase(phase.Accepting)
		r.finish(reviewer, "review", api.HandoffCompleteRequest{Summary: "reviewed the head", Commit: stepRecordsHead}, phase.Accepting)
		last = r.worker(claim.RoleArchitect)
		if prompt, told := last.receiveWithin(20*time.Second, func(*stepClaimant) {}); told {
			last.answer()
			last.startTurn(prompt)
			last.endTurn()
		}
		fmt.Printf("OLD %s the reviewer completed after its review, and the issue stands in %s\n", name, r.d.state().Issues[r.key].Phase)
	case "backlog", "todountaken":
		r.runStep("implementer", answerPass, phase.Testing)
		idle(claim.RoleTester)
		last = r.worker(claim.RoleArchitect)
		r.personMoves("backlog", "issue.updated")
		testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "the old daemon to take the move to backlog", func() bool {
			return string(r.d.state().Issues[r.key].Status) == "backlog"
		})
		time.Sleep(5 * time.Second)
	case "icebox":
		r.runStep("implementer", answerPass, phase.Testing)
		idle(claim.RoleTester)
		last = r.worker(claim.RoleArchitect)
		r.personMoves("icebox", "issue.updated")
		testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "the old daemon to take the move to icebox", func() bool {
			return string(r.d.state().Issues[r.key].Status) == "icebox"
		})
		time.Sleep(5 * time.Second)
	case "linger":
		r.runStep("implementer", answerPass, phase.Testing)
		idle(claim.RoleTester)
		child := r.childInBacklog()
		subject = child
		if status, body := r.d.request(http.MethodPost, "/legion/v1/waves/release",
			api.WaveReleaseRequest{GrantID: r.worker(claim.RoleArchitect).grant(), Issues: []string{child}}, false); status != http.StatusOK {
			t.Fatalf("release_children of %s = %d %s", child, status, body)
		}
		r.waitPhaseOf(child, phase.Implementing, phase.Planning)
		first := claim.RoleImplementer
		if r.d.state().Issues[child].Phase == phase.Planning {
			first = claim.RolePlanner
		}
		worker := r.workerOf(child, first)
		worker.take()
		worker.endTurn()
		last = worker
		r.personMoves("done", "issue.closed")
		testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "the closed tree to linger over its open child", func() bool {
			var lingers bool
			if err := r.st.Pool().QueryRow(ctx, `select linger_until is not null from issues where key = $1`, r.key).Scan(&lingers); err != nil {
				t.Fatal(err)
			}
			return lingers
		})
		time.Sleep(5 * time.Second)
	case "accepting":
		for i, step := range steps[:len(steps)-1] {
			r.runStep(step, answerPass, stepPhase(t, steps[i+1]))
		}
		last = r.worker(claim.RoleArchitect)
	case "retaken":
		r.runStep("implementer", answerPass, phase.Testing)
		testsAndMoves(phase.Reviewing)
		reviewer := r.worker(claim.RoleReviewer)
		reviewer.take()
		reviewer.endTurn()
		reviewAt(r, reviewer, record.ReviewRequestChanges, heads[len(heads)-1])
		r.waitPhase(phase.Implementing)
		last = idle(claim.RoleImplementer)
	case "returned":
		r.runStep("implementer", answerPass, phase.Testing)
		r.runStep("tester", answerFail, phase.Implementing)
		last = idle(claim.RoleImplementer)
	default:
		for i, step := range steps {
			next := r.lastStepInto()
			if i+1 < len(steps) {
				next = stepPhase(t, steps[i+1])
			}
			if stands == "mergerwaits" && i+1 == len(steps) {
				r.worker(claim.Role(step))
				waits := func(context.Context) error { return supervise.ErrLaunchWaits }
				r.spawnHold.Store(&waits)
			}
			switch {
			case pushed != "" && step == "tester":
				testsAndMoves(next)
			case pushed != "" && step == "reviewer":
				reviewer := r.worker(claim.RoleReviewer)
				reviewer.take()
				reviewAt(r, reviewer, record.ReviewApprove, heads[len(heads)-1])
				r.finish(reviewer, "review", api.HandoffCompleteRequest{Summary: "reviewed the head", Commit: heads[len(heads)-1]}, next)
			default:
				r.runStep(step, answerPass, next)
			}
		}
		if stands == "retroopen" {
			idle(claim.RoleImplementer)
		} else {
			r.retro()
		}
		if stands == "mergerwaits" {
			last = r.worker(claim.RoleImplementer)
		} else {
			last = idle(claim.RoleMerger)
		}
	}
	if stands == "verify" {
		mergeAs(r, heads[len(heads)-1], lineMergeCommit)
		tester := r.worker(claim.RoleTester)
		opened, look := r.lookOpens(tester)
		wake := time.Now().Add(lineLookWaits)
		if status, body := r.complete(tester, api.HandoffCompleteRequest{Summary: "production does not carry the merge yet", Verdict: "pending",
			CheckOpenedAt: &opened, LookID: look, WakeAt: &wake}); status != http.StatusOK {
			t.Fatalf("the first look's report = %d %s", status, body)
		}
		tester.endTurn()
		last = tester
	}
	texts := func(query string, args ...any) []string {
		rows, err := r.st.Pool().Query(ctx, query, args...)
		if err != nil {
			t.Fatalf("run %q: %v", query, err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read %q: %v", query, err)
		}
		return lines
	}
	if merge := map[string]string{"merge": "open", "verify": "ended", "mergerwaits": ""}[stands]; merge != "" || stands == "mergerwaits" {
		if !testwait.Holds(45*time.Second, 100*time.Millisecond, func() bool {
			return len(texts(`select kind from step_starts where issue = $1 and kind = 'retro' and run = 'ended'`, r.key)) == 1 &&
				len(texts(`select kind from step_starts where issue = $1 and kind = 'merge' and ($2 = '' or run = $2)`, r.key, merge)) == 1
		}) {
			t.Fatalf("the first retro did not end with the merge %q: %q", merge, texts(`select kind || ' ' || role || ' ' || coalesce(run, '-') from step_starts where issue = $1 order by started_at`, r.key))
		}
	}
	time.Sleep(2 * time.Second)
	if paused {
		pausesTheProject(t, r, name)
	}
	if parked && paused {
		status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
		if status != http.StatusOK {
			t.Fatalf("resume the project = %d %s", status, body)
		}
		fmt.Printf("OLD %s RESUMED: %s\n", name, body)
		time.Sleep(5 * time.Second)
	}
	if parked {
		stands = "parked"
		controllerMoves(r, name, parkedAs)
	}
	if two != nil {
		r.claims = two.claims
	}
	if scene != "" {
		moved.Bundle = name + ".bundle"
		two.git.Run(two.repo.Dir(), "git", "bundle", "create", "--quiet", filepath.Join(os.Getenv(lineStoresEnv), moved.Bundle), "--all")
	}
	facts := lineFacts{Stands: stands, Branch: moved, upgradeFacts: upgradeFacts{Project: r.cfg.Project, Issue: subject, Root: r.key, Title: r.title(), Role: string(last.role), Token: string(last.token),
		Session: last.session, Number: r.number, Artifact: artifact, Heads: heads}}
	for _, token := range slices.Sorted(maps.Keys(r.claims)) {
		worker, held := r.claims[token], r.d.claim(token)
		fmt.Printf("OLD %s %s is %s at generation %d with a process %t, its stand-in ended %t\n", name, token, held.State, held.Generation, held.Locator != nil, worker.exited.Load())
		if held.Locator == nil || worker.exited.Load() || held.State == string(supervise.StateSuspended) || held.State == string(supervise.StateRetired) {
			continue
		}
		worker.mu.Lock()
		facts.Live = append(facts.Live, liveWorker{Token: string(worker.token), Issue: worker.issue, Role: string(worker.role), Tree: worker.tree, Session: worker.session,
			Secret: worker.secret, BootToken: worker.bootToken, Model: worker.model, SetModel: worker.setModel, Open: slices.Clone(worker.open), Counts: maps.Clone(worker.counts),
			Read: worker.read, OutsideForm: worker.outsideForm, Overflowed: worker.overflowed})
		worker.mu.Unlock()
	}
	if stands == "todountaken" {
		var moved createdIssue
		r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]any{"status": "todo"}, http.StatusOK, &moved)
		fmt.Printf("OLD %s the person's todo stands in Dispatch at sequence %d, and the old daemon stops without its event; the daemon holds the status %s\n", name, moved.LastSeq, r.d.state().Issues[r.key].Status)
	}
	r.d.stop()
	for _, text := range texts(`select json_build_object('ID', record->>'id', 'Kind', kind, 'Role', role, 'Run', run, 'Task', record->>'task', 'Result', record->>'result',
		'Session', record->>'session')::text from step_starts where issue = $1 order by started_at`, subject) {
		var run lineRun
		if err := json.Unmarshal([]byte(text), &run); err != nil {
			t.Fatal(err)
		}
		if name == "contradicts" && run.Role == forget && run.Kind == "step" {
			tag, err := r.st.Pool().Exec(ctx, `update phases set verdict = 'fail' where issue = $1 and role = $2`, r.key, forget)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("contradict the finished phase of the %s: %d rows, %v", forget, tag.RowsAffected(), err)
			}
			run.Forgotten = "the agreement of both sides: the old daemon's phase row says fail, Dispatch's step record says passed"
			fmt.Printf("OLD %s BY HAND the %s's finished run %s lost %s\n", name, forget, run.ID, run.Forgotten)
		} else if forget != "" && run.Role == forget && run.Kind == "step" {
			tag, err := r.st.Pool().Exec(ctx, `delete from phases where issue = $1 and role = $2`, r.key, forget)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("forget the finished phase of the %s: %d rows, %v", forget, tag.RowsAffected(), err)
			}
			r.deleteNode(run.ID)
			run.Forgotten = "the phase row and Dispatch's step record"
			fmt.Printf("OLD %s BY HAND the %s's finished run %s lost %s\n", name, forget, run.ID, run.Forgotten)
		}
		facts.Runs = append(facts.Runs, run)
	}
	for _, query := range []string{
		`select 'issue ' || (jsonb_strip_nulls(to_jsonb(i)))::text from issues i`,
		`select 'task ' || (jsonb_strip_nulls(to_jsonb(p)))::text from plan_tasks p`,
		`select 'start ' || (jsonb_strip_nulls(to_jsonb(s) - 'entry_task' - 'given_task'))::text from step_starts s order by started_at`,
		`select 'phase ' || (jsonb_strip_nulls(to_jsonb(p) - 'entry_task' - 'handoff_report'))::text from phases p order by step_place`,
		`select 'check ' || (jsonb_strip_nulls(to_jsonb(c)))::text from production_checks c`,
		`select 'claim ' || token || ' ' || state || ' suspended by ' || coalesce(nullif(suspended_by, ''), '-') || ' place ' || (locator is not null) || ' session ' || session from claims order by token`,
		`select 'pause ' || (jsonb_strip_nulls(to_jsonb(p)))::text from project_pauses p`,
		`select 'outbox ' || id || ' ' || kind || ' ' || payload::text from outbox order by id`,
	} {
		for _, line := range texts(query) {
			fmt.Printf("OLD %s ROW %.1400s\n", name, line)
		}
	}
	if read, err := r.readStepsOf(subject); err != nil {
		fmt.Printf("OLD %s DISPATCH's step records are unread: %v\n", name, err)
	} else {
		for _, task := range read.Tasks {
			for _, step := range task.Steps {
				text, _ := json.Marshal(step)
				fmt.Printf("OLD %s DISPATCH step record of task %s: %.700s\n", name, task.Task, text)
			}
		}
	}
	facts.Tokens = texts(`select token from claims order by token`)
	r.dispatch.stop()
	r.st.Close()
	out := os.Getenv(lineStoresEnv)
	identities := []databaseIdentity{dumpDatabase(t, r.cfg.PostgresDSN, filepath.Join(out, name+".daemon.dump")),
		dumpDatabase(t, r.dispatch.database, filepath.Join(out, name+".dispatch.dump"))}
	for file, value := range map[string]any{name + ".json": facts, name + ".identity.json": identities} {
		text, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, file), text, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, identity := range identities {
		fmt.Printf("OLD %s DATABASE %s of server %s, migration %s: %d rows in %d tables, dumped as %s in %d bytes, sha256 %s\n", name, identity.Database, identity.Server,
			identity.Migration, identity.Total, len(identity.Rows), identity.File, identity.Bytes, identity.SHA256)
	}
	fmt.Printf("OLD %s LEFT %d runs, %d live agents\n", name, len(facts.Runs), len(facts.Live))
}

const linePlannerCommit = "ba5e000000000000000000000000000000000000"

func pausesTheProject(t *testing.T, r *ownerStepsRig, name string) {
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "the move to the next release"}, true)
	if status != http.StatusOK {
		t.Fatalf("the operator's pause = %d %s", status, body)
	}
	states := func(where string) []string {
		rows, err := r.st.Pool().Query(context.Background(), `select role || ' ' || state || ' by ' || coalesce(nullif(suspended_by, ''), '-') from claims where `+where+` order by token`)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return lines
	}
	if !testwait.Holds(4*time.Minute, 500*time.Millisecond, func() bool { return len(states(`state not in ('suspended', 'retired', 'failed')`)) == 0 }) {
		t.Fatalf("the pause did not stop every agent in four minutes: %q", states("true"))
	}
	fmt.Printf("OLD %s PAUSED: %s; the agents are %q\n", name, body, states("true"))
}

func stoppedMerged(r *ownerStepsRig, name string) {
	r.t.Helper()
	read := func(query string, args ...any) []string {
		rows, err := r.st.Pool().Query(context.Background(), query, args...)
		if err != nil {
			r.t.Fatalf("run %q: %v", query, err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			r.t.Fatalf("read %q: %v", query, err)
		}
		return lines
	}
	task := func() []string {
		return read(`select task || ' ' || state || ' at ' || position from plan_tasks where issue = $1 order by task`, r.key)
	}
	testwait.WithinPolling(r.t, 45*time.Second, 100*time.Millisecond, "the only task to stop at its acceptance", func() bool {
		return slices.Equal(task(), []string{"a stopped at 4"})
	})
	before := task()
	r.github.merged(r.number)
	r.github.mu.Lock()
	r.github.find(r.number).mergeSHA = lineMergeCommit
	r.github.mu.Unlock()
	payload, err := json.Marshal(map[string]string{
		"action": "closed", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(r.number), "merged": "true",
		"merge_commit_sha": lineMergeCommit, "head_sha": stepRecordsHead, "base_ref": "main", "head_ref": claim.IssueBranch(r.key), "head_repo": liveRepo,
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.publish(fmt.Sprintf("%s.pr.%d", r.githubSubjectPrefix(), r.number), "github", fmt.Sprintf("pr-%d-merged", r.number), string(payload))
	testwait.WithinPolling(r.t, 45*time.Second, 100*time.Millisecond, "the old daemon to read the merge beside the stopped task", func() bool {
		return slices.Equal(read(`select state || ' ' || coalesce(merge_sha, '') from pull_requests where issue = $1`, r.key), []string{"merged " + lineMergeCommit})
	})
	time.Sleep(20 * time.Second)
	fmt.Printf("OLD %s the task before the merge %q, after it %q; issue %q; runs %q; checks %q\n", name, before, task(),
		read(`select phase || ' ' || status || ' held from ' || coalesce(held_from, '-') || ' reason ' || coalesce(nullif(hold_reason, ''), '-') from issues where key = $1`, r.key),
		read(`select kind || ' ' || coalesce(role, '') || ' ' || run from step_starts where issue = $1 order by started_at`, r.key),
		read(`select merge_sha || ' closed ' || (closed_at is not null) from production_checks where issue = $1`, r.key))
}

// controllerMoves moves the issue as the project's controller does: with a grant of its own on the daemon's route.
func controllerMoves(r *ownerStepsRig, name, status string) {
	t := r.t
	t.Helper()
	ask := func(path string, body any, operator bool, into any) {
		code, text := r.d.request(http.MethodPost, path, body, operator)
		if code != http.StatusOK {
			t.Fatalf("%s = %d %s", path, code, text)
		}
		if into != nil {
			if err := json.Unmarshal(text, into); err != nil {
				t.Fatalf("decode %s: %v", text, err)
			}
		}
	}
	repository := githubtest.GitRepository(t, "acme", "widgets", "main")
	repository.Commit(t, "main", map[string]string{"README.md": "one file\n"}, "one file")
	r.github.serveRepository(repository)
	var capability api.ControllerSecretResponse
	ask("/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true, &capability)
	r.github.serveRepository(nil)
	var registration api.ControllerRegisterResponse
	ask("/legion/v1/claims/register", claim.RegisterRequest{BootToken: capability.Secret, SessionID: "ses_controller", OmpSessionFile: "/sessions/ses_controller.jsonl",
		AgentID: "ses_controller", PluginContract: api.DaemonAPIVersion()}, false, &registration)
	var granted api.GrantResponse
	ask("/legion/v1/grants", api.GrantRequest{SessionID: "ses_controller", Secret: registration.Secret}, false, &granted)
	before := struct {
		createdIssue
		Status string `json:"status"`
	}{}
	if err := r.personRead("/api/v1/issues/"+r.key, &before); err != nil {
		t.Fatal(err)
	}
	ask("/legion/v1/issues/status", api.IssueStatusRequest{GrantID: granted.GrantID, Issue: r.key, Status: status, ExpectedSequence: before.LastSeq}, false, nil)
	after := before
	if err := r.personRead("/api/v1/issues/"+r.key, &after); err != nil {
		t.Fatal(err)
	}
	r.relayIssueEvent(r.key, status, "issue.updated", after.createdIssue)
	testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "the old daemon to hold the controller's "+status, func() bool {
		return string(r.d.state().Issues[r.key].Status) == status
	})
	time.Sleep(30 * time.Second)
	issue := r.d.state().Issues[r.key]
	fmt.Printf("OLD %s PARKED by the controller from %s at sequence %d: Dispatch shows %s at sequence %d, the daemon holds status %s in phase %s\n", name, before.Status, before.LastSeq, after.Status, after.LastSeq, issue.Status, issue.Phase)
	if issue.Phase != phase.Verifying {
		t.Fatalf("the controller's move left %s in %s, want verifying", r.key, issue.Phase)
	}
}

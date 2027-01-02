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
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type lineFacts struct {
	upgradeFacts
	Stands string
	Runs   []lineRun
}

type lineRun struct{ ID, Kind, Role, Run, Task, Result, Session, Forgotten string }

const (
	lineLookWaits = 4 * time.Minute
	// ownNamePlan defines a role of the plan's own that is only named as Legion's retrospective is.
	ownNameRole   = "retro"
	ownNamePrompt = "# The plan's own retro\n\nProbe the change under the name retro."
	ownNamePlan   = ":::plan_role{#retro type=\"testing\" model=\"" + planProberModel + "\"}\n" + ownNamePrompt + "\n:::\n\n"
)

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
		{name: "mergerwaits", stands: "mergerwaits", plan: owner},
		{name: "twotasks", stands: "twotasks"},
		{name: "retroopen", stands: "retroopen", plan: owner},
		{name: "reopened", stands: "reopened", plan: owner},
		{name: "retrolive", stands: "retrolive", plan: owner},
		{name: "retromerged", stands: "retromerged", plan: owner},
		{name: "reopenedretro", stands: "reopenedretro", plan: owner},
		{name: "retrosame", stands: "retrosame", plan: owner},
		{name: "retrotwice", stands: "retrotwice", plan: owner},
		{name: "reopenedtwice", stands: "reopenedtwice", plan: owner},
		{name: "retroqueued", stands: "retroqueued", plan: owner},
		{name: "retrostopped", stands: "retrostopped", plan: owner},
		{name: "retronosource", stands: "retronosource", forget: "implementer", plan: owner},
		{name: "ownnamestep", stands: "ownnamestep", plan: []string{"implementer"}},
		{name: "ownnameboth", stands: "ownnameboth", plan: []string{"implementer"}},
		{name: "mergedroles", stands: "mergedroles"},
		{name: "mergedrolespaused", stands: "mergedrolespaused"},
		{name: "mergedroleshalfpaused", stands: "mergedroleshalfpaused"},
		{name: "childrolespaused", stands: "childrolespaused"},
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
	twice := stands == "retrotwice" || stands == "reopenedtwice"
	if stands == "reopened" || stands == "reopenedretro" || stands == "reopenedtwice" {
		proof.cfg.Linger = 3 * time.Second
	}
	pausedRuntime(t, stands, &proof.cfg)
	project := config.Project{}
	if stands == "verify" || mergedRoles(stands) {
		project.ProductionCheck = claim.RoleTester
	}
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	var two *tasksRig
	var r *ownerStepsRig
	if stands == "twotasks" || stands == "stoppedbeside" || stands == "returnwaits" || stands == "passedwaits" {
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
		r = newOwnerStepsRig(t, proof, board, 1, project, pausedClock(stands))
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
		if stands == "passedwaits" {
			plan.steps["a"] = "implementer reviewer acceptance:owner"
		}
		two.giveTasksPlan(plan)
	} else if steps == nil {
		steps = ownerStepsDefault
	} else if stands == "ownnamestep" || stands == "ownnameboth" {
		artifact = r.document("plan.md", ownNamePlan+planOf("implementer", ownNameRole))
		if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
			t.Fatalf("register_plan of a plan whose own role is named retro = %d %s, want 200", status, body)
		}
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
	case "passedwaits":
		starts := two.takeStarts("a")
		work, _ := taskStepOf(starts["a"].prompt)
		two.workStep(starts["a"].agent, work)
		reviewer, step := two.stepWhere("the review of the first task", func(step taskStep) bool { return step.task == "a" })
		two.workStep(reviewer, step)
		first := func() (place int, state, waits string) {
			if err := r.st.Pool().QueryRow(ctx, `select position, state, step_wait from plan_tasks where issue = $1 and task = 'a'`, r.key).Scan(&place, &state, &waits); err != nil {
				t.Fatal(err)
			}
			return place, state, waits
		}
		testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "the first task to stand at its acceptance", func() bool {
			place, _, _ := first()
			return place == 3
		})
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
		last = two.worker(claim.RoleArchitect)
		last.ownTurn()
		if status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", api.SignOffRequest{GrantID: last.grant(), Issue: r.key, Task: "a"}, false); status != http.StatusOK {
			t.Fatalf("the sign-off of the first task = %d %s", status, body)
		}
		testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "the passed acceptance to wait for a check of the later commit", func() bool {
			_, _, waits := first()
			return waits == string(record.StepWaitAttestation)
		})
		place, state, waits := first()
		fmt.Printf("OLD %s the first task stands at place %d, %s, waiting for %q, and the second is %s\n", name, place, state, waits, two.taskStates()["b"])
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
		held := testwait.Holds(4*time.Minute, 200*time.Millisecond, func() bool { return r.d.state().Issues[r.key].Phase == phase.Held })
		fmt.Printf("OLD %s the lost tester holds the issue %t\n", name, held)
		if !held {
			t.Fatalf("%s stands in %s four minutes after its tester's launches began to fail, want held", r.key, r.d.state().Issues[r.key].Phase)
		}
		status, body := r.d.request(http.MethodPost, "/legion/v1/phase/retry", api.PhaseRetryRequest{GrantID: last.grant(), Issue: r.key,
			Decision: intake.EscalateDecision, Reason: "the runtime starts no process"}, false)
		if status != http.StatusOK {
			t.Fatalf("the architect's escalation = %d %s", status, body)
		}
		time.Sleep(3 * time.Second)
	case "icebox":
		r.runStep("implementer", answerPass, phase.Testing)
		idle(claim.RoleTester)
		last = r.worker(claim.RoleArchitect)
		r.personMoves("icebox", "issue.updated")
		testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "the old daemon to take the move to icebox", func() bool {
			return string(r.d.state().Issues[r.key].Status) == "icebox"
		})
		time.Sleep(5 * time.Second)
	case "childrolespaused":
		last, subject = leaveChild(t, r, name)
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
	case "ownnamestep", "ownnameboth":
		r.runStep("implementer", answerPass, phase.Step)
		own := r.worker(claim.Role(ownNameRole))
		own.take()
		if stands == "ownnamestep" {
			own.endTurn()
			last = own
			break
		}
		r.finish(own, "", api.HandoffCompleteRequest{Summary: "every probe holds", Commit: stepRecordsHead, Verdict: "pass"}, r.lastStepInto())
		idle(claim.RoleImplementer)
		last = idle(claim.RoleMerger)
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
		if twice || stands == "retrosame" {
			r.runStep("implementer", answerPass, phase.Testing)
			r.runStep("tester", answerFail, phase.Implementing)
		}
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
			if stands == "retroqueued" && i+1 == len(steps) {
				busy := r.worker(claim.RoleImplementer)
				busy.send(shimwire.AgentStart{})
				busy.ownTurnStarted()
				busy.waitState(supervise.StateWorking)
			}
			switch {
			case twice && step == "implementer":
				worker := r.worker(claim.RoleImplementer)
				worker.take()
				pushHead(r, lineSecondHead)
				heads = append(heads, lineSecondHead)
				r.finish(worker, "implement", api.HandoffCompleteRequest{Summary: "implemented again", Commit: lineSecondHead}, next)
			case twice && step == "tester":
				r.work(claim.RoleTester, "test", testCompletion(lineSecondHead), next)
			case pushed != "" && step == "tester":
				testsAndMoves(next)
			case (pushed != "" || twice) && step == "reviewer":
				reviewer := r.worker(claim.RoleReviewer)
				reviewer.take()
				reviewAt(r, reviewer, record.ReviewApprove, heads[len(heads)-1])
				r.finish(reviewer, "review", api.HandoffCompleteRequest{Summary: "reviewed the head", Commit: heads[len(heads)-1]}, next)
			default:
				r.runStep(step, answerPass, next)
			}
		}
		switch stands {
		case "retroopen", "retrostopped", "retronosource", "retromerged", "reopenedretro", "retrosame", "retrotwice":
			idle(claim.RoleImplementer)
		case "retrolive":
			r.worker(claim.RoleImplementer).take()
		case "retroqueued":
			testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "the retro's text to wait behind the turn of its agent", func() bool {
				var waits bool
				if err := r.st.Pool().QueryRow(ctx, `select exists (select 1 from pending_task_deliveries where claim_token = $1 and (to_jsonb(pending_task_deliveries)->>'retro_run')::bigint > 0 and confirmed_at is null)
					or exists (select 1 from outbox where kind = 'supervise' and payload->>'role' = 'implementer')`, string(r.token(claim.RoleImplementer))).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits
			})
		case "reopenedtwice":
			rating := stepRecordsRating
			written := r.retroCompletion(&rating)
			if written.Commit != "" {
				written.Commit = lineSecondHead
			}
			r.work(claim.RoleImplementer, "", written, phase.Merging)
		default:
			r.retro()
		}
		if stands == "mergerwaits" {
			last = r.worker(claim.RoleImplementer)
		} else {
			last = idle(claim.RoleMerger)
		}
		if stands == "retrolive" {
			last = r.worker(claim.RoleImplementer)
		}
		if stands == "retromerged" {
			mergeAs(r, heads[len(heads)-1], lineMergeCommit)
			time.Sleep(5 * time.Second)
			fmt.Printf("OLD %s after its merge the issue stands in %s\n", name, r.d.state().Issues[r.key].Phase)
		}
		if stands == "retrostopped" {
			stopTask(t, r, r.worker(claim.RoleArchitect), "a")
			time.Sleep(3 * time.Second)
		}
		if stands == "reopened" || stands == "reopenedretro" || stands == "reopenedtwice" {
			mergeAs(r, heads[len(heads)-1], lineMergeCommit)
			testwait.WithinPolling(t, 90*time.Second, 100*time.Millisecond, "the merged issue to be done", func() bool {
				return r.d.state().Issues[r.key].Phase == phase.Done
			})
			r.waitLingerEnded(1)
			r.todoAgain()
			r.waitStands(r.key, 2, phase.Planning)
			last = r.worker(claim.RoleArchitect)
			time.Sleep(3 * time.Second)
		}
	}
	if stands == "verify" || mergedRoles(stands) {
		mergeAs(r, heads[len(heads)-1], lineMergeCommit)
		tester := r.worker(claim.RoleTester)
		opened, look := r.lookOpens(tester)
		wake := time.Now().Add(lineLookWaits)
		if mergedRoles(stands) {
			wake = time.Now().Add(mergedLookWaits)
		}
		if status, body := r.complete(tester, api.HandoffCompleteRequest{Summary: "production does not carry the merge yet", Verdict: "pending",
			CheckOpenedAt: &opened, LookID: look, WakeAt: &wake}); status != http.StatusOK {
			t.Fatalf("the first look's report = %d %s", status, body)
		}
		tester.endTurn()
		last = tester
	}
	if stands == "mergedroles" {
		secondPullRequest(t, r, name)
	}
	if stands == "mergedroleshalfpaused" {
		releaseBeforeThePause(t, r, name, r.worker(claim.RoleReviewer))
	}
	if leavesPaused(stands) {
		pauseForTheMove(t, r, name)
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
	if two != nil {
		r.claims = two.claims
	}
	facts := lineFacts{Stands: stands, upgradeFacts: upgradeFacts{Project: r.cfg.Project, Issue: subject, Root: r.key, Title: r.title(), Role: string(last.role), Token: string(last.token),
		Session: last.session, Number: r.number, Artifact: artifact, Heads: heads}}
	for _, token := range slices.Sorted(maps.Keys(r.claims)) {
		worker, held := r.claims[token], r.d.claim(token)
		fmt.Printf("OLD %s %s is %s at generation %d with a process %t, its stand-in ended %t\n", name, token, held.State, held.Generation, held.Locator != nil, worker.exited.Load())
		if held.Locator == nil || worker.exited.Load() {
			continue
		}
		worker.mu.Lock()
		facts.Live = append(facts.Live, liveWorker{Token: string(worker.token), Issue: worker.issue, Role: string(worker.role), Tree: worker.tree, Session: worker.session,
			Secret: worker.secret, BootToken: worker.bootToken, Model: worker.model, SetModel: worker.setModel, Open: slices.Clone(worker.open), Counts: maps.Clone(worker.counts),
			Read: worker.read, OutsideForm: worker.outsideForm, Overflowed: worker.overflowed})
		worker.mu.Unlock()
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
		`select 'outbox ' || id || ' ' || kind || ' ' || payload::text from outbox order by id`,
		`select 'claim ' || (jsonb_strip_nulls(to_jsonb(c) - 'session_run'))::text from claims c order by token`,
		`select 'delivery ' || (jsonb_strip_nulls(to_jsonb(d) - 'task'))::text from pending_task_deliveries d order by claim_token`,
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

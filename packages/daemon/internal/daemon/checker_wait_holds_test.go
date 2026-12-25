package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const idleRigHoldBound = time.Minute

func TestAWaitingCheckerPreservesIndependentHoldsOnTheRealDaemon(t *testing.T) {
	t.Parallel()
	names := []string{"operator", "controller", "failed", "retired", "closed-check", "other-role", "running-again", "running-again-open-look", "retro", "paused"}
	plans := map[string]idleRigPlan{}
	for _, name := range names {
		plans[name] = idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true}
	}
	rig := newIdleWakeRigWith(t, idleRigOptions{Clock: supervise.RealClock{}, podLoadSettle: tasksRigLoadSettle, BeforeBoot: func(r *idleWakeRig) {
		r.cfg.Projects[r.cfg.Project] = config.Project{ProductionCheck: claim.RoleImplementer}
		r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = 60, len(names)*4
	}}, plans, names...)
	run, wait := subtestsAtOnce(t)
	for _, issue := range rig.issues {
		runCase := run
		if issue.name == "paused" {
			wait()
			runCase = func(name string, f func(*testing.T)) { t.Run(name, f) }
		}
		runCase(issue.name, func(t *testing.T) {
			target := issue
			if issue.name == "other-role" {
				target = rig.startArchitect(issue)
			}
			checkerWaitStanding(t, rig, issue, "lingering")
			check := checkerWaitOpen(t, rig, issue, idleRigPullNumber(issue.key))
			if issue.name == "running-again-open-look" {
				checkerWaitNewRunReleased(t, rig, issue, check)
				return
			}
			wake := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
			checkerWaitReport(t, rig, issue, check, "pending", &wake)
			switch issue.name {
			case "operator":
				checkerWaitOperator(t, rig, issue, "suspend")
				checkerWaitState(t, rig, issue, supervise.StateSuspended, supervise.SuspendedByOperator)
			case "controller":
				checkerWaitHolderAsks(t, rig, issue, supervise.SuspendedByController, "suspend")
				checkerWaitState(t, rig, issue, supervise.StateSuspended, supervise.SuspendedByController)
			case "failed":
				checkerWaitOperator(t, rig, issue, "stop")
				checkerWaitState(t, rig, issue, supervise.StateRetired, "")
				rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, ExitBeforeReady: true})
				checkerWaitOperator(t, rig, issue, "retry")
				checkerWaitState(t, rig, issue, supervise.StateFailed, "")
				idleRigEventually(t, "the failed checker's between-look failure to be recorded", func() bool {
					return readCheckOpenedAt(t, rig.pool, rig.records, check).FailedLooks == 1
				})
			case "retired":
				checkerWaitOperator(t, rig, issue, "stop")
				checkerWaitState(t, rig, issue, supervise.StateRetired, "")
				checkerWaitRetiredRoleFreed(t, rig, issue)
			case "closed-check":
				checkerWaitReport(t, rig, issue, readCheckOpenedAt(t, rig.pool, rig.records, check), "pass", nil)
				checkerWaitState(t, rig, issue, supervise.StateRetired, "")
				idleRigEventually(t, "no-open-check pod cleanup", func() bool { return !rig.kube.pod(issue.pod) && rig.kube.sandbox(issue.pod) == nil })
				checkerWaitRetiredRoleFreed(t, rig, issue)
			case "other-role":
				rig.awaitReleased(issue)
			case "running-again":
				checkerWaitRunsAgain(t, rig, issue, check)
				run := readIssue(t, rig.pool, issue.key)
				checkerWaitTurnKept(t, rig, issue, check, "the new run's task", func() {
					enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, issue.key, record.SuperviseRequest{
						Op: "start", Tree: issue.tree, Role: issue.role, Generation: run.Generation, Task: "Work the new run of this issue.",
					}, time.Now()))
				}, func(c supervise.Claim) bool {
					return c.Pending.Generation == run.Generation && c.Pending.CheckLook.Look == 0 && c.Pending.RetroRun == 0
				})
			case "retro":
				checkerWaitTurnKept(t, rig, issue, check, "the independent retro task", func() { checkerWaitOpenRetro(t, rig, issue) },
					func(c supervise.Claim) bool { return c.Pending.RetroRun > 0 })
				rig.awaitReleased(issue)
			case "paused":
				rig.awaitReleased(issue)
				status, body := rig.api.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "hold every project start for the proof"}, true)
				if status != http.StatusOK && status != http.StatusAccepted {
					t.Fatalf("project pause = %d %s", status, body)
				}
			}

			before := rig.api.claim(rig.token(target))
			beforeIssue := readIssue(t, rig.pool, issue.key)
			snapshot := readCheckOpenedAt(t, rig.pool, rig.records, check)
			starts := rig.pods.starts(issue.pod)
			pod, sandbox := rig.kube.pod(issue.pod), rig.kube.sandbox(issue.pod) != nil
			message := "independent-hold/" + issue.name
			checkerWaitObservedRoleMessage(t, rig, target, message, issue.name == "running-again")
			if issue.name == "retro" || issue.name == "running-again" {
				checkerWaitReceipt(t, rig, target, message, before.Session)
			} else if issue.name == "paused" {
				if held, err := checkerWaitPauseHeldStart(t.Context(), rig.pool, issue.key); err != nil || !held {
					t.Fatalf("paused checker has no held wake: held=%t, error=%v", held, err)
				}
			} else {
				idleRigEventually(t, "the blocked message's start effects to finish", func() bool {
					var done bool
					if err := rig.pool.QueryRow(t.Context(), `select not exists (select 1 from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start')`, issue.key).Scan(&done); err != nil {
						t.Fatal(err)
					}
					return done
				})
			}
			if issue.name != "retro" && issue.name != "running-again" {
				after := rig.api.claim(rig.token(target))
				if after.State != before.State || after.SuspendedBy != before.SuspendedBy || after.Session != before.Session || rig.pods.starts(issue.pod) != starts || rig.kube.pod(issue.pod) != pod || (rig.kube.sandbox(issue.pod) != nil) != sandbox {
					t.Fatalf("message bypassed %s: claim %+v -> %+v, pod starts %d -> %d", issue.name, before, after, starts, rig.pods.starts(issue.pod))
				}
				if idleRigCount(rig.agents.messages(target.key, string(target.role)), message) != 0 {
					t.Fatalf("the held %s receiver took a message", issue.name)
				}
			}
			if after := readCheckOpenedAt(t, rig.pool, rig.records, check); !reflect.DeepEqual(after, snapshot) {
				t.Fatalf("message changed a held check: %+v -> %+v", snapshot, after)
			}
			afterIssue := readIssue(t, rig.pool, issue.key)
			if !checkerWaitSameLifecycle(afterIssue, beforeIssue) {
				t.Fatalf("message changed the held issue's lifecycle: %+v -> %+v", beforeIssue, afterIssue)
			}
			if issue.name == "paused" {
				checkerWaitStoppedWhilePaused(t, rig, issue, check, message)
			}
			t.Logf("%s: claim=%+v, pod starts=%d, pod=%t, Sandbox=%t", issue.name, rig.api.claim(rig.token(target)), rig.pods.starts(issue.pod), rig.kube.pod(issue.pod), rig.kube.sandbox(issue.pod) != nil)
		})
	}
	wait()
	rig.kube.requireServed(t)
}

func checkerWaitOperator(t *testing.T, r *idleWakeRig, issue idleRigIssue, op string) {
	t.Helper()
	status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token(issue))+"/"+op, nil, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("operator %s = %d %s", op, status, body)
	}
}

func checkerWaitState(t *testing.T, r *idleWakeRig, issue idleRigIssue, state supervise.ClaimState, source supervise.SuspendSource) {
	t.Helper()
	idleRigEventually(t, fmt.Sprintf("%s to be %s by %s", issue.key, state, source), func() bool {
		got := r.api.claim(r.token(issue))
		return got.State == string(state) && (source == "" || got.SuspendedBy == string(source))
	})
}

var plantRunsAgainWritten = make(chan struct{}, 2)

func checkerWaitRunsAgain(t *testing.T, r *idleWakeRig, issue idleRigIssue, check record.ProductionCheck) {
	t.Helper()
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.key, Repo: check.Repo, Number: check.Number,
			Branch: "legion/" + issue.key, Base: "main", HeadSHA: idleRigHead(issue.key), MergeSHA: check.MergeSHA,
			State: record.PullRequestMerged, MergedAt: check.OpenedAt.Add(-time.Minute)})
	}); err != nil {
		t.Fatalf("record the merge of %s: %v", issue.key, err)
	}
	plantRunsAgainWritten <- struct{}{}
	idleRigEventually(t, "plant-279: both running-again cases to record their merges", func() bool { return len(plantRunsAgainWritten) == 2 })
	var keptIssue, keptBranch string
	if err := r.pool.QueryRow(t.Context(), `select issue, branch from pull_requests where lower(repo) = lower($1) and number = $2`,
		check.Repo, check.Number).Scan(&keptIssue, &keptBranch); err != nil {
		t.Logf("plant-279: %s (%s) read no pull request %d of %s before its todo: %v", issue.name, issue.key, check.Number, check.Repo, err)
	} else {
		t.Logf("plant-279: %s (%s) wrote pull request %d of %s; before its todo the row names issue %s, branch %s", issue.name, issue.key, check.Number, check.Repo, keptIssue, keptBranch)
	}
	r.person(issue, "todo")
	idleRigEventually(t, "the new run to own the issue again", func() bool {
		return record.RunsAgain(*readIssue(t, r.pool, issue.key))
	})
}

func checkerWaitNewRunReleased(t *testing.T, r *idleWakeRig, issue idleRigIssue, check record.ProductionCheck) {
	t.Helper()
	architect := issue
	architect.role = claim.RoleArchitect
	baseline := len(r.agents.prompts(issue.key, string(architect.role)))
	defer func() {
		if t.Failed() {
			t.Logf("%s: actual pod starts=%d, completed process stops=%d, pod=%t, Sandbox=%t",
				issue.name, r.pods.starts(issue.pod), r.pods.stops(issue.pod),
				r.kube.pod(issue.pod), r.kube.sandbox(issue.pod) != nil)
		}
	}()
	checkerWaitRunsAgain(t, r, issue, check)
	look := readCheckOpenedAt(t, r.pool, r.records, check)
	if look.Open() || look.Outcome != record.CheckNotRun || look.LookOpen || look.Looks != 1 || look.CurrentLookID() != check.LookID {
		t.Fatalf("the re-entered check open=%t outcome=%s look_open=%t look=%d look_id_matches=%t; want it closed not_run at look 1 with its look id",
			look.Open(), look.Outcome, look.LookOpen, look.Looks, look.CurrentLookID() == check.LookID)
	}
	generation := readIssue(t, r.pool, issue.key).GenerationOf("start", architect.role)
	idleRigEventually(t, "the new run's architect task and queued starts to finish", func() bool {
		if len(r.agents.prompts(issue.key, string(architect.role))) <= baseline ||
			checkerWaitClaim(t, r, architect).ServingGeneration != generation {
			return false
		}
		var pending bool
		if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from outbox where issue = $1
			and kind = 'supervise' and payload->>'op' = 'start')`, issue.key).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return !pending
	})
	run := readIssue(t, r.pool, issue.key)
	r.awaitReleased(issue, architect)
	idleRigEventually(t, "every launcher and role process of the new run's released pod to end", func() bool {
		stops, starts := r.pods.stops(issue.pod), r.pods.starts(issue.pod)
		return stops == starts && !r.kube.pod(issue.pod) && r.kube.sandbox(issue.pod) == nil
	})
	if after := readCheckOpenedAt(t, r.pool, r.records, check); !reflect.DeepEqual(after, look) {
		t.Fatalf("the new run's release changed the check of the run that ended, opened %s (same look id: %t)",
			look.OpenedAt, after.CurrentLookID() == look.CurrentLookID())
	}
	if after := readIssue(t, r.pool, issue.key); !record.RunsAgain(*after) || after.Phase != run.Phase ||
		after.Status != run.Status || after.Generation != run.Generation {
		t.Fatalf("the release changed the new run's standing: %+v -> %+v", run, after)
	}
	t.Logf("%s: claim=%+v, pod starts=%d, stops=%d, check opened=%s, look=%d, look_open=%t, bound=%s",
		issue.name, r.api.claim(r.token(issue)), r.pods.starts(issue.pod), r.pods.stops(issue.pod),
		look.OpenedAt, look.Looks, look.LookOpen, look.BoundAt)
}

func checkerWaitRetiredRoleFreed(t *testing.T, r *idleWakeRig, issue idleRigIssue) {
	t.Helper()
	if status, body := r.listener.freeClaims(r.session(issue)); status != http.StatusNoContent {
		t.Fatalf("free the role claim the retired session of %s left standing = %d %s, want 204", issue.key, status, body)
	}
}

func checkerWaitObservedRoleMessage(t *testing.T, r *idleWakeRig, issue idleRigIssue, message string, live bool) {
	t.Helper()
	nc := testnats.Connect(t, r.natsURL)
	sub, err := nc.SubscribeSync("notifications.legion.wake")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	acks := idleRigWatchAcks(t, r, "listener-idlerig")
	status, body := r.listener.publish(map[string]any{"topic": notify.RoleTopicPrefix + string(r.token(issue)), "message": message,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": message})
	answer := idleRigRoleAnswerOf(t, body)
	forwarded := status == http.StatusOK && !answer.Kept
	switch {
	case live && forwarded:
		return
	case !forwarded && (status != http.StatusAccepted || !answer.Kept):
		t.Fatalf("held role message = %d %s, want 202 kept beside the listener's wake report, or 200 forwarded to a session whose copy the listener holds and then reports a wake for: no live session may hold the role of %s",
			status, body, issue.key)
	}
	var event listenerwire.Envelope
	if !forwarded {
		idleRigEventually(t, "the listener's actual wake report for "+issue.key, func() bool {
			msg, err := sub.NextMsg(100 * time.Millisecond)
			if err != nil {
				return false
			}
			if err := json.Unmarshal(msg.Data, &event); err != nil {
				t.Fatal(err)
			}
			var report struct {
				Role string `json:"role"`
			}
			if err := json.Unmarshal([]byte(event.Payload), &report); err != nil {
				t.Fatal(err)
			}
			return strings.Contains(report.Role, string(r.token(issue)))
		})
	} else {
		session := r.session(issue)
		copied := idleRigStoredCopy(t, r, session, message)
		idleRigAdvanceListenerWait(t, acks, r, session, copied.EventID, idleRigCopyHold, idleRigAgentWait)
		event = idleRigAwaitCopyWake(t, sub, session, copied, "held role message "+message)
		t.Logf("LIVE-PATH held role message for %s forwarded to %s, and the listener's wake for the copy it held followed", issue.key, session)
	}
	idleRigEventually(t, "the daemon to commit that listener report", func() bool {
		var processed bool
		if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from processed_events where source = $1 and event_id = $2)`, event.Source, event.EventID).Scan(&processed); err != nil {
			t.Fatal(err)
		}
		return processed
	})
}

func checkerWaitOpenRetro(t *testing.T, r *idleWakeRig, issue idleRigIssue) {
	t.Helper()
	read := readIssue(t, r.pool, issue.key)
	started := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.MarkRunStarted(ctx, tx, issue.key, read.Generation, issue.tree, started.Add(-time.Hour), true); err != nil {
			return err
		}
		if err := r.records.MarkRetroStarted(ctx, tx, issue.key, read.Generation, started); err != nil {
			return err
		}
		return r.records.OpenRetroAfterClose(ctx, tx, issue.key, read.Generation, issue.tree, started, started.Add(workflow.RetroAfterCloseBound), r.token(issue), 0)
	}); err != nil {
		t.Fatal(err)
	}
	before := len(r.agents.prompts(issue.key, string(issue.role)))
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue.key, record.SuperviseRequest{
		Op: "start", Tree: issue.tree, Role: issue.role, Generation: read.Generation, RetroRun: read.Generation, Task: "Phase: retro. Keep the check's independent retro ownership.",
	}, time.Now()))
	idleRigEventually(t, "the independent retro task reaching its process", func() bool {
		return len(r.agents.prompts(issue.key, string(issue.role))) > before
	})
}

func checkerWaitTurnKept(t *testing.T, r *idleWakeRig, issue idleRigIssue, check record.ProductionCheck, what string, start func(), serves func(supervise.Claim) bool) {
	t.Helper()
	r.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, HoldTurn: true, ExitsAsReleasedInProduction: true})
	start()
	idleRigEventually(t, "a real turn of "+issue.key+" holding "+what, func() bool {
		c := checkerWaitClaim(t, r, issue)
		return c.State == supervise.StateWorking && c.Pending != nil && !c.Pending.ConfirmedAt.IsZero() && serves(c)
	})
	before := checkerWaitClaim(t, r, issue)
	saved := readCheckOpenedAt(t, r.pool, r.records, check)
	for _, route := range []string{"role", "direct"} {
		message := "held-turn/" + issue.name + "/" + route
		checkerWaitSend(t, r, nil, issue, route, message)
		checkerWaitReceipt(t, r, issue, message, before.Session)
		after := checkerWaitClaim(t, r, issue)
		if served, serving := after.ServingCheck(), before.ServingCheck(); after.State != supervise.StateWorking ||
			!reflect.DeepEqual(after.Pending, before.Pending) || !serves(after) || served.Look != serving.Look ||
			!served.OpenedAt.Equal(serving.OpenedAt) || after.ServingRetro() != before.ServingRetro() ||
			!after.LastTurnStart.Equal(before.LastTurnStart) {
			t.Fatalf("a %s message changed %s of %s, or its turn: %+v -> %+v", route, what, issue.key, before, after)
		}
		if got := readCheckOpenedAt(t, r.pool, r.records, check); !reflect.DeepEqual(got, saved) {
			t.Fatalf("a %s message during %s changed the waiting check: %+v -> %+v", route, what, saved, got)
		}
	}
	r.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true})
	idleRigEventually(t, what+" of "+issue.key+" to finish", func() bool {
		return checkerWaitClaim(t, r, issue).State == supervise.StateIdle
	})
}

func checkerWaitStoppedWhilePaused(t *testing.T, r *idleWakeRig, issue idleRigIssue, check record.ProductionCheck, message string) {
	t.Helper()
	checkerWaitOperator(t, r, issue, "stop")
	checkerWaitState(t, r, issue, supervise.StateRetired, "")
	if held, err := checkerWaitPauseHeldStart(t.Context(), r.pool, issue.key); err != nil || !held {
		t.Fatalf("after the stop of %s the pause holds no wake of it: held=%t, error=%v", issue.key, held, err)
	}
	stopped := r.api.claim(r.token(issue))
	beforeIssue := readIssue(t, r.pool, issue.key)
	snapshot := readCheckOpenedAt(t, r.pool, r.records, check)
	starts := r.pods.starts(issue.pod)
	if status, body := r.api.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true); status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("project resume = %d %s", status, body)
	}
	idleRigEventually(t, "the wake the pause held for "+issue.key+" to run", func() bool {
		waiting, err := checkerWaitPauseHeldStart(t.Context(), r.pool, issue.key)
		if err != nil {
			t.Fatal(err)
		}
		return !waiting
	})
	after := r.api.claim(r.token(issue))
	if after.State != stopped.State || after.SuspendedBy != stopped.SuspendedBy || after.Session != stopped.Session ||
		r.pods.starts(issue.pod) != starts || r.kube.pod(issue.pod) || r.kube.sandbox(issue.pod) != nil {
		t.Fatalf("the held wake overrode the operator's stop of %s: claim %+v -> %+v, pod starts %d -> %d", issue.key, stopped, after, starts, r.pods.starts(issue.pod))
	}
	if idleRigCount(r.agents.messages(issue.key, string(issue.role)), message) != 0 {
		t.Fatalf("a process of %s took the message its stopped claim's held wake carried", issue.key)
	}
	if got := readCheckOpenedAt(t, r.pool, r.records, check); !reflect.DeepEqual(got, snapshot) {
		t.Fatalf("the held wake changed the waiting check: %+v -> %+v", snapshot, got)
	}
	if got := readIssue(t, r.pool, issue.key); !checkerWaitSameLifecycle(got, beforeIssue) {
		t.Fatalf("the held wake changed the issue's lifecycle: %+v -> %+v", beforeIssue, got)
	}
}

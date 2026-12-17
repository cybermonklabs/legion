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

// idleRigHoldBound is how long a barrier waits for the agent wake the listener reports for a copy
// it left to the consumer of a session that may not be live (checkerWaitObservedRoleMessage,
// checkerWaitRedelivery). The listener holds such a copy for idleRigCopyHold and then reads
// whether the session's consumer took it, so the report comes about that long after the copy's
// first delivery; a minute keeps a slow runner from failing the row, and a copy the listener
// acknowledged with no report fails at this bound rather than at the test binary's deadline, so
// the later cases still run.
const idleRigHoldBound = time.Minute

// TestAWaitingCheckerPreservesIndependentHoldsOnTheRealDaemon drives on the real
// daemon/listener/launcher stack the fences that
// TestAnOpenCheckWakesOnlyItsWaitingClaimWithoutBypassingIndependentHolds isolates one at a time.
// It observes completed listener reports and actual pod starts. Its running-again-open-look case
// re-enters an issue whose change closes the earlier look, and the new run's idle pod still goes
// through ordinary idle release (checkerWaitNewRunReleased). Its retro and running-again cases
// message the role while it holds the turn of the retro's task or of the new run's, which keeps
// its task and what it serves (checkerWaitTurnKept). Its paused case then stops the checker while
// the pause holds the message's wake, and resumes the project (checkerWaitStoppedWhilePaused).
func TestAWaitingCheckerPreservesIndependentHoldsOnTheRealDaemon(t *testing.T) {
	t.Parallel()
	names := []string{"operator", "controller", "failed", "retired", "closed-check", "other-role", "running-again", "running-again-open-look", "retro", "paused"}
	plans := map[string]idleRigPlan{}
	for _, name := range names {
		plans[name] = idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true}
	}
	rig := newIdleWakeRigWith(t, idleRigOptions{Clock: supervise.RealClock{}, BeforeBoot: func(r *idleWakeRig) {
		r.cfg.Projects[r.cfg.Project] = config.Project{ProductionCheck: claim.RoleImplementer}
		// Pause needs the real wake pacer. Its burst leaves room for setup and failed launches.
		r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = 60, len(names)*4
	}}, plans, names...)
	for _, issue := range rig.issues {
		t.Run(issue.name, func(t *testing.T) {
			target := issue
			if issue.name == "other-role" {
				target = rig.startArchitect(issue)
			}
			checkerWaitStanding(t, rig, issue, "closing")
			check := checkerWaitOpen(t, rig, issue, 1)
			checkerWaitClosing(t, rig, issue, check)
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
				// Supervision fails the claim before the workflow applies ClaimFailed to its check.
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
				// The check's close queued the tree's close again, and that one applies now. The
				// one queued first stays waiting for the check's bound, and finds the close applied.
				idleRigEventually(t, "the close of the tree of "+issue.key+" to apply once its check closed", func() bool {
					return checkerWaitCloseOf(rig, issue) == checkerWaitTreeClose{queued: 1, applied: 1}
				})
				checkerWaitRetiredRoleFreed(t, rig, issue)
			case "other-role":
				rig.awaitReleased(issue)
			case "running-again":
				checkerWaitRunsAgain(t, rig, issue, check)
				// A start of the new run, which names that run and no phase, hands the checking
				// role a task of it.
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
			beforeClose := checkerWaitCloseOf(rig, issue)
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
			if afterClose := checkerWaitCloseOf(rig, issue); afterClose != beforeClose {
				t.Fatalf("message changed the close of the held issue's tree: %+v -> %+v", beforeClose, afterClose)
			}
			if issue.name == "paused" {
				checkerWaitStoppedWhilePaused(t, rig, issue, check, message)
			}
			t.Logf("%s: claim=%+v, pod starts=%d, pod=%t, Sandbox=%t", issue.name, rig.api.claim(rig.token(target)), rig.pods.starts(issue.pod), rig.kube.pod(issue.pod), rig.kube.sandbox(issue.pod) != nil)
		})
	}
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

// checkerWaitRunsAgain is a person's todo of issue, a closing root, which starts its next change
// before its tree's close runs. It waits until the new run owns the issue (record.RunsAgain).
//
// The todo first records the merge of check's pull request on the issue's branch, the evidence the
// record reads to decide that the issue's work merged (workflow's RouteRequest). Without it the
// issue's one row that bears on its merge is the production check, which holds no base and no final
// head, and the todo waits for a read of that pull request from GitHub, which the rig's stand-in
// does not hold: a request that starts nothing is no re-entry to test independent holds against.
func checkerWaitRunsAgain(t *testing.T, r *idleWakeRig, issue idleRigIssue, check record.ProductionCheck) {
	t.Helper()
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.key, Repo: check.Repo, Number: check.Number,
			Branch: "legion/" + issue.key, Base: "main", HeadSHA: idleRigHead(issue.key), MergeSHA: check.MergeSHA,
			State: record.PullRequestMerged, MergedAt: check.OpenedAt.Add(-time.Minute)})
	}); err != nil {
		t.Fatalf("record the merge of %s: %v", issue.key, err)
	}
	r.person(issue, "todo")
	idleRigEventually(t, "the new run to own the issue again", func() bool {
		return record.RunsAgain(*readIssue(t, r.pool, issue.key))
	})
}

// checkerWaitNewRunReleased re-enters issue while look 1 of check is still open: no report or
// bound ended it. The change that re-enters it closes that look as not run, the earlier run's
// (workflow's closeOpenChecksBefore, record.RunsAgain), with its look count and look id as they
// stood, and holds nothing of the new run's pod. Once the pod is idle, the ordinary idle release
// stops every launcher and role process and deletes the pod and its Sandbox. The release changes
// neither that check row nor the new run's standing.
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
	// The change commits before its architect's asynchronous launch. Wait for that run's
	// actual task to finish, not just its issue record or an earlier pod's release.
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
	// The promotion commits the standing with its starts; take the baseline after they finish.
	run := readIssue(t, r.pool, issue.key)
	r.awaitReleased(issue, architect)
	idleRigEventually(t, "every launcher and role process of the new run's released pod to end", func() bool {
		// Read completed stops first: equality with the later start count covers every pod
		// incarnation seen Ready, even one whose start followed the re-admission snapshot.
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

// checkerWaitRetiredRoleFreed brings forward what the listener does by itself for the role of a
// retired claim. A retirement sends no clean stop of the claim's Envoy session (supervise's
// sessionGone names the stops that do), and the rig's process ends as a released Oh My Pi does,
// deleting nothing, so the listener reads that session as the role's live holder until its
// record expires, five minutes after its last registration by default. A message meanwhile is
// forwarded to a session nothing is left of and raises no wake. The listener's forced release
// frees the claim at once (idleRigListener.freeClaims), as its reaper frees it after that expiry
// and as the rig brings every timed state forward, so the message is kept for the role's next
// holder, its wake reaches the daemon, and the case reads what the daemon makes of the retired
// claim.
func checkerWaitRetiredRoleFreed(t *testing.T, r *idleWakeRig, issue idleRigIssue) {
	t.Helper()
	if status, body := r.listener.freeClaims(r.session(issue)); status != http.StatusNoContent {
		t.Fatalf("free the role claim the retired session of %s left standing = %d %s, want 204", issue.key, status, body)
	}
}

// checkerWaitObservedRoleMessage publishes message to issue's role through the real listener and
// returns once every effect of the publish is applied. A role with no live holder is answered 202
// kept, beside the wake report the listener raises for it: the report is read off the wake topic
// and the daemon's commit of it awaited, rather than a stand-in ListenerWake published. That is
// the completion barrier for assertions that a message woke nobody. A role a live session holds
// is answered 200 and the message is forwarded to that session, with no wake for the daemon to
// take, so the answer itself ends the publish's effects. live says whether the case's receiver
// may hold its role live, and its caller then reads the receipt.
//
// A receiver that may not be live can still be answered 200 forwarded: the daemon ends the
// receiver's process and then sends the clean stop of its session, so until that stop reaches the
// listener the listener reads the session as the role's live holder, and the forward's copy goes
// to the session's consumer. The listener holds that copy until the consumer takes it, and
// reports the session's agent wake under the copy's own key when it did not: that report and its
// commit are the barrier then. Without the report the barrier never ends, and the case fails here.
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
		event = idleRigAwaitCopyWake(t, sub, session, copied, "held role message "+message)
		// LIVE-PATH is a test-only mark of a message the listener forwarded while it still read
		// the receiver live, which the planted controls count to show the window was exercised.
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

// checkerWaitTurnKept has issue's role hold the turn it takes on the task start queues, which
// serves names, and sends a message to the role on its topic and to its session while that turn is
// held. Each payload must reach the role's saved session, and the claim's stored task, the look and
// the retro its turns serve, its turn and the waiting check must stay as they were. The turn then
// ends.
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
		// No other message of the case holds this text, so its receipt counts this one alone.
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

// checkerWaitStoppedWhilePaused stops issue's released checker while the project's pause holds
// the wake that message raised, and then resumes the project, which lets the held row run. The row
// finishes without acting: the operator's stop stands on the same session, no pod starts, no
// process takes the message, and the check and the issue stay as they were.
func checkerWaitStoppedWhilePaused(t *testing.T, r *idleWakeRig, issue idleRigIssue, check record.ProductionCheck, message string) {
	t.Helper()
	checkerWaitOperator(t, r, issue, "stop")
	checkerWaitState(t, r, issue, supervise.StateRetired, "")
	if held, err := checkerWaitPauseHeldStart(t.Context(), r.pool, issue.key); err != nil || !held {
		t.Fatalf("after the stop of %s the pause holds no wake of it: held=%t, error=%v", issue.key, held, err)
	}
	stopped := r.api.claim(r.token(issue))
	beforeIssue := readIssue(t, r.pool, issue.key)
	beforeClose := checkerWaitCloseOf(r, issue)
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
	if got := checkerWaitCloseOf(r, issue); got != beforeClose {
		t.Fatalf("the held wake changed the close of the issue's tree: %+v -> %+v", beforeClose, got)
	}
}

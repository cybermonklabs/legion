package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The issues of the rig, one pod each. Each subtest drives the pods it names and no other, so one
// release wave readies them all and no subtest waits for another's.
const (
	idleRigDelivery   = "delivery"
	idleRigChecks     = "checks"
	idleRigRoleWake   = "role-message"
	idleRigAgentWake  = "agent-message"
	idleRigBackstop   = "backstop"
	idleRigKeepNone   = "keeps-nothing"
	idleRigSubscribed = "subscribed-topic"
	idleRigStopped    = "stopped-topic"
	idleRigStuck      = "stuck-resume"
	idleRigRestart    = "daemon-restart"
	idleRigHeldStop   = "held-stop"
	idleRigLapsed     = "lapsed-holder"
	idleRigFreed      = "freed-claim"
	// The four pods whose sessions end as a released Oh My Pi's does in production
	// (idleRigPlan.ExitsAsReleasedInProduction): one per message a sender sends that wakes such a
	// pod, and one for the daemon's own hook prompts.
	idleRigJustReleasedAgent  = "just-released-agent"
	idleRigJustReleasedRole   = "just-released-role"
	idleRigJustReleasedRouted = "just-released-routed"
	idleRigJustReleasedOutbox = "just-released-outbox"
	// The three issues a person closes after the release, whose run had no retro (INFRA-5602): the
	// retro's agent released and woken in its own retro, and the root architect of a closed tree
	// and of a tree past its linger, each woken by a finding sent to its role topic.
	idleRigRetroAfterClose = "retro-after-close"
	idleRigClosedTree      = "closed-tree"
	idleRigExpiredTree     = "expired-tree"
	// The root whose architect's own exit suspends it, and a message to its role topic wakes it.
	idleRigExitedArchitect = "exited-architect"
	// The tree of two pods whose linger's end comes while the retro after the close of its child
	// is open (INFRA-5602's s27): the root, and the child in its tree (idleRigChildOf).
	idleRigPastLinger      = "past-linger"
	idleRigPastLingerChild = "past-linger-child"
)

// idleRigSubscribedTopic is the topic the subscribed pod's session takes with envoy_subscribe: a
// team topic, which is neither a role topic nor an agent subject. It is a team topic because the
// team namespace is the one an agent names a topic of its own under that the notification stream
// captures, and a session is delivered only what its own consumer holds (dispatch://INFRA-771):
// the listener refuses a publish to a notification topic no stream subject captures, by name, so
// a topic of this test's own invention would answer 400 here rather than reach the session.
const idleRigSubscribedTopic = "notifications.team.idlerig-watched"

// idleRigStoppedTopic is followed only by the pod whose interest row the rig stops.
const idleRigStoppedTopic = "notifications.team.idlerig-stopped"

// idleRigSender is the session every message of this test is sent from.
const idleRigSender = "idle-rig-sender"

// TestIdleReleaseAndWake is INFRA-945's A3 acceptance rig: the Go daemon on a real Postgres, a
// real nats-server, a real Envoy listener and the Sandbox runtime on a fake Kubernetes API that
// starts a real `legion launcher` for each pod it reports Ready, whose role processes are
// scripted stand-ins for Oh My Pi that register, claim their role and record each message they
// get. idle_rig_test.go says where each part comes from.
//
// Every pod of the rig is launched and made quiet, and one pass of the daemon's own idle tick
// releases them all: each live claim suspended with the source `released`, and the pod, its disk
// and its Sandbox deleted. The held-stop pod's role process waits for both wake reports and
// a retry of the stored wake before it exits. The other pod releases proceed at the same time.
// Each subtest drives its own pods' wakes: each reads and back-dates only its own issues' rows
// (quietIssues), and none stops anything the others use. The two that count what the five-wake
// pass drove follow them, and the restart of the daemon comes last.
func TestIdleReleaseAndWake(t *testing.T) {
	t.Parallel()
	// The rig is given every plan that sets a field a role process reads as it starts (idleRigPlan):
	// the topics the two subscribed pods' sessions take, as `envoy_subscribe` does, and how each
	// just-released pod's process ends. The held-stop pod's session stops as a session whose
	// plugin still has work on its way out does: it deletes its session record at its SIGTERM and
	// waits for the test to let it exit. The stuck pod's plan is left alone until its own subtest,
	// which can set it then, since TakeTurn is read at each task (idleRigPlan): a session that
	// acknowledges a task and takes no turn has a turn due, which is a pod the rule keeps.
	endsAsReleased := idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true}
	rig := newIdleWakeRig(t, map[string]idleRigPlan{
		idleRigSubscribed:         {TakeTurn: true, Topics: []string{idleRigSubscribedTopic}},
		idleRigStopped:            {TakeTurn: true, Topics: []string{idleRigStoppedTopic}},
		idleRigJustReleasedAgent:  endsAsReleased,
		idleRigJustReleasedRole:   endsAsReleased,
		idleRigJustReleasedRouted: endsAsReleased,
		idleRigJustReleasedOutbox: endsAsReleased,
		idleRigHeldStop:           {TakeTurn: true, HoldsStop: true},
	},
		idleRigDelivery, idleRigChecks, idleRigRoleWake, idleRigAgentWake, idleRigBackstop,
		idleRigKeepNone, idleRigSubscribed, idleRigStuck, idleRigRestart, idleRigLapsed, idleRigFreed,
		idleRigJustReleasedAgent, idleRigJustReleasedRole, idleRigJustReleasedRouted, idleRigJustReleasedOutbox,
		idleRigHeldStop, idleRigRetroAfterClose, idleRigClosedTree, idleRigExpiredTree, idleRigPastLinger,
		idleRigPastLingerChild, idleRigStopped, idleRigExitedArchitect)

	held := rig.issue(idleRigHeldStop)
	letStopEnd := func() { rig.agents.setPlan(held.key, string(held.role), idleRigPlan{TakeTurn: true}) }
	t.Cleanup(letStopEnd)
	rig.quiet()
	rig.awaitStopping(held)
	heldPrompts := len(rig.agents.prompts(held.key, string(held.role)))
	run, wait := subtestsAtOnce(t)
	run("AWakeDuringAHeldStopBringsThePodBackOnce", func(t *testing.T) {
		defer letStopEnd()
		idleRigWakeAfterHeldStop(t, rig, held, heldPrompts, letStopEnd)
	})
	// The other pods can finish their release while the held stop waits for the listener.
	// Do not back-date the held pod's claim once that stop can end and the wake can take it.
	others := slices.DeleteFunc(slices.Clone(rig.issues), func(issue idleRigIssue) bool { return issue.key == held.key })
	rig.awaitReleased(others...)
	// What each role was given before its pod was released — the phase task the daemon's boot
	// handed it — is what every count below is taken from.
	rig.markPrompts()
	// Read the parents' phases before starting the remaining wakes. The past-linger subtest
	// below ends the awaiting_children the phase subtest holds a parent to.
	parentPhases := map[string]string{}
	for _, issue := range rig.issues {
		if idleRigIsParent(issue.name) {
			var at string
			if err := rig.pool.QueryRow(context.Background(), "select phase from issues where key = $1", issue.key).Scan(&at); err != nil {
				t.Fatalf("read the phase of %s: %v", issue.name, err)
			}
			parentPhases[issue.key] = at
		}
	}
	// First, while the release is moments old: the role claim each of these processes left
	// standing is freed by the listener's reaper once it has gone a live window unrenewed, and the
	// role message below must find that claim still naming the released session before then.
	run("AMessageToAJustReleasedRoleWakesItsPod", func(t *testing.T) {
		idleRigWakeJustReleased(t, rig)
	})

	// The daemon's own messages to a released role, two hook prompts, whose rows wake the role's
	// pod and then publish while its woken session has not claimed the role yet.
	run("TheHookPromptsOfAReleasedRoleReachItsWokenSessionOnce", func(t *testing.T) {
		idleRigOutboxWakesJustReleased(t, rig)
	})

	run("AReleasedPodComesBackOnEachOfTheFiveWakes", func(t *testing.T) {
		idleRigWakeAll(t, rig)
	})

	// The task each role was given at the rig's start is its phase's own: the daemon's boot
	// starts the implementer of an issue at `implementing`, whose phase it is, and gives it that
	// phase's task.
	//
	// One issue is the exception: a parent starts no phase while a Dispatch child of it is open
	// (awaiting_children, cybermonklabs/legion#4592), so the root of s27, whose child is open in
	// implementing, is moved there by the first admission pass and given no start task. It is held
	// to that instead: it stood in awaiting_children when the subtests started (parentPhases).
	run("APhaseTaskReachesItsRole", func(t *testing.T) {
		for _, issue := range rig.issues {
			if idleRigIsParent(issue.name) {
				if at := parentPhases[issue.key]; at != string(phase.AwaitingChildren) {
					t.Errorf("%s, the parent of an open child, stands in %s, want %s", issue.name, at, phase.AwaitingChildren)
				}
				continue
			}
			if prompts := rig.agents.prompts(issue.key, string(issue.role)); len(prompts) == 0 {
				t.Errorf("%s's role was given no task at the rig's start", issue.name)
			}
		}
	})

	// Row (a) of check k3 (dispatch://INFRA-2846): a role message published right after the
	// release finds the claim the released session left standing. The role process removed its
	// session's record as it stopped and nothing else (idleRigRoleProcess.unregister), so the
	// claim names a holder that is not live, and the listener keeps the message for the role's
	// next live holder and answers 202 holder_lapsed (spec R4), raising the wake report beside
	// that answer.
	run("ARoleMessageToALapsedHolderIsKeptWakesTheRoleAndReachesItOnce", func(t *testing.T) {
		idleRigKeptWakesAndReaches(t, rig, rig.issue(idleRigLapsed), idleRigRoleLapsed,
			"kept while the released session's claim stood", "lapsed-holder-1")
	})

	// Row (b) of check k3: a role message published after the released session's claim is freed
	// finds the role unclaimed, and the listener keeps it and answers 202 unclaimed, raising the
	// wake report beside that answer. The claim is freed by the listener's forced release, for
	// this row's pod alone (idleRigListener.freeClaims).
	run("ARoleMessageToAFreedClaimIsKeptWakesTheRoleAndReachesItOnce", func(t *testing.T) {
		issue := rig.issue(idleRigFreed)
		if status, body := rig.listener.freeClaims(rig.session(issue)); status != http.StatusNoContent {
			t.Fatalf("freeing the claims of %s's released session answered %d %s, want 204", issue.key, status, body)
		}
		idleRigKeptWakesAndReaches(t, rig, issue, idleRigRoleUnclaimed,
			"kept after the released session's claim was freed", "freed-claim-1")
	})

	run("ARoleMessageThatKeepsNothingStillWakesTheRole", func(t *testing.T) {
		issue := rig.issue(idleRigKeepNone)
		token := string(rig.token(issue))
		// A role publish to a released role has two answers now that the listener keeps a role
		// message for the role's next holder (sjawhar/legion#2588): kept, which the five-wake
		// pass's own role message and rows (a) and (b) above take, and this one, row (c) of check
		// k3. `keep: false` is the field a sender that holds a queue of its own sets
		// (notify.Publish), it keeps nothing, and it is answered 404 with the holder state the
		// listener found: holder_lapsed, since the released session's claim still stands
		// (dispatch://INFRA-2846/spec R4). It is the `keep: false` case R3 item 3 names, and the
		// one where only the wake can bring the role back: nothing waits on the role's kept lane,
		// so the sender's next attempt is the only way this message ever reaches a session.
		status, body := rig.listener.publish(map[string]any{
			"topic": notify.RoleTopicPrefix + token, "message": "keeps nothing", "keep": false,
			"source": "agent", "source_session": idleRigSender, "idempotency_key": "keep-none-1",
		})
		idleRigKeptNothing(t, status, body, idleRigRoleLapsed)
		rig.awaitResumed(issue, 2)
		rig.awaitTask(issue, "The wake is a message somebody published to your role topic ("+token+")")
		if prompts := rig.newPrompts(issue); len(prompts) != 1 {
			t.Fatalf("the woken role was given %v, want exactly one task", idleRigTexts(prompts))
		}
		// Nothing was kept, so the woken session is given nothing until the sender tries again;
		// its next attempt reaches it, once.
		if messages := rig.agents.messages(issue.key, string(issue.role)); len(messages) != 0 {
			t.Errorf("the woken session was given %v, want nothing: the publish kept nothing", idleRigTexts(messages))
		}
		idleRigRetryPublish(t, rig, issue, "keeps nothing", "keep-none-1")
	})

	run("AnEventOnASubscribedTopicWakesThePodAndReachesIt", func(t *testing.T) {
		// The release stopped the process without removing its interest row. The listener
		// finds the session gone and reports the wake for the topic it still follows.
		rig.awaitFollowedTopicWake(t, rig.issue(idleRigSubscribed), idleRigSubscribedTopic,
			"an event on a topic the session took", "subscribed-1")
	})

	run("AnEventOnATopicAStoppedSessionKeptWakesThePodAndReachesIt", func(t *testing.T) {
		issue := rig.issue(idleRigStopped)
		rig.stopTopicInterest(t, issue)
		rig.awaitFollowedTopicWake(t, issue, idleRigStoppedTopic,
			"an event on a topic the stopped row kept", "stopped-topic-1")
	})

	run("AResumeWithNoFirstTurnAfterTenMinutesIsWarnedAndRecordedStuck", func(t *testing.T) {
		issue := rig.issue(idleRigStuck)
		// From here its session acknowledges the task its wake gives it and takes no turn.
		rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: false})
		// A role message, because R5's resume is what the daemon records for a wake it answered
		// (store.RecordPodWakeTx); a delivery the daemon already held is its own account of why
		// the pod came back and records none. This sender sets no keep flag, so the listener
		// keeps the message for the role's next holder and answers 202 kept, and raises the wake
		// report beside that answer as it does beside the 404 (roleSend.noHolder).
		status, body := rig.listener.publish(map[string]any{
			"topic": notify.RoleTopicPrefix + string(rig.token(issue)), "message": "take up your phase",
			"source": "agent", "source_session": idleRigSender, "idempotency_key": "stuck-1",
		})
		idleRigKept(t, status, body, idleRigRoleLapsed)
		rig.awaitResumed(issue, 2)
		idleRigEventually(t, "the resume of "+issue.key+" recorded", func() bool {
			return len(rig.resumesOf(issue)) == 1
		})
		// The clock the stuck pass reads is the resume's stuck clock against the daemon's now
		// (warnStuckResumes), so the test moves the wake and its clock ten minutes into the past.
		// The role process acknowledged its task and started no turn, so no first turn was ever
		// stamped.
		rig.ageResume(issue, 11*time.Minute)
		idleRigEventually(t, "the warning about the resume with no first turn", func() bool {
			return rig.logged("wake: a released pod's resume has had no first turn since its wake",
				map[string]string{"issue": issue.key, "role": string(issue.role)}) == 1
		})
		idleRigEventually(t, "the stuck resume on the record", func() bool {
			for _, resume := range rig.resumesOf(issue) {
				if resume.Stuck {
					return true
				}
			}
			return false
		})
		for _, resume := range rig.resumesOf(issue) {
			if resume.FirstTurnAt != "" {
				t.Errorf("the resume of %s records a first turn at %s, want none: its role took no turn", issue.key, resume.FirstTurnAt)
			}
		}
		if warned := rig.logged("wake: a released pod's resume has had no first turn since its wake",
			map[string]string{"issue": issue.key}); warned != 1 {
			t.Errorf("the stuck resume of %s was warned about %d times, want once", issue.key, warned)
		}
	})

	// INFRA-5602's s14 and s15: a person closes an issue whose run had no retro, and the retro Legion
	// runs after the close brings its released implementer back for the retro's task. Once that
	// turn has ended, the idle period releases the retro's agent as it releases a role of an issue
	// in the workflow, and a message to its role topic brings it back in its kept session.
	run("ARetroAfterACloseIsReleasedAndComesBackOnAMessageToItsRole", func(t *testing.T) {
		idleRigRetroReleasedAndWoken(t, rig)
	})

	// INFRA-5602's s27: the linger's end of a tree comes while the retro after the close of its
	// child is open, and applies at its deadline: it closes the tree's other claims and leaves the
	// retro its agent. Once the agent's turn has ended, the idle period releases it, and a message
	// to its role topic brings it back in its kept session, as in s14 and s15.
	run("ARetroOpenPastTheLingersDeadlineIsReleasedAndWoken", func(t *testing.T) {
		idleRigRetroOpenPastTheLingersDeadline(t, rig)
	})

	// INFRA-5602's s16: the close of a tree whose root architect is live suspends that architect,
	// and the retro its run owes runs after the close. With the retro's agent's turn over and its
	// pod released, a finding sent to the root architect's role topic, which no live session holds,
	// is kept and its wake reported, the daemon resumes the architect's claim in its kept session,
	// and the woken process gets the finding once.
	run("AMessageToTheRootArchitectOfAClosedTreeResumesItAndReachesIt", func(t *testing.T) {
		idleRigClosedTreesArchitectWoken(t, rig)
	})

	// INFRA-5602's s21: a root parked in the backlog lingers, its linger's end retires every claim
	// of the tree, and a person then closes it done, which owes its run a retro in the tree's
	// reopened lifecycle. With the retro's agent's turn over and its pod released, a finding sent to
	// the root architect's role topic relaunches the retired architect in its kept session there,
	// and its process gets the finding once.
	run("AMessageToTheRetiredRootArchitectOfAnExpiredTreeRelaunchesIt", func(t *testing.T) {
		idleRigExpiredTreesArchitectRelaunched(t, rig)
	})
	wait()
	// A filtered run might not run the held-stop subtest.
	letStopEnd()

	// This reads what the pass above drove: the five wakes happen once, and this counts what each
	// woken role was given for them. The pass above waited for every one of these tasks, so a
	// count of none here is a task that never came rather than one still on its way.
	t.Run("EachWokenRoleGetsItsTaskOnceNamingTheWake", func(t *testing.T) {
		for _, wake := range idleRigWakes(rig) {
			prompts := rig.newPrompts(wake.issue)
			if len(prompts) != 1 {
				t.Errorf("%s's woken role was given %d tasks, want exactly one: %v", wake.issue.name, len(prompts), idleRigTexts(prompts))
				continue
			}
			if !strings.Contains(prompts[0].Text, wake.task) {
				t.Errorf("%s's woken role was given %q, want a task naming the wake with %q", wake.issue.name, prompts[0].Text, wake.task)
			}
			if wake.issue.name != idleRigDelivery && !strings.Contains(prompts[0].Text, idleRigWakePreamble) {
				t.Errorf("%s's task does not say its pod was released and brought back: %q", wake.issue.name, prompts[0].Text)
			}
		}
	})

	// Each of the five wakes gives its woken role a task of no phase: the row every wake writes
	// names none (workflow's wakeRow), and the operator's delivery is the operator's own task,
	// which names none either.
	t.Run("ATaskWithNoPhaseReachesItsRole", func(t *testing.T) {
		for _, wake := range idleRigWakes(rig) {
			if idleRigCount(rig.newPrompts(wake.issue), wake.task) == 0 {
				t.Errorf("%s's woken role was never given its wake's task %q", wake.issue.name, wake.task)
			}
		}
	})

	// A tree root's architect reports its own exit, which suspends its
	// claim. A message to its role topic, which no live session holds, is kept and its wake
	// reported, the daemon starts the architect again in the session it kept, and the woken
	// process gets the message once, through the real listener.
	t.Run("AMessageToARootArchitectItsOwnExitSuspendedWakesItAndReachesIt", func(t *testing.T) {
		idleRigExitedArchitectWoken(t, rig)
	})

	// Last, because it restarts the daemon: the worker stream binds a port of its own on every
	// boot, so the launchers of the pods the earlier subtests woke are left dialling the old one.
	t.Run("AMessageSentDuringTheReleaseReachesTheWokenSessionOnceAcrossARestart", func(t *testing.T) {
		// First the two the daemon was up for, the role message and the direct message of the
		// five-wake pass. The role message's sender tries again, keeping nothing, and that next
		// attempt reaches the woken session exactly once. The direct message needs no next
		// attempt: the listener stored it when it was sent, so that one send reaches the woken
		// session exactly once, from the session's own consumer.
		idleRigRetryPublish(t, rig, rig.issue(idleRigRoleWake), "the role message the sender tried again", "role-retry-1")
		idleRigDeliveredOnce(t, rig, rig.issue(idleRigAgentWake), "the direct message, again")

		// Then the same two across a restart, on a pod still released: the listener reports both
		// wakes while the daemon is down, its durable consumer holds them, and the daemon acts on
		// them once it is back.
		issue := rig.issue(idleRigRestart)
		token := string(rig.token(issue))
		session := rig.session(issue)
		beforeResumes := idleRigReplayResumeCount(t, rig, issue)
		stream, err := rig.js.Stream(context.Background(), "ENVOY_NOTIFICATIONS")
		if err != nil {
			t.Fatalf("read the listener's notification stream: %v", err)
		}
		streamInfo, err := stream.Info(context.Background())
		if err != nil {
			t.Fatalf("read the listener's notification stream position: %v", err)
		}
		beforeWake := streamInfo.State.LastSeq
		rig.stopDaemon()
		status, body := rig.listener.publish(map[string]any{
			"topic": notify.RoleTopicPrefix + token, "message": "sent while the daemon was down",
			"source": "agent", "source_session": idleRigSender, "idempotency_key": "restart-role-1",
		})
		idleRigKept(t, status, body, idleRigRoleLapsed)
		status, body = rig.listener.send(map[string]any{
			"target_session": session, "message": "sent to the session while the daemon was down",
			"source": "agent", "source_session": idleRigSender, "idempotency_key": "restart-agent-1",
		})
		idleRigStoredForGone(t, status, body)
		replaySeq := idleRigReplayWakeReports(t, rig, beforeWake, token, session)
		rig.restart()
		rig.awaitResumed(issue, 2)
		idleRigAwaitWakeAck(t, rig, replaySeq)
		// The two wakes the listener reported while the daemon was down reach it on its durable
		// consumer once it is back, and the first of them resumes the claim: a wake acts only on
		// a claim that is still released (workflow's wakeReleased), so the pod comes back once
		// and its role is given exactly one task, naming the wake that woke it.
		// The resume is the claim's; the task reaches its agent once the replacement pod is up and
		// the delivery's own retry has found it, which is a few seconds later. Either wake may be
		// the one that took it, so this waits for the task rather than for one wake's wording.
		idleRigEventually(t, "the task the wake gave "+issue.key+"'s woken role", func() bool {
			return len(rig.newPrompts(issue)) > 0
		})
		prompts := rig.newPrompts(issue)
		if len(prompts) != 1 {
			t.Fatalf("the woken role of %s was given %d tasks after the restart, want exactly one: %v",
				issue.key, len(prompts), idleRigTexts(prompts))
		}
		role := "The wake is a message somebody published to your role topic (" + token + ")"
		agent := "The wake is a message somebody sent to your session (" + session + ")"
		if !strings.Contains(prompts[0].Text, role) && !strings.Contains(prompts[0].Text, agent) {
			t.Errorf("the woken role of %s was given %q, want a task naming the role message or the direct message",
				issue.key, prompts[0].Text)
		}
		if !strings.Contains(prompts[0].Text, idleRigWakePreamble) {
			t.Errorf("%s's task does not say its pod was released and brought back: %q", issue.key, prompts[0].Text)
		}
		// The role message was kept for the role's next holder, so the claim the wake's own pod
		// makes is what hands it over (drainKeptRole) and it reaches the woken session once:
		// nothing but this pod coming back claims that role, so the kept copy moves no sooner
		// than the wake. The direct message was stored on the session's own agent subject when it
		// was sent, the listener knowing the session from its record (idleRigStoredForGone). The
		// woken session registers under the same id, and its new consumer starts at the floor
		// the released one left, so it is handed that message from its own consumer, once, and
		// its sender has no second attempt to make.
		idleRigDeliveredOnce(t, rig, issue, "sent while the daemon was down")
		idleRigDeliveredOnce(t, rig, issue, "sent to the session while the daemon was down")
		if resumes := idleRigReplayResumeCount(t, rig, issue); resumes != beforeResumes+1 {
			t.Fatalf("the replayed wakes left %d resume records for %s, want %d", resumes, issue.key, beforeResumes+1)
		}
		seen := rig.agents.role(issue.key, string(issue.role))
		if seen.Registered != 2 || seen.Session != session {
			t.Fatalf("the replayed wakes registered role %s %d times in session %q, want two registrations in %q",
				issue.key, seen.Registered, seen.Session, session)
		}
	})

	rig.kube.requireServed(t)
}

func idleRigReplayResumeCount(t *testing.T, rig *idleWakeRig, issue idleRigIssue) int {
	t.Helper()
	var count int
	if err := rig.pool.QueryRow(context.Background(), `select count(*) from pod_resumes where project = $1 and issue = $2`, rig.project, issue.key).Scan(&count); err != nil {
		t.Fatalf("count resume records for %s: %v", issue.key, err)
	}
	return count
}

// idleRigWakePreamble is the sentence every wake's task opens with (workflow.WakeTask).
var idleRigWakePreamble = workflow.WakeTask("", "", workflow.StoppedByRelease)[:len("Your issue's pod had been released while it was idle, and this wake brought it back.")]

// idleRigDeliveredTask is the task the daemon has for the role of the delivery pod, which is R3
// item 1's wake: the delivery is its own account of why the pod came back.
const idleRigDeliveredTask = "the daemon had this task for you while your pod was gone"

// idleRigWake is one of the five wakes of R3: the issue whose pod it brings back, and the words
// the task it gives its woken role names that wake with.
type idleRigWake struct {
	issue idleRigIssue
	task  string
}

// idleRigWakes is the five wakes with the task each gives, written once: the pass that drives
// them waits for each of these tasks and the subtest that counts them reads the same words, so
// neither can assert on a wording the other does not wait for. The role token and the session id
// are the released process's, and a relaunched process registers the same of both (a resumed
// session keeps the id of the session file its launch resumes, newIdleRigRoleProcess), so this
// reads the same before a wake and after it.
func idleRigWakes(rig *idleWakeRig) []idleRigWake {
	checks, role, agent := rig.issue(idleRigChecks), rig.issue(idleRigRoleWake), rig.issue(idleRigAgentWake)
	return []idleRigWake{
		{rig.issue(idleRigDelivery), idleRigDeliveredTask},
		{checks, "The wake is a CI settlement on your pull request's head: " + idleRigHead(checks.key)[:12] + " passed every check"},
		{role, "The wake is a message somebody published to your role topic (" + string(rig.token(role)) + ")"},
		{agent, "The wake is a message somebody sent to your session (" + rig.session(agent) + ")"},
		{rig.issue(idleRigBackstop), "The wake is the release's backstop running out"},
	}
}

// idleRigWakeAll drives the five wakes of R3, once each, and waits for each pod to come back and
// for the task its wake gives it.
func idleRigWakeAll(t *testing.T, rig *idleWakeRig) {
	t.Helper()
	// 1. A delivery the daemon has for a role of the pod. It reaches the released claim through
	//    deliverResuming, the same path every workflow start takes to a suspended claim.
	delivery := rig.issue(idleRigDelivery)
	rig.deliver(delivery, idleRigDeliveredTask)

	// 2. A CI settlement the daemon records for the head of the issue's pull request, while the
	//    phase worker's phase is open.
	checks := rig.issue(idleRigChecks)
	rig.publishSettlement(checks)

	// 3. A message published to a role topic of the pod, from a sender that sets no keep flag:
	//    no live session holds the role, whose claim still names the released session, so the
	//    listener keeps the message for the role's next live holder and answers the sender 202
	//    kept for the lapsed holder (sjawhar/legion#2588, dispatch://INFRA-2846), raising the wake
	//    report beside that answer. The kept copy waits for a live holder of the role, which
	//    nothing but this pod coming back brings, so the wake is still the only thing that moves
	//    this message on.
	role := rig.issue(idleRigRoleWake)
	status, body := rig.listener.publish(map[string]any{
		"topic": notify.RoleTopicPrefix + string(rig.token(role)), "message": "the role message, again",
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "role-wake-1",
	})
	idleRigKept(t, status, body, idleRigRoleLapsed)

	// 4. A message sent to the agent subject of a released session. The session's entry went
	//    with its pod and the listener's known-session store still holds its record, so the
	//    listener stores the message on the session's agent subject, answers the sender 200
	//    stopped and gone, and raises the wake report beside that answer, as it raised it beside
	//    the 404 such a send was answered before the store. The stored message waits in the
	//    session's own consumer for the session to run again under the same id.
	agent := rig.issue(idleRigAgentWake)
	status, body = rig.listener.send(map[string]any{
		"target_session": rig.session(agent), "message": "the direct message, again",
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "agent-wake-1",
	})
	idleRigStoredForGone(t, status, body)

	// 5. The backstop, which needs nothing sent: it was armed by the release itself, and the
	//    test brings its due time forward rather than waiting the period out.
	backstop := rig.issue(idleRigBackstop)
	rig.dueBackstop(backstop)
	for _, issue := range []idleRigIssue{delivery, checks, role, agent, backstop} {
		rig.awaitResumed(issue, 2)
	}
	// The claim's resume and the task are two steps of one outbox `start` row, in that order: the
	// row resumes the claim, waits out the relaunch, and only then delivers the row's task
	// (outbox's start executor). A wake's task therefore reaches its woken role strictly after
	// the resume above, so every wake waits for its own task as well.
	for _, wake := range idleRigWakes(rig) {
		rig.awaitTask(wake.issue, wake.task)
	}
	for _, issue := range []idleRigIssue{delivery, checks, role, agent, backstop} {
		// A second pod was made for the wake. Whether one stands now is not asserted: a woken pod
		// that goes quiet again for the rig's idle period (idleRigIdleMinutes) is released afresh,
		// which is the rule working, not a wake that failed.
		if started := rig.pods.starts(issue.pod); started < 2 {
			t.Errorf("%s's pod was started %d times, want a second pod for the wake", issue.key, started)
		}
	}
	// Each wake is recorded against the release it ended, with the kind that woke it.
	kinds := map[string]string{
		delivery.key: "",
		checks.key:   pods.WakeChecks,
		role.key:     pods.WakeRoleMessage,
		agent.key:    pods.WakeAgentMessage,
		backstop.key: pods.WakeBackstop,
	}
	recorded := map[string]string{}
	for _, resume := range rig.releaseRecords(delivery).Resumes {
		if want, ours := kinds[resume.Issue]; ours && want != "" {
			recorded[resume.Issue] = resume.Kind
		}
	}
	for issue, want := range kinds {
		if want == "" {
			continue
		}
		if got := recorded[issue]; got != want {
			t.Errorf("the resume of %s is recorded as %q, want %q", issue, got, want)
		}
	}
}

// idleRigRoleLapsed is the holder state a role of a released pod resolves to: its session's
// record is removed as its process stops, by the process itself (idleRigRoleProcess.unregister)
// or, for one that ends as a released Oh My Pi does, by the daemon's clean stop
// (idleRigPlan.ExitsAsReleasedInProduction), and its claim is left standing, so the claim names a
// holder that is not live. It is the word both answers of a role publish carry for it — the
// 202's kept_reason and the 404's reason (roleholder.HolderLapsed).
const idleRigRoleLapsed = roleholder.HolderLapsed

// idleRigRoleUnclaimed is the holder state of a role no claim names, in the same two answers: a
// released pod's role once its claim is freed (idleRigListener.freeClaims).
const idleRigRoleUnclaimed = roleholder.Unclaimed

// idleRigRoleAnswer is what a role publish's answer says about the keep and the holder: the
// 202's own kept, kept_reason and kept_until (listenerwire.PublishResponse), the 404's reason
// (listenerwire.RoleRefusal), which names the same holder states in the same words, and the holder
// and holder_state both carry for a holder the claim names.
type idleRigRoleAnswer struct {
	Kept        bool   `json:"kept"`
	KeptReason  string `json:"kept_reason"`
	KeptUntil   int64  `json:"kept_until"`
	Reason      string `json:"reason"`
	Holder      string `json:"holder"`
	HolderState string `json:"holder_state"`
}

func idleRigRoleAnswerOf(t *testing.T, body string) idleRigRoleAnswer {
	t.Helper()
	var answer idleRigRoleAnswer
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode the role publish's answer %q: %v", body, err)
	}
	return answer
}

// idleRigKept is the answer a role publish gets when the listener kept the message for the
// role's next live holder: 202, kept true, kept_reason naming the state the resolution found, and
// kept_until naming the end of the copy's hour, in epoch milliseconds, which lies ahead of the
// answer. Every field is read, so a 202 that kept nothing cannot pass for one that kept the
// message.
func idleRigKept(t *testing.T, status int, body, reason string) {
	t.Helper()
	answer := idleRigRoleAnswerOf(t, body)
	if status != http.StatusAccepted || !answer.Kept || answer.KeptReason != reason {
		t.Fatalf("the role publish answered %d %s, want 202 kept for %q: no live session holds the role, so the listener keeps the message for its next holder",
			status, body, reason)
	}
	if answer.KeptUntil <= time.Now().UnixMilli() {
		t.Fatalf("the role publish answered %d %s, want kept_until ahead of now: the listener keeps the message for an hour and names when that hour ends",
			status, body)
	}
}

// idleRigKeptNothing is the answer a role publish gets when nothing was kept: the 404 whose
// reason names the state the resolution found, which is what a sender's own fallback runs on
// (notify.ErrNoHolder). The absent kept flag is read too, so a publish the listener kept after
// all cannot pass for one that kept nothing.
func idleRigKeptNothing(t *testing.T, status int, body, reason string) {
	t.Helper()
	if answer := idleRigRoleAnswerOf(t, body); status != http.StatusNotFound || answer.Kept || answer.Reason != reason {
		t.Fatalf("the role publish answered %d %s, want 404 %s with nothing kept: no live session holds the role",
			status, body, reason)
	}
}

// idleRigKeptWakesAndReaches holds rows (a) and (b) of check k3 for the released role of issue:
// a role message from a sender that sets no keep flag is answered 202 kept for reason, the wake
// the listener reports beside that answer brings the role back with one task naming the role
// message, and the kept copy reaches the woken session once. The woken pod's claim of the role
// is what hands the copy over (drainKeptRole): nothing but that pod coming back gives the role a
// live holder, so the copy moves no sooner than the wake.
func idleRigKeptWakesAndReaches(t *testing.T, rig *idleWakeRig, issue idleRigIssue, reason, message, key string) {
	t.Helper()
	token := string(rig.token(issue))
	status, body := rig.listener.publish(map[string]any{
		"topic": notify.RoleTopicPrefix + token, "message": message,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": key,
	})
	idleRigKept(t, status, body, reason)
	rig.awaitResumed(issue, 2)
	rig.awaitTask(issue, "The wake is a message somebody published to your role topic ("+token+")")
	if prompts := rig.newPrompts(issue); len(prompts) != 1 {
		t.Fatalf("the woken role of %s was given %v, want exactly one task", issue.key, idleRigTexts(prompts))
	}
	idleRigDeliveredOnce(t, rig, issue, message)
}

// idleRigRetryPublish is the sender's next attempt at a role message, which the wake exists to
// make reach a live session: the sender repeats while no live session holds the role — each such
// attempt is itself a wake — and the one attempt the listener accepts reaches the woken session
// exactly once.
//
// It publishes keep: false, the field the one sender that retries from a queue of its own sets
// (the Legion daemon's notices, notify.Publish). Nothing is kept for the role, so the attempt a
// live holder took is the only way this message can reach the session and the count below reads
// that attempt and nothing else. Every other role publish of the rig lets the listener keep the
// message, as the daemon's own kept publishes do. One kept copy is counted by no function: the
// five-wake pass's role message (idleRigWakeAll's `role-wake-1`), whose pass reads the wake it
// raises and not the copy's hand-over. Every other is counted where it is handed over
// (idleRigDeliveredOnce), by the function that counts it: idleRigKeptWakesAndReaches counts one
// copy for each of rows (a) and (b) of check k3; idleRigWakeJustReleased counts the
// just-released role's message; idleRigOutboxWakesJustReleased counts the daemon's two hook
// prompts; and the restart subtest
// (AMessageSentDuringTheReleaseReachesTheWokenSessionOnceAcrossARestart) counts the role message
// sent while the daemon was down.
func idleRigRetryPublish(t *testing.T, rig *idleWakeRig, issue idleRigIssue, message, key string) {
	t.Helper()
	publish := func() int {
		status, _ := rig.listener.publish(map[string]any{
			"topic": notify.RoleTopicPrefix + string(rig.token(issue)), "message": message, "keep": false,
			"source": "agent", "source_session": idleRigSender, "idempotency_key": key,
		})
		return status
	}
	idleRigUntil(t, "a role message reaching the live holder of "+issue.key, func() bool {
		return publish() == http.StatusOK
	})
	idleRigDeliveredOnce(t, rig, issue, message)
}

// The words a send's answer gives its target (listenerwire.SendResponse, cmd/listener's
// sendHandler): state stopped is a session nothing holds the relay subject of, or one the listener
// knows only by its known-session record, and recipient_state gone is a session the registry
// holds no entry of within the gone horizon. A role publish names a lapsed holder's session by the
// same word, its holder_state.
const (
	idleRigSendStopped   = "stopped"
	idleRigRecipientGone = "gone"
)

// idleRigSendAnswer is what a send's answer says of its target: the state the listener found it
// in, its recipient state and its last registration (Unix ms).
type idleRigSendAnswer struct {
	State          string `json:"state"`
	RecipientState string `json:"recipient_state"`
	LastSeen       int64  `json:"last_seen"`
}

func idleRigSendAnswerOf(t *testing.T, body string) idleRigSendAnswer {
	t.Helper()
	var answer idleRigSendAnswer
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode the send's answer %q: %v", body, err)
	}
	return answer
}

// idleRigIsStoredForGone is whether a send's answer is the one a send to a released session gets:
// the session's entry went with its pod and the listener's known-session store still holds its
// record, so the listener stores the message on the session's agent subject and answers 200,
// state stopped, recipient_state gone and last_seen the record's. Every field is read, so neither
// the 404 of a session no store knows nor the answer of a live one can pass for it. It decodes the
// body itself and fails nothing, so a caller that carries on past a wrong answer can.
func idleRigIsStoredForGone(status int, body string) bool {
	var answer idleRigSendAnswer
	return status == http.StatusOK && json.Unmarshal([]byte(body), &answer) == nil &&
		answer.State == idleRigSendStopped && answer.RecipientState == idleRigRecipientGone && answer.LastSeen > 0
}

// idleRigStoredForGone fails the test unless the send's answer is the one a send to a released
// session gets (idleRigIsStoredForGone).
func idleRigStoredForGone(t *testing.T, status int, body string) {
	t.Helper()
	if !idleRigIsStoredForGone(status, body) {
		t.Fatalf("the send answered %d %s, want 200 stored with state %s, recipient_state %s and the record's last_seen: the session is gone with its pod, and the listener still knows it",
			status, body, idleRigSendStopped, idleRigRecipientGone)
	}
}

// idleRigHeldStopMessage is the direct message sent to the held-stop pod's session while its
// stop is held.
const idleRigHeldStopMessage = "sent while the release was still stopping the session"

// idleRigSendDuringTheStop sends the direct message to the issue's session while the release
// wave stops the issue's role: after the role process has deleted its session record and said
// that it is stopping, and before the release records the claim as released. The listener knows
// the session only by its known-session record, so it stores the message, and its send route
// reports the wake at once (cmd/listener's reportAgentWake). That wake finds the claim live in a
// release that has not ended.
func idleRigSendDuringTheStop(t *testing.T, rig *idleWakeRig, issue idleRigIssue) listenerwire.SendResponse {
	t.Helper()
	status, body := rig.listener.send(map[string]any{
		"target_session": rig.session(issue), "message": idleRigHeldStopMessage,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "held-stop-1",
	})
	idleRigStoredForGone(t, status, body)
	if state := rig.api.claim(rig.token(issue)); state.State == string(supervise.StateSuspended) {
		t.Fatalf("%s's claim was %s by %q when the send was answered, want it still live: the message must reach the listener while the release still stops the role",
			issue.key, state.State, state.SuspendedBy)
	}
	var sent listenerwire.SendResponse
	if err := json.Unmarshal([]byte(body), &sent); err != nil || sent.EventID == "" || sent.DedupeKey == "" {
		t.Fatalf("send for %s did not identify its stored message: %q (%v)", issue.key, body, err)
	}
	return sent
}

func idleRigWakeAfterHeldStop(t *testing.T, rig *idleWakeRig, issue idleRigIssue, heldPrompts int, letStopEnd func()) {
	t.Helper()
	session := rig.session(issue)
	notBefore := idleRigRetryHeldWake(t, rig, issue, letStopEnd)
	rig.awaitResumed(issue, 2)
	// The held pod can wake before markPrompts, so it uses its own count from before the send.
	newPrompts := func() []idleRigMessage {
		return rig.agents.prompts(issue.key, string(issue.role))[heldPrompts:]
	}
	task := "The wake is a message somebody sent to your session (" + session + ")"
	idleRigEventually(t, "the held pod's woken role given its wake's task", func() bool {
		return idleRigCount(newPrompts(), task) >= 1
	})
	if waited := rig.loggedWhere("an intake fact waits and is applied again after its delay", func(entry map[string]any) bool {
		reason := fmt.Sprint(entry["error"])
		return strings.Contains(reason, session) && strings.Contains(reason, issue.key)
	}); waited < 2 {
		t.Errorf("daemon logged %d waits for the wake of %s, want the original wait and a retry while the release stopped the role", waited, session)
	}
	// A wake taken before the release was recorded would be paired with no release.
	var releases []api.ReleaseRecord
	for _, release := range rig.releaseRecords(issue).Releases {
		if release.Issue == issue.key {
			releases = append(releases, release)
		}
	}
	resumes := rig.resumesOf(issue)
	if len(releases) != 1 || len(resumes) != 1 || resumes[0].Release != releases[0].ID || resumes[0].Kind != pods.WakeAgentMessage {
		t.Errorf("%s has the releases %+v and the resumes %+v, want one release and one %s resume recorded against it",
			issue.key, releases, resumes, pods.WakeAgentMessage)
	}
	// The resume must name the later take, not the stored report's time or a retry before exit.
	for _, resume := range resumes {
		at, err := time.Parse(time.RFC3339, resume.At)
		if err != nil || at.Before(notBefore) {
			t.Errorf("%s's resume was taken at %q, want a take no earlier than %s",
				issue.key, resume.At, notBefore.UTC().Format(time.RFC3339))
		}
	}
	idleRigDeliveredOnce(t, rig, issue, idleRigHeldStopMessage)
	if prompts := newPrompts(); len(prompts) != 1 || !strings.Contains(prompts[0].Text, idleRigWakePreamble) {
		t.Errorf("%s's woken role was given %v, want exactly one task that says its pod was released and brought back",
			issue.key, idleRigTexts(prompts))
	}
	if started := rig.pods.starts(issue.pod); started != 2 {
		t.Errorf("%s's pod was started %d times, want twice: once at the rig's start and once for the wake", issue.key, started)
	}
}

// idleRigRetryHeldWake advances only JetStream's wait. The daemon still asks the server for
// its full delay, retries the same stored wake while the role is stopping, and takes the wake
// only on a delivery after the release. The listener's own wait for the stored message is real.
func idleRigRetryHeldWake(t *testing.T, rig *idleWakeRig, issue idleRigIssue, letStopEnd func()) time.Time {
	t.Helper()
	ctx := testwait.Context(t)
	session := rig.session(issue)
	const streamName = "ENVOY_NOTIFICATIONS"
	consumer := streamName + "." + intake.WakeConsumerName(rig.cfg.Project)
	stream, err := rig.js.Stream(ctx, streamName)
	if err != nil {
		t.Fatal(err)
	}
	conn := testnats.Connect(t, rig.natsURL)
	answers, err := conn.SubscribeSync("$JS.ACK." + consumer + ".>")
	if err != nil {
		t.Fatal(err)
	}
	advisories, err := conn.SubscribeSync("$JS.EVENT.ADVISORY.CONSUMER.MSG_NAKED." + consumer)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	readUntil := func(sub *nats.Subscription, what string, match func(*nats.Msg) bool) {
		t.Helper()
		for {
			message, err := sub.NextMsgWithContext(ctx)
			if err != nil {
				t.Fatalf("wait for %s: %v", what, err)
			}
			if match(message) {
				return
			}
		}
	}

	sent := idleRigSendDuringTheStop(t, rig, issue)
	key := "legion.wake.agent." + session + "." + sent.DedupeKey
	var seq uint64
	var reportAt time.Time
	var accelerated string
	waitForRetry := func(delivered uint64) string {
		t.Helper()
		var subject string
		readUntil(answers, fmt.Sprintf("the daemon's delayed NAK for delivery %d of %s's held wake", delivered, session), func(answer *nats.Msg) bool {
			meta, err := (&nats.Msg{Reply: answer.Subject, Sub: answer.Sub}).Metadata()
			if err != nil {
				t.Fatalf("decode wake acknowledgement metadata: %v", err)
			}
			if seq == 0 {
				stored, err := stream.GetMsg(ctx, meta.Sequence.Stream)
				if err != nil {
					t.Fatalf("read stream message %d: %v", meta.Sequence.Stream, err)
				}
				var report listenerwire.Envelope
				if json.Unmarshal(stored.Data, &report) != nil || report.DedupeKey != key {
					return false
				}
				var wake struct {
					Kind    string `json:"kind"`
					Session string `json:"session"`
					At      int64  `json:"at"`
				}
				if err := json.Unmarshal([]byte(report.Payload), &wake); err != nil || wake.Kind != intake.ListenerWakeAgent || wake.Session != session || wake.At <= 0 {
					t.Fatalf("wake report %s does not name an agent wake with a time for %s: %q", report.EventID, session, report.Payload)
				}
				seq, reportAt = meta.Sequence.Stream, time.UnixMilli(wake.At)
			}
			if meta.Sequence.Stream != seq || bytes.Equal(answer.Data, []byte("+WPI")) {
				return false
			}
			// The wildcard subscription also sees our own immediate NAK.
			// Ignore only that exact request, not a wrong reply from the daemon.
			if answer.Subject == accelerated && bytes.Equal(answer.Data, []byte("-NAK")) {
				return false
			}
			var nak struct {
				Delay time.Duration `json:"delay"`
			}
			payload, ok := bytes.CutPrefix(answer.Data, []byte("-NAK "))
			if meta.NumDelivered != delivered || !ok || json.Unmarshal(payload, &nak) != nil || nak.Delay != 30*time.Second {
				t.Fatalf("daemon answered delivery %d of %s's held wake with %q, want a 30 s NAK on delivery %d",
					meta.NumDelivered, session, answer.Data, delivered)
			}
			subject = answer.Subject
			return true
		})
		// The server emits this advisory while applying the NAK under its consumer lock.
		// Without it the original delayed NAK could overwrite our immediate NAK.
		readUntil(advisories, fmt.Sprintf("JetStream to accept the delay for delivery %d of %s's wake", delivered, session), func(message *nats.Msg) bool {
			var taken struct {
				StreamSeq  uint64 `json:"stream_seq"`
				Deliveries uint64 `json:"deliveries"`
			}
			if err := json.Unmarshal(message.Data, &taken); err != nil {
				t.Fatalf("decode JetStream's NAK advisory: %v", err)
			}
			return taken.StreamSeq == seq && taken.Deliveries == delivered
		})
		return subject
	}
	redeliver := func(subject string) {
		t.Helper()
		accelerated = subject
		if err := conn.Publish(subject, []byte("-NAK")); err != nil {
			t.Fatalf("request redelivery of %s's wake: %v", session, err)
		}
		if err := conn.FlushWithContext(ctx); err != nil {
			t.Fatalf("flush redelivery request for %s's wake: %v", session, err)
		}
	}
	redeliver(waitForRetry(1))
	retry := waitForRetry(2)
	idleRigEventually(t, "the listener to report the held message from both the send route and the stored copy", func() bool {
		data, err := os.ReadFile(rig.listener.logs)
		if err != nil {
			t.Fatal(err)
		}
		var copyReported bool
		var reports int
		for line := range bytes.SplitSeq(data, []byte("\n")) {
			var entry struct {
				Msg       string `json:"msg"`
				SessionID string `json:"session_id"`
				EventID   string `json:"event_id"`
				DedupeKey string `json:"dedupe_key"`
			}
			if json.Unmarshal(line, &entry) != nil {
				continue
			}
			// The two routes share one key. The copy identifies itself by the sent event,
			// and each route logs once that JetStream accepted its report.
			copyReported = copyReported || (entry.Msg == "listener agent wake reported" && entry.SessionID == session && entry.EventID == sent.EventID)
			if entry.DedupeKey == key && (entry.Msg == "legion wake report published" || entry.Msg == "legion wake report was already stored") {
				reports++
			}
		}
		return copyReported && reports >= 2
	})
	if state := rig.api.claim(rig.token(issue)); state.State == string(supervise.StateSuspended) {
		t.Fatalf("%s's claim was already suspended after the two reports and the first retry", issue.key)
	}
	releaseRecorded := func() bool {
		t.Helper()
		var recorded bool
		if err := rig.pool.QueryRow(ctx, `select exists (
			select 1 from pod_releases where project = $1 and issue = $2 and roles <> ''
		)`, rig.project, issue.key).Scan(&recorded); err != nil {
			t.Fatalf("read the release of %s: %v", issue.key, err)
		}
		return recorded
	}
	if releaseRecorded() {
		t.Fatalf("%s's pod release was recorded before the test let the role exit", issue.key)
	}
	// The resume record names whole seconds. Distinguish its take time from the stored
	// report's second, and rule out a take before the test lets the role exit.
	notBefore := reportAt.Truncate(time.Second).Add(time.Second)
	if now := time.Now().Truncate(time.Second); now.After(notBefore) {
		notBefore = now
	}
	letStopEnd()
	// Claim suspension precedes the pod release record. Wait for the record so this retry
	// cannot race the teardown and pair the resume with no release.
	idleRigEventually(t, "the daemon to record the held pod's completed release", releaseRecorded)
	// The real listener wait normally already separates the two times, but a late report may
	// have been stored in the current second.
	idleRigEventually(t, "the take time to be distinguishable from the report's time", func() bool {
		return !time.Now().Before(notBefore)
	})
	redeliver(retry)
	return notBefore
}

// stopTopicInterest writes what the listener's reaper would write after its 15-minute
// allowance, which the rig cannot shorten. The row keeps the registration's directory and time.
func (r *idleWakeRig) stopTopicInterest(t *testing.T, issue idleRigIssue) {
	t.Helper()
	ctx, cancel := replyContext(t)
	defer cancel()
	session := r.session(issue)
	bucket, err := r.js.KeyValue(ctx, "envoy_interests")
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	live, err := bucket.Get(ctx, session)
	if err != nil {
		t.Fatalf("read the interest row of %s: %v", session, err)
	}
	var row struct {
		Session   json.RawMessage `json:"session_id"`
		Dir       json.RawMessage `json:"dir"`
		UpdatedAt json.RawMessage `json:"updated_at"`
	}
	if err := json.Unmarshal(live.Value(), &row); err != nil {
		t.Fatalf("decode the interest row of %s: %v", session, err)
	}
	stopped := fmt.Sprintf(`{"session_id":%s,"machine_id":"","dir":%s,"topics":[%q],"updated_at":%s,"stopped":true}`,
		row.Session, row.Dir, idleRigStoppedTopic, row.UpdatedAt)
	if _, err := bucket.Update(ctx, session, []byte(stopped), live.Revision()); err != nil {
		t.Fatalf("stop the interest row of %s: %v", session, err)
	}

	// Do not publish through a live row the listener has not yet replaced in memory.
	// A listener of the release before this one refuses the stopped row (500, "is unreadable"),
	// so that answer also lets the negative control reach the wake assertion.
	idleRigEventually(t, "the listener reading the stopped interest row of "+session, func() bool {
		replies, cancelReplies := replyContext(t)
		defer cancelReplies()
		req, err := http.NewRequestWithContext(replies, http.MethodGet, r.listener.url+"/v1/interests/"+session, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		defer response.Body.Close()
		switch response.StatusCode {
		case http.StatusOK:
			var row struct {
				Stopped   bool   `json:"stopped"`
				MachineID string `json:"machine_id"`
			}
			return json.NewDecoder(response.Body).Decode(&row) == nil && row.Stopped && row.MachineID == ""
		case http.StatusInternalServerError:
			body, err := io.ReadAll(response.Body)
			return err == nil && strings.Contains(string(body), "is unreadable")
		default:
			return false
		}
	})
}

// awaitFollowedTopicWake publishes one event and checks the recorded resume, the task and
// delivery to the session's own consumer. The delivery check can cause a later agent wake.
func (r *idleWakeRig) awaitFollowedTopicWake(t *testing.T, issue idleRigIssue, topic, message, key string) {
	t.Helper()
	status, body := r.listener.publish(map[string]any{
		"topic": topic, "message": message,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": key,
	})
	if status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("the topic publish answered %d %s, want it taken", status, body)
	}
	r.awaitResumed(issue, 2)
	r.awaitTask(issue, "The wake is a message published on a topic your session follows (`"+topic+"`)")
	idleRigDeliveredOnce(t, r, issue, message)
	var followed int
	resumes := r.resumesOf(issue)
	for _, resume := range resumes {
		if resume.Kind == "followed_topic" {
			followed++
		}
	}
	if followed != 1 {
		t.Errorf("the resumes of %s are %+v, want exactly one of kind followed_topic", issue.key, resumes)
	}
}

// idleRigDeliveredOnce holds the once-ness R3 items 3 and 4 ask of a sender whose message the
// wake brought a session back for: the one attempt the listener accepted reaches the woken
// session exactly once, and stays at one.
//
// What makes "stays at one" something to read rather than a span to wait out is the session's
// own consumer. Every message a session is given reaches it as a frame of that one consumer, in
// the order the listener stored them, and the role process records each frame as it answers it
// (idleRigRoleProcess.openDelivery and relayed, idle_rig_agent_test.go) — a role-lane forward
// included, since the listener stores that on the session's agent subject and it comes back as
// a frame of the same consumer. So a second copy of the message, from whichever lane, is
// recorded before a message the listener took after it: this sends one such message and waits
// for it, and the count is read once that message is in. That is what the six-second poll it
// replaces was waiting out, and it is an observation of the rig's own delivery rather than a
// guess at how long one takes.
func idleRigDeliveredOnce(t *testing.T, rig *idleWakeRig, issue idleRigIssue, message string) {
	t.Helper()
	recorded := func(text string) int {
		return idleRigCount(rig.agents.messages(issue.key, string(issue.role)), text)
	}
	idleRigEventually(t, "the message reaching the woken session of "+issue.key, func() bool {
		return recorded(message) >= 1
	})
	// The text is the session's own message count, which only grows, so each of this row's
	// deliveries is followed by a message of its own and no wait here is answered by an earlier
	// one. It holds none of the message's own words, which idleRigCount matches on.
	after := fmt.Sprintf("the rig's next message to %s, its %dth", issue.key,
		len(rig.agents.messages(issue.key, string(issue.role))))
	status, body := rig.listener.send(map[string]any{
		"target_session": rig.session(issue), "message": after,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": after,
	})
	if status != http.StatusOK {
		t.Fatalf("the message sent to the session of %s after %q answered %d %s, want 200",
			issue.key, message, status, body)
	}
	// A woken pod that goes quiet is released afresh within the rig's idle period, so the
	// session may have gone again since the message reached it. Such a send is stored and
	// answered stopped, and raises the wake its pod comes back for, so its record waits for a
	// pod as well as for the delivery: the wait's bound is testwait.Remaining's (idleRigWaiting).
	// The send's answer is still read, so an answer that does not decode fails the row.
	idleRigSendAnswerOf(t, body)
	idleRigEventually(t, "the message sent to "+issue.key+" after the one its wake was for", func() bool {
		return recorded(after) >= 1
	})
	if got := recorded(message); got != 1 {
		t.Fatalf("the woken session of %s recorded the message %d times for the one attempt the listener accepted, want once: %v",
			issue.key, got, idleRigTexts(rig.agents.messages(issue.key, string(issue.role))))
	}
}

// idleRigUntil is idleRigEventually at a sender's pace: a second between attempts, so a retry
// loop that is itself a wake does not send a hundred of them a second. Its bound is
// testwait.Remaining's, as idleRigEventually's is (idleRigWaiting).
func idleRigUntil(t *testing.T, what string, attempt func() bool) {
	t.Helper()
	idleRigWaiting(t, what, time.Second, attempt)
}

// awaitTask waits until the issue's woken role has been given a task carrying want.
func (r *idleWakeRig) awaitTask(issue idleRigIssue, want string) {
	r.t.Helper()
	idleRigEventually(r.t, "the woken role of "+issue.key+" given its wake's task", func() bool {
		return idleRigCount(r.newPrompts(issue), want) >= 1
	})
}

// idleRigSettle runs check now and again for the whole of within, so a test that must see
// nothing happen watches for it rather than reading once and moving on. Its span is the watch
// itself, where every other wait of the row takes testwait.Remaining's bound: it has one caller,
// the backstop of an issue that waits on another issue, whose claim is that nothing was woken. Each
// wake tick of the span reads that backstop due and passes over it, and a pass that wakes nothing
// leaves nothing positive to wait for. Every other wait of the row is for something that does
// happen, and gives up only at the end of that bound (idleRigWaiting).
func idleRigSettle(t *testing.T, within time.Duration, check func()) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		check()
		if t.Failed() || time.Now().After(deadline) {
			return
		}
		time.Sleep(idleRigPoll)
	}
}

// idleRigTexts is what a failure prints of the messages a role recorded.
func idleRigTexts(messages []idleRigMessage) []string {
	texts := make([]string, 0, len(messages))
	for _, message := range messages {
		texts = append(texts, message.Text)
	}
	return texts
}

// deliver hands the issue's role a task the daemon holds for it, through the route that posts a
// RequestDeliver to the claim's machine — the same event every workflow start carries, and the
// one deliverResuming resumes a released claim for.
func (r *idleWakeRig) deliver(issue idleRigIssue, task string) {
	r.t.Helper()
	token := r.token(issue)
	status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		r.t.Fatalf("deliver to %s = %d %s", token, status, body)
	}
}

// session is the session id the issue's role process registered.
func (r *idleWakeRig) session(issue idleRigIssue) string {
	r.t.Helper()
	seen := r.agents.role(issue.key, string(issue.role))
	if seen.Session == "" {
		r.t.Fatalf("%s's role process has registered no session", issue.key)
	}
	return seen.Session
}

// resumesOf is every recorded resume of the issue.
func (r *idleWakeRig) resumesOf(issue idleRigIssue) []api.ResumeRecord {
	r.t.Helper()
	var mine []api.ResumeRecord
	for _, resume := range r.releaseRecords(issue).Resumes {
		if resume.Issue == issue.key {
			mine = append(mine, resume)
		}
	}
	return mine
}

// dueBackstop brings the issue's armed backstop due now, which is the clock the backstop pass
// reads: the row's due time against the daemon's own (workflowRuntime.fireDueBackstops).
func (r *idleWakeRig) dueBackstop(issue idleRigIssue) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(),
		`update pod_wake_backstops set due_at = now() - interval '1 minute' where project = $1 and issue = $2 and not fired`,
		r.project, issue.key); err != nil {
		r.t.Fatalf("bring the backstop of %s due: %v", issue.key, err)
	}
}

// armedADayAgo moves the issue's open backstop's arm time more than workflow.WaitSilenceBound
// into the past, which is the clock the backstop of an issue waiting on another issue is
// measured on (fireDueBackstops, workflow's podBackstopDue).
func (r *idleWakeRig) armedADayAgo(issue idleRigIssue) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(),
		fmt.Sprintf(`update pod_wake_backstops set armed_at = now() - interval '%d seconds' where project = $1 and issue = $2 and not fired`,
			int((workflow.WaitSilenceBound+time.Hour).Seconds())),
		r.project, issue.key); err != nil {
		r.t.Fatalf("move the arm time of the backstop of %s a day back: %v", issue.key, err)
	}
}

// backstopOf is the issue's newest backstop row: when it was armed, whether it was fired, and
// whether there is one.
func (r *idleWakeRig) backstopOf(issue idleRigIssue) (armed time.Time, fired, found bool) {
	r.t.Helper()
	err := r.pool.QueryRow(context.Background(), `select armed_at, fired from pod_wake_backstops
		where project = $1 and issue = $2 order by id desc limit 1`, r.project, issue.key).Scan(&armed, &fired)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, false
	}
	if err != nil {
		r.t.Fatalf("read the backstop of %s: %v", issue.key, err)
	}
	return armed.UTC(), fired, true
}

// newestReleaseAt is the moment the issue's newest release was recorded (pod_releases.at), which
// the release writes just before it arms its backstop (outbox.recordPodRelease, armBackstops).
func (r *idleWakeRig) newestReleaseAt(issue idleRigIssue) time.Time {
	r.t.Helper()
	var at time.Time
	if err := r.pool.QueryRow(context.Background(), `select at from pod_releases
		where project = $1 and issue = $2 order by id desc limit 1`, r.project, issue.key).Scan(&at); err != nil {
		r.t.Fatalf("read the newest release of %s: %v", issue.key, err)
	}
	return at.UTC()
}

// waitsOnAnother records the issue as an issue the daemon started that waits on blocker
// (recordWaitingOn), with Dispatch showing blocker in progress. Without the unfinished blocker,
// an admission pass of the booted daemon gives the issue its slot back and clears the mark
// (admit's promoteHolds) before any wake tick reads it.
func (r *idleWakeRig) waitsOnAnother(issue idleRigIssue, blocker string) {
	r.t.Helper()
	r.board.place(blocker, "in_progress", "", false)
	recordWaitingOn(context.Background(), r.t, r.pool, r.cfg.Project, issue.key, blocker, time.Now().UTC())
}

// ageResume moves the issue's recorded wakes, and the stuck clock each starts, into the past. The
// stuck pass reads the resume's stuck clock against the daemon's clock and nothing else
// (warnStuckResumes, store's clock_at), so this row is the clock the ten minutes of R5 is measured
// on.
func (r *idleWakeRig) ageResume(issue idleRigIssue, by time.Duration) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(),
		fmt.Sprintf(`update pod_resumes set at = at - interval '%[1]d seconds', clock_at = clock_at - interval '%[1]d seconds'
			where project = $1 and issue = $2`, int(by.Seconds())),
		r.project, issue.key); err != nil {
		r.t.Fatalf("age the resumes of %s: %v", issue.key, err)
	}
}

// idleRigRetroTask is words every retro task carries, its first line's (workflow's continueLine at
// the retro): a role given a task carrying them has been given its retro's.
const idleRigRetroTask = "Phase: retro."

// idleRigRetroReleasedAndWoken is INFRA-5602's s14 and s15 on the retro-after-close pod, whose
// implementer the release wave released while its issue was in implementing. A person closes the
// issue, and its run had no retro, so the close keeps that implementer, the agent of the retro on
// main, and the retro's start brings it back with the retro's task, which it takes a turn on.
// With that turn over and the retro open, the idle period releases it as it releases a role of an
// issue in the workflow: its claim suspended as released and its pod gone (s14). A message to its
// role topic, which no live session holds, is kept for it, and the wake the listener reports
// brings it back in the session it kept, with one task naming the wake, and the kept message
// reaches it once (s15).
func idleRigRetroReleasedAndWoken(t *testing.T, rig *idleWakeRig) {
	t.Helper()
	issue := rig.issue(idleRigRetroAfterClose)
	rig.markRunStarted(issue)
	rig.person(issue, "done")
	rig.awaitResumed(issue, 2)
	rig.awaitTask(issue, idleRigRetroTask)
	idleRigRetroAgentReleasedAndWoken(t, rig, issue, "retro-after-close-1")
}

// idleRigRetroAgentReleasedAndWoken is s14 and s15 from the moment the agent of issue's retro after
// its close has taken the retro's task: the idle period releases it, and a message to its role
// topic, published under key, is kept and wakes it in the session it kept, with one task naming
// the wake, and reaches it once.
func idleRigRetroAgentReleasedAndWoken(t *testing.T, rig *idleWakeRig, issue idleRigIssue, key string) {
	t.Helper()
	token := rig.token(issue)
	kept := rig.api.claim(token).Session
	given := len(rig.agents.prompts(issue.key, string(issue.role)))

	rig.awaitReleased(issue)

	message := "a question for the retro's agent about its finding"
	status, body := rig.listener.publish(map[string]any{
		"topic": notify.RoleTopicPrefix + string(token), "message": message,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": key,
	})
	idleRigKept(t, status, body, idleRigRoleLapsed)
	rig.awaitResumed(issue, 3)
	wake := "The wake is a message somebody published to your role topic (" + string(token) + ")"
	since := func() []idleRigMessage { return rig.agents.prompts(issue.key, string(issue.role))[given:] }
	idleRigEventually(t, "the woken retro's agent of "+issue.key+" given its wake's task", func() bool {
		return idleRigCount(since(), wake) >= 1
	})
	if prompts := since(); len(prompts) != 1 {
		t.Fatalf("the woken retro's agent of %s was given %v since its retro's task, want exactly the wake's task", issue.key, idleRigTexts(prompts))
	}
	if got := rig.api.claim(token).Session; got != kept {
		t.Errorf("the woken retro's agent of %s runs session %q, want the session it kept, %q", issue.key, got, kept)
	}
	idleRigEventually(t, "the wake of "+issue.key+" recorded as a role message's", func() bool {
		for _, resume := range rig.resumesOf(issue) {
			if resume.Kind == pods.WakeRoleMessage {
				return true
			}
		}
		return false
	})
	idleRigDeliveredOnce(t, rig, issue, message)
}

// idleRigRetroOpenPastTheLingersDeadline is INFRA-5602's s27 on the past-linger tree: a child of
// the root's tree is closed, whose run had no retro, so its retro after the close opens and its
// agent takes the retro's task. A person then closes the root, which lingers, and the linger's end
// is brought forward. It applies at its deadline although the child's retro is open (an open retro
// holds no other issue): every claim of the root retires, and the child's claim, the retro's agent,
// does not, since the end writes no close row for the issue whose retro is open. With the agent's
// turn over the idle period releases it, and a message to its role topic wakes it, as in s14 and
// s15.
func idleRigRetroOpenPastTheLingersDeadline(t *testing.T, rig *idleWakeRig) {
	t.Helper()
	root, child := rig.issue(idleRigPastLinger), rig.issue(idleRigPastLingerChild)
	rig.markRunStarted(child)
	rig.person(child, "done")
	rig.awaitResumed(child, 2)
	rig.awaitTask(child, idleRigRetroTask)

	rig.person(root, "done")
	endLinger(t, rig.pool, root.key, func(what string, cond func() bool) { idleRigEventually(t, what, cond) })
	idleRigEventually(t, "every claim of "+root.key+" retired by its linger's end, which its child's open retro does not delay", func() bool {
		return rig.api.claim(rig.token(root)).State == string(supervise.StateRetired)
	})
	if got := rig.api.claim(rig.token(child)); got.State == string(supervise.StateRetired) {
		t.Fatalf("the retro's agent of %s after the linger's end = %+v, want its claim kept: the end writes no close row for the issue whose retro is open", child.key, got)
	}
	idleRigRetroAgentReleasedAndWoken(t, rig, child, "past-linger-1")
}

// idleRigClosedTreesArchitectWoken is INFRA-5602's s16 on the closed-tree pod: its root architect
// runs, and a person closes the root, whose run had no retro. The close suspends the architect,
// as a root's close suspends every role but the ones it keeps, and keeps the implementer, whose
// retro's task the retro's start brings it. The retro's agent publishes a finding to the root
// architect's role topic (the publish below stands for it), which no live session holds: the
// listener keeps it and reports the wake, the daemon resumes the claim the close suspended, in
// the session it kept, while the retro after the close is open in its tree, and the woken
// architect's process gets the finding once, through the real listener.
func idleRigClosedTreesArchitectWoken(t *testing.T, rig *idleWakeRig) {
	t.Helper()
	issue := rig.issue(idleRigClosedTree)
	architect := rig.startArchitect(issue)
	token := rig.token(architect)
	kept := rig.api.claim(token).Session
	rig.markRunStarted(issue)
	rig.person(issue, "done")
	idleRigEventually(t, "the root architect of "+issue.key+" suspended by the close", func() bool {
		c := rig.api.claim(token)
		return c.State == string(supervise.StateSuspended) && c.SuspendedBy == string(supervise.SuspendedByDaemon)
	})
	rig.awaitTask(issue, idleRigRetroTask)
	// The retro's agent shares the pod with the architect it woke, and the pod's start gate holds
	// the second role's start until the first's session load has settled, a timer the rig's clock
	// never fires (stillClock). With the retro's turn over its agent is released first, as s14
	// does, so the woken architect is the only role the pod starts.
	rig.awaitReleased(issue)

	finding := "a requirement the retro after the close found unmet"
	status, body := rig.listener.publish(map[string]any{
		"topic": notify.RoleTopicPrefix + string(token), "message": finding,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "closed-tree-finding-1",
	})
	idleRigKept(t, status, body, idleRigRoleLapsed)
	rig.awaitResumed(architect, 2)
	if got := rig.api.claim(token).Session; got != kept {
		t.Errorf("the woken root architect of %s runs session %q, want the session it kept, %q", issue.key, got, kept)
	}
	idleRigDeliveredOnce(t, rig, architect, finding)
}

// idleRigExpiredTreesArchitectRelaunched is INFRA-5602's s21 on the expired-tree pod: its root
// architect runs, and a person parks the root in the backlog, which starts no retro. The tree
// lingers, its linger's end is brought forward, and that end retires every claim of the tree.
// A person then closes the root done: its run had no retro, so the close owes one, in the tree's
// lifecycle reopened for it, and the retro's start relaunches the implementer for the retro's
// task. A finding published to the root architect's role topic, which no live session holds, is
// kept and its wake relaunches the retired architect in the session it kept, in that reopened
// lifecycle, and its process gets the finding once.
func idleRigExpiredTreesArchitectRelaunched(t *testing.T, rig *idleWakeRig) {
	t.Helper()
	issue := rig.issue(idleRigExpiredTree)
	architect := rig.startArchitect(issue)
	token := rig.token(architect)
	kept := rig.api.claim(token).Session
	rig.markRunStarted(issue)
	rig.person(issue, "backlog")
	idleRigEventually(t, "the root architect of "+issue.key+" suspended by the park", func() bool {
		c := rig.api.claim(token)
		return c.State == string(supervise.StateSuspended) && c.SuspendedBy == string(supervise.SuspendedByDaemon)
	})
	endLinger(t, rig.pool, issue.key, func(what string, cond func() bool) { idleRigEventually(t, what, cond) })
	idleRigEventually(t, "every claim of "+issue.key+" retired by its linger's end", func() bool {
		return rig.api.claim(token).State == string(supervise.StateRetired) &&
			rig.api.claim(rig.token(issue)).State == string(supervise.StateRetired)
	})

	rig.person(issue, "done")
	rig.awaitTask(issue, idleRigRetroTask)
	// As in s16, the retro's agent is released before the finding wakes the architect, so the pod
	// starts one role.
	rig.awaitReleased(issue)

	finding := "a requirement the retro after the linger found unmet"
	status, body := rig.listener.publish(map[string]any{
		"topic": notify.RoleTopicPrefix + string(token), "message": finding,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "expired-tree-finding-1",
	})
	// The linger's end retired the claim and may have freed the role's claim on the listener, so
	// the role resolves to a lapsed holder or to no holder at all; either way the message is kept.
	if answer := idleRigRoleAnswerOf(t, body); status != http.StatusAccepted || !answer.Kept ||
		(answer.KeptReason != idleRigRoleLapsed && answer.KeptReason != idleRigRoleUnclaimed) {
		t.Fatalf("the finding's publish answered %d %s, want 202 kept for %q or %q: no live session holds the role",
			status, body, idleRigRoleLapsed, idleRigRoleUnclaimed)
	}
	rig.awaitResumed(architect, 2)
	if got := rig.api.claim(token).Session; got != kept {
		t.Errorf("the relaunched root architect of %s runs session %q, want the session it kept, %q", issue.key, got, kept)
	}
	idleRigDeliveredOnce(t, rig, architect, finding)
}

// idleRigExitedArchitectWoken is the exited-architect pod's case: its root
// architect runs, and its process reports its own exit (POST /legion/v1/claims/exit, as pi-legion
// reports it with the registration's secret), which suspends the claim of a tree's root rather than
// retiring it. A message published to the root architect's role topic, which no live session holds,
// is kept and its wake reported: the daemon starts the architect again in the session it kept, and
// the woken process gets the message once, through the real listener.
//
// The exit is posted once the daemon has applied the launch's ready and the outbox holds nothing
// for the architect (idleRigAwaitNothingHeld). That ready queues a catch-up (workflow's
// claimReady), and a notice still queued for a root architect its own exit suspended resumes it at
// the notice's next attempt (the outbox's exitWake). An exit posted before that attempt can be
// followed by the resume before the exit's answer reaches the rig, so that no read finds the claim
// suspended and the wait for it runs to the end of testwait.Remaining's bound.
func idleRigExitedArchitectWoken(t *testing.T, rig *idleWakeRig) {
	t.Helper()
	issue := rig.issue(idleRigExitedArchitect)
	architect := rig.startArchitect(issue)
	token := rig.token(architect)
	held := rig.api.claim(token)
	idleRigAwaitNothingHeld(t, rig, architect, held.Generation)
	process := rig.agents.role(architect.key, string(claim.RoleArchitect))
	exit := claim.ExitRequest{ClaimToken: token, SessionID: process.Session, Secret: process.Secret,
		Generation: held.Generation, Reason: "the agent ended its session"}
	if status, answer := rig.api.request(http.MethodPost, "/legion/v1/claims/exit", exit, false); status != http.StatusNoContent {
		t.Fatalf("the architect's exit answered %d %s, want 204", status, answer)
	}
	idleRigEventually(t, "the root architect of "+issue.key+" suspended by its own exit", func() bool {
		c := rig.api.claim(token)
		return c.State == string(supervise.StateSuspended) && c.SuspendedBy == string(supervise.SuspendedByExit)
	})

	message := "a decision for the root architect its own exit stopped"
	status, published := rig.listener.publish(map[string]any{
		"topic": notify.RoleTopicPrefix + string(token), "message": message,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "exited-architect-1",
	})
	// The exit ended the process, so the role's claim on the listener names a lapsed holder, or none
	// once the listener's reaper freed it; either way the message is kept.
	if answer := idleRigRoleAnswerOf(t, published); status != http.StatusAccepted || !answer.Kept ||
		(answer.KeptReason != idleRigRoleLapsed && answer.KeptReason != idleRigRoleUnclaimed) {
		t.Fatalf("the message's publish answered %d %s, want 202 kept for %q or %q: no live session holds the role",
			status, published, idleRigRoleLapsed, idleRigRoleUnclaimed)
	}
	rig.awaitResumed(architect, 2)
	if got := rig.api.claim(token).Session; got != held.Session {
		t.Errorf("the woken root architect of %s runs session %q, want the session it kept, %q", issue.key, got, held.Session)
	}
	idleRigDeliveredOnce(t, rig, architect, message)
}

// idleRigAwaitNothingHeld waits until the daemon has applied the ready of architect's launch, a
// tree root's architect, and the outbox holds nothing that starts it again by rule once its own
// exit has suspended it (supervise.Claim.ExitSuspended): no notice queued on its issue, since a
// notice's attempt resumes such a claim (the outbox's exitWake), and no start of its role, since
// the start resumes it when it runs. The ready's fact queues the launch's catch-up in the
// transaction that marks the fact processed, and the claim reads ready before that fact is
// applied (supervise's durableWrite publishes the claim, then reports the ready), so one statement
// reads the mark and the rows: a read that finds the mark finds the catch-up too.
func idleRigAwaitNothingHeld(t *testing.T, rig *idleWakeRig, architect idleRigIssue, launch uint64) {
	t.Helper()
	ready := terminalEventID(supervise.Claim{Token: rig.token(architect), Generation: launch}, supervise.StateReady)
	idleRigEventually(t, fmt.Sprintf("the ready of launch %d of the root architect of %s applied, and no notice or start of it queued", launch, architect.key), func() bool {
		var applied bool
		var held int
		if err := rig.pool.QueryRow(context.Background(), `select
			exists(select 1 from processed_events where source = $1 and event_id = $2),
			(select count(*) from outbox where issue = $3
				and (kind = $4 or (kind = $5 and payload->>'op' = 'start' and payload->>'role' = $6)))`,
			terminalSource, ready, architect.key, string(record.OutboxKindNotice), string(record.OutboxKindSupervise),
			string(claim.RoleArchitect)).Scan(&applied, &held); err != nil {
			t.Fatalf("read the ready of %s and the outbox rows held for its root architect: %v", architect.key, err)
		}
		return applied && held == 0
	})
}

// markRunStarted records the run issue stands on as started, as the workflow records it when an
// issue's first phase starts (record.Store.MarkRunStarted). The rig seeds each issue in
// implementing with no such start behind it, so a close would otherwise read its run as one
// Legion never started, which owes no retro (INFRA-5602's P1).
func (r *idleWakeRig) markRunStarted(issue idleRigIssue) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.MarkRunStarted(ctx, tx, issue.key, 1, issue.tree, time.Now().Add(-time.Hour).UTC(), true)
	}); err != nil {
		r.t.Fatalf("mark the run of %s started: %v", issue.key, err)
	}
}

// person is a person's move of issue to status on the Dispatch dashboard, as Dispatch's event of
// it reaches the daemon (child_adoption_live_test.go's publishIssueBy): the board shows the
// status first and stores the event, which carries the issue's next sequence.
func (r *idleWakeRig) person(issue idleRigIssue, status string) {
	r.t.Helper()
	var seq int64
	if err := r.pool.QueryRow(context.Background(), "select last_dispatch_seq from issues where key = $1", issue.key).Scan(&seq); err != nil {
		r.t.Fatalf("read the Dispatch sequence of %s: %v", issue.key, err)
	}
	seq++
	if issue.tree == issue.key {
		r.board.show(issue.key, status)
	} else {
		r.board.place(issue.key, status, issue.tree, false)
	}
	var parent any
	if issue.tree != issue.key {
		parent = issue.tree
	}
	r.publishDispatch("notifications.dispatch.issue."+issue.key+".issue.updated", map[string]any{
		"issue_key": issue.key, "project": r.cfg.Project, "seq": seq, "type": "issue.updated",
		"actor": map[string]string{"kind": "user", "id": "operator"}, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{
			"key": issue.key, "status": status, "title": "An idle pod", "parent": parent, "rank": "U",
			"labels": liveDispatchLabels(parent == nil), "last_seq": seq, "project": r.cfg.Project, "resolved_repo": liveRepo,
		},
	})
}

// startArchitect starts the root architect of issue, a tree root of the rig, as admission's
// promotion starts a tree's architect: a plain start of the role, which the outbox runs by
// creating the claim and spawning it in the issue's pod, where podReady starts its launcher. It
// waits for the architect's process to register and its claim to be live, and answers the
// architect as the rig's waits read a role.
func (r *idleWakeRig) startArchitect(issue idleRigIssue) idleRigIssue {
	r.t.Helper()
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, issue.key,
		record.SuperviseRequest{Op: "start", Tree: issue.key, Role: claim.RoleArchitect, Generation: 1}, time.Now()))
	architect := issue
	architect.role = claim.RoleArchitect
	r.awaitResumed(architect, 1)
	return architect
}

// idleRigWaitsOnAnother is the issue of the rig below: its pod is released while it is at work,
// and then the daemon records it as waiting on another issue.
const idleRigWaitsOnAnother = "waits-on-another"

// R9 of dispatch://INFRA-2746, on the acceptance rig of INFRA-945 (idle_rig_test.go says where
// each part comes from). The rig's real idle release of the issue arms its open phase's backstop
// through armBackstops, and the row's armed_at is the moment of that release, within a second of
// the release record. The issue is then recorded as waiting on another issue, its slot given back
// for an unfinished Dispatch blocker (record.Issue.ReleasedForWaitAt), and its backstop brought
// due: the daemon's own wake tick (fireDueBackstops) wakes nothing, pass after pass, and leaves the
// row unfired, since a waiting issue's backstop wakes its pod only workflow.WaitSilenceBound after
// the release armed it. With the arm time moved more than a day back, the next tick wakes the pod,
// and the woken role's task names the backstop.
//
// INFRA-2753 is the case: its released pod was woken by the backstop seven times in a night while
// it waited on LINUX-1478.
func TestSilentPhaseWorkerOfAnIssueWaitingOnAnotherIsNotWokenByItsBackstopUnderADay(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRig(t, nil, idleRigWaitsOnAnother)
	issue := rig.issue(idleRigWaitsOnAnother)
	token := rig.token(issue)
	rig.quiet()
	rig.awaitReleased(issue)
	rig.markPrompts()

	var armed time.Time
	idleRigEventually(t, "the backstop the release of "+issue.key+" armed", func() bool {
		var found bool
		armed, _, found = rig.backstopOf(issue)
		return found
	})
	if released := rig.newestReleaseAt(issue); armed.Sub(released).Abs() > time.Second {
		t.Fatalf("the backstop of %s was armed at %s, %s from its release at %s, want the moment of the release, within a second",
			issue.key, armed, armed.Sub(released), released)
	}

	rig.waitsOnAnother(issue, rig.cfg.Project+"-90")
	started := rig.pods.starts(issue.pod)
	rig.dueBackstop(issue)

	// Every wake tick of this span reads the row due and passes over it.
	idleRigSettle(t, 12*idleRigTick, func() {
		state := rig.api.claim(token)
		if state.State != string(supervise.StateSuspended) || state.SuspendedBy != string(supervise.SuspendedByReleased) {
			t.Fatalf("%s is %s (suspended by %q) with its backstop due, want it still released: its issue waits on another issue and the backstop was armed under a day ago",
				issue.key, state.State, state.SuspendedBy)
		}
		if _, fired, _ := rig.backstopOf(issue); fired {
			t.Fatalf("the backstop of %s is fired, want it open: a fired row is never read again, and the pod would not come back after the day", issue.key)
		}
		if rig.kube.pod(issue.pod) {
			t.Fatalf("a pod came back for %s while its issue waits and its backstop was armed under a day ago", issue.key)
		}
	})
	if got := rig.pods.starts(issue.pod); got != started {
		t.Fatalf("%s's pod was started %d times, want the %d it had: the backstop woke nothing", issue.key, got, started)
	}

	rig.armedADayAgo(issue)
	rig.awaitResumed(issue, 2)
	rig.awaitTask(issue, "The wake is the release's backstop running out")
	idleRigEventually(t, "the backstop's resume of "+issue.key+" recorded", func() bool {
		resumes := rig.resumesOf(issue)
		return len(resumes) == 1 && resumes[0].Kind == pods.WakeBackstop
	})
	rig.kube.requireServed(t)
}

// idleRigReplayWakeReports identifies the role report and the agent report stored while the daemon
// is down: the role message's one report, marked kept once its copy was stored, and the agent
// message's report, so the replay check can wait for their actual consumption.
func idleRigReplayWakeReports(t *testing.T, rig *idleWakeRig, after uint64, token, session string) uint64 {
	t.Helper()
	stream, err := rig.js.Stream(context.Background(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("read the listener's notification stream: %v", err)
	}
	var last uint64
	idleRigEventually(t, "the role and agent wake reports stored during the restart", func() bool {
		info, err := stream.Info(context.Background())
		if err != nil {
			return false
		}
		var keptRole, agent bool
		var maxSeq uint64
		for seq := after + 1; seq <= info.State.LastSeq; seq++ {
			message, err := stream.GetMsg(context.Background(), seq)
			if err != nil || message.Subject != "notifications.legion.wake" {
				continue
			}
			wake, ok := decodeWakeReport(message.Data)
			if !ok {
				continue
			}
			matched := false
			if wake.Kind == "role_message" && wake.Role == token && wake.Kept {
				matched, keptRole = true, true
			}
			if wake.Kind == "agent_message" && wake.Session == session {
				matched, agent = true, true
			}
			if matched && seq > maxSeq {
				maxSeq = seq
			}
		}
		if !keptRole || !agent {
			return false
		}
		last = maxSeq
		return true
	})
	return last
}

func idleRigAwaitWakeAck(t *testing.T, rig *idleWakeRig, sequence uint64) {
	t.Helper()
	if sequence == 0 {
		t.Fatal("no replay wake reports were observed")
	}
	idleRigEventually(t, "the daemon to acknowledge the replayed wake reports", func() bool {
		return wakeAcked(context.Background(), rig.js, rig.cfg.Project, sequence)
	})
}

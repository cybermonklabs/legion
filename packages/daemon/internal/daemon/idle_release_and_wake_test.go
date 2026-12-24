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
	"strconv"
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
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	idleRigDelivery           = "delivery"
	idleRigChecks             = "checks"
	idleRigRoleWake           = "role-message"
	idleRigAgentWake          = "agent-message"
	idleRigBackstop           = "backstop"
	idleRigKeepNone           = "keeps-nothing"
	idleRigSubscribed         = "subscribed-topic"
	idleRigStopped            = "stopped-topic"
	idleRigStuck              = "stuck-resume"
	idleRigRestart            = "daemon-restart"
	idleRigHeldStop           = "held-stop"
	idleRigLapsed             = "lapsed-holder"
	idleRigFreed              = "freed-claim"
	idleRigJustReleasedAgent  = "just-released-agent"
	idleRigJustReleasedRole   = "just-released-role"
	idleRigJustReleasedRouted = "just-released-routed"
	idleRigJustReleasedOutbox = "just-released-outbox"
	idleRigRetroAfterClose    = "retro-after-close"
	idleRigClosedTree         = "closed-tree"
	idleRigExpiredTree        = "expired-tree"
	idleRigExitedArchitect    = "exited-architect"
	idleRigPastLinger         = "past-linger"
	idleRigPastLingerChild    = "past-linger-child"
)

const idleRigSubscribedTopic = "notifications.team.idlerig-watched"

const idleRigStoppedTopic = "notifications.team.idlerig-stopped"

const idleRigSender = "idle-rig-sender"

func TestIdleReleaseAndWake(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRigWith(t, idleRigOptions{parallelStarts: true, outboxSweep: idleRigTick}, nil,
		idleRigDelivery, idleRigChecks, idleRigRoleWake, idleRigAgentWake, idleRigBackstop, idleRigRestart)
	rig.awaitReleased(rig.issues...)

	rig.markPrompts()

	t.Run("APhaseTaskReachesItsRole", func(t *testing.T) {
		idleRigRequireBootPhaseTasks(t, rig)
	})

	t.Run("AReleasedPodComesBackOnEachOfTheFiveWakes", func(t *testing.T) {
		idleRigWakeAll(t, rig)
	})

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

	t.Run("ATaskWithNoPhaseReachesItsRole", func(t *testing.T) {
		for _, wake := range idleRigWakes(rig) {
			if idleRigCount(rig.newPrompts(wake.issue), wake.task) == 0 {
				t.Errorf("%s's woken role was never given its wake's task %q", wake.issue.name, wake.task)
			}
		}
	})

	t.Run("AMessageSentDuringTheReleaseReachesTheWokenSessionOnceAcrossARestart", func(t *testing.T) {
		idleRigRetryPublish(t, rig, rig.issue(idleRigRoleWake), "the role message the sender tried again", "role-retry-1")
		idleRigDeliveredOnce(t, rig, rig.issue(idleRigAgentWake), "the direct message, again")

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

func TestIdleWakesForTopicsAndDormantClaims(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRigWith(t, idleRigOptions{podLoadSettle: tasksRigLoadSettle, parallelStarts: true, outboxSweep: idleRigTick}, map[string]idleRigPlan{
		idleRigSubscribed: {TakeTurn: true, Topics: []string{idleRigSubscribedTopic}},
		idleRigStopped:    {TakeTurn: true, Topics: []string{idleRigStoppedTopic}},
		idleRigHeldStop:   {TakeTurn: true, HoldsStop: true},
	}, idleRigKeepNone, idleRigSubscribed, idleRigStuck, idleRigLapsed, idleRigFreed,
		idleRigHeldStop, idleRigStopped, idleRigExitedArchitect)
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
	others := slices.DeleteFunc(slices.Clone(rig.issues), func(issue idleRigIssue) bool { return issue.key == held.key })
	rig.awaitReleased(others...)
	rig.markPrompts()
	t.Run("APhaseTaskReachesItsRole", func(t *testing.T) {
		idleRigRequireBootPhaseTasks(t, rig)
	})
	run("ARoleMessageToALapsedHolderIsKeptWakesTheRoleAndReachesItOnce", func(t *testing.T) {
		idleRigKeptWakesAndReaches(t, rig, rig.issue(idleRigLapsed), idleRigRoleLapsed,
			"kept while the released session's claim stood", "lapsed-holder-1")
	})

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
		if messages := rig.agents.messages(issue.key, string(issue.role)); len(messages) != 0 {
			t.Errorf("the woken session was given %v, want nothing: the publish kept nothing", idleRigTexts(messages))
		}
		idleRigRetryPublish(t, rig, issue, "keeps nothing", "keep-none-1")
	})

	run("AnEventOnASubscribedTopicWakesThePodAndReachesIt", func(t *testing.T) {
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
		rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: false})
		status, body := rig.listener.publish(map[string]any{
			"topic": notify.RoleTopicPrefix + string(rig.token(issue)), "message": "take up your phase",
			"source": "agent", "source_session": idleRigSender, "idempotency_key": "stuck-1",
		})
		idleRigKept(t, status, body, idleRigRoleLapsed)
		rig.awaitResumed(issue, 2)
		idleRigEventually(t, "the resume of "+issue.key+" recorded", func() bool {
			return len(rig.resumesOf(issue)) == 1
		})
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
	wait()
	letStopEnd()
	t.Run("AMessageToARootArchitectItsOwnExitSuspendedWakesItAndReachesIt", func(t *testing.T) {
		idleRigExitedArchitectWoken(t, rig)
	})
	rig.kube.requireServed(t)
}

func TestIdleWakesForMessagesAfterProductionRelease(t *testing.T) {
	t.Parallel()
	endsAsReleased := idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true}
	rig := newIdleWakeRigWith(t, idleRigOptions{parallelStarts: true}, map[string]idleRigPlan{
		idleRigJustReleasedAgent:  endsAsReleased,
		idleRigJustReleasedRole:   endsAsReleased,
		idleRigJustReleasedRouted: endsAsReleased,
		idleRigJustReleasedOutbox: endsAsReleased,
	}, idleRigJustReleasedAgent, idleRigJustReleasedRole, idleRigJustReleasedRouted, idleRigJustReleasedOutbox)
	rig.awaitReleased(rig.issues...)
	t.Run("APhaseTaskReachesItsRole", func(t *testing.T) {
		idleRigRequireBootPhaseTasks(t, rig)
	})
	rig.markPrompts()
	run, wait := subtestsAtOnce(t)
	run("AMessageToAJustReleasedRoleWakesItsPod", func(t *testing.T) {
		idleRigWakeJustReleased(t, rig)
	})

	run("TheHookPromptsOfAReleasedRoleReachItsWokenSessionOnce", func(t *testing.T) {
		idleRigOutboxWakesJustReleased(t, rig)
	})
	wait()
	rig.kube.requireServed(t)
}

func TestIdleWakesAfterTreeClose(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRigWith(t, idleRigOptions{podLoadSettle: tasksRigLoadSettle, parallelStarts: true}, nil,
		idleRigRetroAfterClose, idleRigClosedTree, idleRigExpiredTree, idleRigPastLinger, idleRigPastLingerChild)
	rig.awaitReleased(rig.issues...)
	t.Run("APhaseTaskReachesItsRole", func(t *testing.T) {
		idleRigRequireBootPhaseTasks(t, rig)
	})
	run, wait := subtestsAtOnce(t)
	run("ARetroAfterACloseIsReleasedAndComesBackOnAMessageToItsRole", func(t *testing.T) {
		idleRigRetroReleasedAndWoken(t, rig)
	})

	run("ARetroOpenPastTheLingersDeadlineIsReleasedAndWoken", func(t *testing.T) {
		idleRigRetroOpenPastTheLingersDeadline(t, rig)
	})

	run("AMessageToTheRootArchitectOfAClosedTreeResumesItAndReachesIt", func(t *testing.T) {
		idleRigClosedTreesArchitectWoken(t, rig)
	})

	run("AMessageToTheRetiredRootArchitectOfAnExpiredTreeRelaunchesIt", func(t *testing.T) {
		idleRigExpiredTreesArchitectRelaunched(t, rig)
	})
	wait()
	rig.kube.requireServed(t)
}

func TestAWakeNoClaimOfTheDaemonHoldsTakesNoFactGate(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRigWith(t, idleRigOptions{parallelStarts: true}, nil, idleRigAgentWake)
	agent := rig.issue(idleRigAgentWake)
	rig.awaitReleased(agent)
	rig.markPrompts()
	rig.built.mu.Lock()
	pool := rig.built.store.Pool()
	rig.built.mu.Unlock()
	release, err := pool.FactGate(testwait.Context(t), true)
	if err != nil {
		t.Fatalf("take the daemon's fact gate: %v", err)
	}
	defer release()
	session := "ses_no_claim_of_" + rig.project
	role := string(rig.roleToken(idleRigIssue{key: rig.cfg.Project + "-999"}, claim.RoleImplementer))
	var last uint64
	for _, report := range []map[string]any{
		{"kind": intake.ListenerWakeAgent, "session": session},
		{"kind": intake.ListenerWakeFollowed, "session": session, "topic": idleRigSubscribedTopic},
		{"kind": intake.ListenerWakeRole, "role": role},
	} {
		last = idleRigPublishWakeReport(t, rig, report)
	}
	testwait.WithinPolling(t, time.Minute, idleRigPoll, "the daemon to acknowledge, while its fact gate is held, the wakes no claim of it holds", func() bool {
		return wakeAcked(t.Context(), rig.js, rig.cfg.Project, last)
	})
	release()

	status, body := rig.listener.send(map[string]any{
		"target_session": rig.session(agent), "message": "a message for the released session",
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "claimed-wake-1",
	})
	idleRigStoredForGone(t, status, body)
	rig.awaitResumed(agent, 2)
	rig.awaitTask(agent, "The wake is a message somebody sent to your session ("+rig.session(agent)+")")
	rig.kube.requireServed(t)
}

func idleRigPublishWakeReport(t *testing.T, rig *idleWakeRig, report map[string]any) uint64 {
	t.Helper()
	report["at"] = time.Now().UnixMilli()
	payload, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	id := "wake-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	envelope, err := json.Marshal(map[string]any{
		"event_id": id, "source": "envoy", "source_event_id": id, "topic": "notifications.legion.wake", "dedupe_key": id,
		"issued_at": time.Now().UnixMilli(), "payload_summary": "a listener wake report", "payload": string(payload), "trace_id": id,
	})
	if err != nil {
		t.Fatal(err)
	}
	ack, err := rig.js.Publish(t.Context(), "notifications.legion.wake", envelope)
	if err != nil {
		t.Fatalf("publish the wake report %s: %v", payload, err)
	}
	return ack.Sequence
}

func idleRigRequireBootPhaseTasks(t *testing.T, rig *idleWakeRig) {
	t.Helper()
	for _, issue := range rig.issues {
		if idleRigIsParent(issue.name) {
			var at string
			if err := rig.pool.QueryRow(t.Context(), "select phase from issues where key = $1", issue.key).Scan(&at); err != nil {
				t.Fatalf("read the phase of %s: %v", issue.name, err)
			}
			if at != string(phase.AwaitingChildren) {
				t.Errorf("%s, the parent of an open child, stands in %s, want %s", issue.name, at, phase.AwaitingChildren)
			}
			continue
		}
		if prompts := rig.agents.prompts(issue.key, string(issue.role)); len(prompts) == 0 {
			t.Errorf("%s's role was given no task at the rig's start", issue.name)
		}
	}
}

func idleRigReplayResumeCount(t *testing.T, rig *idleWakeRig, issue idleRigIssue) int {
	t.Helper()
	var count int
	if err := rig.pool.QueryRow(context.Background(), `select count(*) from pod_resumes where project = $1 and issue = $2`, rig.project, issue.key).Scan(&count); err != nil {
		t.Fatalf("count resume records for %s: %v", issue.key, err)
	}
	return count
}

var idleRigWakePreamble = workflow.WakeTask("", "", workflow.StoppedByRelease)[:len("Your issue's pod had been released while it was idle, and this wake brought it back.")]

const idleRigDeliveredTask = "the daemon had this task for you while your pod was gone"

type idleRigWake struct {
	issue idleRigIssue
	task  string
}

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

func idleRigWakeAll(t *testing.T, rig *idleWakeRig) {
	t.Helper()
	delivery := rig.issue(idleRigDelivery)
	rig.deliver(delivery, idleRigDeliveredTask)

	checks := rig.issue(idleRigChecks)
	rig.publishSettlement(checks)

	role := rig.issue(idleRigRoleWake)
	status, body := rig.listener.publish(map[string]any{
		"topic": notify.RoleTopicPrefix + string(rig.token(role)), "message": "the role message, again",
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "role-wake-1",
	})
	idleRigKept(t, status, body, idleRigRoleLapsed)

	agent := rig.issue(idleRigAgentWake)
	status, body = rig.listener.send(map[string]any{
		"target_session": rig.session(agent), "message": "the direct message, again",
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "agent-wake-1",
	})
	idleRigStoredForGone(t, status, body)

	backstop := rig.issue(idleRigBackstop)
	rig.dueBackstop(backstop)
	for _, issue := range []idleRigIssue{delivery, checks, role, agent, backstop} {
		rig.awaitResumed(issue, 2)
	}
	for _, wake := range idleRigWakes(rig) {
		rig.awaitTask(wake.issue, wake.task)
	}
	for _, issue := range []idleRigIssue{delivery, checks, role, agent, backstop} {
		if started := rig.pods.starts(issue.pod); started < 2 {
			t.Errorf("%s's pod was started %d times, want a second pod for the wake", issue.key, started)
		}
	}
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

const idleRigRoleLapsed = roleholder.HolderLapsed

const idleRigRoleUnclaimed = roleholder.Unclaimed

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

func idleRigKeptNothing(t *testing.T, status int, body, reason string) {
	t.Helper()
	if answer := idleRigRoleAnswerOf(t, body); status != http.StatusNotFound || answer.Kept || answer.Reason != reason {
		t.Fatalf("the role publish answered %d %s, want 404 %s with nothing kept: no live session holds the role",
			status, body, reason)
	}
}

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

const (
	idleRigSendStopped   = "stopped"
	idleRigRecipientGone = "gone"
)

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

func idleRigIsStoredForGone(status int, body string) bool {
	var answer idleRigSendAnswer
	return status == http.StatusOK && json.Unmarshal([]byte(body), &answer) == nil &&
		answer.State == idleRigSendStopped && answer.RecipientState == idleRigRecipientGone && answer.LastSeen > 0
}

func idleRigStoredForGone(t *testing.T, status int, body string) {
	t.Helper()
	if !idleRigIsStoredForGone(status, body) {
		t.Fatalf("the send answered %d %s, want 200 stored with state %s, recipient_state %s and the record's last_seen: the session is gone with its pod, and the listener still knows it",
			status, body, idleRigSendStopped, idleRigRecipientGone)
	}
}

const idleRigHeldStopMessage = "sent while the release was still stopping the session"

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

func idleRigRetryHeldWake(t *testing.T, rig *idleWakeRig, issue idleRigIssue, letStopEnd func()) time.Time {
	t.Helper()
	session := rig.session(issue)
	wakeWatch := idleRigWatchAcks(t, rig, intake.WakeConsumerName(rig.cfg.Project))
	listenerWatch := idleRigWatchAcks(t, rig, "listener-idlerig")
	stream, err := rig.js.Stream(wakeWatch.ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	sent := idleRigSendDuringTheStop(t, rig, issue)
	key := "legion.wake.agent." + session + "." + sent.DedupeKey
	var seq uint64
	var reportAt time.Time
	var accelerated string
	waitForRetry := func(delivery uint64) (*nats.Msg, *nats.MsgMetadata) {
		t.Helper()
		ack, meta := wakeWatch.answer(t, fmt.Sprintf("the daemon's delayed NAK for delivery %d of %s's held wake", delivery, session),
			func(ack *nats.Msg, meta *nats.MsgMetadata) bool {
				if bytes.Equal(ack.Data, []byte("+WPI")) || (ack.Subject == accelerated && bytes.Equal(ack.Data, []byte("-NAK"))) {
					return false
				}
				if seq != 0 {
					return meta.Sequence.Stream == seq
				}
				stored, err := stream.GetMsg(wakeWatch.ctx, meta.Sequence.Stream)
				if err != nil {
					t.Fatal(err)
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
				return true
			})
		if meta.NumDelivered != delivery {
			t.Fatalf("daemon answered delivery %d of %s's held wake, want delivery %d", meta.NumDelivered, session, delivery)
		}
		idleRigRequireNAK(t, ack, 30*time.Second)
		return ack, meta
	}
	ack, meta := waitForRetry(1)
	accelerated = ack.Subject
	wakeWatch.redeliver(t, ack, meta)
	retry, retryMeta := waitForRetry(2)
	idleRigAdvanceListenerWait(t, listenerWatch, rig, session, sent.EventID, idleRigAgentWait)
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
		if err := rig.pool.QueryRow(wakeWatch.ctx, `select exists (
			select 1 from pod_releases where project = $1 and issue = $2 and roles <> ''
		)`, rig.project, issue.key).Scan(&recorded); err != nil {
			t.Fatalf("read the release of %s: %v", issue.key, err)
		}
		return recorded
	}
	if releaseRecorded() {
		t.Fatalf("%s's pod release was recorded before the test let the role exit", issue.key)
	}
	notBefore := reportAt.Truncate(time.Second).Add(time.Second)
	if now := time.Now().Truncate(time.Second).Add(time.Second); now.After(notBefore) {
		notBefore = now
	}
	letStopEnd()
	idleRigEventually(t, "the daemon to record the held pod's completed release", releaseRecorded)
	idleRigEventually(t, "the take time to be distinguishable from the report's time", func() bool {
		return !time.Now().Before(notBefore)
	})
	wakeWatch.redeliver(t, retry, retryMeta)
	return notBefore
}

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

func idleRigDeliveredOnce(t *testing.T, rig *idleWakeRig, issue idleRigIssue, message string) {
	t.Helper()
	recorded := func(text string) int {
		return idleRigCount(rig.agents.messages(issue.key, string(issue.role)), text)
	}
	idleRigEventually(t, "the message reaching the woken session of "+issue.key, func() bool {
		return recorded(message) >= 1
	})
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
	idleRigSendAnswerOf(t, body)
	idleRigEventually(t, "the message sent to "+issue.key+" after the one its wake was for", func() bool {
		return recorded(after) >= 1
	})
	if got := recorded(message); got != 1 {
		t.Fatalf("the woken session of %s recorded the message %d times for the one attempt the listener accepted, want once: %v",
			issue.key, got, idleRigTexts(rig.agents.messages(issue.key, string(issue.role))))
	}
}

func idleRigUntil(t *testing.T, what string, attempt func() bool) {
	t.Helper()
	idleRigWaiting(t, what, time.Second, attempt)
}

func (r *idleWakeRig) awaitTask(issue idleRigIssue, want string) {
	r.t.Helper()
	idleRigEventually(r.t, "the woken role of "+issue.key+" given its wake's task", func() bool {
		return idleRigCount(r.newPrompts(issue), want) >= 1
	})
}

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

func idleRigTexts(messages []idleRigMessage) []string {
	texts := make([]string, 0, len(messages))
	for _, message := range messages {
		texts = append(texts, message.Text)
	}
	return texts
}

func (r *idleWakeRig) deliver(issue idleRigIssue, task string) {
	r.t.Helper()
	token := r.token(issue)
	status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		r.t.Fatalf("deliver to %s = %d %s", token, status, body)
	}
}

func (r *idleWakeRig) session(issue idleRigIssue) string {
	r.t.Helper()
	seen := r.agents.role(issue.key, string(issue.role))
	if seen.Session == "" {
		r.t.Fatalf("%s's role process has registered no session", issue.key)
	}
	return seen.Session
}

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

func (r *idleWakeRig) dueBackstop(issue idleRigIssue) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(),
		`update pod_wake_backstops set due_at = now() - interval '1 minute' where project = $1 and issue = $2 and not fired`,
		r.project, issue.key); err != nil {
		r.t.Fatalf("bring the backstop of %s due: %v", issue.key, err)
	}
}

func (r *idleWakeRig) armedADayAgo(issue idleRigIssue) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(),
		fmt.Sprintf(`update pod_wake_backstops set armed_at = now() - interval '%d seconds' where project = $1 and issue = $2 and not fired`,
			int((workflow.WaitSilenceBound+time.Hour).Seconds())),
		r.project, issue.key); err != nil {
		r.t.Fatalf("move the arm time of the backstop of %s a day back: %v", issue.key, err)
	}
}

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

func (r *idleWakeRig) newestReleaseAt(issue idleRigIssue) time.Time {
	r.t.Helper()
	var at time.Time
	if err := r.pool.QueryRow(context.Background(), `select at from pod_releases
		where project = $1 and issue = $2 order by id desc limit 1`, r.project, issue.key).Scan(&at); err != nil {
		r.t.Fatalf("read the newest release of %s: %v", issue.key, err)
	}
	return at.UTC()
}

func (r *idleWakeRig) waitsOnAnother(issue idleRigIssue, blocker string) {
	r.t.Helper()
	r.board.place(blocker, "in_progress", "", false)
	recordWaitingOn(context.Background(), r.t, r.pool, r.cfg.Project, issue.key, blocker, time.Now().UTC())
}

func (r *idleWakeRig) ageResume(issue idleRigIssue, by time.Duration) {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(),
		fmt.Sprintf(`update pod_resumes set at = at - interval '%[1]d seconds', clock_at = clock_at - interval '%[1]d seconds'
			where project = $1 and issue = $2`, int(by.Seconds())),
		r.project, issue.key); err != nil {
		r.t.Fatalf("age the resumes of %s: %v", issue.key, err)
	}
}

const idleRigRetroTask = "Phase: retro."

func idleRigRetroReleasedAndWoken(t *testing.T, rig *idleWakeRig) {
	t.Helper()
	issue := rig.issue(idleRigRetroAfterClose)
	rig.markRunStarted(issue)
	rig.person(issue, "done")
	rig.awaitResumed(issue, 2)
	rig.awaitTask(issue, idleRigRetroTask)
	idleRigRetroAgentReleasedAndWoken(t, rig, issue, "retro-after-close-1")
}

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
	rig.awaitReleased(issue)

	finding := "a requirement the retro after the linger found unmet"
	status, body := rig.listener.publish(map[string]any{
		"topic": notify.RoleTopicPrefix + string(token), "message": finding,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "expired-tree-finding-1",
	})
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

func (r *idleWakeRig) markRunStarted(issue idleRigIssue) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.MarkRunStarted(ctx, tx, issue.key, 1, issue.tree, time.Now().Add(-time.Hour).UTC(), true)
	}); err != nil {
		r.t.Fatalf("mark the run of %s started: %v", issue.key, err)
	}
}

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

func (r *idleWakeRig) startArchitect(issue idleRigIssue) idleRigIssue {
	r.t.Helper()
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, issue.key,
		record.SuperviseRequest{Op: "start", Tree: issue.key, Role: claim.RoleArchitect, Generation: 1}, time.Now()))
	architect := issue
	architect.role = claim.RoleArchitect
	r.awaitResumed(architect, 1)
	return architect
}

const idleRigWaitsOnAnother = "waits-on-another"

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

func recordWaitingOn(ctx context.Context, t *testing.T, pool *store.Pool, project, issue, blocker string, at time.Time) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var seq int64
		if err := tx.QueryRow(ctx, `select coalesce(max(dispatch_seq), 0) from dispatch_issues where key = $1`,
			issue).Scan(&seq); err != nil {
			return err
		}
		for _, reading := range []record.DispatchReading{
			{Key: issue, Project: project, Seq: seq + 1, Status: record.Carry("in_progress"), Parent: record.Carry(""),
				Blockers: record.Carry([]string{blocker})},
			{Key: blocker, Project: project, Seq: 1, Status: record.Carry("in_progress"), Parent: record.Carry(""),
				Blockers: record.Carry[[]string](nil)},
		} {
			if err := records.PutDispatchIssue(ctx, tx, reading); err != nil {
				return err
			}
		}
		return records.ReleaseSlotForWait(ctx, tx, issue, at)
	}); err != nil {
		t.Fatalf("record %s as waiting on %s: %v", issue, blocker, err)
	}
}

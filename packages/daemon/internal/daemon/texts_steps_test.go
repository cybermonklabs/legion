package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// goldenStep is one step this change took out of a daemon text, for one set of its readers: the
// kind, the sentence an earlier release sent, as the Go literal of its builder, with a format
// verb (%s, %[1]s or %d, and … stand for any text), and the readers.
type goldenStep struct {
	kind     texts.Kind
	sentence string
	readers  string
}

// goldenTurnEnded is the plugin's `turn ended` notice (TURN_ENDED_NOTICE in
// packages/pi-shared/src/stall-watchdog.ts), which the spec's Design names among the plugin
// notices R2 builds from a record: no kind of the daemon's list, but a text that this change took
// a step out of all the same.
const goldenTurnEnded texts.Kind = "turn ended"

// goldenWorkspaceAfterRelease is an earlier release's account of a workspace after an idle release,
// the one line of its data file workflow/workspace-after-release.txt without the line's newline,
// which its wake task said (workflow/wake.go:WakeTask) and its plugin's workspace recreated notice
// said too (packages/pi-shared/src/workspace-recreated.ts).
const goldenWorkspaceAfterRelease = "The idle release does not take a pod whose workspace holds a commit on a working copy or a bookmark that no remote branch or tag holds, or a working-copy change: such work stays in the pod. When the pod's disk goes with it, the next pod's workspace is made again from what was pushed to this issue's branch (the repository's default branch if nothing was). A commit that no working copy and no bookmark reaches, such as one left on a side head with jj new, is not kept."

// goldenUnpushedCommits is the command that lists every commit on a working copy or a bookmark
// that origin does not hold, of which idle-release-declined and pod-kept name the first by id and
// count the others (more_commit_ids). The command is the same in every text of the two kinds, so
// it is a step that their readers' prompts give (go/architect-common.md, go/worker-common.md), as
// the architect decided (dispatch://INFRA-3686/comment/40f9e77a-5761-4d12-ae06-c1a7a8886b65). It is
// built from workspace.WorkRevset, the work that the read counts, so a change of the revset fails
// TestEveryStepTakenOutOfATextIsInItsReadersPrompt until the prompts follow it.
const goldenUnpushedCommits = "jj log -r '" + workspace.WorkRevset + "' --no-graph"

// goldenOtherProjectChild is what an earlier release's children-first, awaiting-children,
// retro-held and pr-blocked notices said of a child of another project
// (workflow/engine.go:otherProjectChild), a step the architect's prompt gives
// (go/architect-common.md).
const goldenOtherProjectChild = "A child of another project is not yours to release or end: it runs as the top of a tree of its own, in its own project, " +
	"once it has the legion label, and its own architect or a person moves it."

// goldenSteps is the table of every step taken out of a daemon text, for each of its readers, and
// TestEveryStepTakenOutOfATextIsInItsReadersPrompt finds each in the prompt of each of its readers.
var goldenSteps = []goldenStep{
	{texts.PhaseAssignment, " Handoff: %s version %d (dispatch handoff-read --issue %s --phase %s --version %d).", "planner, implementer, tester, reviewer, merger"},
	{texts.PhaseAssignment, "Continue %s. Issue: %s. Phase: %s.", "planner, implementer, tester, reviewer, merger"},
	{texts.PhaseAssignment, " Head %s is the merge of %s forward that landed after the review, and the reviewer is asked to read it: merge head %s only once the reviewer's approval of it is on the pull request.", "merger"},
	{texts.PhaseAssignment, " Head %s is a merge of %s forward, and it needs no new review: merge head %s once the checks that the repository requires pass.", "merger"},
	{texts.PhaseAssignment, "the reviewer completed its round on pull request #%d with no review that decides it: only an APPROVE of head %s or a REQUEST_CHANGES ends the round", "reviewer"},
	{texts.PhaseAssignment, "; a review that would otherwise have decided this round was set aside - ", "reviewer"},
	{texts.PhaseAssignment, ", from an account with write access to the repository or from the reviewer's own session as the review App (…), and a COMMENT decides nothing", "reviewer"},
	{texts.PhaseAssignment, "the reviewer approved %s on pull request #%d, which does not approve head %s: a push since may have changed code, so only an APPROVE of %s or a REQUEST_CHANGES ends the round", "reviewer"},
	{texts.PhaseAssignment, "the reviewer approved head %s on pull request #%d, and GitHub reports that head %s rather than one it would merge.", "reviewer"},
	{texts.PhaseAssignment, "; a skipped check ran nothing on this head", "reviewer"},
	{texts.PhaseResume, " Resume the existing phase work.", "planner, implementer, tester, reviewer, merger"},
	{texts.PhaseResume, "Continue %s. Issue: %s. %s: %s.", "planner, implementer, tester, reviewer, merger"},
	{texts.CheckLook, "unknown, read it from the pull request on GitHub", "tester"},
	{texts.CheckLook, "unknown, read it from the pull request on GitHub", "implementer"},
	{texts.CheckLook, " This is the last look: no look follows.", "tester"},
	{texts.CheckLook, " This is the last look: no look follows.", "implementer"},
	{texts.CheckLook, "Do what the deployment instructions say to reach production and read whether production carries the merge. ", "tester"},
	{texts.CheckLook, "Do what the deployment instructions say to reach production and read whether production carries the merge. ", "implementer"},
	{texts.CheckLook, "Where it does, drive the changed path and observe each requirement of the issue that only the deploy can show, read from the spec version that bound the review, each as the requirement names it: observing something else is never that requirement observed. ", "tester"},
	{texts.CheckLook, "Where it does, drive the changed path and observe each requirement of the issue that only the deploy can show, read from the spec version that bound the review, each as the requirement names it: observing something else is never that requirement observed. ", "implementer"},
	{texts.CheckLook, "pass only once you drove the changed path in production and observed every one of those requirements, and recorded the issue's after_merge check with dispatch result at the merge commit, its observed naming each requirement and what you saw of it and what woke this look, and put the line that command prints in the pull request body; ", "tester"},
	{texts.CheckLook, "pass only once you drove the changed path in production and observed every one of those requirements, and recorded the issue's after_merge check with dispatch result at the merge commit, its observed naming each requirement and what you saw of it and what woke this look, and put the line that command prints in the pull request body; ", "implementer"},
	{texts.CheckLook, " Report pending when production does not carry the merge yet, or carries it with one of those requirements still unobserved and a look still to follow, the summary naming what is missing and what you will look for next, with no result recorded and the pull request body saying the check is still open on the merge commit.", "tester"},
	{texts.CheckLook, " Report pending when production does not carry the merge yet, or carries it with one of those requirements still unobserved and a look still to follow, the summary naming what is missing and what you will look for next, with no result recorded and the pull request body saying the check is still open on the merge commit.", "implementer"},
	{texts.CheckLook, "fail for a defect, never an issue you file (skill://legion-worker/references/findings.md), …; record the after_merge check as a fail with dispatch result at the merge commit, and name the message or the ask in its observed, in the line you put in the pull request body and in the summary.", "tester"},
	{texts.CheckLook, "record the after_merge check as a fail with dispatch result at the merge commit, and name the message or the ask in its observed, in the line you put in the pull request body and in the summary.", "tester"},
	{texts.CheckLook, "fail for a defect, never an issue you file (skill://legion-worker/references/findings.md), …; record the after_merge check as a fail with dispatch result at the merge commit, and name the message or the ask in its observed, in the line you put in the pull request body and in the summary.", "implementer"},
	{texts.CheckLook, "record the after_merge check as a fail with dispatch result at the merge commit, and name the message or the ask in its observed, in the line you put in the pull request body and in the summary.", "implementer"},
	{texts.CheckLook, "and a requirement observed as not met, or still unobserved when no look follows this one, whether or not production carries the merge, is a defect", "tester"},
	{texts.CheckLook, "and a requirement observed as not met, or still unobserved when no look follows this one, whether or not production carries the merge, is a defect", "implementer"},
	{texts.CheckLook, " Report pending only for an issue with none of those requirements, the summary naming what you could not drive, with no result recorded.", "tester"},
	{texts.CheckLook, " Report pending only for an issue with none of those requirements, the summary naming what you could not drive, with no result recorded.", "implementer"},
	{texts.CheckLook, " This last look's pending carries no wake_at and closes the check as not run: before reporting it, write on the pull request why the check did not run within the bound.", "tester"},
	{texts.CheckLook, " This last look's pending carries no wake_at and closes the check as not run: before reporting it, write on the pull request why the check did not run within the bound.", "implementer"},
	{texts.CheckLook, "At that report the daemon stops this process and keeps this session, and your next look resumes it with a task naming the summary you gave as what woke it.", "tester"},
	{texts.CheckLook, "Besides it, only the look at the check's bound and the retry of a look nobody reported start one. A time less than a minute ahead is moved out to a minute, and a time at or after the check's own bound starts no look of its own, since the look at the bound already stands. ", "tester"},
	{texts.CheckLook, "Besides it, only the look at the check's bound and the retry of a look nobody reported start one. A time less than a minute ahead is moved out to a minute, and a time at or after the check's own bound starts no look of its own, since the look at the bound already stands. ", "implementer"},
	{texts.CheckLook, "At that report the daemon stops this process and keeps this session, and your next look resumes it with a task naming the summary you gave as what woke it.", "implementer"},
	{texts.CheckLook, " Wait for nothing in this session: end the turn with the report.", "tester"},
	{texts.CheckLook, " Wait for nothing in this session: end the turn with the report.", "implementer"},
	// This sentence is an earlier release's, the tail of the look-id line (intake/facts.go:LookIDLine,
	// "This look has the look id `<id>`. Your report gives check_opened_at and look_id from
	// this task."); the report's step in the look task itself is the row below.
	{texts.CheckLook, "Your report gives check_opened_at and look_id from this task.", "tester, implementer"},
	{texts.RootResume, "Your ask %s on %s was retracted when its decision block left the spec, so no person will answer it. Read the spec as it stands; if you still need the decision, ask again.", "architect (root)"},
	{texts.RootResume, "Your ask %s on %s was closed by %s, so no person will answer it. Read its thread; if you still need the decision, ask again.", "architect (root)"},
	{texts.RootResume, " Waiting on you: %s; read each thread and reply.", "architect (root)"},
	{texts.RootResume, " Still with the person: %s. Hand each one back once you have done what the answer asks — a reply in its thread that leaves the turn with the person", "architect (root)"},
	{texts.RootResume, " — or close it if you no longer need it. Handing one back starts your next wait; then end your turn.", "architect (root)"},
	{texts.RootResume, " Still with the person: %s. Continue.", "architect (root)"},
	{texts.RootResume, " When the %s is ready, hand the request back to the person: request approval again and register that version with register_gate", "architect (root)"},
	{texts.RootResume, ". Handing it back starts your next wait; then end your turn.", "architect (root)"},
	{texts.RootResume, " The design gate is closed at version %d, as no registration of that version has opened it: when the %s is ready, register it at its current version, which opens the gate with no approval.", "architect (root)"},
	{texts.RootResume, " Read the review, and revise the %s as they ask.", "architect (root)"},
	{texts.RootResume, " A person approved the %s after that review, so it asks for no revision now; read it.", "architect (root)"},
	{texts.RootResume, " A person then requested changes to your %s at %s. Read the review, and revise the %s as they ask.", "architect (root)"},
	{texts.RootResume, "A newer version of your %s on %s, %s, handed the approval request back to you. Read it and the request's thread.", "architect (root)"},
	{texts.RootResume, " Continue.", "architect (root)"},
	{texts.RootResume, "; read it.", "architect (root)"},
	{texts.RootResume, "; read that thread.", "architect (root)"},
	{texts.RootResume, "; read its thread.", "architect (root)"},
	{texts.RootResume, "; read the issue's asks and its spec.", "architect (root)"},
	{texts.KeptDecisions, "While nobody in %s's tree could hear it, a person decided on the tree: %s. Read each before you continue.", "architect (root)"},
	{texts.KeptDecisions, "The %s is approved at version %d and is now at version %d: request approval of version %d, as skill://legion-architect/references/design-gate.md (\"The armed gate\") says.", "architect (root)"},
	{texts.ArchitectStart, "Take it up in this turn, as your role says: claim it in Dispatch", "architect (root)"},
	{texts.ArchitectStart, " Nothing else starts this tree, and no message is coming.", "architect (root)"},
	{texts.ArchitectStart, "Decompose nothing and release no child.", "architect (root)"},
	{texts.ArchitectStart, " Decompose nothing anew.", "architect (root)"},
	{texts.ArchitectStart, "Re-admission cleared the old generation and its design gate with it. ", "architect (root)"},
	{texts.ArchitectStart, " Its pull request has merged, so the daemon starts no worker for that phase, and the root stands there until the rest of its tree has left the workflow, when the daemon closes it.", "architect (root)"},
	// An earlier release's wake after a release (workflow/wake.go:WakeTask, "..." +
	// WorkspaceAfterRelease + " Your session is as you left it. "), whose middle is that release's data
	// file (goldenWorkspaceAfterRelease).
	{texts.PodWake, "Your issue's pod had been released while it was idle, and this wake brought it back. %s Your session is as you left it. ", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, "Your issue's pod had been released while it was idle, and this wake brought it back. %s Your session is as you left it. ", "architect"},
	{texts.PodWake, goldenWorkspaceAfterRelease, "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, goldenWorkspaceAfterRelease, "architect"},
	{texts.PodWake, "the backstop armed for %s's architect came due, and its acceptance waits", "architect"},
	{texts.PodWake, ". Read the checks before you decide anything.", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, ". Read the checks before you decide anything.", "architect"},
	{texts.PodWake, "; skipped %s: a skipped check ran nothing on this head", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, "; skipped %s: a skipped check ran nothing on this head", "architect"},
	{texts.PodWake, "A message sent with keep: false is not kept, and its sender sends it again.", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, "A message sent with keep: false is not kept, and its sender sends it again.", "architect"},
	{texts.PodWake, ") while your pod was gone. A message that Envoy or Dispatch stored for your session reaches you in this session. ", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, ") while your pod was gone. A message that Envoy or Dispatch stored for your session reaches you in this session. ", "architect"},
	{texts.PodWake, "A direct Envoy message that Envoy refused reaches you when its sender sends it again.", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, "A direct Envoy message that Envoy refused reaches you when its sender sends it again.", "architect"},
	{texts.PodWake, ". Nothing else asked for you, so take up your phase where you left it.", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, "Your project was paused, and its pause stopped your session. This wake started it again. Your pod, your workspace and any work you had not pushed are as you left them. ", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, "Your project was paused, and its pause stopped your session. This wake started it again. Your pod, your workspace and any work you had not pushed are as you left them. ", "architect"},
	// An earlier release's message of a declined idle release (daemon/outbox.go:declineMessage),
	// told to the role the release's check read the workspace through: any role of the issue pod.
	{texts.IdleReleaseDeclined, "The idle release does not take a pod whose workspace holds such work, so the pod stays and the release waits for your push. The daemon does not push for you.", "planner, implementer, tester, reviewer, merger"},
	{texts.IdleReleaseDeclined, "The idle release does not take a pod whose workspace holds such work, so the pod stays and the release waits for your push. The daemon does not push for you.", "architect"},
	{texts.IdleReleaseDeclined, "Push the work that you keep to legion/%s, and abandon the work that you do not keep. ", "planner, implementer, tester, reviewer, merger"},
	{texts.IdleReleaseDeclined, "Push the work that you keep to legion/%s, and abandon the work that you do not keep. ", "architect"},
	{texts.IdleReleaseDeclined, "You are told this once: the daemon reads the workspace again after a turn of a role of this issue, and tells you again only if it finds other work.", "planner, implementer, tester, reviewer, merger"},
	{texts.IdleReleaseDeclined, "You are told this once: the daemon reads the workspace again after a turn of a role of this issue, and tells you again only if it finds other work.", "architect"},
	// The command that lists every unpushed commit, which the message leaves to its readers' prompts.
	{texts.IdleReleaseDeclined, goldenUnpushedCommits, "planner, implementer, tester, reviewer, merger"},
	{texts.IdleReleaseDeclined, goldenUnpushedCommits, "architect"},
	{texts.PodWake, ") while your session was stopped. A message that Envoy or Dispatch stored for your session reaches you in this session. ", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, ") while your session was stopped. A message that Envoy or Dispatch stored for your session reaches you in this session. ", "architect"},
	{texts.PodWake, "The wake is a message published on a topic your session follows (", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, "The wake is a message published on a topic your session follows (", "architect"},
	{texts.PodWake, "Envoy kept your subscriptions: that message, and every other one published on the topics you follow while you were away, reaches this session from its own consumer, possibly before this task.", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, "Envoy kept your subscriptions: that message, and every other one published on the topics you follow while you were away, reaches this session from its own consumer, possibly before this task.", "architect"},
	{texts.RelaunchNote, "Before you do any of that work again, check what it already did.", "planner, implementer, tester, reviewer, merger"},
	{texts.RelaunchNote, "Before you do any of that work again, check what it already did.", "architect"},
	{texts.RelaunchNote, "Before you do any of that work again, check what it already did.", "controller"},
	{texts.RelaunchNote, "Then continue the task.", "planner, implementer, tester, reviewer, merger"},
	{texts.RelaunchNote, "Then continue the task.", "architect"},
	{texts.RelaunchNote, "Your tool calls in flight were never answered.", "planner, implementer, tester, reviewer, merger"},
	{texts.RelaunchNote, "Your tool calls in flight were never answered.", "architect"},
	{texts.RelaunchNote, "Your tool calls in flight were never answered.", "controller"},
	{texts.RelaunchNote, "No result of that work will come to you.", "planner, implementer, tester, reviewer, merger"},
	{texts.RelaunchNote, "No result of that work will come to you.", "architect"},
	{texts.RelaunchNote, "No result of that work will come to you.", "controller"},
	{texts.RelaunchNote, "Your transcript does not say so.", "planner, implementer, tester, reviewer, merger"},
	{texts.RelaunchNote, "Your transcript does not say so.", "architect"},
	{texts.RelaunchNote, "Your transcript does not say so.", "controller"},
	{texts.RelaunchNote, "The subagents and background jobs of that turn are gone.", "planner, implementer, tester, reviewer, merger"},
	{texts.RelaunchNote, "The subagents and background jobs of that turn are gone.", "architect"},
	{texts.RelaunchNote, "The subagents and background jobs of that turn are gone.", "controller"},
	{texts.RelaunchNote, "The daemon has no report of the background work of that turn.", "planner, implementer, tester, reviewer, merger"},
	{texts.RelaunchNote, "The daemon has no report of the background work of that turn.", "architect"},
	{texts.RelaunchNote, "The daemon has no report of the background work of that turn.", "controller"},
	{texts.RelaunchNote, "So the subagents and background jobs of that turn are gone.", "planner, implementer, tester, reviewer, merger"},
	{texts.RelaunchNote, "So the subagents and background jobs of that turn are gone.", "architect"},
	{texts.RelaunchNote, "So the subagents and background jobs of that turn are gone.", "controller"},
	{texts.RelaunchNote, "Every other subagent and background job that you started in that process is gone too.", "planner, implementer, tester, reviewer, merger"},
	{texts.RelaunchNote, "Every other subagent and background job that you started in that process is gone too.", "architect"},
	{texts.RelaunchNote, "Every other subagent and background job that you started in that process is gone too.", "controller"},
	{texts.RelaunchNote, "The daemon has no report of the background work of your last turn.", "planner, implementer, tester, reviewer, merger"},
	{texts.RelaunchNote, "The daemon has no report of the background work of your last turn.", "architect"},
	{texts.RelaunchNote, "The daemon has no report of the background work of your last turn.", "controller"},
	{texts.RelaunchNote, "So every subagent and background job that you started in that process is gone.", "planner, implementer, tester, reviewer, merger"},
	{texts.RelaunchNote, "So every subagent and background job that you started in that process is gone.", "architect"},
	{texts.RelaunchNote, "So every subagent and background job that you started in that process is gone.", "controller"},
	{texts.RelaunchNote, "Before you start any of that work again, check what it already did.", "planner, implementer, tester, reviewer, merger"},
	{texts.RelaunchNote, "Before you start any of that work again, check what it already did.", "architect"},
	{texts.RelaunchNote, "Before you start any of that work again, check what it already did.", "controller"},
	{texts.AbandonedSessionNote, "Before you repeat any of that work, %s, and tell the architect your Legion addressing line names what you found, unless that is you or it names none.", "planner, implementer, tester, reviewer, merger"},
	{texts.AbandonedSessionNote, "read the issue, then your branch %s and the handoff records its phases wrote on the issue, which `dispatch handoff-read --issue %s --phase <word>` reads (%s)", "planner, implementer, tester, reviewer, merger"},
	{texts.AbandonedSessionNote, ", and tell the architect your Legion addressing line names what you found, unless that is you or it names none.", "planner, implementer, tester, reviewer, merger"},
	{texts.AbandonedSessionNote, ", and tell the architect your Legion addressing line names what you found, unless that is you or it names none.", "architect"},
	{texts.AbandonedSessionNote, "Before you repeat any of that work, %s, and tell the architect", "controller"},
	{texts.AbandonedSessionNote, "This session is a new one: the turns, tool calls, subagents and background jobs of that session are gone, and only what it pushed and committed survives.", "planner, implementer, tester, reviewer, merger"},
	{texts.AbandonedSessionNote, "This session is a new one: the turns, tool calls, subagents and background jobs of that session are gone, and only what it pushed and committed survives.", "architect"},
	{texts.AbandonedSessionNote, "This session is a new one: the turns, tool calls, subagents and background jobs of that session are gone, and only what it pushed and committed survives.", "controller"},
	{texts.AbandonedSessionNote, " Then continue the task.", "planner, implementer, tester, reviewer, merger"},
	{texts.AbandonedSessionNote, " Then continue the task.", "architect"},
	{texts.AbandonedSessionNote, " Then continue the task.", "controller"},
	{texts.AbandonedSessionNote, "The session this controller ran before this one, %q, was replaced by this one: %q.", "controller"},
	{texts.AbandonedSessionNote, "and Envoy messages sent to that session may be lost", "controller"},
	{texts.AbandonedSessionNote, ", so read the daemon's state and the Dispatch records your start procedure reads before you act on any of that session's work.", "controller"},
	// The abandoned session's sentence of a session that was another agent's, of an earlier step
	// (supervise/delivery.go:abandonedTask, AbandonedSession.OfAnotherAgent), which the note tells
	// as of_another_agent.
	{texts.AbandonedSessionNote, "The session this claim ran before this one, %q, was another agent's, of an earlier step, and was left behind: %q.", "planner, implementer, tester, reviewer, merger"},
	{texts.AbandonedSessionNote, "The session this claim ran before this one, %q, was another agent's, of an earlier step, and was left behind: %q.", "architect"},
	{texts.AbandonedSessionNote, "You are a new agent on this step.", "planner, implementer, tester, reviewer, merger"},
	{texts.AbandonedSessionNote, "You are a new agent on this step.", "architect"},
	{texts.AbandonedSessionNote, "You start in a session of your own, and nothing of that session is yours: what the earlier steps did is in what they pushed and committed and in what they reported.", "planner, implementer, tester, reviewer, merger"},
	{texts.AbandonedSessionNote, "You start in a session of your own, and nothing of that session is yours: what the earlier steps did is in what they pushed and committed and in what they reported.", "architect"},
	{texts.AbandonedSessionNote, "Before you begin, %s.", "planner, implementer, tester, reviewer, merger"},
	{texts.AbandonedSessionNote, "Before you begin, %s.", "architect"},
	{texts.AbandonedSessionNote, " Then do the task.", "planner, implementer, tester, reviewer, merger"},
	{texts.AbandonedSessionNote, " Then do the task.", "architect"},
	{texts.OutOfMemoryNote, "The work that filled the pod can be another role's, not yours. An issue pod runs no heavy build and no whole test suite, so read skill://legion-worker/references/tools.md before you run such work again, and send it to CI on the pull request or where your deployment's instructions say.", "planner, implementer, tester, reviewer, merger"},
	{texts.OutOfMemoryNote, "The work that filled the pod can be another role's, not yours.", "architect"},
	{texts.OutOfMemoryNote, "An issue pod runs no heavy build and no whole test suite, so read skill://legion-worker/references/tools.md before you run such work again, and send it to CI on the pull request or where your deployment's instructions say.", "architect"},
	// An earlier release's notes of a disk limit eviction behind its plain sentence (supervise/plain_cause.go:
	// diskLimitCounts, testDatabaseCounts), which both the relaunch note's cause and the cut-turn
	// note's sentence carried (endDied), and that release's sentence of a task sent again to a process a
	// read found running (supervise/delivery.go:sentAgainTask).
	{texts.RelaunchNote, "That limit counts each role's home, /tmp and /var/tmp, the container's logs and what is written in the container's own layer.", "planner, implementer, tester, reviewer, merger"},
	{texts.RelaunchNote, "That limit counts each role's home, /tmp and /var/tmp, the container's logs and what is written in the container's own layer.", "architect"},
	{texts.RelaunchNote, "That limit counts each role's home, /tmp and /var/tmp, the container's logs and what is written in the container's own layer.", "controller"},
	{texts.RelaunchNote, "It also counts the pod's test database, which fills up with the databases test runs make and never drop. Drop each database a test run makes when the run ends.", "planner, implementer, tester, reviewer, merger"},
	{texts.RelaunchNote, "It also counts the pod's test database, which fills up with the databases test runs make and never drop. Drop each database a test run makes when the run ends.", "architect"},
	{texts.RelaunchNote, "It also counts the pod's test database, which fills up with the databases test runs make and never drop. Drop each database a test run makes when the run ends.", "controller"},
	{texts.CutTurnNote, "That limit counts each role's home, /tmp and /var/tmp, the container's logs and what is written in the container's own layer.", "planner, implementer, tester, reviewer, merger"},
	{texts.CutTurnNote, "That limit counts each role's home, /tmp and /var/tmp, the container's logs and what is written in the container's own layer.", "architect"},
	{texts.CutTurnNote, "That limit counts each role's home, /tmp and /var/tmp, the container's logs and what is written in the container's own layer.", "controller"},
	{texts.CutTurnNote, "It also counts the pod's test database, which fills up with the databases test runs make and never drop. Drop each database a test run makes when the run ends.", "planner, implementer, tester, reviewer, merger"},
	{texts.CutTurnNote, "It also counts the pod's test database, which fills up with the databases test runs make and never drop. Drop each database a test run makes when the run ends.", "architect"},
	{texts.CutTurnNote, "It also counts the pod's test database, which fills up with the databases test runs make and never drop. Drop each database a test run makes when the run ends.", "controller"},
	{texts.SentAgainNote, "This task is sent to you again because the daemon wrongly read your process as ended; your process did not end, so carry on from where your conversation stands.", "planner, implementer, tester, reviewer, merger"},
	{texts.SentAgainNote, "This task is sent to you again because the daemon wrongly read your process as ended; your process did not end, so carry on from where your conversation stands.", "architect"},
	{texts.SentAgainNote, "This task is sent to you again because the daemon wrongly read your process as ended; your process did not end, so carry on from where your conversation stands.", "controller"},
	{texts.ProviderErrorNote, "Your work did not cause it. ", "planner, implementer, tester, reviewer, merger"},
	{texts.ProviderErrorNote, "Read what that turn already did in your workspace and on the issue's branch. Then continue the task.", "planner, implementer, tester, reviewer, merger"},
	{texts.ProviderErrorNote, "Read what that turn already did in your workspace and on the issue's branch. Then continue the task.", "architect"},
	{texts.ProviderErrorNote, "Read what that turn already did in your workspace and on the issue's branch. Then continue the task.", "controller"},
	{texts.ProviderErrorNote, "The daemon sends you the task again. ", "planner, implementer, tester, reviewer, merger"},
	{texts.ProviderErrorNote, "The daemon sends you the task again. ", "architect"},
	{texts.ProviderErrorNote, "The daemon sends you the task again. ", "controller"},
	{texts.ChecksRed, "the head conflicts with %s: GitHub runs no checks on it; merge %s forward", "architect"},
	{texts.ChecksRed, ": the %s is asked to merge %s forward, and the issue %s", "architect"},
	{texts.CatchUp, "; start or resume it as your role says", "architect (root)"},
	{texts.CatchUp, "; start or resume your issue as your role says", "architect (child)"},
	{texts.CatchUp, "; in accepting, waiting for your acceptance, which no worker gives: %s (read the evidence, then sign_off or request_backward_move)", "architect (root)"},
	{texts.CatchUp, "; in accepting, waiting for your acceptance, which no worker gives: %s (read the evidence, then sign_off or request_backward_move)", "architect (child)"},
	{texts.CatchUp, "Your tool calls in flight were never answered.", "architect"},
	{texts.CatchUp, "The subagents and background jobs of that turn are gone.", "architect"},
	{texts.CatchUp, "The daemon has no report of the background work of that turn.", "architect"},
	{texts.CatchUp, "So the subagents and background jobs of that turn are gone.", "architect"},
	{texts.CatchUp, "Every other subagent and background job that you started in that process is gone too.", "architect"},
	{texts.CatchUp, "The daemon has no report of the background work of your last turn.", "architect"},
	{texts.CatchUp, "So every subagent and background job that you started in that process is gone.", "architect"},
	{texts.CatchUp, "No result of that work will come to you.", "architect"},
	{texts.CatchUp, "Your transcript does not say so.", "architect"},
	{texts.CatchUp, "Before you start any of that work again, check what it already did.", "architect"},
	{texts.CatchUp, "Before you start any of that work again, check what it already did.", "architect (root)"},
	{texts.CatchUp, "Before you start any of that work again, check what it already did.", "architect (child)"},
	{texts.CatchUp, "While nobody in %s's tree could hear it, a person decided on the tree: %s. Read each before you continue.", "architect (root)"},
	{texts.CatchUp, "The %s is approved at version %d and is now at version %d: request approval of version %d, as skill://legion-architect/references/design-gate.md (\"The armed gate\") says.", "architect (root)"},
	{texts.PRMerged, "%s closes once the last of them leaves the workflow.", "architect"},
	{texts.BaseMerged, "pull request #%d of %s merged at %s, and pull request #%d of %s is still based on its branch %s", "architect"},
	{texts.PRMergedIntoBase, "Pull request #%d merged into `%s`. This merge closes nothing and moves no phase.", "architect"},
	{texts.PRMergedIntoBase, " The change reaches the default branch `%s` only if `%s` carries it there, directly or through later base merges.", "architect"},
	{texts.PRMergedIntoBase, " The issue was already done before this merge. Do not write its status.", "architect"},
	{texts.PRMergedIntoBase, " The change reached `%s` through pull request #%d's merge.", "architect"},
	{texts.PRMergedIntoBase, " The change will not reach the default branch `%s` through the recorded merge of `%s`: that branch merged before it received the change.", "architect"},
	{texts.PRMergedIntoBase, " Legion does not count the recorded merge of `%s` as carrying the change to the default branch `%s`: Legion cannot tell whether its recorded merge came before or after this merge (both merged in the same second or no merge time was recorded).", "architect"},
	{texts.PRMergedIntoBase, " A later merge of `%s` can carry the change to the default branch `%s`, directly or through later base merges.", "architect"},
	{texts.PRMergedIntoBase, " Legion cannot confirm that this change reaches the default branch `%s` through the recorded merges.", "architect"},
	{texts.PRMergedIntoBase, " The production check uses pull request #%d's merge into `%s`.", "architect"},
	{texts.PRMergedIntoBase, " The production check waits for a later merge of `%s` that reaches `%s` or a branch not recorded for another issue's pull request, directly or through later base merges.", "architect"},
	{texts.PRMergedIntoBase, " The production check waits for `%s` to merge into `%s` or a branch not recorded for another issue's pull request, directly or through later base merges.", "architect"},
	{texts.PRMergedIntoBase, " A person closes the root issue. `close_root` refuses it once its phase has started.", "architect"},
	{texts.PullRequestMissing, "Tell its implementer (envoy_publish to `%s%s`) to open the pull request from %s; the daemon records it and moves %s to the next step of its task once it is open at %s. ", "architect"},
	{texts.PullRequestMissing, "When the work should not go on, decide %s's phase as for a pull request closed without merging.", "architect"},
	// The steps an earlier release's notice of a completion that waits on a pull request open at
	// another head said (workflow/pullrequest.go:tellPullRequestAtAnotherHead), whose record names
	// both heads and the pull request as fields now.
	{texts.PullRequestMissing, "so %s stays in implementing: the daemon moves it on only on a pull request at the commit the completion reports. ", "architect"},
	{texts.PullRequestMissing, "Tell its implementer (envoy_publish to `%s%s`): if %s holds %s, to stand on it (`jj -R \"$LEGION_WORKSPACE\" git fetch`, then `jj -R \"$LEGION_WORKSPACE\" new %s@origin`), write its handoff record with `head` set to %s and complete again; ", "architect"},
	{texts.PullRequestMissing, "if %s is newer, GitHub did not move the pull request onto the push, so to carry it with an empty commit of its own (`jj -R \"$LEGION_WORKSPACE\" new --no-edit --insert-after @- -m '%s: carry the pull request to the pushed commit'`), push it, and complete at that new `@-` with a handoff record that names it. ", "architect"},
	{texts.PullRequestMissing, "The daemon moves %s to the next step of its task once the pull request's head is the commit its completion reports. ", "architect"},
	{texts.MessageRefused, " settling that is yours — ask a person with `dispatch ask` to set the status on the issue.", "architect"},
	{texts.MessageRefused, "; post what a person still needs yourself.", "architect"},
	{texts.MessageRefused, " The reason the write posts beside the status is on the issue already, so no one need post it again.", "architect"},
	{texts.ChildStatus, "Its own architect starts with it and owns it while that architect holds its role: its decomposition, its children and its acceptance. You hear its child-status and child-closed notices", "architect"},
	{texts.ChildStatus, "%[1]s is beneath %[2]s, whose head the last step of its task passed and the daemon has already accepted, so %[1]s is recorded at admitted and nothing starts it while %[2]s stands in retro or merging.", "architect"},
	{texts.ChildStatus, "It runs under its own architect, and its work reaches the tree of %s only through that tree's own issues.", "architect"},
	{texts.ChildrenFirst, "A child you released and a child you did not release leave by the same status write. ", "architect"},
	{texts.ChildrenFirst, "%s is blocked_by %s, which stands above it on its own Dispatch parent chain, so neither can start until a person takes that link off", "architect"},
	{texts.ChildrenFirst, "Each one must be released and run until it leaves the workflow, closed, moved to icebox, or moved out from under %s, to another parent or to none; %s starts its own first phase when the last of them has. ", "architect"},
	{texts.ChildrenFirst, "A released child, a held one included, stays under %s, because this wait ends when that child leaves the workflow. ", "architect"},
	{texts.ChildrenFirst, "Move out from under %s only a child you have not released and that should not run now. ", "architect"},
	{texts.ChildrenFirst, "Move it under another issue you own (the root's architect owns every issue of the tree, a child's architect its own issue and the issues under it) that has started a phase and has not reached accepting, and never under an issue it waits on. ", "architect"},
	{texts.ChildrenFirst, "After the move, have the person on your tree's root asked when that child's work should run or stop: the root's architect asks with dispatch ask, and a child's architect sends the question to the architect above it. ", "architect"},
	{texts.ChildrenFirst, "Release it when they say to run it; when they say to stop it, close it, or move it to icebox under the rule when they say its work should wait, citing their answer. ", "architect"},
	{texts.ChildrenFirst, "Until they answer, sign off neither the issue you moved it under nor any issue above it that you accept. ", "architect"},
	{texts.ChildrenFirst, "Where you own no such issue to move the child under, have the person asked the same way.", "architect"},
	{texts.CarriedGateOpened, "; any child waiting on it starts", "architect (root)"},
	{texts.ChildNotRecorded, " Set its repository to one of the project's (dispatch issue-update --repo owner/name), then release it again.", "architect"},
	{texts.ChildNotRecorded, " Set a repository both Legion Apps are installed on, spelled as GitHub spells it (dispatch issue-update --repo owner/name), then release it again.", "architect"},
	{texts.ChildNotRecorded, "; the daemon said so on the issue.", "architect"},
	{texts.ChildReleaseStalled, " Release %s first, then release %s again.", "architect"},
	{texts.ChildReleaseStalled, "; inspect the tree before trying again", "architect"},
	{texts.ChildReleaseStalled, "its parent %s is not recorded: release %s first, then %s", "architect"},
	{texts.ChildReleaseStalled, " in Dispatch now: release it again once it is todo)", "architect"},
	{texts.ChildReleaseStalled, "the daemon records a child only under a recorded parent", "architect"},
	{texts.ChildReleaseStalled, "(left out for now because GitHub did not answer its App installation read, or its default-branch read past GitHub's rate limit)", "architect"},
	{texts.ChildReleaseStalled, "%s is left out for now because GitHub did not answer its App installation read, or its default-branch read past GitHub's rate limit.", "architect"},
	{texts.ChildReleaseStalled, " will not record %s either.", "architect"},
	{texts.ChildReleaseStalled, " Release %s again once %s is recorded.", "architect"},
	{texts.ChildReleaseStalled, " If %s is still not recorded when the daemon recovers %s, the daemon tells the architect that owns %s, or the tree root's architect if %s is not recorded in this tree then.", "architect"},
	{texts.ChildReleaseStalled, "GitHub answered for %s again (both role Apps' installation reads, and the read of its name and default branch), and the daemon recovered its issues from Dispatch's listing, but these children a release_children released while it was unread are still not recorded", "architect"},
	{texts.ChildReleaseStalled, "%s (its parent %s is recorded now: release %s again)", "architect"},
	{texts.WorkerDied, "%s's own architect failed; its notices come to you until it runs again, and the daemon starts it again at %s's next phase start", "architect"},
	{texts.WorkerDied, "%s's own architect failed at its acceptance, which only it is told: the daemon starts it again now, and its notices come to you until it runs again. To stop it, stop its task with stop_task, or, where stop_task answers PLAN_NOT_TAKEN, move %s to backlog", "architect"},
	{texts.WorkerDied, "%s's own architect failed at its acceptance, which only it is told: a start of it is queued already, and its notices come to you until it runs again", "architect"},
	{texts.WorkerDied, " It is the owner of %s's acceptance, which only it is told, so the daemon starts it again now. To stop it, move %s to backlog.", "controller"},
	{texts.WorkerDied, " It is the owner of %s's acceptance, which only it is told, and a start of it is queued already. To stop it, move %s to backlog.", "controller"},
	{texts.WorkerDied, "the %s does not work %s's phase %s; nothing is held", "architect"},
	{texts.WorkerDied, "it does not start again by itself", "architect"},
	{texts.WorkerStalled, "The arguments of a call are never recorded, so they are in no part of this notice.", "architect"},
	{texts.WorkerStalled, "The task it was serving is still owed to it", "architect"},
	{texts.WorkerStalled, "nothing was charged to the claim.", "architect"},
	{texts.WorkerStalled, "the stall itself charged the claim nothing; the one launch failure the replacement charged is what it was charged.", "architect"},
	{texts.WorkerStalled, "the stall itself charged the claim nothing; the %d launch failures the replacement charged are what it was charged.", "architect"},
	{texts.WorkerStalled, "The daemon made no stop of its stalled process, and the claim records that process still, so nothing the daemon has done has taken away what that process holds.", "architect"},
	{texts.WorkerStalled, "The runtime did not confirm the stop of its stalled process, so that process may be running still and holding what it runs on.", "architect"},
	{texts.WorkerStalled, "the daemon ended the %s's turn", "architect"},
	{texts.WorkerStalled, "the daemon took the %s's turn off its claim", "architect"},
	{texts.WorkerStalled, "the daemon took back the %s's task without ending its turn", "architect"},
	{texts.WorkerStalled, "the daemon's stall backstop acted on the %s's stalled turn", "architect"},
	{texts.WorkerStalled, "past the %s this deployment gives the role (worker_stall_backstop_hours)", "architect"},
	{texts.WorkerStalled, "and started a replacement in its place", "architect"},
	{texts.WorkerStalled, "its session was brought back on the replacement the daemon started", "architect"},
	{texts.WorkerStalled, "and queued the replacement launch", "architect"},
	{texts.WorkerStalled, "the launch that replaces it is queued in the daemon's wake pacing and is due at …: what the park settled is that launch queued and the claim waiting on it until then.", "architect"},
	{texts.WorkerStalled, "What comes due at … may be nothing at all, or not the launch the park queued — a suspension waiting for this claim, the lifecycle recheck every launch makes refusing this one, the tree's close dropping the queued launch, a take-back the store refuses when that launch comes due, a launch whose own write or start the daemon cannot make, and an operator's task that runs this launch before it is due are among the things that can change it", "architect"},
	{texts.WorkerStalled, "and did not get a replacement started in its place", "architect"},
	{texts.WorkerStalled, "the launch that replaces it has not started: either its write was refused, which the daemon tries again at its probe interval, or the daemon's own shutdown cut the launch short, which the daemon's next start takes up; ", "architect"},
	{texts.WorkerStalled, "and a suspension waiting for this claim, a tree cleanup already reserved or the claim's launch budget running out leaves it suspended or failed with nothing started for it instead", "architect"},
	{texts.WorkerStalled, "in the suspension that was already waiting for it", "architect"},
	{texts.WorkerStalled, "a suspension that was already waiting for this claim ran instead of a replacement, and the claim is suspended with nothing queued for it: what it waits on is a resume, or a close that retires it (its tree's, or, for a claim of a child, that child's close as done)", "architect"},
	{texts.WorkerStalled, "and could not make the replacement, which failed the claim", "architect"},
	{texts.WorkerStalled, "every try at the replacement was refused, which ran the claim's launch budget out, so the claim is failed and nothing is queued for it: what it waits on is a retry, a later start of its role (a child's next phase start starts that child's failed architect again), or a close that retires it (…)", "architect"},
	{texts.WorkerStalled, "and queued the replacement launch at its issue's start gate", "architect"},
	{texts.WorkerStalled, "the launch that replaces it waits at its issue's start gate behind the roles of the issue that start or load their sessions before it, one load at a time, and the replacement starts when the gate grants it its start.", "architect"},
	{texts.WorkerStalled, "A suspension of this claim, a close that retires it, or the daemon's own shutdown, which the daemon's next start takes up, can come before that start, and a start refused until the claim's launch budget runs out leaves it failed with nothing started for it", "architect"},
	{texts.WorkerStalled, "The arguments of a call are never recorded, so they are in no part of this notice.", "controller"},
	{texts.WorkerStalled, "The task it was serving is still owed to it", "controller"},
	{texts.WorkerStalled, "nothing was charged to the claim.", "controller"},
	{texts.WorkerStalled, "the stall itself charged the claim nothing; the one launch failure the replacement charged is what it was charged.", "controller"},
	{texts.WorkerStalled, "the stall itself charged the claim nothing; the %d launch failures the replacement charged are what it was charged.", "controller"},
	{texts.WorkerStalled, "The daemon made no stop of its stalled process, and the claim records that process still, so nothing the daemon has done has taken away what that process holds.", "controller"},
	{texts.WorkerStalled, "The runtime did not confirm the stop of its stalled process, so that process may be running still and holding what it runs on.", "controller"},
	{texts.WorkerStalled, "the daemon ended the %s's turn", "controller"},
	{texts.WorkerStalled, "the daemon took the %s's turn off its claim", "controller"},
	{texts.WorkerStalled, "the daemon took back the %s's task without ending its turn", "controller"},
	{texts.WorkerStalled, "the daemon's stall backstop acted on the %s's stalled turn", "controller"},
	{texts.WorkerStalled, "past the %s this deployment gives the role (worker_stall_backstop_hours)", "controller"},
	{texts.WorkerStalled, "and started a replacement in its place", "controller"},
	{texts.WorkerStalled, "its session was brought back on the replacement the daemon started", "controller"},
	{texts.WorkerStalled, "and queued the replacement launch", "controller"},
	{texts.WorkerStalled, "the launch that replaces it is queued in the daemon's wake pacing and is due at …: what the park settled is that launch queued and the claim waiting on it until then.", "controller"},
	{texts.WorkerStalled, "What comes due at … may be nothing at all, or not the launch the park queued — a suspension waiting for this claim, the lifecycle recheck every launch makes refusing this one, the tree's close dropping the queued launch, a take-back the store refuses when that launch comes due, a launch whose own write or start the daemon cannot make, and an operator's task that runs this launch before it is due are among the things that can change it", "controller"},
	{texts.WorkerStalled, "and did not get a replacement started in its place", "controller"},
	{texts.WorkerStalled, "the launch that replaces it has not started: either its write was refused, which the daemon tries again at its probe interval, or the daemon's own shutdown cut the launch short, which the daemon's next start takes up; ", "controller"},
	{texts.WorkerStalled, "and a suspension waiting for this claim, a tree cleanup already reserved or the claim's launch budget running out leaves it suspended or failed with nothing started for it instead", "controller"},
	{texts.WorkerStalled, "in the suspension that was already waiting for it", "controller"},
	{texts.WorkerStalled, "a suspension that was already waiting for this claim ran instead of a replacement, and the claim is suspended with nothing queued for it: what it waits on is a resume, or a close that retires it (its tree's, or, for a claim of a child, that child's close as done)", "controller"},
	{texts.WorkerStalled, "and could not make the replacement, which failed the claim", "controller"},
	{texts.WorkerStalled, "every try at the replacement was refused, which ran the claim's launch budget out, so the claim is failed and nothing is queued for it: what it waits on is a retry, a later start of its role (a child's next phase start starts that child's failed architect again), or a close that retires it (…)", "controller"},
	{texts.WorkerStalled, "and queued the replacement launch at its issue's start gate", "controller"},
	{texts.WorkerStalled, "the launch that replaces it waits at its issue's start gate behind the roles of the issue that start or load their sessions before it, one load at a time, and the replacement starts when the gate grants it its start.", "controller"},
	{texts.WorkerStalled, "A suspension of this claim, a close that retires it, or the daemon's own shutdown, which the daemon's next start takes up, can come before that start, and a start refused until the claim's launch budget runs out leaves it failed with nothing started for it", "controller"},
	{texts.WorkerSilent, ". A suspension an operator holds over the claim refuses that start when the outbox runs it", "architect"},
	{texts.WorkerSilent, " is a phase worker nothing will prompt: its process is up and between turns, it holds no task of %s", "architect"},
	{texts.WorkerSilent, "past the bound this deployment gives a phase worker (worker_silence_minutes)", "architect"},
	{texts.WorkerSilent, "the daemon wrote the start row that sends the work of phase entry %d its phase row names, which its claim, last given entry %d, never had", "architect"},
	{texts.WorkerSilent, "the daemon wrote the start row that sends the phase's task again, on phase entry %d its phase row names and its claim was already given", "architect"},
	{texts.WorkerSilent, "the daemon wrote the start row that sends the phase's task again", "architect"},
	{texts.WorkerBackgroundStalled, "The daemon sent that worker nothing and will send it nothing for this: nothing can tell a background job that hung from a long one, so read what its session says it is waiting on and decide whether that work needs a decision of its own", "architect"},
	{texts.WorkerBackgroundStalled, "which is past the bound this deployment sets for it (worker_background_hours)", "architect"},
	{texts.WorkerBackgroundStalled, "Phase task %s for %s cannot adopt. %s reported %s running %s ago. End the job in that session, or ask the controller to stop or retry the claim.", "architect"},
	{texts.SessionLost, "It is running a fresh agent, which has read none of its own earlier turns; only what it pushed and committed survives.", "architect"},
	{texts.SessionForgotten, "its pod's launcher is older than this release and could not look the session up by its id, and Oh My Pi did not resume it by that id.", "architect"},
	{texts.SessionForgotten, "The daemon deleted nothing of that session.", "architect"},
	{texts.SessionForgotten, "The %s is running a fresh agent, which has read none of its own earlier turns; only what it pushed and committed survives.", "architect"},
	{texts.SessionStoreFault, " Nothing is lost and nothing is charged; the daemon tries again every minute, and no worker of this issue runs until the store answers.", "controller"},
	{texts.KeptDecisionNotice, "; any child waiting on it starts", "controller"},
	{texts.KeptDecisionNotice, "a human approved %s's spec document at version %d, which opens the gate %s carried", "controller"},
	{texts.KeptDecisionNotice, "; set %s to todo to bring it back", "controller"},
	{texts.UpdateStalled, "The bound of the update round is past.", "controller"},
	{texts.UpdateStalled, "The daemon does not replace the pod until the operator resumes each of them.", "controller"},
	{texts.UpdateStalled, "The round waits for the operator to resume a claim.", "controller"},
	{texts.UpdateStalled, "The daemon has no process to replace the pod through.", "controller"},
	{texts.UpdateStalled, "A replacement is in flight, and the round waits for it.", "controller"},
	{texts.UpdateStalled, "The round waits until the daemon can read the pod.", "controller"},
	{texts.UpdateStalled, "The round waits for a claim of the issue to run again.", "controller"},
	{texts.UpdateStalled, "A project's pause held pod %s of %s.", "controller"},
	{texts.UpdateStalled, "The launch of %s waits for this pod's update round.", "controller"},
	{texts.UpdateStalled, "The round tried to read every head of the pod's disk.", "controller"},
	{texts.UpdateStalled, "The read could not be made. The error of the read, in quotes, is: %s. The daemon can open another round after … minutes to read the disk again.", "controller"},
	{texts.UpdateStalled, "The read found work that no branch or tag on origin holds. ", "controller"},
	{texts.UpdateStalled, "The working copy held a change (commit %s).", "controller"},
	{texts.UpdateStalled, "The workspace held %d commits that no branch or tag on origin holds. The first %d of these commits are: %s.", "controller"},
	{texts.UpdateStalled, "The workspace held one commit that no branch or tag on origin holds: %s.", "controller"},
	{texts.UpdateStalled, "The workspace held %d commits that no branch or tag on origin holds: %s.", "controller"},
	{texts.UpdateStalled, "The round kept the pod and its disk, and ended. The daemon pushes and saves nothing.", "controller"},
	{texts.UpdateStalled, "If the launcher still cannot read the disk, see “Carrying unpushed work out of an issue's pod” in docs/kubernetes.md. Repeating replace_pod will not make the same read succeed.", "controller"},
	{texts.UpdateStalled, "Push the work from the pod's disk before you request another round with replace_pod. That round replaces the pod only if the read finds nothing that origin lacks.", "controller"},
	{texts.ProviderErrors, "; the daemon keeps the task and sends it again every %s at most", "controller"},
	{texts.ProviderErrors, "the last of them ran no prompt of the daemon's (a phase reminder, an Envoy message or a background job's result), so the daemon sends no task again for it", "controller"},
	{texts.TreeStalled, "Read the tree and decide what it needs. You can ask a role what it waits on. You can park the tree.", "controller"},
	{texts.TreeStalled, "No agent of the tree is at work.", "controller"},
	{texts.ArchitectStalled, " That time is counted from the end of pause %d at %s, which held the project.", "controller"},
	{texts.ArchitectStalled, " That time is counted from %s, when the wake pacing let out its architect's launch, which pause %d held.", "controller"},
	{texts.ArchitectStalled, " That time is counted from %s, when a turn of its architect first confirmed a task of phase entry %d.", "controller"},
	{texts.ArchitectStalled, " The daemon writes no second start while that task stands.", "controller"},
	{texts.ArchitectStalled, ", and the outbox only runs that start again on its backoff", "controller"},
	{texts.ArchitectStalled, " The root waits on a person, and the daemon queues the next start of its architect when that wait is answered.", "controller"},
	// An earlier release's pod-wait-held reasons (daemon/idle.go:podWaitHeldWords, daemon/outbox.go:
	// podWaitWithNoReleaseWords and podWaitDeclinedWords): what the record's fields mean, each step
	// they gave the controller, and what ends the wait.
	{texts.PodWaitHeld, "The daemon removes such a pod when it has had no activity for %d minutes, but not while the operator or the controller holds a claim of it.", "controller"},
	{texts.PodWaitHeld, "Resume or stop that claim. Then the daemon replaces or removes the pod, and %s start in a new pod.", "controller"},
	{texts.PodWaitHeld, "The start of %s waits until an operator acts.", "controller"},
	{texts.PodWaitHeld, "The disk of that pod can hold work that a role did not push.", "controller"},
	{texts.PodWaitHeld, "The daemon keeps the pod and opens no update round for %s while that read stands.", "controller"},
	{texts.PodWaitHeld, "The wait ends when a role of %s starts or runs a turn, or when the pod goes.", "controller"},
	{texts.PodWaitHeld, "Have a role push that work first.", "controller"},
	{texts.PodWaitHeld, "The wait ends one hour after that read, when a role of %s starts or runs a turn, or when the pod goes.", "controller"},
	{texts.PodWaitHeld, "Then the daemon opens the update round of the pod. The round asks each role to push, and replaces the pod only if its read finds no such work.", "controller"},
	{texts.PodWaitHeld, "You can also ask for an update round of the pod now.", "controller"},
	{texts.PodWaitHeld, "No role runs in the pod, so the daemon opens no update round for it. Then the idle release reads the workspace again before it releases the pod.", "controller"},
	{texts.PodWaitHeld, "If no role of %s runs, start one in this pod, for example with `legion claims resume`.", "controller"},
	{texts.PodWaitHeld, "You are told this once.", "controller"},
	// The decline's reason as the pod-wait-held words of a start of one role gave it
	// (daemon/outbox.go:podWaitDeclinedWords, of a pod no role runs in).
	{texts.PodWaitHeld, "No role runs in the pod, so the daemon keeps the pod and opens no update round for it.", "controller"},
	{texts.PodWaitHeld, "Then the idle release reads the workspace again before it releases the pod.", "controller"},
	{texts.MemoryGuardKill, "The launcher's memory guard stopped one of your processes with SIGKILL because your pod was near its memory limit: ", "controller"},
	{texts.MemoryGuardKill, "%s (pid %d) held %s of anonymous memory while the pod's anonymous memory read %s of its %s limit. ", "controller"},
	{texts.MemoryGuardKill, "The pod's kernel stopped one of your processes because the pod ran out of memory: ", "controller"},
	{texts.MemoryGuardKill, "%s (pid %d) held %s when the pod's memory read %s of its %s limit. ", "controller"},
	{texts.MemoryGuardKill, "Your session and the pod's other processes go on. ", "controller"},
	{texts.MemoryGuardKill, "Do not run the same program again unchanged: bound its output (a page, a limit, a stream), or send heavy work where your deployment's instructions say.", "controller"},
	{texts.MemoryGuardKill, "It was one of the processes that run your session, not a command you ran. If it was your agent, your turn ended with it, and so did every command it was running. " +
		"The daemon then starts the same session again, as it does after any exit of your session's process. ", "controller"},
	{texts.MemoryGuardKill, "Bound the output of what you run (a page, a limit, a stream), and send heavy work where your deployment's instructions say.", "controller"},
	{texts.CISettled, " Nothing moved on it: decide whether to re-run the checks, wait for them, or fix the code.", "implementer"},
	{texts.CISettled, " Nothing moved on it: decide whether to re-run the checks, wait for them, or fix the code.", "planner, tester, reviewer, merger"},
	{texts.CISettled, " Nothing moved on it: decide whether to re-run the checks, wait for them, or fix the code.", "architect"},
	{texts.CISettled, "; a skipped check ran nothing on this head", "planner, implementer, tester, reviewer, merger"},
	{texts.CISettled, "; a skipped check ran nothing on this head", "architect"},
	{texts.CISettled, "; a skipped check ran nothing on this head", "reviewer"},
	{texts.GateMoved, "and every step the deployment gates now stands open, so the design you are working to is the approved one. A merge the closed gate held is released.", "planner, implementer, tester, reviewer"},
	{texts.GateMoved, "so the design you are working to may change. Your phase goes on; the merge waits until every gated step stands open again.", "planner, implementer, tester, reviewer"},
	{texts.GateMoved, "so the design you are working to may change. Your phase goes on; the merge waits until every gated step stands open again.", "merger"},
	{texts.GateMoved, "so the design you are working to may change. Your phase goes on; the merge waits until every gated step stands open again.", "architect (root)"},
	{texts.GateMoved, "and every step the deployment gates now stands open, so the design you are working to is the approved one. A merge the closed gate held is released.", "merger"},
	{texts.GateMoved, "and every step the deployment gates now stands open, so the design you are working to is the approved one. A merge the closed gate held is released.", "architect (root)"},
	{texts.GateMoved, "The design gate of %s opened: a person approved version %d of its %s document (%s), ", "planner, implementer, tester, reviewer, merger"},
	{texts.GateMoved, "The design gate of %s opened: a person approved version %d of its %s document (%s), ", "architect (root)"},
	{texts.GateMoved, " Nothing your issue holds changed since version %d, which your phase took.", "planner, implementer, tester, reviewer, merger"},
	{texts.GateMoved, " Nothing the tree holds changed since version %d, which you took.", "architect (root)"},
	{texts.DesignNews, "The approved design of %s changed for %s, which you hold in %s:", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "The design gate of %s opened: a person approved version %d of its %s document (%s), ", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "The design gate of %s closed: version %d of its %s document (%s) is with its reviewer, ", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "and every step the deployment gates now stands open, so the design you are working to is the approved one. A merge the closed gate held is released.", "merger"},
	{texts.DesignNews, "so the design you are working to may change. Your phase goes on; the merge waits until every gated step stands open again.", "merger"},
	{texts.DesignNews, "since version %d, which %s last took", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "the first version a person approved; %s took none before it", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "since a version the daemon could not read", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "No approved version came before it, so read it whole.", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "Dispatch named no changed section or block of it.", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "%s could not be read: %q.", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "Read it: `dispatch doc-read --issue %s --artifact %s --version %d`", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "Sections: ", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "the text before the first section", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "the text outside every section", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "the %s section headed %q", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "the %s section with an empty heading", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "Blocks of type %q", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "Nothing your issue holds changed since version %d, which your phase took.", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "holds the same text as version %d", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "differs from it only in decision blocks", "planner, implementer, tester, reviewer, merger"},
	{texts.DesignNews, "As your role's prompt says, read each named section and check at the new version: if your work is stale, call `request_backward_move` with a reason that names the version and the change; if it is current, write a `dispatch comment` on %s that names the version and why; an issue whose pull request has merged never moves back.", "implementer, tester, reviewer, merger"},
	{texts.DesignNews, "As your role's prompt says, read each named section and check at the new version. A stale plan is your own work wherever your task places your step, so it does not move back. If your plan is stale, revise `plan.md` in place to match the new version of the design, then run the plan review again. If your plan is current, write a `dispatch comment` on %s that names the version and why.", "planner"},
	{texts.DesignNews, "The approved design of %s changed for %s, which you hold in %s:", "architect"},
	{texts.DesignNews, "The design gate of %s opened: a person approved version %d of its %s document (%s), ", "architect"},
	{texts.DesignNews, "The design gate of %s closed: version %d of its %s document (%s) is with its reviewer, ", "architect"},
	{texts.DesignNews, "since version %d, which %s last took", "architect"},
	{texts.DesignNews, "since version %d, which %s last took", "architect (root)"},
	{texts.DesignNews, "the first version a person approved; %s took none before it", "architect"},
	{texts.DesignNews, "since a version the daemon could not read", "architect"},
	{texts.DesignNews, "No approved version came before it, so read it whole.", "architect"},
	{texts.DesignNews, "Dispatch named no changed section or block of it.", "architect"},
	{texts.DesignNews, "%s could not be read: %q.", "architect"},
	{texts.DesignNews, "Read it: `dispatch doc-read --issue %s --artifact %s --version %d`", "architect"},
	{texts.DesignNews, "Sections: ", "architect"},
	{texts.DesignNews, "the text before the first section", "architect"},
	{texts.DesignNews, "the text outside every section", "architect"},
	{texts.DesignNews, "the %s section headed %q", "architect"},
	{texts.DesignNews, "the %s section with an empty heading", "architect"},
	{texts.DesignNews, "Blocks of type %q", "architect"},
	{texts.DesignNews, "holds the same text as version %d", "architect"},
	{texts.DesignNews, "differs from it only in decision blocks", "architect"},
	{texts.DesignNews, "Nothing your issue holds changed since version %d, which your phase took.", "architect"},
	{texts.DesignNews, "It holds the same text as version %d", "architect (root)"},
	{texts.DesignNews, "Only its decision blocks changed", "architect (root)"},
	{texts.DesignNews, "As your prompt says, read each named section and check at the new version, then sign %s off with `sign_off`, or call `request_backward_move` to move it back to planning, implementing or testing, with a reason that names the version and the change.", "architect"},
	{texts.DesignNews, "As your prompt says, read each named section and check at the new version, then sign %s off with `sign_off`, or call `request_backward_move` to move it back to planning, implementing or testing, with a reason that names the version and the change.", "architect (child)"},
	{texts.DesignNews, "A person approved a new version of the design of %s. What changed, for each pair of versions this news names:", "architect (root)"},
	{texts.DesignNews, "Each issue of the tree of %s, with its phase and what it is told:", "architect (root)"},
	{texts.DesignNews, "version %d of the %s document, %s", "architect (root)"},
	{texts.DesignNews, "%s; a task tells %s now.", "architect (root)"},
	{texts.DesignNews, "%s; %s holds a task it has not taken yet, and the news waits until it takes that task.", "architect (root)"},
	{texts.DesignNews, "%s; the next start of %s carries it.", "architect (root)"},
	{texts.DesignNews, "%s. You hold it in accepting, so you answer it yourself: read what changed, then %s.", "architect (root)"},
	{texts.DesignNews, "told nothing: the approved version holds the same text as the one it took, apart from decision blocks.", "architect (root)"},
	{texts.DesignNews, "told nothing: only the root's checks changed, and they are the root's alone to prove.", "architect (root)"},
	{texts.DesignNews, "told nothing: its phase already took the approved version.", "architect (root)"},
	{texts.DesignNews, "told nothing: it has not started, and its first phase starts from the approved version.", "architect (root)"},
	{texts.DesignNews, "told nothing while it waits on a person: no phase holder works it.", "architect (root)"},
	{texts.DesignNews, "told nothing while it is held: the release that moves it back into a phase carries what it is owed then.", "architect (root)"},
	{texts.DesignNews, "told nothing: its work is done.", "architect (root)"},
	{texts.DesignNews, "told nothing: its status takes it out of the workflow.", "architect (root)"},
	{texts.DesignNews, "told nothing: its pull request has merged, and merged work never moves back. Give the new work to an issue of this tree whose pull request is still open, or `dispatch ask` the person.", "architect (root)"},
	{texts.DesignNews, "told nothing yet: the gate closed again before this was sent; what it is owed goes once a person approves the version now with its reviewer.", "architect (root)"},
	{texts.DesignNews, "the architect of ", "architect (root)"},
	{texts.DesignNews, "its own architect", "architect (root)"},
	{texts.ApprovedRoundStuck, " The issue waits in reviewing until GitHub reports the head clean, unstable or has_hooks", "reviewer"},
	{texts.ApprovedRoundStuck, "The daemon reads no ruleset and so names no required check: …, which makes the missing check the thing to look for.", "reviewer"},
	{texts.ApprovedRoundStuck, "The daemon reads the base's rules only on a conflicting read and so names no required check: …, which makes the missing check the thing to look for.", "reviewer"},
	{texts.ApprovedRoundStuck, "the reviewer approved head %s on pull request #%d, and GitHub reports that head %s rather than one it would merge.", "reviewer"},
	{texts.ApprovedRoundStuck, "; a skipped check ran nothing on this head", "reviewer"},
	{texts.ReviewStuck, "; a skipped check ran nothing on this head", "architect"},
	{texts.ReviewStuck, "the reviewer completed its round on pull request #%d with no review that decides it: only an APPROVE of head %s or a REQUEST_CHANGES ends the round", "architect"},
	{texts.ReviewStuck, ", from an account with write access to the repository or from the reviewer's own session as the review App", "architect"},
	{texts.ReviewStuck, "(its Legion footer naming the session recorded on the reviewer's claim, and naming %s as the head it read: a review-App review whose footer names no head, or another head, is set aside and decides nothing, since GitHub's commit_id for a review moves with the pull request)", "architect"},
	{texts.ReviewStuck, ", and a COMMENT decides nothing", "architect"},
	{texts.ReviewStuck, "; a review that would otherwise have decided this round was set aside - ", "architect"},
	{texts.ReviewStuck, "the reviewer approved %s on pull request #%d, which does not approve head %s: a push since may have changed code, so only an APPROVE of %s or a REQUEST_CHANGES ends the round", "architect"},
	{texts.ReviewStuck, "the reviewer approved head %s on pull request #%d, and GitHub reports that head %s rather than one it would merge.", "architect"},
	{texts.ReviewStuck, "The daemon reads the base's rules only on a conflicting read and so names no required check: …, which makes the missing check the thing to look for.", "architect"},
	{texts.ReviewStuck, " The issue waits in reviewing until GitHub reports the head clean, unstable or has_hooks", "architect"},
	{texts.MemoryKill, "The pod's other processes and your session go on. ", "planner, implementer, tester, reviewer, merger"},
	{texts.MemoryKill, "The pod's other processes and your session go on. ", "architect"},
	{texts.MemoryKill, "Heavy work — a build, a whole test suite, anything that needs much memory — runs where your deployment's instructions say, not in this pod: read skill://legion-worker/references/tools.md before you run it again.", "planner, implementer, tester, reviewer, merger"},
	{texts.MemoryKill, "Heavy work — a build, a whole test suite, anything that needs much memory — runs where your deployment's instructions say, not in this pod: read skill://legion-worker/references/tools.md before you run it again.", "architect"},
	{texts.MemoryKill, "It was one of the processes that run your session, not a command you ran. If it was your agent, your turn ended with it, and so did every other process of your role. The daemon then starts the same session again and sends again any task that the turn was running. It counts each such exit of a role's process as a failed launch, and at the limit of failed launches it fails your claim instead. ", "planner, implementer, tester, reviewer, merger"},
	{texts.MemoryKill, "It was one of the processes that run your session, not a command you ran. If it was your agent, your turn ended with it, and so did every other process of your role. The daemon then starts the same session again and sends again any task that the turn was running. It counts each such exit of a role's process as a failed launch, and at the limit of failed launches it fails your claim instead. ", "architect"},
	{texts.MemoryKill, "%s (pid %d) held %s of anonymous memory while the pod's anonymous memory read %s of its %s limit. ", "planner, implementer, tester, reviewer, merger"},
	{texts.MemoryKill, "%s (pid %d) held %s of anonymous memory while the pod's anonymous memory read %s of its %s limit. ", "architect"},
	{texts.MemoryKill, "%s (pid %d) held %s when the pod's memory read %s of its %s limit. ", "planner, implementer, tester, reviewer, merger"},
	{texts.MemoryKill, "%s (pid %d) held %s when the pod's memory read %s of its %s limit. ", "architect"},
	// An earlier release's note of a role's agent that the memory guard stopped
	// (workflow/engine.go:guardAgentKillNote, with memoryKillRelaunch), whose cause the record names
	// as guard-agent; its sizes are the held sentence above, and its last sentence the heavy work's.
	{texts.MemoryKill, "The launcher's memory guard stopped your agent with SIGKILL because the pod stayed near its memory limit: ", "planner, implementer, tester, reviewer, merger"},
	{texts.MemoryKill, "The launcher's memory guard stopped your agent with SIGKILL because the pod stayed near its memory limit: ", "architect"},
	{texts.MemoryKill, "Your agent had grown by the guard's floor (floor_percent of the limit) or more since the pod's memory first came near the limit, " +
		"and ending your commands would not have freed that memory: they held too little of it, or none of them grew while the memory went on rising. ", "planner, implementer, tester, reviewer, merger"},
	{texts.MemoryKill, "Your agent had grown by the guard's floor (floor_percent of the limit) or more since the pod's memory first came near the limit, " +
		"and ending your commands would not have freed that memory: they held too little of it, or none of them grew while the memory went on rising. ", "architect"},
	{texts.MemoryKill, "Your turn ended with your agent, and so did every other process of your role. ", "planner, implementer, tester, reviewer, merger"},
	{texts.MemoryKill, "Your turn ended with your agent, and so did every other process of your role. ", "architect"},
	{texts.MemoryKill, "The daemon then starts the same session again and sends again any task that the turn was running. " +
		"It counts each such exit of a role's process as a failed launch, and at the limit of failed launches it fails your claim instead. ", "planner, implementer, tester, reviewer, merger"},
	{texts.MemoryKill, "The daemon then starts the same session again and sends again any task that the turn was running. " +
		"It counts each such exit of a role's process as a failed launch, and at the limit of failed launches it fails your claim instead. ", "architect"},
	{texts.HookPrompt, " Moves back this hook counts: %d.", "planner, implementer, tester, reviewer, merger"},
	{texts.MergeForwardAsk, ", and a second read of GitHub confirmed it.", "implementer, merger"},
	{texts.MergeForwardAsk, "The next step of the issue is the merge, and GitHub cannot merge a head that conflicts with its base.", "implementer, merger"},
	{texts.MergeForwardAsk, "The daemon could not read the rules of %s, so it cannot tell if every check that %s requires passed on this head.", "implementer, merger"},
	{texts.MergeForwardAsk, "A ruleset of %s requires a pull request to be current with %s before it merges.", "implementer, merger"},
	{texts.MergeForwardAsk, "A check that %s requires has not passed on this head, and GitHub runs no checks on a head that conflicts with its base.", "implementer, merger"},
	{texts.MergeForwardAsk, " Merge %s forward in the issue workspace, $LEGION_WORKSPACE. Every role of the issue shares that one workspace.", "implementer"},
	{texts.MergeForwardAsk, " Merge %s forward in the issue workspace, $LEGION_WORKSPACE. Every role of the issue shares that one workspace.", "merger"},
	{texts.MergeForwardAsk, " Merge %s forward in the issue workspace, $LEGION_WORKSPACE. Every role of the issue but the reviewer, which reads from a clone of its own, shares that one workspace.", "implementer"},
	{texts.MergeForwardAsk, " Merge %s forward in the issue workspace, $LEGION_WORKSPACE. Every role of the issue but the reviewer, which reads from a clone of its own, shares that one workspace.", "merger"},
	{texts.MergeForwardAsk, " Merge as skill://legion-worker/references/conflicts-and-rewrites.md says, and push the issue branch.", "implementer"},
	{texts.MergeForwardAsk, " Merge as skill://legion-worker/references/conflicts-and-rewrites.md says, and push the issue branch.", "merger"},
	{texts.MergeForwardAsk, " Write no handoff and make no completion for this forward merge.", "implementer"},
	{texts.MergeForwardAsk, " Write no handoff and make no completion for this forward merge.", "merger"},
	{texts.MergeForwardAsk, " Your own assignment in implementing stands, and so does its completion.", "implementer"},
	{texts.MergeForwardAsk, " The merge and its conflict are yours to resolve, as your role says.", "merger"},
	{texts.MergeForwardAsk, " When your merge lands, the daemon asks the reviewer to read it and approve the new head, where your task has a reviewer step.", "merger"},
	{texts.MergeForwardAsk, " When your merge lands, the new head needs no new review: merge it once the checks that the repository requires pass.", "merger"},
	{texts.MergeForwardHold, " The implementer is asked to merge %s forward in the issue workspace, $LEGION_WORKSPACE, which you share with it.", "tester, reviewer, merger"},
	{texts.MergeForwardHold, " Stop writing the workspace now.", "tester, reviewer, merger"},
	{texts.MergeForwardHold, " Do not merge the pull request, and do not put it in the merge queue.", "merger"},
	{texts.MergeForwardHold, " Do not complete your phase at head %s. Complete it at the new head that the daemon names.", "tester, reviewer, merger"},
	{texts.MergeForwardHold, " Keep your session and the jobs of your turn. The daemon tells you the new head when it lands.", "tester, reviewer, merger"},
	{texts.MergeForwardHold, " A result you recorded at head %s stays a result of head %s.", "tester, reviewer, merger"},
	{texts.MergeForwardHold, " The implementer is asked to merge %s forward in the issue workspace. Your $LEGION_WORKSPACE is your own clone of the issue, not that workspace, and the merge does not change it. Before the daemon tells you the new head, it starts your process again in a clone at that head.", "reviewer"},
	{texts.MergeForwardHold, " Stop your review now.", "reviewer"},
	{texts.MergeForwardHold, " Your session is kept. The relaunch at the new head ends this process and the jobs of your turn.", "reviewer"},
	{texts.MergeForwardHold, "The next step of the issue is the merge, and GitHub cannot merge a head that conflicts with its base.", "tester, reviewer, merger"},
	{texts.MergeForwardHold, "The daemon could not read the rules of %s, so it cannot tell if every check that %s requires passed on this head.", "tester, reviewer, merger"},
	{texts.MergeForwardHold, "A ruleset of %s requires a pull request to be current with %s before it merges.", "tester, reviewer, merger"},
	{texts.MergeForwardHold, "A check that %s requires has not passed on this head, and GitHub runs no checks on a head that conflicts with its base.", "tester, reviewer, merger"},
	{texts.MergeForwardLanded, " Read what changed since the old head: for a merge of the base, `git show --remerge-diff %s` shows how the merge resolved the conflict, and `git diff --stat %s^1 %s` lists the files the base brought in; for any other new head, run `git diff %s %s`.", "tester, reviewer, merger"},
	{texts.MergeForwardLanded, " Then go on with your work at the new head.", "tester, reviewer, merger"},
	{texts.MergeForwardLanded, " Merge the pull request or put it in the merge queue at head %s only once the reviewer's approval of that head is on the pull request.", "merger"},
	{texts.MergeForwardLanded, " Merge the pull request or put it in the merge queue at head %s once the checks that the repository requires pass. It needs no new review.", "merger"},
	{texts.ConflictNotice, "Pull request https://github.com/%s/pull/%d at %s conflicts with %s. No merge forward request is open.", "architect, planner, implementer, tester, reviewer, merger"},
	{texts.MergeForwardReview, " Read what the merge changed since the old head: for a merge of the base, `git show --remerge-diff %s` shows how the merge resolved the conflict, and `git diff --stat %s^1 %s` lists the files the base brought in; for any other new head, run `git diff %s %s`.", "reviewer"},
	{texts.MergeForwardReview, " Then approve the new head %s by its SHA, with the Legion footer of your review naming that head, or request changes.", "reviewer"},
	{texts.MergeForwardReview, " Write no handoff and make no completion for this review.", "reviewer"},
	{texts.MergeForwardReview, " Then tell %s.", "reviewer"},
	{texts.UpdateAsk, "2. If you need a scratch file as evidence, put it on Dispatch.", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "2. If you need a scratch file as evidence, put it on Dispatch.", "architect"},
	{texts.UpdateAsk, "These things go with the pod when the round ends:", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "These things go with the pod when the round ends:", "architect"},
	{texts.UpdateAsk, "Do not start new work now.", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "Do not start new work now.", "architect"},
	{texts.UpdateAsk, "It then ends once each role's last report names no subagent and no background job that runs, and no role is in a turn.", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "It then ends once each role's last report names no subagent and no background job that runs, and no role is in a turn.", "architect"},
	{texts.UpdateAsk, "Your plugin sends that report at the end of each turn.", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "Your plugin sends that report at the end of each turn.", "architect"},
	{texts.UpdateAsk, "A subagent or a background job that runs does not delay it either: when the round ends, the pod goes, whatever runs in it.", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "A subagent or a background job that runs does not delay it either: when the round ends, the pod goes, whatever runs in it.", "architect"},
	{texts.UpdateAsk, "Do these five steps, in this order:", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "Do these five steps, in this order:", "architect"},
	{texts.UpdateAsk, "2. Let each subagent and each background job that you started finish.", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "2. Let each subagent and each background job that you started finish.", "architect"},
	{texts.UpdateAsk, "Stop one that cannot finish before %[2]s.", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "Stop one that cannot finish before %[2]s.", "architect"},
	{texts.UpdateAsk, "Then commit and push what it made.", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "Then commit and push what it made.", "architect"},
	{texts.UpdateAsk, "3. If you need a scratch file as evidence, put it on Dispatch.", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "3. If you need a scratch file as evidence, put it on Dispatch.", "architect"},
	{texts.UpdateAsk, "5. End your turn.", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "5. End your turn.", "architect"},
	{texts.UpdateAsk, "If a subagent or a background job finishes after you answer, commit and push what it made.", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "If a subagent or a background job finishes after you answer, commit and push what it made.", "architect"},
	{texts.UpdateAsk, "Then call `ready_for_update` again with round: \"%[1]s\" before you end that turn.", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "Then call `ready_for_update` again with round: \"%[1]s\" before you end that turn.", "architect"},
	{texts.UpdateAsk, "A service that you started with a name is not in the report.", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "A service that you started with a name is not in the report.", "architect"},
	{texts.UpdateAsk, "It does not delay the round, and it goes with the pod.", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "It does not delay the round, and it goes with the pod.", "architect"},
	{texts.UpdateAsk, "If your `legion` tool has no \"ready_for_update\" operation, do steps 1, 2 and 3 now.", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "If your `legion` tool has no \"ready_for_update\" operation, do steps 1, 2 and 3 now.", "architect"},
	{texts.MergeQueueRemoval, " Read the pull request and its removals on GitHub, as step 5 of your role says.", "merger"},
	{texts.MergeQueueRemoval, " The daemon could not read the pull request from GitHub. So it does not know if GitHub merged it.", "merger"},
	{texts.MergeQueueRemoval, " The event the daemon received names no reason for the removal.", "merger"},
	{texts.MergeQueueRemoval, " Then act on what you read.", "merger"},
	{texts.VolumeNearFull, "the volume %s's roles share on pod %s was still above its low mark when the sweep ended", "architect"},
	{texts.VolumeNearFull, "and the volume grew by %d bytes while the sweep ran", "architect"},
	{texts.VolumeNearFull, "; each size is the apparent size of the files at or under its path, with a file linked under more than one name counted under each name, so the sizes can sum past the bytes the volume uses", "architect"},
	{texts.VolumeNearFull, "; %q holds at least %d bytes (%d older than an hour, %d older than a day, of what the walk could read): the walk could not make %d of its reads under it, the first at %q", "architect"},
	{texts.VolumeNearFull, "; the size walk was cut before it reached every target", "architect"},
	{texts.VolumeNearFull, "the cache trimmer on %s's pod %s has switched itself off and frees nothing more until the pod's roles container restarts (trimmer %q)", "architect"},
	{texts.VolumeNearFull, ": it made no reading of the volume", "architect"},
	{texts.VolumeNearFull, "; it stopped because %q", "architect"},
	{texts.VolumeNearFull, "; %d older faults are left out of this report", "architect"},
	{texts.UpdateAsk, "1. You create no commit, so you push nothing.", "reviewer"},
	{texts.PlanNotTaken, " To run a plan it did not take, give it again with register_plan as your own.", "architect"},
	{texts.PlanNotTaken, "%s is in the variant %s of the experiment %s, whose issues run the project's default steps.", "architect"},
	{texts.RetroHeld, "A parent is accepted only once no issue beneath it is still in the workflow.", "architect"},
	{texts.RetroHeld, "Run each one to done, or end it; Legion starts the retro when the last one leaves.", "architect"},
	// The steps of an earlier release's texts that a row of its own names: the look task's wake_at, its defect steps
	// and its report step
	// (workflow/check.go:checkTask), the update ask's turn (supervise/table.go:UpdateTask), the
	// relaunch's continue for the controller (supervise/relaunch.go:relaunchSentence), the provider
	// error's cause for the architect and the controller (supervise/providererror.go:providerErrorTask),
	// the abandoned session's reads for the architect (supervise/delivery.go:abandonedTask), the
	// resume's design-approved wake (workflow/awaiting_reconcile.go:resumeTask), the start's
	// registration that opens the gate (workflow/architect_start.go:writeGateAsk), and the plugin's
	// turn-ended step for the controller (pi-shared/src/stall-watchdog.ts:restartMessage, its two
	// literals joined).
	{texts.CheckLook, " A pending report also carries wake_at, an RFC 3339 time: when you want your next look. ", "tester"},
	{texts.CheckLook, " A pending report also carries wake_at, an RFC 3339 time: when you want your next look. ", "implementer"},
	{texts.CheckLook, "a defect with a clear fix goes to the controller topic your Legion addressing line names, with its evidence posted as a comment on the controller's report issue; ", "tester"},
	{texts.CheckLook, "a defect with a clear fix goes to the controller topic your Legion addressing line names, with its evidence posted as a comment on the controller's report issue; ", "implementer"},
	{texts.CheckLook, "a defect that needs a decision is a dispatch ask on that report issue, whose reference you then publish to the controller topic.", "tester"},
	{texts.CheckLook, "a defect that needs a decision is a dispatch ask on that report issue, whose reference you then publish to the controller topic.", "implementer"},
	{texts.CheckLook, " Either names this issue, the pull request, the merge commit, what you drove and what failed; ", "tester"},
	{texts.CheckLook, " Either names this issue, the pull request, the merge commit, what you drove and what failed; ", "implementer"},
	{texts.CheckLook, "Then report with the legion tool's handoff_complete and a verdict, committing nothing: ", "tester"},
	{texts.CheckLook, "Then report with the legion tool's handoff_complete and a verdict, committing nothing: ", "implementer"},
	{texts.UpdateAsk, "This message can arrive while you are in a turn.", "planner, implementer, tester, reviewer, merger"},
	{texts.UpdateAsk, "This message can arrive while you are in a turn.", "architect"},
	{texts.RelaunchNote, "Then continue the task.", "controller"},
	{texts.ProviderErrorNote, "Your work did not cause it. ", "architect"},
	{texts.ProviderErrorNote, "Your work did not cause it. ", "controller"},
	{texts.AbandonedSessionNote, "read the issue, then your branch %s and the handoff records its phases wrote on the issue, which `dispatch handoff-read --issue %s --phase <word>` reads (%s)", "architect"},
	{texts.RootResume, " The design gate is open at version %d: %s, so act on it as on design-approved.", "architect (root)"},
	{texts.RootResume, " Your %s is approved at version %d and the design gate is open: %s, so act on it as on design-approved.", "architect (root)"},
	{texts.ArchitectStart, " register that spec%s at its current version, which opens the design gate with no approval.", "architect (root)"},
	{goldenTurnEnded, "Nothing else was touched. Decide whether that call is still worth making, and go on with your work.", "controller"},
	// The rest of an earlier release's start task (workflow/architect_start.go). Each of its steps has a row
	// here: writeFreshTree's spec and decomposition, writeCarriedPhase's resume,
	// writeGateStanding's carry and take-up (its two literals joined), writeGateOpen's take-up,
	// and writeGateAsk's approval and registration for one gated document and for several. Its
	// other prose literals have no row: the label of each shape (ArchitectFreshTreeLabel to
	// ArchitectDecompositionLabel), the facts that each shape stated (the root that is yours, the
	// slot, the generation, the phase, the gate that a hand-over brought, the worker that the
	// daemon starts, and what the root's own first phase waits for, writeGateOpen's two literals
	// joined), and gateStanding's clause for each state of a step. A sentence that gives two steps
	// has a row for each step.
	{texts.ArchitectStart, ", have its root spec written and %s, then", "architect (root)"},
	{texts.ArchitectStart, "every child of your decomposition filed", "architect (root)"},
	{texts.ArchitectStart, "resume the tree from that phase", "architect (root)"},
	{texts.ArchitectStart, ", carry that gate on from where it stands and take the tree up from there", "architect (root)"},
	{texts.ArchitectStart, "take the tree up from where it stands", "architect (root)"},
	{texts.ArchitectStart, " request approval of %s and register that step of its design gate%s.", "architect (root)"},
	{texts.ArchitectStart, " request approval of each document this deployment gates and register each of their steps of its design gate%s: %s.", "architect (root)"},
	{texts.ArchitectStart, "its tree is open at generation", "architect (root)"},
	{texts.ArchitectStart, "in the run a hand-over carried it into", "architect (root)"},
	{texts.ArchitectStart, "its design gate already stands part way", "architect (root)"},
	{texts.ArchitectStart, "its design gate is open", "architect (root)"},
	{texts.ArchitectStart, "ran at an earlier generation", "architect (root)"},
	{texts.ArchitectStart, "%s is yours and %s %d, holding an admission slot%s. ", "architect (root)"},
	{texts.ArchitectStart, " while nothing in it runs", "architect (root)"},
	{texts.ArchitectStart, " Its own first phase starts only once its design gate opens.", "architect (root)"},
	{texts.ArchitectStart, ", and that hand-over brought no design gate", "architect (root)"},
	{texts.ArchitectStart, ", with the design gate that hand-over brought", "architect (root)"},
	{texts.ArchitectStart, "%s is yours and stands in %s, %s%s. ", "architect (root)"},
	{texts.ArchitectStart, " No worker works that phase, so the daemon starts none for it.", "architect (root)"},
	{texts.ArchitectStart, " That phase is your own, so the daemon starts no worker for it.", "architect (root)"},
	{texts.ArchitectStart, " The daemon starts that phase's own worker itself.", "architect (root)"},
	{texts.ArchitectStart, "%s is yours and %s: %s. ", "architect (root)"},
	{texts.ArchitectStart, "The daemon starts its first phase itself once it holds an admission slot and neither an open child under it nor an issue it is blocked by holds that phase back.", "architect (root)"},
	{texts.ArchitectStart, "%s is yours and its tree %s and is open again at generation %d, holding an admission slot. ", "architect (root)"},
	{texts.ArchitectStart, " Its own first phase starts only once its design gate opens again.", "architect (root)"},
	{texts.ArchitectStart, "its %s is not registered", "architect (root)"},
	{texts.ArchitectStart, "its %s is registered at version %d, which opened the gate with no approval", "architect (root)"},
	{texts.ArchitectStart, "its %s is registered at version %d and a person has approved that version", "architect (root)"},
	{texts.ArchitectStart, "its %s is registered at version %d and a person has asked for changes to it", "architect (root)"},
	{texts.ArchitectStart, "its %s is registered at version %d and no person has answered it", "architect (root)"},
	// The sentences of the texts earlier releases wrote while this change was open, each of which
	// this change made a record of its kind. The wait on children
	// (workflow/awaiting_children.go:awaitingChildrenNotice,
	// ReturnFromChildren, returnTask, mergedChildren): the rules for ending a child stay word for
	// word (record.EndChildRule), so the row of ChildrenFirst names them and no row repeats them.
	{texts.AwaitingChildren, "is in awaiting_children, holding the start of %s: %s. No phase of %s starts while Dispatch shows an open child under it: %s.", "architect"},
	{texts.AwaitingChildren, ", as %s unless its pull request merged meanwhile", "architect"},
	{texts.AwaitingChildren, " The wait ends when no child under %s is open: each one released and run until it leaves the workflow, closed, moved to icebox, or moved out from under %s to an issue outside its tree or to no parent.", "architect"},
	{texts.AwaitingChildren, " Then %s goes back to the start it held by itself%s, on a task that names each child that merged during the wait; the return asks for no forward merge, and each testing round of %s runs on its head merged with the tip of the pull request's base branch.", "architect"},
	{texts.AwaitingChildren, " It holds no admission slot while it waits, and request_backward_move, sign_off and stop_task on it are refused (%s).", "architect"},
	{texts.AwaitingChildren, "%s left awaiting_children: no Dispatch child of it is open now, and %s, so it is back in %s with no forward merge. It waits on your sign_off, as an issue in %s does.", "architect"},
	{texts.AwaitingChildren, "its walk holds no step between the implementer's and %s", "architect"},
	{texts.ChildrenMerged, "These Dispatch children of %s merged during the wait: %s", "planner, implementer, tester, reviewer"},
	{texts.PhaseAssignment, "%s goes back from awaiting_children now that no Dispatch child of it is open, and starts %s, since no round before the wait %s on a base that carries its children's merges. The held start of %s was for this: %s", "tester, reviewer"},
	{texts.PhaseEnded, "the daemon ended your %s phase, and the issue is in %s now: it waits on its open Dispatch children, and no task of yours follows.", "planner, implementer, tester, reviewer"},
	{texts.PhaseEnded, " A completion of %s is refused (HANDOFF_NOT_CURRENT_PHASE).", "planner, implementer, tester, reviewer"},
	{texts.PhaseEnded, "Commit and push what you have to the issue's branch, and do no more work on %s.", "planner, implementer, tester, reviewer"},
	{texts.PhaseEnded, "Write and push nothing more, because the %s may be merging in the workspace you share: put what you found on the Dispatch issue, and do no more work on %s.", "planner, implementer, tester, reviewer"},
	{texts.PhaseEnded, " Nothing of yours is stopped: your turn, your jobs, your process and your session run on.", "planner, implementer, tester, reviewer"},
	{texts.PhaseEnded, "The daemon gives the issue its next task once its children are finished.", "planner, implementer, tester, reviewer"},
	{texts.MergeForwardDropped, "The daemon dropped the merge forward of %s onto head %s that it asked of you for %s: if you have begun that merge, finish it, push it and do nothing more; if you have not begun it, begin none.", "implementer, merger"},
	{texts.MergeForwardDropped, " The daemon does not ask for that merge forward again: in a later task of the issue, merge %s forward only once GitHub reads its pull request CONFLICTING.", "implementer, merger"},
	{texts.MergeForwardWithdrawn, "the merge of %s forward onto head %s of %s is no longer your work.", "implementer"},
	{texts.MergeForwardWithdrawn, " The issue stands in %s. Merge nothing for the merge-forward message about head %s, and push no merge of %s for it.", "implementer"},
	{texts.MergeForwardWithdrawn, " The daemon asks the role whose merge it is when the next step needs the merge.", "implementer"},
	{texts.MergeForwardWithdrawn, " Write no handoff and make no completion for this message.", "implementer"},
	// The roots that rest on an ancestor's approval (workflow/gate_basis.go:restingRootsTask,
	// restingClause, tellOpened, tellRegisteredBasis, the leave of a root) and what ended a wait on
	// an ancestor's request (ownDocumentEnded, changesAct, newerVersionAct, judgeBasisRead,
	// ancestorLeft, tellBasisChanges).
	{texts.RestingRoots, "These roots rest on the approval of %s and are still in the workflow: %s. ", "architect"},
	{texts.RestingRoots, "The daemon refuses the sign-off and the close of %s, and holds its retro where its task has no acceptance step, while any of them is in the workflow (%s). ", "architect"},
	{texts.RestingRoots, "Each root's own architect, or a person, moves it.", "architect"},
	{texts.CatchUp, "; resting on the approval of %s and still in the workflow: %s (the daemon refuses the sign-off and the close of %s, and holds its retro where its task has no acceptance step, while any of them is; each root's own architect, or a person, moves it)", "architect"},
	{texts.DesignApproved, "An ancestor's approval opened the %s step of %s. A person approved version %d of the %s of %s. ", "architect"},
	{texts.DesignApproved, "%s registered version %d of its own %s on that approval. No person approved that version.", "architect"},
	{texts.RestingRoot, "An ancestor's approval opened the %s step of %s. A person approved version %d of %s. %s rests on this approval.", "architect"},
	{texts.RestingRoot, "%s registered its %s step on version %d of %s. The step stays closed until a person answers approval request %s of that version. %s rests on %s while the step waits.", "architect"},
	{texts.RestingRoot, "%s registered its %s step again with no basis on %s. The step no longer waits on approval request %s of version %d of the %s of %s.", "architect"},
	{texts.RestingRoot, "%s left the workflow: its status is %s.", "architect"},
	{texts.RestingRoot, " Its %s %s on the approval of %s. The sign-off and the close of %s, and its retro where its task has no acceptance step, no longer wait for %s.", "architect"},
	{texts.BasisEnded, "The %s step of %s no longer waits on approval request %s of version %d of %s.", "architect"},
	{texts.BasisEnded, "The step stays closed, registered on %s with no basis.", "architect"},
	{texts.BasisEnded, "%s requested changes on version %d of %s: %q.", "architect"},
	{texts.BasisEnded, "%s requested changes on version %d of %s.", "architect"},
	{texts.BasisEnded, "Version %d of %s is newer than version %d, which the request asks a person to approve.", "architect"},
	{texts.BasisEnded, "%s approved version %d of %s, and %s is no person.", "architect"},
	{texts.BasisEnded, "%s closed approval request %s of version %d of %s, as %s, with no approval of that version.", "architect"},
	{texts.BasisEnded, "%s approved version %d of %s, the root's own document. That approval opened the %s step of %s and ended its wait on the ancestor's request.", "architect"},
	{texts.BasisEnded, "Version %d of %s, the root's own document, is newer than version %d, which the step was registered at.", "architect"},
	{texts.BasisEnded, "Dispatch shows %s %s, so %s is accepted.", "architect"},
	{texts.BasisEnded, "%s no longer carries the %s label.", "architect"},
	{texts.BasisEnded, "The daemon moved %s into %s, so %s is accepted.", "architect"},
	{texts.BasisChangesRequested, "%s requested changes on version %d of %s, after the approval of that version that the %s step of %s stands open on.", "architect"},
	{texts.BasisChangesRequested, " The step stays open. ", "architect"},
	{texts.BasisChangesRequested, "The step of %s stays open.", "architect"},
	{texts.BasisChangesRequested, "The daemon's read of Dispatch gave no reason; read the review on the document.", "architect"},
	{texts.BasisChangesRequested, "The person's reason: %q", "architect"},
	// The prompt that ended undelivered (daemon/hook_prompt.go:hookPromptUndeliveredNotice).
	{texts.HookPromptUndelivered, "Legion hook %s's prompt to the %s of %s was not delivered, because %s. ", "architect"},
	{texts.HookPromptUndelivered, "A message on %s names it with its words, with every other prompt to the %s that ends undelivered before that message posts at %s. ", "architect"},
	{texts.HookPromptUndelivered, "Give the words to the %s another way if its round still needs them.", "architect"},
	// The keeps and takes of a pod (daemon/podkeep.go and workspace_check.go:
	// keptMessage, roundKeptMessage, podKeptMessage, workspaceTakenMessage, launchTakenMessage,
	// readFound, workSentences; daemon/podupdate.go: pushedWorkMessage, keptDiskMessage,
	// roundOpenedFor), each of which is the fields of its record now.
	{texts.WorkspaceKept, "The daemon did not delete the pod of %s", "architect"},
	{texts.WorkspaceKept, ". No role process runs in this pod, so the pod's launcher read its workspace before the delete.", "architect"},
	{texts.WorkspaceKept, "The daemon did not replace the pod of %s (pod %s) for an update round. The round read the workspace before the replacement.", "architect"},
	{texts.WorkspaceKept, "The daemon read the workspace of the pod of %s (pod %s) again. The pod is kept for its disk.", "architect"},
	{texts.WorkspaceKept, "The launcher could not read the workspace, so the daemon cannot show that the workspace holds nothing that no branch or tag on origin holds. The error of the read, in quotes, is: ….", "architect"},
	{texts.WorkspaceKept, "The workspace holds work that no branch or tag on origin holds.", "architect"},
	{texts.WorkspaceKept, "The working copy holds a change (commit %s).", "architect"},
	{texts.WorkspaceKept, "The workspace holds %d commits on a working copy or a bookmark that origin does not hold. The first %d of these commits are: %s.", "architect"},
	{texts.WorkspaceKept, "The workspace holds one commit on a working copy or a bookmark that origin does not hold: %s.", "architect"},
	{texts.WorkspaceKept, "The workspace holds %d commits on a working copy or a bookmark that origin does not hold: %s.", "architect"},
	{texts.WorkspaceKept, "The claims of %s are: %s.", "architect"},
	{texts.WorkspaceKept, "The daemon holds no claim of %s.", "architect"},
	{texts.WorkspaceKept, "The daemon does not push this work and does not save it. The pod stays until a later read finds nothing that origin does not hold, the runtime makes another pod for the issue, or the issue closes, or its tree closes or lingers. ", "architect"},
	{texts.WorkspaceKept, "The daemon does not push this work and does not save it. ", "architect"},
	{texts.WorkspaceKept, "The daemon opens no update round of its own over the pod until a later read finds nothing that origin does not hold, or the runtime makes another pod for the issue. ", "architect"},
	{texts.WorkspaceKept, "The project's controller can still ask for a round. That round keeps the pod again if its read still finds work that origin does not hold, or if the read fails. ", "architect"},
	{texts.WorkspaceKept, "The daemon reads the workspace again after a role of the issue starts or runs a turn.", "architect"},
	{texts.WorkspaceKept, "To keep the work, start a role of %s in this pod, for example with `legion claims resume` or `legion claims retry`, and push the work to legion/%s. ", "architect"},
	{texts.WorkspaceKept, "To keep the work, have a role of %s push it to legion/%s. If no role of %s runs, start one in this pod, for example with `legion claims resume` or `legion claims retry`. ", "architect"},
	{texts.WorkspaceKept, "You are told this once for this pod.", "architect"},
	{texts.WorkspaceKept, "Because the read failed, the daemon also reads the workspace again after an hour.", "architect"},
	{texts.WorkspaceKept, "The pod and its disk stay, and the roles keep working in the pod on its old image and settings.", "architect"},
	{texts.WorkspaceKept, "The round ended with no replacement. ", "architect"},
	{texts.WorkspaceKept, " The drift the daemon reads of the pod is: ….", "architect"},
	{texts.WorkspaceKept, "The reasons were: ….", "architect"},
	{texts.WorkspaceKept, "The daemon did not record why.", "architect"},
	{texts.PodKept, "The daemon did not replace this issue's pod (pod %s) for an update round. The read of the workspace before the replacement found work that no branch or tag on origin holds.", "planner, implementer, tester, reviewer, merger"},
	{texts.PodKept, "The daemon read this issue's workspace again (pod %s). The pod is kept for its disk, and the daemon opens no update round of its own over it. ", "planner, implementer, tester, reviewer, merger"},
	{texts.PodKept, "The pod and its disk stay, and you keep working in this pod on its old image and settings.", "planner, implementer, tester, reviewer, merger"},
	{texts.PodKept, "The daemon does not push for you. Push the work that you keep to legion/%s, and abandon the work that you do not keep. ", "planner, implementer, tester, reviewer, merger"},
	{texts.PodKept, "The daemon reads the workspace again after each turn of a role of this issue. When a read finds nothing that origin does not hold, a later round replaces the pod. ", "planner, implementer, tester, reviewer, merger"},
	{texts.PodKept, "The round ended with no replacement. ", "planner, implementer, tester, reviewer, merger"},
	{texts.PodKept, "The working copy holds a change (commit %s).", "planner, implementer, tester, reviewer, merger"},
	{texts.PodKept, "The workspace holds %d commits on a working copy or a bookmark that origin does not hold: %s.", "planner, implementer, tester, reviewer, merger"},
	// The command that lists every unpushed commit, which the message leaves to its readers' prompts.
	{texts.PodKept, goldenUnpushedCommits, "planner, implementer, tester, reviewer, merger"},
	{texts.WorkspaceTaken, "The daemon replaced the pod of %s (pod %s) for the update round %s. ", "architect"},
	{texts.WorkspaceTaken, "The round was over a drift that breaks the pod, so no role could keep working in the pod.", "architect"},
	{texts.WorkspaceTaken, "The round was over a drift that the roles can keep working under. The read that the round made found nothing that is not on a branch %s, so the round replaced the pod. The read that this notice tells of was made for another act on the same pod.", "architect"},
	{texts.WorkspaceTaken, "The pod and its disk are gone.", "architect"},
	{texts.WorkspaceTaken, "The pod is gone. Its disk is a kept volume, and the volume is still there.", "architect"},
	{texts.WorkspaceTaken, "These roles had not answered the round, and no process of these roles ran in the pod: %s.", "architect"},
	{texts.WorkspaceTaken, "No read of the workspace could be made before the replacement. The error of the read, in quotes, is: %s. The daemon does not know if the workspace held work %s.", "architect"},
	{texts.WorkspaceTaken, "Before the replacement, the daemon read the issue workspace. The read found work %s.", "architect"},
	{texts.WorkspaceTaken, "The working copy held a change (commit %s).", "architect"},
	{texts.WorkspaceTaken, "The workspace held one commit %s: %s.", "architect"},
	{texts.WorkspaceTaken, "The workspace held %d commits %s: %s.", "architect"},
	{texts.WorkspaceTaken, "The workspace held %d commits %s. The first %d of these commits are: %s.", "architect"},
	{texts.WorkspaceTaken, "Work that is not on a branch %s is lost.", "architect"},
	{texts.WorkspaceTaken, "Each role must read its issue branch at origin to see the work that it pushed.", "architect"},
	{texts.WorkspaceTaken, "Work that each role pushed before the pod went is on the issue branch of the repository `%s`. In the new pod, origin is the repository `%s`. To see that work, each role must read the issue branch of the repository `%s`.", "architect"},
	{texts.WorkspaceTaken, "The daemon could not read the repository that this issue's record holds now. It does not know which repository is origin in the new pod. ", "architect"},
	{texts.WorkspaceTaken, " is on that volume. The next pod of this issue mounts the volume.", "architect"},
	{texts.WorkspaceTaken, "This issue moved from the repository `%s` to the repository `%s`. ", "architect"},
	{texts.WorkspaceTaken, "That pod makes a new workspace of `%s`. Every role works in that new workspace. No role works in the workspace of `%s` again. To keep that work, read it at `%s` in the next pod. Put that work on the issue branch in the new workspace. Then push the issue branch.", "architect"},
	{texts.WorkspaceTaken, "If that pod makes a workspace of a different repository, read that work at `%s` in that pod. Put that work on the issue branch in the new workspace. Then push the issue branch.", "architect"},
	{texts.WorkspaceTaken, "A launch of the %s replaced the pod of %s (pod %s) on its own account, because %s. The pod and its disk are gone.", "architect"},
	{texts.WorkspaceTaken, "A launch of the %s deleted the Sandbox of %s (uid %s) and the kept volume it owned, which was the disk of the issue's pods, on its own account, because %s.", "architect"},
	{texts.WorkspaceTaken, " The Sandbox ran pod %s, and the pod went with it.", "architect"},
	{texts.WorkspaceTaken, " The last pod that used the volume was pod %s.", "architect"},
	{texts.WorkspaceTaken, "To find pushed work, read the issue branch %s.", "architect"},
	{texts.WorkspaceTaken, "You are told this once for this replacement.", "architect"},
	{texts.ClaimWriteRefused, "The daemon did not keep the new state of the %s claim of %s at generation %d, because the store refused the claim write. ", "architect, controller"},
	{texts.ClaimWriteRefused, "The store call was %s. The state in the store is %s, and the refused state was %s. ", "architect, controller"},
	{texts.ClaimWriteRefused, "The store found that the claim's row holds another delivery than the one the daemon retired, so there is no SQLSTATE, and the constraint is the store's rule %s. ", "architect, controller"},
	{texts.ClaimWriteRefused, "The store refused the write before it sent a statement, so there is no SQLSTATE, and the constraint is the store's rule %s. ", "architect, controller"},
	{texts.ClaimWriteRefused, "The SQLSTATE is %s, and the server named no constraint. ", "architect, controller"},
	{texts.ClaimWriteRefused, "The SQLSTATE is %s, and the constraint is %s. ", "architect, controller"},
	{texts.ClaimWriteRefused, "The daemon put the claim back to the row in the store, and it asks the agent for its state. ", "architect, controller"},
	{texts.ClaimWriteRefused, "Architect: act only if the role stays stuck for more than one probe interval (probe_interval_seconds). Then send the claim and this notice to the controller. ", "architect"},
	{texts.ClaimWriteRefused, "Controller: treat this as a defect of the daemon. In the daemon's log, find the lines %s and %s for this claim. File the defect with the claim, the SQLSTATE and the constraint.", "controller"},
	// The sentences of an earlier release's texts that the merges of main took out, for each reader whose prompt
	// gives the step: the root's resume on an ancestor's approval
	// (workflow/awaiting_reconcile.go:resumeTask), the kept decisions
	// (workflow/parked_decision.go:KeptDecisionsTask), the look task's report
	// (workflow/check.go:checkTask, and the report's look id), the handoff's correction
	// (workflow/effects.go:task) and the retro after a close (workflow/retro.go:findingsClause,
	// retroAfterCloseTask), the round a person's approval leaves stuck
	// (workflow/review.go:personApprovalUnreadReason), the silent worker of an issue that waits on
	// another (workflow/silence.go:workerSilentWaitDid, workerSilentDid), the children-first notice
	// (workflow/children_first_notice.go), the wake after an idle release that did not finish and
	// the two message wakes (workflow/wake.go:cancelledWakePreamble, WakeTask) and the stall
	// backstop's parked launch (daemon/stallbackstop.go:stallBackstopEnds).
	{texts.RootResume, " Do not request approval of your own %s.", "architect (root)"},
	{texts.RootResume, " Read that document before you register the %s step again. ", "architect (root)"},
	{texts.RootResume, "You can register the step on a later version of that document, with register_gate's basis. ", "architect (root)"},
	{texts.RootResume, "Or you can request approval of your own %s and register that version with register_gate. ", "architect (root)"},
	{texts.RootResume, "A request you hand to the person starts your next wait. Then end your turn.", "architect (root)"},
	{texts.RootResume, " The step stands open on that approval at version %d, and the design gate is open: %s, so act on it as on design-approved.", "architect (root)"},
	{texts.RootResume, " Your %s step stands open at version %d on an ancestor's approval: %s. No person approved that version of your %s. ", "architect (root)"},
	{texts.RootResume, "The design gate is open: %s, so act on it as on design-approved.", "architect (root)"},
	{texts.KeptDecisions, "A person approved version %d of the %s, and the %s is now at version %d. ", "architect (root)"},
	{texts.KeptDecisions, "Request approval of version %d, as skill://legion-architect/references/design-gate.md (\"The armed gate\") says. ", "architect (root)"},
	{texts.KeptDecisions, "The other way is to write %s as a view on an approved ancestor and register the step on that ancestor's approval, as the same page says.", "architect (root)"},
	{texts.CheckLook, " The check opened at `%s`: your report names it with check_opened_at `%s`.", "tester, implementer"},
	{texts.CheckLook, "Then report with the legion tool's handoff_complete, check_opened_at from this task and a verdict, committing nothing: ", "tester, implementer"},
	{texts.CheckLook, "Then report with the legion tool's handoff_complete, check_opened_at and look_id from this task and a verdict, committing nothing: ", "tester, implementer"},
	{texts.PhaseAssignment, "; the newest version of that record: dispatch handoff-read --issue %s --phase %s.", "planner, implementer, tester, reviewer, merger"},
	{texts.PhaseAssignment, " A version above %d is a correction its writer recorded after the daemon accepted version %d, so read it too.", "planner, implementer, tester, reviewer, merger"},
	{texts.PhaseAssignment, " Where a later version names another head, the head this task names is still %s.", "planner, implementer, tester, reviewer, merger"},
	{texts.PhaseAssignment, " This issue is closed: the retro moves it nowhere, and the retro skill's steps that move work back do not apply to it.", "implementer"},
	{texts.PhaseAssignment, " A requirement this retro finds unmet goes to the tree's root architect: publish it to %s, and that architect puts it to the person as one decision.", "implementer"},
	{texts.PhaseAssignment, " A requirement that another open child of the same parent carries is pending and goes to no one.", "implementer"},
	{texts.PhaseAssignment, " Report the retro with the legion tool's handoff_complete, with plan_rating and plan_reason, and no verdict.", "implementer"},
	{texts.PhaseAssignment, "a person approved head %s on pull request #%d, and the reviewer completed its round at %s, so it has not read the approved code: only the reviewer's own APPROVE of %s or a REQUEST_CHANGES ends the round", "reviewer"},
	{texts.ReviewStuck, "a person approved head %s on pull request #%d, and the reviewer completed its round at %s, so it has not read the approved code: only the reviewer's own APPROVE of %s or a REQUEST_CHANGES ends the round", "architect"},
	{texts.WorkerSilent, "the daemon wrote no start row: the issue gave its admission slot back to wait on another issue, and a start would wait for that slot and hold the pod meanwhile. ", "architect"},
	{texts.WorkerSilent, "The first sweep after the issue holds a slot again sends the worker its phase's task if it is still quiet", "architect"},
	{texts.WorkerSilent, "; to reach it before then, message it", "architect"},
	{texts.WorkerSilent, "past the bound the daemon gives a phase worker of an issue it records as waiting on another issue (WaitSilenceBound, %d hours)", "architect"},
	{texts.WorkerSilent, ". A suspension the operator or the controller holds over the agent refuses that start when the outbox runs it", "architect"},
	{texts.ChildrenFirst, "Each one must be released and run until it leaves the workflow, closed, moved to icebox, or moved out from under %s to an issue outside its tree or to no parent; %s starts its own first phase when the last of them has. ", "architect"},
	{texts.ChildrenFirst, "Move out from under %s, to no parent, only a child you have not released and that should not run now, and never under another issue of this tree: an open child holds every phase start of the issue it stands under.", "architect"},
	{texts.PodWake, "An idle release of your issue's pod stopped your role, and that release did not finish, so your role goes on in the same pod. Your session, your workspace and any work you had not pushed are as you left them. ", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, "An idle release of your issue's pod stopped your role, and that release did not finish, so your role goes on in the same pod. Your session, your workspace and any work you had not pushed are as you left them. ", "architect"},
	{texts.PodWake, "A message that Envoy kept for your role reaches this session, for one hour after Envoy kept it. ", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, "A message that Envoy kept for your role reaches this session, for one hour after Envoy kept it. ", "architect"},
	{texts.PodWake, "It comes as an Envoy card that shows kept_at, possibly before this task. ", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, "It comes as an Envoy card that shows kept_at, possibly before this task. ", "architect"},
	{texts.PodWake, "When that hour ends before a session takes the message, Envoy drops it and tells its sender. ", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, "When that hour ends before a session takes the message, Envoy drops it and tells its sender. ", "architect"},
	{texts.PodWake, "A message that Envoy did not keep, such as one sent with keep: false, does not reach you, and its sender must send it again.", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, "A message that Envoy did not keep, such as one sent with keep: false, does not reach you, and its sender must send it again.", "architect"},
	{texts.PodWake, "A message that Envoy or Dispatch stored for your session reaches this session, for 72 hours after it was stored. ", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, "A message that Envoy or Dispatch stored for your session reaches this session, for 72 hours after it was stored. ", "architect"},
	{texts.PodWake, "A message that neither stored, such as a direct send that Envoy refused, does not reach you, and its sender must send it again.", "planner, implementer, tester, reviewer, merger"},
	{texts.PodWake, "A message that neither stored, such as a direct send that Envoy refused, does not reach you, and its sender must send it again.", "architect"},
	{texts.WorkerStalled, "the launch that replaces it is queued in the daemon's wake pacing, which estimated, when the daemon read it for this notice, that it lets the launch out at %s: a change to the pacing's queues or to its pace can move that moment earlier or later, for example a wake ahead of it in its own queue that leaves moves it earlier, and a wake that joins and is let out ahead of it moves it later. ", "architect"},
	{texts.WorkerStalled, "What the park settled is that launch queued and the claim waiting on it until the pacing lets it out. ", "architect"},
	{texts.WorkerStalled, "What the pacing lets out then may be nothing at all, or not the launch the park queued — a suspension waiting for this claim, the lifecycle recheck every launch makes refusing this one, the tree's close dropping the queued launch, a take-back the store refuses when that launch comes due, a launch whose own write or start the daemon cannot make, and an operator's task that runs this launch before it is due are among the things that can change it", "architect"},
	{texts.WorkerStalled, "the launch that replaces it is queued in the daemon's wake pacing, which estimated, when the daemon read it for this notice, that it lets the launch out at %s: a change to the pacing's queues or to its pace can move that moment earlier or later, for example a wake ahead of it in its own queue that leaves moves it earlier, and a wake that joins and is let out ahead of it moves it later. ", "controller"},
	{texts.WorkerStalled, "What the park settled is that launch queued and the claim waiting on it until the pacing lets it out. ", "controller"},
	{texts.WorkerStalled, "What the pacing lets out then may be nothing at all, or not the launch the park queued — a suspension waiting for this claim, the lifecycle recheck every launch makes refusing this one, the tree's close dropping the queued launch, a take-back the store refuses when that launch comes due, a launch whose own write or start the daemon cannot make, and an operator's task that runs this launch before it is due are among the things that can change it", "controller"},
	// The sentence an earlier release's notices over a parent's open children said of a child of
	// another project (workflow/engine.go:otherProjectChild, which childrenLeave gave the
	// children-first and awaiting-children notices and childrenAcceptedAfter the retro-held notice
	// of an open child, and workflow/review.go:recordRound the pr-blocked notice that names open
	// children), each of which names those children as fields of its record now.
	{texts.ChildrenFirst, goldenOtherProjectChild, "architect"},
	{texts.AwaitingChildren, goldenOtherProjectChild, "architect"},
	{texts.RetroHeld, goldenOtherProjectChild, "architect"},
	{texts.PRBlocked, goldenOtherProjectChild, "architect"},
}

// The check c-daemon-texts-are-facts, fourth test: no golden sample holds a sentence that this
// change took out of a daemon text, for any of its readers, outside what R8 keeps and another
// author's words.
func TestNoGoldenSampleHoldsASentenceTakenOutOfAText(t *testing.T) {
	t.Parallel()
	held, err := os.ReadFile(goldenTextsPath)
	if err != nil {
		t.Fatalf("read the golden file: %v", err)
	}
	var golden goldenFile
	if err := json.Unmarshal(held, &golden); err != nil {
		t.Fatalf("decode the golden file: %v", err)
	}
	if len(golden.Samples) == 0 {
		t.Fatal("the golden file holds no sample")
	}
	sentences := make([]*regexp.Regexp, len(goldenSteps))
	for i, step := range goldenSteps {
		sentences[i] = goldenSentence(step.sentence)
	}
	for _, sample := range golden.Samples {
		said := goldenSaid(t, sample)
		for i, step := range goldenSteps {
			if sentences[i].MatchString(said) {
				t.Errorf("%s holds %q, the step of %s that this change took out of the text for the %s", sample.id(), step.sentence, step.kind, step.readers)
			}
		}
	}
}

// goldenSaid is what a golden sample says in the daemon's own words: a task's text but the spans
// of R1's blocks and of the sentences R8 keeps, or a payload's every string but those its words
// object names, which are another author's.
func goldenSaid(t *testing.T, sample goldenSample) string {
	t.Helper()
	if sample.Form == texts.Task {
		units := utf16.Encode([]rune(sample.Text))
		var said []uint16
		at := 0
		for _, span := range sample.Spans {
			said = append(said, units[at:span.Start]...)
			at = span.End
		}
		said = append(said, units[at:]...)
		return string(utf16.Decode(said))
	}
	var payload any
	if err := json.Unmarshal(sample.Payload, &payload); err != nil {
		t.Fatalf("decode the payload of %s: %v", sample.id(), err)
	}
	if text, ok := payload.(string); ok {
		return text
	}
	values := map[string]string{}
	goldenFlatten(payload, "", values)
	words := map[string]bool{}
	for path := range values {
		if rest, ok := strings.CutPrefix(path, "words."); ok {
			field, _, _ := strings.Cut(rest, ".by")
			field, _, _ = strings.Cut(field, ".at")
			field, _, _ = strings.Cut(field, ".rest")
			field, _, _ = strings.Cut(field, ".more")
			words[field] = true
		}
	}
	var said strings.Builder
	for _, path := range slices.Sorted(goldenKeys(values)) {
		if strings.HasPrefix(path, "words.") || words[path] {
			continue
		}
		said.WriteString(values[path])
		said.WriteString("\n")
	}
	return said.String()
}

// goldenVerb is a format verb, with or without an argument index such as %[2]s, or an elision of
// a sentence of the table.
var goldenVerb = regexp.MustCompile(`%(?:\[[0-9]+\])?[sdqv]|…`)

// goldenSentence is a sentence of the table as a pattern: its fixed parts word for word, trimmed
// of the spaces at its ends, with any text where a format verb or an elision stands.
func goldenSentence(sentence string) *regexp.Regexp {
	parts := goldenVerb.Split(strings.TrimSpace(sentence), -1)
	for i, part := range parts {
		parts[i] = regexp.QuoteMeta(part)
	}
	return regexp.MustCompile(strings.Join(parts, `(?s:.*?)`))
}

// goldenPassagesPath is the table of the passages that give each step of goldenSteps to each of
// its readers, one entry for each passage, which names its row by the row's kind and sentence. A
// row added to goldenSteps takes its passages here, and a prompt that drops a passage fails
// TestEveryStepTakenOutOfATextIsInItsReadersPrompt until the prompt or the table follows.
const goldenPassagesPath = "testdata/texts.passages.json"

// goldenPassageFile is the file at goldenPassagesPath.
type goldenPassageFile struct {
	Passages []goldenPassage `json:"passages"`
}

// goldenPassage is a passage of a reader's prompt, or of a skill that prompt names, that gives
// that reader its own rule for a step of goldenSteps: the step itself where the step is that
// reader's, or the rule that it is not. File is a prompt part, by its path below internal/prompts
// (roles/… or go/…), or a skill's SKILL.md, by its path in the repository (skills/<name>/SKILL.md),
// and Quote is the passage word for word. Reader is one reader of the row, spelled as goldenSteps
// spells it: "architect" stands for the root's architect and a child's alike, so its file is one
// that both their prompts read.
type goldenPassage struct {
	Kind     texts.Kind `json:"kind"`
	Sentence string     `json:"sentence"`
	Reader   string     `json:"reader"`
	File     string     `json:"file"`
	Quote    string     `json:"quote"`
}

// goldenCommandPassages are the passages of goldenUnpushedCommits, which the test builds from
// workspace.WorkRevset rather than reading them from goldenPassagesPath: the architect's prompt
// and each phase worker's give the command in their passage on idle-release-declined, and each
// phase worker's in its passage on pod-kept.
func goldenCommandPassages() []goldenPassage {
	passages := []goldenPassage{{texts.IdleReleaseDeclined, goldenUnpushedCommits, "architect", "go/architect-common.md", goldenUnpushedCommits}}
	for _, kind := range []texts.Kind{texts.IdleReleaseDeclined, texts.PodKept} {
		for _, reader := range []string{"planner", "implementer", "tester", "reviewer", "merger"} {
			passages = append(passages, goldenPassage{kind, goldenUnpushedCommits, reader, "go/worker-common.md", goldenUnpushedCommits})
		}
	}
	return passages
}

// goldenDeploymentFact is what no quote of a passage may hold, since a prompt serves every
// deployment: a digit (a number, a date or a time), a dispatch:// link, a github.com address, or a
// project key such as INFRA-.
var goldenDeploymentFact = regexp.MustCompile(`[0-9]|dispatch://|github\.com|\b[A-Z]{2,}-`)

// goldenArchitects are the two architects that a reader "architect" of goldenSteps stands for:
// the root's, whose prompt Compose builds with isRoot, and a child's.
var goldenArchitects = []string{"architect (root)", "architect (child)"}

// goldenReaders is each reader that readers names, spelled as goldenSteps spells them, with
// "architect" standing for both goldenArchitects.
func goldenReaders(readers string) []string {
	var named []string
	for _, reader := range strings.Split(readers, ",") {
		reader = strings.TrimSpace(reader)
		if reader == "architect" {
			named = append(named, goldenArchitects...)
		} else {
			named = append(named, reader)
		}
	}
	return named
}

// goldenReaderRole is the role of a reader that goldenReaders names: either architect is the
// architect's role.
func goldenReaderRole(reader string) claim.Role {
	if slices.Contains(goldenArchitects, reader) {
		return claim.RoleArchitect
	}
	return claim.Role(reader)
}

// goldenPrompt is a prompt a reader is launched with: each part, by its path as a goldenPassage
// names a file, and the text of every part.
type goldenPrompt struct {
	files []string
	text  string
}

// reads says whether the prompt reads file: one of its parts, or the SKILL.md of a skill that one
// of its parts names (skill://<name>).
func (p goldenPrompt) reads(file string) bool {
	if name, ok := goldenSkill(file); ok {
		return regexp.MustCompile(`skill://` + regexp.QuoteMeta(name) + `(?:[^A-Za-z0-9_-]|$)`).MatchString(p.text)
	}
	return slices.Contains(p.files, file)
}

// goldenSkill is the name of the skill whose SKILL.md file is, and false where file is no skill's
// SKILL.md.
func goldenSkill(file string) (string, bool) {
	rest, ok := strings.CutPrefix(file, "skills/")
	if !ok {
		return "", false
	}
	name, ok := strings.CutSuffix(rest, "/SKILL.md")
	return name, ok && name != "" && !strings.Contains(name, "/")
}

// goldenPassageText is the text of the file of a passage: a prompt part, read from internal/prompts,
// or a skill's SKILL.md, read from the repository.
func goldenPassageText(file string) (string, error) {
	var path string
	if _, ok := goldenSkill(file); ok {
		path = filepath.Join("..", "..", "..", "..", filepath.FromSlash(file))
	} else if strings.HasPrefix(file, "roles/") || strings.HasPrefix(file, "go/") {
		path = filepath.Join("..", "prompts", filepath.FromSlash(file))
	} else {
		return "", fmt.Errorf("%s is no prompt part (roles/… or go/…) and no skill's SKILL.md (skills/<name>/SKILL.md)", file)
	}
	body, err := os.ReadFile(path)
	return string(body), err
}

// goldenPrompts are the prompts that each reader the list names (texts.Entries) is launched with,
// composed as the daemon composes them (prompts.Composer): a phase worker's by Compose, the root's
// architect's and a child's by Compose with and without isRoot, and the controller's by
// ControllerPromptPaths, for a headless launch and for one in the operator's terminal.
func goldenPrompts(t *testing.T) map[string][]goldenPrompt {
	t.Helper()
	stateDir := t.TempDir()
	composer, err := prompts.New(stateDir)
	if err != nil {
		t.Fatalf("snapshot the role prompts: %v", err)
	}
	// prompts.New writes the shared role parts (roles/ of internal/prompts) below prompts/shared of
	// the state directory, and the daemon's own parts (go/) below prompts/go.
	snapshot := filepath.Join(stateDir, "prompts")
	prompt := func(paths []string) goldenPrompt {
		var composed goldenPrompt
		var text strings.Builder
		for _, path := range paths {
			rel, err := filepath.Rel(snapshot, path)
			if err != nil {
				t.Fatalf("name the prompt part %s: %v", path, err)
			}
			file := filepath.ToSlash(rel)
			if part, ok := strings.CutPrefix(file, "shared/"); ok {
				file = "roles/" + part
			}
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read the prompt part %s: %v", path, err)
			}
			composed.files = append(composed.files, file)
			text.Write(body)
		}
		composed.text = text.String()
		return composed
	}
	compose := func(role claim.Role, isRoot bool) []goldenPrompt {
		parts, err := composer.Compose(role, isRoot)
		if err != nil {
			t.Fatalf("compose the %s's prompt: %v", role, err)
		}
		return []goldenPrompt{prompt(parts.RolePromptPaths)}
	}
	roles := map[claim.Role]bool{}
	for _, entry := range texts.Entries() {
		for _, role := range entry.Readers {
			roles[role] = true
		}
	}
	launched := map[string][]goldenPrompt{}
	for role := range roles {
		switch role {
		case claim.RoleArchitect:
			launched[goldenArchitects[0]] = compose(role, true)
			launched[goldenArchitects[1]] = compose(role, false)
		case claim.RoleController:
			for _, headless := range []bool{true, false} {
				paths, err := composer.ControllerPromptPaths(headless)
				if err != nil {
					t.Fatalf("compose the controller's prompt (headless %t): %v", headless, err)
				}
				launched[string(role)] = append(launched[string(role)], prompt(paths))
			}
		default:
			launched[string(role)] = compose(role, false)
		}
	}
	return launched
}

// The check c-daemon-texts-are-facts, fourth test, by the name the Verification gives it: each
// step that this change took out of a daemon text (goldenSteps) is in the prompt of each of its
// readers, in a passage of goldenPassagesPath (and goldenCommandPassages) that gives that reader
// its own rule for the step. It fails where a row's reader has no passage, where a passage names
// no row, where its file does not hold its quote word for word or is not read by the reader's
// prompt, composed as the daemon composes it, where its quote names a number, a date, a time or a
// project of one deployment, and where the list (texts.Entries) does not give a row's kind to the
// row's reader, whose row is then stale. TestNoGoldenSampleHoldsASentenceTakenOutOfAText is the
// test's other half: no golden sample holds a step of the table.
func TestEveryStepTakenOutOfATextIsInItsReadersPrompt(t *testing.T) {
	t.Parallel()
	held, err := os.ReadFile(goldenPassagesPath)
	if err != nil {
		t.Fatalf("read the table of passages: %v", err)
	}
	var table goldenPassageFile
	if err := json.Unmarshal(held, &table); err != nil {
		t.Fatalf("decode the table of passages: %v", err)
	}
	if len(table.Passages) == 0 {
		t.Fatal("the table of passages holds no passage")
	}
	passages := append(table.Passages, goldenCommandPassages()...)
	launched := goldenPrompts(t)

	type row struct {
		kind     texts.Kind
		sentence string
	}
	readers := map[row][]string{}
	for _, step := range goldenSteps {
		key := row{step.kind, step.sentence}
		readers[key] = append(readers[key], goldenReaders(step.readers)...)
		entry, listed := texts.Lookup(step.kind)
		if !listed {
			// The plugin's turn ended notice is no kind of the list, so the list names no reader
			// of it.
			if step.kind != goldenTurnEnded {
				t.Errorf("%s step %q: the kind is not on the list (texts.Entries)", step.kind, step.sentence)
			}
			continue
		}
		for _, reader := range goldenReaders(step.readers) {
			if !slices.Contains(entry.Readers, goldenReaderRole(reader)) {
				t.Errorf("%s step %q is the %s's, which the list does not give %s: the reader does not get the text, so the row is stale", step.kind, step.sentence, reader, step.kind)
			}
		}
	}

	served := map[row]map[string]bool{}
	bodies := map[string]string{}
	for _, passage := range passages {
		key := row{passage.Kind, passage.Sentence}
		name := fmt.Sprintf("the %s's passage of %s step %q in %s", passage.Reader, passage.Kind, passage.Sentence, passage.File)
		if readers[key] == nil {
			t.Errorf("%s: no row of goldenSteps is that step", name)
		}
		body, read := bodies[passage.File]
		if !read {
			if body, err = goldenPassageText(passage.File); err != nil {
				t.Errorf("%s: read the file: %v", name, err)
			}
			bodies[passage.File] = body
		}
		if !strings.Contains(body, passage.Quote) {
			t.Errorf("%s: %s does not hold the quote %q", name, passage.File, passage.Quote)
		}
		if fact := goldenDeploymentFact.FindString(passage.Quote); fact != "" {
			t.Errorf("%s: the quote %q names %q, a number, a date, a time or a project of one deployment", name, passage.Quote, fact)
		}
		if served[key] == nil {
			served[key] = map[string]bool{}
		}
		for _, reader := range goldenReaders(passage.Reader) {
			if readers[key] != nil && !slices.Contains(readers[key], reader) {
				t.Errorf("%s: no row of goldenSteps is that step for the %s", name, reader)
			}
			launches, ok := launched[reader]
			if !ok {
				t.Errorf("%s: the %s gets no kind of the list, so it has no prompt here", name, reader)
				continue
			}
			for _, prompt := range launches {
				if !prompt.reads(passage.File) {
					t.Errorf("%s: the %s's prompt (%s) does not read %s", name, reader, strings.Join(prompt.files, ", "), passage.File)
				}
			}
			served[key][reader] = true
		}
	}
	for _, step := range goldenSteps {
		for _, reader := range goldenReaders(step.readers) {
			if !served[row{step.kind, step.sentence}][reader] {
				t.Errorf("%s step %q has no passage of the %s's prompt in %s", step.kind, step.sentence, reader, goldenPassagesPath)
			}
		}
	}
}

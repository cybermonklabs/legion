package supervise

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/jjrevset"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/workerevent"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type CheckLook struct {
	Look     int
	OpenedAt time.Time
}

func (l CheckLook) same(other CheckLook) bool {
	return l.Look == other.Look && l.OpenedAt.Equal(other.OpenedAt)
}

func (l CheckLook) newerThan(other CheckLook) bool {
	if l.Look <= 0 {
		return false
	}
	if other.Look <= 0 {
		return true
	}
	if !l.OpenedAt.Equal(other.OpenedAt) {
		return l.OpenedAt.After(other.OpenedAt)
	}
	return l.Look > other.Look
}

type RetroRun uint64

const retroWakeTaskPrefix = "retro-wake:"

func RetroWakeTaskID(id string) string { return retroWakeTaskPrefix + id }

func retroWakeTask(id string) bool { return strings.HasPrefix(id, retroWakeTaskPrefix) }

func (d Delivery) RetroWake() bool { return retroWakeTask(d.ID) }

type WorkRevision uint64

type WorkAdvance struct {
	Base WorkRevision
	IDs  []string
}

type PhaseCompletion struct {
	Session    string
	Generation uint64
	Phase      phase.Phase
	PlanTask   string
	Entry      int64
	Revision   WorkRevision
}

func (p PhaseCompletion) Matches(session string, generation uint64, current phase.Phase, task string, entry int64, revision WorkRevision) bool {
	return session != "" && generation != 0 && current != "" && revision != 0 && p.Revision == revision &&
		(current != phase.Step || entry > 0) &&
		p.Session == session && p.Generation == generation && p.Phase == current && p.PlanTask == task && p.Entry == entry
}

type Delivery struct {
	ID                      string
	TaskLaunch              *claim.TaskLaunch
	TaskLaunchProof         claim.TaskLaunchProof
	ObservedTaskModel       bool
	Task                    string
	Reason                  string
	MinPluginContract       int
	OwnerStep               *OwnerStepRun
	Branch                  string
	WaitID                  string
	Generation              uint64
	Entry                   int64
	Role                    claim.Role
	GitHubLeaseRole         string
	PhaseAssignment         bool
	PhaseAssignmentEntry    int64
	PhaseAssignmentRevision WorkRevision
	CheckLook               CheckLook
	LookID                  string
	RetroRun                RetroRun
	PlanTask                string
	Phase                   phase.Phase
	QueuedAt                time.Time
	DeliveredAt             time.Time
	MarkedBy                string
	ConfirmedAt             time.Time
	Interrupted             bool
	Prompted                bool
	OutOfMemory             bool
	SendFailures            int
	LastSendFailureAt       time.Time
	LastSendError           string
	AnsweredFailures        int
	AnsweredTold            bool
	IssuedSends             []IssuedSend
	Kept                    []byte
	Resume                  []byte
	News                    []byte
	Carried                 []byte
	Ran                     bool
	ShimRecord              ShimRecord
	NewsOnly                bool
	ProviderErrorRetries    int
	ProviderErrorNote       string
	RoundNamed              bool
	Agent                   plan.AgentID
	StartAt                 StartAt
}

// IssuedSend is a send of its delivery this daemon issued, kept with the delivery so that a daemon
// started after it counts the send's first answer and no repeat of it. The machine sets a
// delivery's IssuedSends, at most maxIssuedSends of them, each time it writes the delivery, and
// reads them back when it is built from the row. A send is written before its prompt goes out,
// and its Answered mark only in the write that carries its answer's count and the end of the
// silent run.
type IssuedSend struct {
	Request    string
	Generation uint64
	Answered   bool
}

type StartAt struct {
	Bookmark           string `json:"bookmark"`
	Base               string `json:"base"`
	MergedHead         string `json:"mergedHead"`
	ImplementationRole bool   `json:"implementationRole,omitempty"`
}

// RolePreparesNextChange permits the built-in implementer and a recorded custom implementation
// role. A saved delivery from before the role mark cannot give a reader the writer's command.
func RolePreparesNextChange(role claim.Role, implementationRole bool) bool {
	return role == claim.RoleImplementer || (implementationRole && claim.IsPlanRoleName(role))
}

// HasBranchStart reports whether this delivery gives its worker the next-change command.
func (d Delivery) HasBranchStart(claimRole claim.Role) bool {
	role := d.Role
	if role == "" {
		role = claimRole
	}
	return d.Phase != "" && d.StartAt.Set() && RolePreparesNextChange(role, d.StartAt.ImplementationRole)
}

// assignsGitHubRole reports whether the delivery gives its worker a Cipher GitHub role step. A delivery whose
// role's type names no lease (NoGitHubRoleStep) gives none, and the worker keeps its owner route.
func (d Delivery) assignsGitHubRole() bool {
	if d.GitHubLeaseRole == NoGitHubRoleStep {
		return false
	}
	return d.GitHubLeaseRole != "" || d.TaskLaunch != nil || !d.NewsOnly && !d.RetroWake()
}
func (s StartAt) Set() bool { return s.Bookmark != "" }

func workingCopyLine(d Delivery) string {
	if d.Phase == "" || !d.StartAt.Set() {
		return ""
	}
	command := shellprefix.LegionProgram + " " + shellprefix.Command([]string{"working-copy", "--branch", d.StartAt.Bookmark, "--base", d.StartAt.Base, "--merged-head", d.StartAt.MergedHead})
	const probe = shellprefix.LegionProgram + ` working-copy --help 2>/dev/null | grep -E '^[[:space:]]*--from[[:space:]]' >/dev/null`
	return fmt.Sprintf("Start your working copy at this change's branch before you change a file: `if %s; then %s; else %s; fi`.\n\n",
		probe, command, startFallback(d.StartAt))
}

func startFallback(s StartAt) string {
	one := func(revset string) string { return shellprefix.Word("exactly(" + revset + ", 1)") }
	leftBehind := shellprefix.Word(`::@ ~ ::(remote_bookmarks() | present(commit_id(` + s.MergedHead + `))) ~ (empty() & description(exact:""))`)
	apart := shellprefix.Word("The copy did not move. Bookmark " + s.Bookmark + " does not stand where origin's does: push it, or set it to origin's, then run this again.")
	upgrade := shellprefix.Word("The copy did not move. This fallback could not confirm that origin is ready. Use a newer Legion binary whose working-copy command has --from. Run this command again.")
	head := one("present(commit_id(" + s.MergedHead + "))")
	base := one(jjrevset.Origin(s.Base))
	bookmark, baseName := jjrevset.String(s.Bookmark), jjrevset.String(s.Base)
	return `(cd "$LEGION_WORKSPACE" && jj git fetch --ignore-working-copy --config=git.abandon-unreachable-commits=false --branch ` + shellprefix.Word("exact:"+bookmark) + ` --branch ` + shellprefix.Word("exact:"+baseName) +
		` && if { o=$(jj log --ignore-working-copy --no-graph -r ` + one(jjrevset.Origin(s.Bookmark)) + ` -T commit_id) && b=$(jj log --ignore-working-copy --no-graph -r ` + base + ` -T commit_id) && ` +
		`{ [ "$o" = "$b" ] || { h=$(jj log --ignore-working-copy --no-graph -r ` + head + ` -T commit_id) && merged=$(jj log --ignore-working-copy --no-graph -r "commit_id($o) & ::commit_id($h)" -T commit_id) && [ -z "$merged" ]; }; }; }; then ` +
		`t=$(jj log --no-graph -r ` + one(`bookmarks(exact:`+bookmark+`)`) + ` -T commit_id) && if [ "$t" != "$o" ]; then echo ` + apart + ` >&2; false` +
		`; else p=$(jj log --no-graph -r @- -T 'commit_id ++ "\n"') && if [ "$p" != "$t" ]; then w=$(jj log --no-graph -T 'commit_id ++ " "' -r ` + leftBehind + `)` +
		` && if [ -z "$w" ]; then jj new "commit_id($t)"; else echo "The copy did not move. Push these commits, then run this again: $w" >&2; false; fi; fi; fi` +
		`; else echo ` + upgrade + ` >&2; false; fi)`
}

func (d *Delivery) BranchOf(issue string) string {
	if d != nil && d.Branch != "" {
		return d.Branch
	}
	return claim.IssueBranch(issue)
}

func (d Delivery) StillWorked(generation uint64, p phase.Phase, state ClaimState) bool {
	return !d.NewsOnly && d.Generation == generation && d.Phase == p && (d.ConfirmedAt.IsZero() || state == StateWorking)
}

func (d Delivery) SupersededBy(generation uint64, entry int64) bool {
	if d.Generation == 0 || d.Entry <= 0 {
		return false
	}
	return d.Generation < generation || (d.Generation == generation && d.Entry < entry)
}

func (d Delivery) SupersededByPlanTask(request RequestDeliver) bool {
	return d.Phase != "" && request.Phase != "" && d.PlanTask != "" && request.PlanTask != "" && d.PlanTask != request.PlanTask &&
		d.Generation != 0 && d.Generation == request.Generation && d.Entry < request.Entry
}

type sentences struct{ abandoned, ended bool }

func (d Delivery) message(c Claim, comment bool) (string, sentences) {
	text, carried := d.Task, sentences{}
	relaunch := d.Relaunch()
	if relaunch && c.EndedWork.Tells() {
		text, carried.ended = RelaunchSentence(c.EndedWork), true
	}
	if d.TaskLaunch == nil && c.Role == claim.RoleReviewer && !relaunch && !d.RoundNamed {
		text += reviewround.RoundSentence("")
	}
	var guidance string
	if d.TaskLaunch == nil {
		guidance = d.StepGuidance()
	}
	switch {
	case d.TaskLaunch == nil && c.Role == claim.RoleReviewer && relaunch:
		text += c.ReviewContract(comment)
	case d.TaskLaunch == nil && c.Role == claim.RoleReviewer:
		body, round, _ := reviewround.Split(text)
		text = body + guidance + c.ReviewContract(comment) + round
	case d.TaskLaunch == nil && c.Role != claim.RoleArchitect && commitid.Valid(c.ReviewLaunchHead):
		recorded := "\n\n" + reviewround.LaunchHeadLabel + ": " + c.ReviewLaunchHead + "."
		if relaunch {
			text += recorded
		} else {
			body, round, _ := reviewround.Split(text)
			text = body + guidance + recorded + round
		}
	default:
		text += guidance
	}
	if !relaunch && MergerRulesApply(c.Role, d.Phase) {
		text = mergingTask(text, c.Issue, comment, mergeReportOf(d.TaskLaunch != nil))
	}
	again := !relaunch && c.sentAgain(d)
	var prefix string
	if c.Abandoned.Tells() {
		prefix, carried.abandoned = abandonedTask(c, &d, !relaunch && !c.EndedWork.Tells() && !again), true
	}
	oldTurn := c.Abandoned.Tells() && !(c.EndedWork.Tells() && c.EndedWork.TaskTurn)
	switch {
	case relaunch:
	case c.EndedWork.Tells():
		prefix, carried.ended = prefix+relaunchSentence(c.EndedWork.inFrontOf(d), true)+"\n\n", true
	case d.Interrupted && !oldTurn && !again:
		prefix += interruptedTask(c.EndedWork.Cause)
	}
	if d.Interrupted && d.OutOfMemory && !oldTurn && (!again || carried.ended) {
		prefix += outOfMemoryNote(c.EndedWork)
	}
	if again {
		prefix += sentAgainTask
	}
	if d.ProviderErrorNote != "" {
		prefix += d.ProviderErrorNote + "\n\n"
	}
	if d.HasBranchStart(c.Role) {
		prefix = workingCopyLine(d) + prefix
	}
	return prefix + text, carried
}

func (c Claim) ReviewContract(comment bool) string {
	var head, recorded string
	if commitid.Valid(c.ReviewLaunchHead) {
		head = c.ReviewLaunchHead
		recorded = "\n\n" + reviewround.LaunchHeadLabel + ": " + head + "."
	}
	return reviewround.Contract(head, comment) + recorded
}

func MergingTask(task, issue string, comment bool) string {
	return mergingTask(task, issue, comment, mergeHandoff)
}

// MergingTaskByCommand is the same text for a merger that reads its task and reports it with dispatch
// commands. The end of its task's text says how it reports the merge.
func MergingTaskByCommand(task, issue string, comment bool) string {
	return mergingTask(task, issue, comment, mergeReportByCommand)
}

// mergeReport is how a merger tells Legion of its work: with a handoff before the merge and a report
// after it, with the report alone, or with the report command.
type mergeReport int

const (
	mergeHandoff mergeReport = iota
	mergeReportAlone
	mergeReportByCommand
)

func mergeReportOf(native bool) mergeReport {
	if native {
		return mergeReportAlone
	}
	return mergeHandoff
}

func mergingTask(task, issue string, comment bool, how mergeReport) string {
	names := "the pull request, the head and any review that a base merge of yours asked for"
	freshReview := "After pushing a base merge, ask the reviewer for a fresh review of the new head only if the repository requires it or the pull request holds changes that the earlier review did not cover. " +
		"If you resolved a conflict by hand, give the architect the pull request and the head, and wait for a passing review of that resolution before you enqueue or submit the head. "
	if comment {
		names = "the pull request and the head"
		freshReview = ""
	}
	queued := "For a head already in the queue, record the ordinary handoff below. Continue on success or `HANDOFF_ALREADY_RECORDED`. "
	handoff := "To record the ordinary handoff, call `handoff_complete` with a summary that names " + names + ". " +
		"Send no `report` or `merged_pull_request` on that call. The call moves nothing. " +
		"Record it before a direct merge or submission to a repository or deployment merge route. " +
		"If `HANDOFF_ALREADY_RECORDED` is followed by another phase reminder, tell the architect that the completion was refused.\n\n"
	enqueued := "After GitHub accepts an enqueue, record the ordinary handoff and declare a wait on the queue entry.\n\n"
	if how != mergeHandoff {
		queued = ""
		handoff = ""
		enqueued = "After GitHub accepts an enqueue, declare a wait on the queue entry.\n\n"
	}
	confirmed := "If GitHub confirms the merge, use the `merged_pull_request` form of `handoff_complete`.\n\n" +
		"If Legion says the merge report's run is not current or the completion was already recorded, read the task record. " +
		"End the turn if it records that pull request merged at the reported head or shows the run ended. Otherwise tell the architect. " +
		"If Legion cannot verify the merge on a current run, read GitHub again. " +
		"Retry the same report once only if GitHub still shows that exact merge. Tell the architect if you cannot confirm it or the retry fails.\n\n"
	entryWait, routeWait := "Declare a wait on that entry. ", "Declare a wait on the route and head until GitHub confirms the merge. "
	if how == mergeReportByCommand {
		enqueued = "After GitHub accepts an enqueue, wait for the next event of the queue entry.\n\n"
		confirmed = "If GitHub confirms the merge, report it as the end of this text says.\n\n" +
			"If Dispatch says that your task was replaced or stopped, read `dispatch steps --issue " + issue + "`. " +
			"End the turn if it shows that the task has passed or ended. Otherwise tell the architect.\n\n"
		entryWait, routeWait = "Wait for the next event of that entry. ", "Wait for the next event of the route or the head until GitHub confirms the merge. "
	}
	return task + "\n\nRead GitHub for each assigned pull request. " +
		"Read it in the same turn after a direct merge or when asked to check a possibly missed merge. " +
		confirmed +
		"For an open pull request, read its head, base rules, checks and queue. " +
		"Apply the repository's and deployment's routing instructions before choosing a merge route. Follow their checks and refusals before any native GitHub operation. " +
		"Tell the architect if the change cannot build or run without another change or if only a person can give a required review.\n\n" +
		"If the base requires the merge window's check, `Legion merge order` or `merge-window`, read the latest `Legion merge order` run for the head from the required App, or any App if none is named. " +
		"Only where that read succeeds and finds no `Legion merge order` run, read the latest `merge-window` run the same way. " +
		"If the read fails or the check has not passed, wait to merge. Only a completed run whose conclusion is `success` has passed. A head with no run of either name has not passed, so it waits. An advisory check adds no gate. " +
		"The window's check, `merge-bot`, and `Dispatch verification` are merge checks. A hold, skipped check, draft run, or `ci-ok` that says the merge window prevented testing gives no CI failure to diagnose. " +
		"Diagnose genuine required CI failures even while a merge check holds the head. " +
		queued +
		"Leave queued entries in place. If an entry stays `UNMERGEABLE` on a merge group, tell the architect once with its pull request, head, base commit and state. " +
		entryWait + "If GitHub holds a clean entry `UNMERGEABLE` with no merge group, take it out and enter it again, once for each head. " +
		"Confirm a reported base conflict with `git merge-tree` before treating it as a conflict.\n\n" +
		"A head that left the queue goes in again only in the cases below, whatever the enqueue steps later in this task or in a repository role file say. " +
		"Before you enter it again, read its removals on GitHub and your own `dispatch comment`s on the issue. " +
		"A clean entry that GitHub held `UNMERGEABLE` with no merge group goes in again once for each head, as above. " +
		"After a removal for a merge conflict, merge the base forward where `git merge-tree` shows a conflict with its tip. Otherwise make the one further enqueue of that head. " +
		"After a removal for a failed check that the deciding job's log shows was not the entry's fault, enter the same head again once for that removal, and at most twice for the same deciding job and failure sign. " +
		"At the third such removal, enter nothing, post a `dispatch comment` on the issue that names the three removals' `RemovedFromMergeQueueEvent` ids, the deciding job and the failure sign, and tell the architect once. Later such removals of that head get no entry either. " +
		"Record each removal you act on in a `dispatch comment` on the issue that names its `RemovedFromMergeQueueEvent` id, so a second notice of that removal enters nothing.\n\n" +
		"If the base requires `merge-bot`, let Dispatch's merge bot merge it. For a GitHub stack, read the rule on its trunk. " +
		"Do not merge, enqueue or submit it through another route. Wait for GitHub to report the head merged, not for a `merge-bot` run. " +
		"Where the base also requires the window's check, a read of it that has not passed holds the head on this route too: keep the wait, and return nothing for it. " +
		"End that wait to diagnose a genuine required CI failure or a staging failure the bot attributes to this head. " +
		"Read the bot's issue comment or the failed CI job's log.\n\n" +
		"If no repository or deployment route applies and this is a GitHub stack, merge one pull request at a time. Let each lower pull request merge through its owner first. " +
		"If a lower pull request has no active owner, ask the architect to resume that work or take yours off the stack. " +
		"When none below is open, use GitHub's `unstack`. Tell the architect which pull requests it removed, then read the pull request again.\n\n" +
		handoff +
		"If the repository or deployment names an alternative route for this base, use that route. Bind the submission to the exact head. " +
		"Do not fall back to a native call if that route refuses. " + routeWait +
		"If a native merge queue applies and the routing instructions permit enqueueing, call `enqueuePullRequest` with `expectedHeadOid` set to that head. " +
		"If `squash_merge_commit_message` is `PR_BODY`, first put `Dispatch: " + issue + "` in the pull request body. " +
		enqueued +
		"If direct merging applies and the routing instructions permit it, use `gh pr merge --match-head-commit <head>` with the head you read. Do not enable auto-merge or bypass a rule. " +
		"Use the pull request title and number as the subject and an empty body. " +
		"Read the repository's allowed methods and the base's `allowed_merge_methods`. Exclude merge commits under `required_linear_history`. " +
		"On the default branch, prefer squash, then merge commit, then rebase. " +
		"On other bases, prefer a merge commit first to preserve ancestry. If no method is allowed, tell the architect.\n\n" +
		"Before pushing a base merge, check the merged tree. " +
		freshReview +
		"If a required CI check also fails on the base, fix it in a separate pull request against the base from a branch of your tree. " +
		"Link that pull request to no issue. Send its link to the architect to merge. Wait for the architect to confirm the merge. " +
		"If a failure the code did not cause (a lost runner, a full runner disk, a network or GitHub API error) repeats after the one allowed retry, send both logs to the architect."
}

func MergerRulesApply(role claim.Role, at phase.Phase) bool {
	return role == claim.RoleMerger && (at == phase.Merging || at == "")
}

func HashBootToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func pendingID(p *Delivery) string {
	if p == nil {
		return ""
	}
	return p.ID
}

func (m *Machine) queue(ctx context.Context, request RequestDeliver) error {
	if request.TaskLaunch == nil && m.deps.TaskByCommand != nil && m.deps.TaskByCommand(m.claim) {
		return &RefusedError{State: m.claim.State, Request: "deliver", Err: ErrTaskByCommand}
	}
	id := request.ID
	if request.PhaseAssignment && len(m.workAdvance.IDs) != 0 {
		return &RefusedError{State: m.claim.State, Request: "deliver", Err: ErrDeliveryPending}
	}
	queued := m.given(request)
	codex := m.claim.RecordedSessionBackend() == runtime.BackendCodex
	waitWake := request.WaitID != ""
	if pending := m.claim.Pending; pending != nil {
		if (id != "" && pending.ID == id && pending.Task == request.Task) || queued {
			return nil
		}
		if pending.TaskLaunch != nil {
			return &RefusedError{State: m.claim.State, Request: "deliver", Err: ErrDeliveryPending}
		}
		if pending.ConfirmedAt.IsZero() {
			drop, err := m.deadPendingDrop(ctx, *pending)
			if err != nil {
				return err
			}
			if drop == keepsTask && pending.RetroRun > 0 {
				holds, err := m.retroAfterCloseHolds(ctx, *pending)
				if err != nil {
					return err
				}
				if !holds {
					drop = dropRetroTaskLeft
				}
			}
			if drop != keepsTask {
				if m.send != nil || (drop == dropPhaseLeft && m.awaitsResult()) {
					return m.refuseBehindPending(ctx)
				}
				switch drop {
				case dropLookEnded:
					m.log.Info("supervise: the pending production check look no longer holds; the newer task takes its place",
						"replaced", pending.ID, "look", pending.CheckLook.Look, "delivery", id)
				case dropRetroTaskLeft:
					m.log.Info("supervise: the pending retro task no longer holds; the newer task takes its place",
						"replaced", pending.ID, "retroRun", pending.RetroRun, "delivery", id)
				default:
					m.log.Info("supervise: the issue has left the phase the pending task was queued for; the newer task takes its place",
						"replaced", pending.ID, "queuedFor", pending.Phase, "delivery", id)
				}
				if _, err := m.retireEndedTask(ctx); err != nil {
					return err
				}
			}
		}
	}
	if pending := m.claim.Pending; pending != nil {
		switch {
		case request.NewsOnly && HoldsTask(pending),
			codex && waitWake && pending.Phase != "" && !pending.NewsOnly && (m.askConfirmed == pending.ID || pending.ProviderErrorRetries > 0):
			return m.refuseBehindPending(ctx)
		case pending.ConfirmedAt.IsZero():
			owed, attempt := pending.ID, pending.ProviderErrorRetries
			replaced, err := m.replaceOwedTask(ctx)
			if err != nil {
				return err
			}
			switch {
			case replaced && relaunchTask(owed):
				m.log.Info("supervise: a newer task replaces the daemon's delivery of the relaunch's record, which no prompt waits on; it carries the record's sentence in its place",
					"replaced", owed, "delivery", id)
			case replaced:
				m.log.Info("supervise: a newer task replaces the one a provider error took back",
					"owed", owed, "attempt", attempt, "delivery", id)
			case m.supersedes(*pending, request):
				why := "supervise: the root architect's unconfirmed task of an earlier run or entry is superseded by the newer entry's task, which takes its place"
				switch {
				case pending.NewsOnly:
					why = "supervise: the untaken task of news alone gives way to the newer entry's task, which carries that news itself"
				case pending.SupersededByPlanTask(request):
					why = "supervise: the untaken task of a plan task whose step the claim runs no more gives way to the newer entry's start of another plan task, which takes its place"
				}
				m.log.Info(why,
					"superseded", pending.ID, "supersededGeneration", pending.Generation, "supersededEntry", pending.Entry,
					"supersededTask", pending.PlanTask, "delivery", id, "generation", request.Generation, "entry", request.Entry,
					"task", request.PlanTask)
				if err := m.dropPending(ctx); err != nil {
					return err
				}
			default:
				return m.refuseBehindPending(ctx)
			}
		default:
			m.log.Info("supervise: the pending task was taken by a turn, so the newer task takes its place",
				"taken", pending.ID, "delivery", id, "phase", string(request.Phase), "generation", request.Generation)
			m.untellInFlight()
			if err := m.retirePending(ctx); err != nil {
				return err
			}
		}
	}
	if queued {
		m.log.Info("supervise: the claim was given this work already; not queued again",
			"row", request.Row, "entry", request.Entry, "role", request.Role, "given", m.claim.GivenEntryOf(request.Role), "delivery", id)
		return nil
	}
	if m.owedWrite != nil && m.owedWrite.retire != "" {
		return m.refuseBehindPending(ctx)
	}
	if codex && (request.NewsOnly || waitWake) {
		if r := m.currentRetiredAsk(); r != nil && r.Phase != "" && !r.NewsOnly && r.WaitID == "" {
			stands, err := m.retiredAskStands(ctx, r)
			if err != nil {
				return err
			}
			if stands {
				return m.refuseBehindPending(ctx)
			}
		}
	}
	if id == "" {
		id = rand.Text()
	}
	role := m.claim.otherRole(request.Role)
	d := request.delivery(id, role, m.deps.Clock.Now())
	if request.TaskLaunch != nil {
		launch := *request.TaskLaunch
		d.TaskLaunch, d.TaskLaunchProof = &launch, request.TaskLaunchProof
	}
	if request.Row > 0 || request.Entry > 0 || request.PhaseAssignment {
		stored := m.stored()
		if request.PhaseAssignment {
			stored.CompletedPhase = PhaseCompletion{}
			stored.WorkAdvance = WorkAdvance{Base: m.claim.WorkRevision, IDs: []string{fmt.Sprintf("assignment:%d:%s", request.Generation, id)}}
			stored.WorkRevision = m.claim.WorkRevision + 1
			d.PhaseAssignmentRevision = stored.WorkRevision
		}
		if request.Row > 0 {
			stored.DeliveredRows = append(slices.Clone(m.claim.DeliveredRows), request.Row)
		}
		switch {
		case request.Entry > 0 && role != "":
			stored.RoleEntries = stored.RoleEntries.with(role, RoleEntry{Given: request.Entry, Served: stored.RoleEntries[role].Served})
		case request.Entry > 0:
			stored.GivenEntry = request.Entry
			stored.Handshake = m.claim.Handshake.queued(request.Entry, request.Generation, d.QueuedAt)
		}
		written := m.putClaimAndDelivery(ctx, stored, d)
		m.recorded(ctx, written)
		if err := m.writeFailed("PutClaimAndDelivery", written); err != nil {
			return err
		}
		m.claim.DeliveredRows, m.claim.GivenEntry, m.claim.Handshake, m.claim.RoleEntries =
			stored.DeliveredRows, stored.GivenEntry, stored.Handshake, stored.RoleEntries
		m.claim.CompletedPhase = stored.CompletedPhase
		if request.PhaseAssignment {
			m.claim.WorkRevision = stored.WorkRevision
			m.claim.WorkRevisionOp = stored.WorkAdvance.IDs[0]
		}
	} else if err := m.writeFailed("PutDelivery", m.putDelivery(ctx, d)); err != nil {
		return err
	}
	m.claim.Pending, m.unsaved = &d, false
	if codex {
		m.askRetired = nil
	}
	return nil
}

func (r RequestDeliver) delivery(id string, role claim.Role, at time.Time) Delivery {
	return Delivery{ID: id, Task: r.Task, Reason: r.Reason, MinPluginContract: r.MinPluginContract, OwnerStep: r.OwnerStep,
		Phase: r.Phase, Generation: r.Generation, Kept: r.Kept,
		Resume: r.Resume, News: r.News, NewsOnly: r.NewsOnly, Entry: r.Entry, Role: role,
		PhaseAssignment: r.PhaseAssignment, PhaseAssignmentEntry: r.PhaseAssignmentEntry,
		CheckLook: r.CheckLook, LookID: r.LookID, RetroRun: r.RetroRun, PlanTask: r.PlanTask, WaitID: r.WaitID,
		QueuedAt: at, RoundNamed: r.RoundNamed, Branch: r.Branch, Agent: r.Agent, StartAt: r.StartAt,
		GitHubLeaseRole: r.GitHubLeaseRole}
}

func (m *Machine) refuseBehindPending(ctx context.Context) error {
	if err := m.sendPending(ctx); err != nil {
		return err
	}
	return &RefusedError{State: m.claim.State, Request: "deliver", Err: ErrDeliveryPending}
}

func (m *Machine) given(request RequestDeliver) bool {
	if request.Entry > 0 && !request.ResendEntry {
		return request.Entry <= m.claim.GivenEntryOf(request.Role)
	}
	return request.Row > 0 && slices.Contains(m.claim.DeliveredRows, request.Row)
}

func (m *Machine) supersedes(p Delivery, request RequestDeliver) bool {
	if !p.ConfirmedAt.IsZero() || m.send != nil || m.awaitsResult() {
		return false
	}
	if request.Entry <= 0 || m.given(request) {
		return false
	}
	if p.NewsOnly || p.SupersededByPlanTask(request) {
		return true
	}
	if !m.claim.treeRoot() || request.ResendEntry || request.Generation == 0 || p.Role != m.claim.otherRole(request.Role) {
		return false
	}
	return p.SupersededBy(request.Generation, request.Entry)
}

func (c Claim) answeredOpenRound() bool {
	return c.UpdateRound != "" && c.UpdateSignalledAt != nil
}

func (c Claim) openRoundHoldsTask() bool {
	if updatesRound(c.Pending, c.UpdateRound) {
		return false
	}
	return c.answeredOpenRound() || c.podRoundHoldsNextTask()
}

// podRoundHoldsNextTask says that an open update round replaces the pod of this claim's process, and
// that its pending delivery is a task its agent has not begun. That task starts in the new pod. A
// task already begun goes on.
func (c Claim) podRoundHoldsNextTask() bool {
	p := c.Pending
	return c.InOpenPodRound() && p != nil && p.TaskLaunch != nil && !p.Begun()
}

func (m *Machine) podRoundHoldsNextTask() bool {
	return m.claim.podRoundHoldsNextTask() && (m.deps.PodRoundYields == nil || !m.deps.PodRoundYields(m.claim.Issue))
}

// Begun says that the daemon has begun to send this delivery to its agent, or that the agent has it.
func (d *Delivery) Begun() bool {
	return d != nil && (d.Prompted || !d.DeliveredAt.IsZero() || !d.ConfirmedAt.IsZero())
}

func (m *Machine) sendPending(ctx context.Context) error {
	return m.sendPendingBy(ctx, m.startSend, false)
}

func (m *Machine) sendPendingBy(ctx context.Context, deliver func(context.Context, runtime.Conn) error, asking bool) error {
	if _, holds := m.pauseHolds(); holds {
		return nil
	}
	if state := m.claim.State; (state != StateReady && state != StateIdle) || m.launchWaits() || m.processGone || m.podReplacementHolds() {
		return nil
	}
	if m.deps.ProjectReleaseHolds != nil && m.deps.ProjectReleaseHolds() {
		return nil
	}
	if m.claim.answeredOpenRound() || m.podRoundHoldsNextTask() {
		return nil
	}
	p := m.claim.Pending
	if p == nil || !p.ConfirmedAt.IsZero() || m.send != nil || m.waitsForTaskGitHubRole(p) {
		return nil
	}
	if !asking && m.asked.delivery == p.ID {
		return nil
	}
	if m.gatePluginTask(*p) {
		return nil
	}
	if m.staleRefusesClaim() {
		if m.staleHeldDelivery != p.ID {
			m.staleHeldDelivery = p.ID
			m.log.Info("supervise: the process speaks another plugin contract, so this daemon refuses its every legion call; the task waits for the process the refresh lane's relaunch starts",
				"delivery", p.ID, "pluginContract", m.claim.PluginContract, "daemonApiVersion", m.deps.PluginContract)
		}
		return nil
	}
	take := func(ctx context.Context, conn runtime.Conn) error {
		if m.claim.Role != claim.RoleController {
			if err := m.startGitHubDelivery(ctx, conn, m.claim.Pending); err != nil {
				return err
			}
		}
		return deliver(ctx, conn)
	}
	if m.waitsForProviderError(p.ID) {
		return nil
	}
	if p.TaskLaunch != nil {
		if _, awaiting := m.timers[TimerTurn]; awaiting {
			return nil
		}
		conn, ok := m.deps.Conns.Conn(m.claim.Token)
		if !ok {
			return nil
		}
		if m.deps.TaskSessionOwed != nil {
			owed, err := m.deps.TaskSessionOwed(ctx, *p)
			if err != nil {
				m.log.Warn("supervise: the store did not answer whether this task's launch records its session; the task waits",
					"delivery", p.ID, "error", err)
			}
			if owed || err != nil {
				return nil
			}
		}
		return take(ctx, conn)
	}
	reviews, err := m.reviewsRecordedHead(ctx)
	if err != nil {
		m.log.Warn("supervise: the store did not answer whether this claim's role commits in its phase; the task waits", "delivery", p.ID, "error", err)
		return nil
	}
	if m.deps.DeliveryWaits != nil && m.deps.DeliveryWaits(m.claim, reviews, PendingTaskHold) != nil {
		return nil
	}
	if _, awaiting := m.timers[TimerTurn]; awaiting {
		return nil
	}
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok {
		m.log.Info("supervise: no connection; the delivery waits for the shim's hello", "delivery", p.ID)
		return nil
	}
	drop, err := m.pendingDrop(ctx, *p)
	if err != nil {
		return err
	}
	says := true
	if drop == keepsTask {
		next, err := m.currentTaskText(ctx)
		if err != nil {
			return err
		}
		if says, err = m.currentNews(ctx, next); err != nil {
			return err
		}
	}
	if drop != keepsTask || !says {
		switch drop {
		case dropWaitReplaced:
			m.log.Info("supervise: the wait-time task's declaration, session or run changed; dropped without delivery", "delivery", p.ID, "wait", p.WaitID)
		case dropUpdateAsk:
			round, _ := updateRoundOf(p.ID)
			m.log.Info("supervise: this task is an ask an older daemon queued for an update round; it is dropped and never sent",
				"delivery", p.ID, "asked", round, "round", m.claim.UpdateRound, "left", m.claim.UpdateLeftRound)
		case dropSpentRelaunch:
			m.log.Info("supervise: the daemon's own delivery of a relaunch's record has nothing to say, since that record no longer tells; it is dropped rather than sent",
				"delivery", p.ID, "cause", m.claim.EndedWork.Cause, "ended", m.claim.EndedWork.Generation, "toldBy", m.claim.EndedWork.ToldBy)
		case dropLookEnded:
			m.log.Info("supervise: the production check look this task was queued for no longer holds; it is dropped rather than sent",
				"delivery", p.ID, "issue", m.claim.Issue, "look", p.CheckLook.Look)
		case dropRetroWakeTaken:
			m.log.Info("supervise: this task is a retro's wake of the tree root's architect, and its tree takes that wake no more (it runs again, or the hour after its last retro after a close ended has passed); it is dropped rather than sent",
				"delivery", p.ID, "issue", m.claim.Issue)
		case dropRetroTaskLeft:
			m.log.Info("supervise: this task is the task of a retro of no phase that no longer holds (its retro ended by its report, its bound, a todo, the merger's return, or a next change's start); it is dropped rather than sent",
				"delivery", p.ID, "issue", m.claim.Issue, "run", p.RetroRun)
		case dropPhaseLeft:
			m.log.Info("supervise: the issue has left the phase, run or entry this task was queued for; it is dropped rather than sent",
				"delivery", p.ID, "issue", m.claim.Issue, "queuedFor", p.Phase, "entry", p.Entry)
		default:
			m.log.Info("supervise: this task was queued for news of the approved design and none of it stands now; it is retired rather than sent",
				"delivery", p.ID, "issue", m.claim.Issue)
		}
		if err := m.retirePending(ctx); err != nil {
			return err
		}
		if err := m.answerAskFirstAfterDrop(ctx); err != nil {
			return err
		}
		return m.relaunchAfterDrop(ctx)
	}
	if err := m.holdRecorded(ctx, m.claim.Session, m.claim.SessionFile); err != nil {
		var refusal claim.Refusal
		switch {
		case !errors.As(err, &refusal):
			m.logStoreFailure(ctx, err, slog.LevelWarn, sendHoldUnanswered, "delivery", p.ID)
		case m.unheldDelivery != p.ID:
			m.unheldDelivery = p.ID
			m.log.Error("supervise: this claim records a session it does not hold, so no task is sent to its process; the task waits until the claim holds it: an operator gives the claim a new session, or records it as the rightful holder of a name held for none",
				"delivery", p.ID, "session", m.claim.Session, "error", err)
		}
		return nil
	}
	if m.asksRoot(*p) {
		m.askFirst = false
		hears, err := m.rootHears(ctx, *p)
		if err != nil {
			return err
		}
		if !hears {
			m.log.Info("supervise: the root of this task's tree has no architect to hear it; the task stays pending",
				"delivery", p.ID, "issue", m.claim.Issue, "run", p.Generation)
			return nil
		}
		sends, err := m.currentRootTask(ctx)
		if err != nil {
			return err
		}
		if !sends {
			return m.relaunchAfterDrop(ctx)
		}
		return take(ctx, conn)
	}
	askAgent := m.askFirst && !m.askFirstNeverTakes(*p)
	m.askFirst = false
	if askAgent {
		if streaming, _ := m.streaming(ctx, conn); streaming {
			if m.gitHubDeliveryWasNotIssued(p) {
				if err := m.recordAgentTurn(ctx, "supervise: the agent is in a turn of its own; the GitHub role of its waiting task was not delivered"); err != nil {
					return err
				}
				return m.restoreGitHubRole(ctx)
			}
			m.claim.State = StateWorking
			m.startTurn(p.ID)
			m.log.Info("supervise: the agent is in a turn; confirming the delivery an earlier daemon sent", "delivery", p.ID)
			news, _ := m.turnAnswers(ctx)
			return m.confirmByQuestion(ctx, news)
		}
	}
	if len(p.Resume) > 0 {
		sends, err := m.currentRootTask(ctx)
		if err != nil || !sends {
			return err
		}
	}
	if m.deps.WaitHolds != nil {
		holds, err := m.deps.WaitHolds(ctx, m.claim, *p)
		if err != nil || holds {
			return err
		}
	}
	return take(ctx, conn)
}

var (
	sendHoldUnanswered = storeFailureLines{
		failed:  "supervise: the store did not answer whether this claim holds its session; the task waits",
		stopped: "supervise: the daemon's stop cut short the hold of this claim's session; the task waits, and the claim's next decision asks again",
	}
)

type taskDrop int

const (
	keepsTask taskDrop = iota
	dropUpdateAsk
	dropSpentRelaunch
	dropPhaseLeft
	dropLookEnded
	dropRetroWakeTaken
	dropRetroTaskLeft
	dropWaitReplaced
)

func (m *Machine) pendingDrop(ctx context.Context, p Delivery) (taskDrop, error) {
	if p.UpdateAsk() {
		return dropUpdateAsk, nil
	}
	if p.Relaunch() && !m.claim.EndedWork.Tells() {
		return dropSpentRelaunch, nil
	}
	if p.WaitID != "" && m.deps.WaitTaskCurrent != nil {
		current, err := m.deps.WaitTaskCurrent(ctx, m.claim, p.WaitID)
		if err != nil {
			return keepsTask, err
		}
		if !current {
			return dropWaitReplaced, nil
		}
	}
	drop, err := m.deadPendingDrop(ctx, p)
	if err != nil || drop != keepsTask {
		return drop, err
	}
	var holds bool
	if p.RetroWake() {
		if holds, err = m.retroWakeHolds(ctx); err != nil {
			return keepsTask, err
		}
		if !holds {
			return dropRetroWakeTaken, nil
		}
	}
	if p.RetroRun > 0 {
		if holds, err = m.retroAfterCloseHolds(ctx, p); err != nil {
			return keepsTask, err
		}
		if !holds {
			return dropRetroTaskLeft, nil
		}
	}
	return keepsTask, nil
}

// DeliveryHolds says why the task of request no longer holds, by the rules that drop the claim's pending task before
// its send, or "" when it holds. With compose, a task that holds comes back with the plan's text and the working copy as
// they are now.
func (m *Machine) DeliveryHolds(ctx context.Context, request RequestDeliver, compose bool) (Delivery, string, error) {
	if !m.mu.TryLock() {
		return Delivery{}, "", ErrMachineBusy
	}
	defer m.mu.Unlock()
	d := request.delivery(request.ID, m.claim.otherRole(request.Role), m.deps.Clock.Now())
	drop, err := m.pendingDrop(ctx, d)
	if err != nil || drop != keepsTask {
		return Delivery{}, dropWhy[drop], err
	}
	if !compose {
		return d, "", nil
	}
	if d.Task, d.News, err = m.taskTextNow(ctx, d); err == nil {
		d.Task, d.News, err = m.workingCopyNow(ctx, d)
	}
	return d, "", err
}

var dropWhy = map[taskDrop]string{
	dropUpdateAsk:      "it asks for an update round",
	dropSpentRelaunch:  "the relaunch's record it tells no longer tells",
	dropPhaseLeft:      "the issue left the phase, run or entry it was written for",
	dropLookEnded:      "the production check look it was written for no longer holds",
	dropRetroWakeTaken: "its tree takes a retro's wake no more",
	dropRetroTaskLeft:  "the retro it was written for no longer holds",
	dropWaitReplaced:   "the declaration, session or run of the wait it was written for changed",
}

func (m *Machine) deadPendingDrop(ctx context.Context, p Delivery) (taskDrop, error) {
	holds, err := m.stepStands(ctx, p)
	if err != nil {
		return keepsTask, err
	}
	if !holds {
		return dropPhaseLeft, nil
	}
	if holds, err = m.lookHolds(ctx, p); err != nil {
		return keepsTask, err
	}
	if !holds {
		return dropLookEnded, nil
	}
	return keepsTask, nil
}

func (m *Machine) asksRoot(d Delivery) bool {
	return m.deps.RootHears != nil && d.Phase == "" && d.Generation != 0 && m.claim.treeRoot()
}

func unsentNews(d Delivery) bool { return len(d.News) > 0 && len(d.Carried) == 0 }

func unsentStart(d Delivery, role claim.Role) bool {
	return d.HasBranchStart(role) && d.DeliveredAt.IsZero()
}

func unacknowledgedLook(d Delivery) bool { return d.CheckLook.Look > 0 && d.DeliveredAt.IsZero() }

func (m *Machine) askFirstNeverTakes(d Delivery) bool {
	return m.asksRoot(d) || unsentNews(d) || unsentStart(d, m.claim.Role) || unacknowledgedLook(d) || (d.Phase != "" && d.DeliveredAt.IsZero())
}

func (m *Machine) rootHears(ctx context.Context, d Delivery) (bool, error) {
	if !m.asksRoot(d) {
		return true, nil
	}
	hears, err := m.deps.RootHears(ctx, m.claim, d)
	if err != nil {
		return false, fmt.Errorf("read whether the root of %s has an architect to hear its task: %w", m.claim.Token, err)
	}
	return hears, nil
}

func (m *Machine) currentRootTask(ctx context.Context) (bool, error) {
	p := m.claim.Pending
	if m.deps.RootTask == nil {
		return true, nil
	}
	task, kept, news, err := m.deps.RootTask(ctx, m.claim, *p)
	if err != nil {
		return false, fmt.Errorf("read what the task held for %s says now: %w", m.claim.Token, err)
	}
	if task == p.Task && bytes.Equal(kept, p.Kept) && bytes.Equal(news, p.News) {
		return true, nil
	}
	if task == "" {
		m.log.Info("supervise: nothing this held task named is this tree's to tell now; it is retired rather than sent",
			"delivery", p.ID, "issue", m.claim.Issue, "run", p.Generation)
		return false, m.retirePending(ctx)
	}
	if err := m.rewritePending(ctx, task, kept, news); err != nil {
		return false, err
	}
	if len(p.Resume) > 0 {
		m.log.Info("supervise: the resume task is written from the record as it stands at this send",
			"delivery", p.ID, "issue", m.claim.Issue, "run", p.Generation)
		return true, nil
	}
	m.log.Info("supervise: this held task is written again as the record stands at this send, without any item that is no longer this tree's to tell now",
		"delivery", p.ID, "issue", m.claim.Issue, "run", p.Generation)
	return true, nil
}

func (m *Machine) rewritePending(ctx context.Context, task string, kept, news []byte) error {
	next := *m.claim.Pending
	next.Task, next.Kept, next.News = task, kept, news
	err := m.putDelivery(ctx, next)
	if m.saved(m.writeFailed("PutDelivery", err)) != nil {
		return err
	}
	*m.claim.Pending = next
	return nil
}

func (m *Machine) currentTaskText(ctx context.Context) (Delivery, error) {
	p := m.claim.Pending
	task, news, err := m.taskTextNow(ctx, *p)
	if err != nil {
		return Delivery{}, err
	}
	if task == p.Task && bytes.Equal(news, p.News) {
		return *p, nil
	}
	m.log.Info("supervise: a later version of the plan changed the text of this held task's task; the task is sent with it",
		"delivery", p.ID, "issue", m.claim.Issue, "phase", p.Phase, "run", p.Generation, "retroRun", p.RetroRun)
	if len(p.News) > 0 {
		next := *p
		next.Task, next.News = task, news
		return next, nil
	}
	if err := m.rewritePending(ctx, task, p.Kept, news); err != nil {
		return Delivery{}, err
	}
	return *m.claim.Pending, nil
}

func (m *Machine) taskTextNow(ctx context.Context, d Delivery) (string, []byte, error) {
	if m.deps.TaskText == nil || (d.RetroRun == 0 && (d.Phase == "" || d.Generation == 0)) {
		return d.Task, d.News, nil
	}
	task, news, err := m.deps.TaskText(ctx, m.claim, d)
	if err != nil {
		return "", nil, fmt.Errorf("read the text of the task of %s's held task now: %w", m.claim.Token, err)
	}
	return task, news, nil
}

func (m *Machine) workingCopyNow(ctx context.Context, d Delivery) (string, []byte, error) {
	if m.deps.WorkingCopy == nil || (d.Phase == "" && d.RetroRun == 0) || d.NewsOnly {
		return d.Task, d.News, nil
	}
	task, news, err := m.deps.WorkingCopy(ctx, m.claim, d)
	if err != nil {
		return "", nil, fmt.Errorf("write again the working copy line of the task held for %s: %w", m.claim.Token, err)
	}
	return task, news, nil
}

func (m *Machine) currentNews(ctx context.Context, d Delivery) (bool, error) {
	p := m.claim.Pending
	if m.deps.DesignNews == nil || len(d.News) == 0 || len(d.Resume) > 0 {
		return true, nil
	}
	task, news, err := m.deps.DesignNews(ctx, m.claim, d)
	if err != nil {
		return false, fmt.Errorf("read what the news task held for %s says now: %w", m.claim.Token, err)
	}
	if task == "" {
		return false, nil
	}
	if task == p.Task && bytes.Equal(news, p.News) {
		return true, nil
	}
	if err := m.rewritePending(ctx, task, p.Kept, news); err != nil {
		return false, err
	}
	m.log.Info("supervise: the news this task carries was read again from the record; the task is sent as it reads now",
		"delivery", p.ID, "issue", m.claim.Issue)
	return true, nil
}

func (m *Machine) answerAskFirstAfterDrop(ctx context.Context) error {
	if !m.askFirst || m.claim.Pending != nil {
		return nil
	}
	if state := m.claim.State; state != StateReady && state != StateIdle {
		return nil
	}
	m.askFirst = false
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok {
		return nil
	}
	if streaming, _ := m.streaming(ctx, conn); !streaming {
		return nil
	}
	m.log.Info("supervise: the agent is in a turn of its own after its task was dropped")
	m.claim.State = StateWorking
	m.startTurn("")
	return m.persist(ctx)
}

func (m *Machine) dropPending(ctx context.Context) error {
	if err := m.retirePending(ctx); err != nil {
		return err
	}
	return m.answerAskFirstAfterDrop(ctx)
}

var ErrTaskSending = wait.New("the task is on its way to the agent")

func (m *Machine) AskExactTask(ctx context.Context, asker Claim, id string, launch claim.TaskLaunch, askerGone func() bool) (AskedTask, error) {
	m.mu.Lock()
	defer m.unlock()
	p := m.claim.Pending
	if askerMoved(m.claim, asker) || p == nil || p.ID != id || p.TaskLaunch == nil || *p.TaskLaunch != launch ||
		!p.ConfirmedAt.IsZero() || m.send != nil || m.awaitsResult() || m.waitsForProviderError(id) || askerGone() || m.waitsForTaskGitHubRole(p) ||
		(m.claim.State != StateReady && m.claim.State != StateIdle) {
		return AskedTask{}, nil
	}
	if m.claim.Role != claim.RoleController {
		conn, ok := m.deps.Conns.Conn(m.claim.Token)
		if !ok {
			// A task that takes no role step is answered with no connection to the shim, as main answers it.
			if m.hasGitHubEnrollmentRoute() && p.assignsGitHubRole() {
				return AskedTask{}, nil
			}
		} else if err := m.startGitHubDelivery(ctx, conn, p); err != nil {
			return AskedTask{}, err
		}
	}
	if err := m.markGitHubRoleAsked(ctx, id); err != nil {
		return AskedTask{}, err
	}
	m.asked = askedTask{delivery: id}
	return AskedTask{Task: p.Task, DeliveryID: id}, nil
}

func (m *Machine) waitsForTaskGitHubRole(d *Delivery) bool {
	return d.TaskLaunch != nil && d.GitHubLeaseRole == "" && m.hasGitHubEnrollmentRoute()
}

func (m *Machine) sentOut(d Delivery) bool {
	return !d.ConfirmedAt.IsZero() || !d.DeliveredAt.IsZero() || m.send != nil || m.awaitsResult()
}

func (m *Machine) AdoptQueuedTaskDelivery(ctx context.Context, id string, request RequestDeliver, byCommand bool) error {
	m.mu.Lock()
	defer m.unlock()
	pending := m.claim.Pending
	if pending == nil || pending.ID != id || request.Claim != m.claim.Token || request.TaskLaunch == nil {
		return ErrDeliveryPending
	}
	adopted := pending.TaskLaunch != nil
	if adopted && (*pending.TaskLaunch != *request.TaskLaunch || pending.TaskLaunchProof != request.TaskLaunchProof) {
		return ErrDeliveryPending
	}
	sent := m.sentOut(*pending)
	if adopted && (sent || pending.Task == request.Task) {
		return nil
	}
	if sent {
		return ErrDeliveryPending
	}
	if byCommand {
		return m.retirePending(ctx)
	}
	launch := *request.TaskLaunch
	role := pending.Role
	if request.Role != "" {
		role = m.claim.otherRole(request.Role)
	}
	next := Delivery{ID: id, Role: role, GitHubLeaseRole: request.GitHubLeaseRole, QueuedAt: pending.QueuedAt,
		Task: request.Task, PlanTask: request.PlanTask, Kept: pending.Kept, News: pending.News,
		TaskLaunch: &launch, TaskLaunchProof: request.TaskLaunchProof}
	if err := m.putDelivery(ctx, next); err != nil {
		return err
	}
	m.claim.Pending = &next
	return nil
}

// BindTaskGitHubRole records the source role for a task delivery queued by an earlier daemon.
func (m *Machine) BindTaskGitHubRole(ctx context.Context, launch claim.TaskLaunch, proof claim.TaskLaunchProof, role claim.Role, lease string) error {
	m.mu.Lock()
	defer m.unlock()
	p := m.claim.Pending
	if p == nil || p.TaskLaunch == nil || *p.TaskLaunch != launch || p.TaskLaunchProof != proof || p.GitHubLeaseRole != "" {
		return nil
	}
	next := *p
	next.Role, next.GitHubLeaseRole = m.claim.otherRole(role), lease
	if err := m.putDelivery(ctx, next); err != nil {
		return err
	}
	m.claim.Pending = &next
	if m.hasGitHubEnrollmentRoute() && m.claim.State == StateWorking && !next.ConfirmedAt.IsZero() {
		if err := m.wantGitHubRole(ctx, &next); err != nil {
			return err
		}
		return m.restoreGitHubRole(ctx)
	}
	return nil
}

func (m *Machine) DropTaskDelivery(ctx context.Context, launch claim.TaskLaunch) error {
	return m.dropTaskDelivery(ctx, launch, nil, false)
}

func (m *Machine) DropBoundTaskDelivery(ctx context.Context, launch claim.TaskLaunch, proof claim.TaskLaunchProof) error {
	return m.dropTaskDelivery(ctx, launch, &proof, false)
}

// DropSettledTaskDelivery drops the launch's delivery once Dispatch holds its task's report, but not
// while the claim still owes the result of the prompt that carried it (resultPending): that result marks
// the delivery ran (promptResulted, markDeliveryRan), and a drop before it leaves the mark no row, so the
// mark is lost without a word (markDeliveryRan takes ErrNoSuchDelivery as done).
func (m *Machine) DropSettledTaskDelivery(ctx context.Context, launch claim.TaskLaunch) error {
	return m.dropTaskDelivery(ctx, launch, nil, true)
}

func (m *Machine) dropTaskDelivery(ctx context.Context, launch claim.TaskLaunch, proof *claim.TaskLaunchProof, settled bool) error {
	m.mu.Lock()
	defer m.unlock()
	if p := m.claim.Pending; p == nil || p.TaskLaunch == nil || *p.TaskLaunch != launch || proof != nil && p.TaskLaunchProof != *proof ||
		settled && m.resultPending() {
		return nil
	}
	return m.dropHeldTask(ctx)
}

// DropImportedTaskDelivery drops the pending delivery id where it names no task launch. The import of an
// issue's tasks names a delivery's launch in the store alone, so a claim loaded before the import holds the
// delivery without it, and DropTaskDelivery finds none. An agent that was sent the delivery keeps it until its
// turn ends, so it is not told the same task a second time. The end of that turn then reports the claim idle,
// since a retired delivery that names no launch otherwise tells the daemon nothing.
func (m *Machine) DropImportedTaskDelivery(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.unlock()
	if p := m.claim.Pending; p == nil || p.ID != id || p.TaskLaunch != nil {
		return nil
	}
	if m.claim.State == StateWorking || m.resultPending() {
		m.passedTask = id
		return nil
	}
	return m.dropHeldTask(ctx)
}

func (m *Machine) dropHeldTask(ctx context.Context) error {
	m.forgetSend()
	m.forgetOutstanding()
	m.asked = askedTask{}
	m.disarm(TimerTurn)
	return m.retirePending(ctx)
}

func (m *Machine) RetireStoppedTask(ctx context.Context, p phase.Phase, generation uint64, entry int64) (bool, error) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "RetireStoppedTask"
	if err := m.rereadWait(); err != nil {
		return false, err
	}
	if d := m.askRetired; d != nil && m.claim.RecordedSessionBackend() == runtime.BackendCodex &&
		HoldsTaskOf(&d.Delivery, generation, p) && (entry <= 0 || d.Entry <= entry) {
		m.askRetired = nil
	}
	d := m.claim.Pending
	if d == nil || d.Phase == "" || d.Phase != p || d.Generation != generation || (entry > 0 && d.Entry > entry) {
		return false, nil
	}
	if m.send != nil {
		return false, ErrTaskSending
	}
	m.log.Info("supervise: the workflow stopped the phase this task was queued for; it is retired rather than kept",
		"delivery", d.ID, "issue", m.claim.Issue, "phase", p, "entry", d.Entry, "confirmed", !d.ConfirmedAt.IsZero(),
		"outstanding", m.outstanding)
	m.untellInFlight()
	if err := m.retirePending(ctx); err != nil {
		return false, err
	}
	m.disarm(TimerTurn)
	if err := m.answerAskFirstAfterDrop(ctx); err != nil {
		return true, err
	}
	return true, m.relaunchAfterDrop(ctx)
}

func (m *Machine) RetireLookTask(ctx context.Context, look CheckLook, reported bool) (bool, error) {
	m.mu.Lock()
	defer m.unlock()
	if m.evicted.Load() {
		return false, ErrEvicted
	}
	m.section = "RetireLookTask"

	retire := false
	if d := m.claim.Pending; d != nil && d.CheckLook.same(look) && d.ConfirmedAt.IsZero() {
		holds, err := m.lookHolds(ctx, *d)
		if err != nil {
			return false, err
		}
		if !holds {
			if m.send != nil {
				return false, ErrTaskSending
			}
			retire = true
		}
	}

	claimChanged := false
	if reported {
		if look.newerThan(m.claim.ServingCheckLook) {
			m.claim.ServingCheckLook = look
			claimChanged = true
		}
		before := m.claim.Budgets
		m.claim.Budgets.PromptFailures, m.claim.Budgets.PromptRetires = 0, 0
		if m.claim.Budgets != before {
			claimChanged = true
		}
	}

	if !retire {
		if claimChanged {
			return false, m.persist(ctx)
		}
		return false, nil
	}

	d := m.claim.Pending
	m.log.Info("supervise: the production check look this task was queued for ended; it is retired rather than kept",
		"delivery", d.ID, "issue", m.claim.Issue, "look", look.Look, "reported", reported, "outstanding", m.outstanding)
	retired, err := m.retireEndedTask(ctx)
	if err != nil {
		if !retired && claimChanged {
			m.oweWrite("RetireDelivery", err)
		}
		return retired, err
	}
	return true, m.relaunchAfterDrop(ctx)
}

func (m *Machine) retireEndedTask(ctx context.Context) (retired bool, err error) {
	if err := m.retirePending(ctx); err != nil {
		return false, err
	}
	m.disarm(TimerTurn)
	m.answeredBusy = ""
	return true, m.answerAskFirstAfterDrop(ctx)
}

func (m *Machine) relaunchAfterDrop(ctx context.Context) error {
	if err := m.queueRelaunch(ctx); err != nil {
		return err
	}
	return m.sendPending(ctx)
}

func (m *Machine) stepStands(ctx context.Context, d Delivery) (bool, error) {
	if m.deps.StepStands == nil || d.Phase == "" {
		return true, nil
	}
	stands, err := m.deps.StepStands(ctx, m.claim, d)
	if err != nil {
		return false, fmt.Errorf("read whether the step of %s's task stands: %w", m.claim.Token, err)
	}
	return stands, nil
}

func (m *Machine) lookHolds(ctx context.Context, d Delivery) (bool, error) {
	if m.deps.LookHolds == nil || d.CheckLook.Look <= 0 {
		return true, nil
	}
	if d.LookID == "" {
		return false, nil
	}
	holds, err := m.deps.LookHolds(ctx, m.claim.Issue, m.claim.Role, d.CheckLook, d.LookID)
	if err != nil {
		return false, fmt.Errorf("read the production check look of %s: %w", m.claim.Token, err)
	}
	return holds, nil
}

func (m *Machine) retroWakeHolds(ctx context.Context) (bool, error) {
	if m.deps.RetroWakeHolds == nil {
		return true, nil
	}
	holds, err := m.deps.RetroWakeHolds(ctx, m.claim.Issue)
	if err != nil {
		return false, fmt.Errorf("read whether the tree of %s takes a retro's wake: %w", m.claim.Token, err)
	}
	return holds, nil
}

func (m *Machine) retroAfterCloseHolds(ctx context.Context, d Delivery) (bool, error) {
	if m.deps.RetroAfterCloseHolds == nil {
		return true, nil
	}
	holds, err := m.deps.RetroAfterCloseHolds(ctx, m.claim, d)
	if err != nil {
		return false, fmt.Errorf("read whether the retro of no phase of run %d of %s is open: %w", d.RetroRun, m.claim.Token, err)
	}
	return holds, nil
}

func (m *Machine) retirePending(ctx context.Context) error {
	return m.retirePendingWithCompletion(ctx, false, false)
}

func (m *Machine) retirePendingWithCompletion(ctx context.Context, completed, turnSettled bool) error {
	p := m.claim.Pending
	m.disarm(TimerPromptRetry)
	retired := m.stored()
	if role := retired.GitHubRole.Pending; role != nil && role.ID == p.ID && !p.ConfirmedAt.IsZero() {
		retired.GitHubRole = role.Role
	}
	var completion PhaseCompletion
	if completed && p.PhaseAssignment {
		completion = PhaseCompletion{Session: m.claim.Session, Generation: p.Generation, Phase: p.Phase,
			PlanTask: p.PlanTask, Entry: p.PhaseAssignmentEntry, Revision: p.PhaseAssignmentRevision}
		if completion.Matches(retired.Session, p.Generation, p.Phase, p.PlanTask, p.PhaseAssignmentEntry, m.claim.WorkRevision) {
			retired.CompletedPhase = completion
			retired.CompletionWrite = completion
		} else {
			completion = PhaseCompletion{}
		}
	}
	other := retired.RoleEntries[p.Role]
	switch {
	case !p.ConfirmedAt.IsZero() && p.Role != "":
		retired.ServingGeneration, retired.ServingCheckLook, retired.ServingRetroRun =
			m.claim.ServingRun(), m.claim.ServingCheck(), m.claim.ServingRetro()
		if served := m.claim.ServingEntry(p.Role); served != other.Served {
			retired.RoleEntries = retired.RoleEntries.with(p.Role, RoleEntry{Given: other.Given, Served: served})
		}
	case !p.ConfirmedAt.IsZero():
		retired.ServingGeneration, retired.ServedEntry, retired.ServingCheckLook, retired.ServingRetroRun =
			m.claim.ServingRun(), m.claim.ServingEntry(p.Role), m.claim.ServingCheck(), m.claim.ServingRetro()
	case p.Entry != 0 && p.Role != "" && p.Entry == other.Given:
		retired.RoleEntries = retired.RoleEntries.with(p.Role, RoleEntry{Given: other.Served, Served: other.Served})
	case p.Entry != 0 && p.Role == "" && p.Entry == m.claim.GivenEntry:
		retired.GivenEntry = retired.ServedEntry
	}
	retired.Budgets.Deaths = 0
	retired.EndedWork.SentAgain = ""
	err := m.writeClaim(ctx, func(ctx context.Context) (bool, error) {
		return m.deps.Store.RetireDelivery(ctx, retired, p.ID)
	})
	if errors.Is(err, ErrOtherDelivery) {
		m.unsaved = true
		return err
	}
	if err != nil && !errors.Is(err, ErrNoSuchDelivery) && m.sortWriteFailure("RetireDelivery", err) == WriteRefused {
		m.recorded(ctx, err)
		return err
	}
	if err != nil {
		retired.CompletedPhase = m.claim.CompletedPhase
	}
	writtenWork := retired.WorkAdvance
	retired.WorkAdvance, retired.ClearedAtEpoch = WorkAdvance{}, 0
	retired.CompletionWrite = PhaseCompletion{}
	retired.Over = m.claim.Over
	if p.ID == m.askConfirmed {
		codex := m.claim.RecordedSessionBackend() == runtime.BackendCodex
		if turnSettled || !codex {
			m.askRetired = &retiredAsk{Delivery: *p}
			if codex {
				m.askRetired.expires = m.deps.Clock.Now().Add(codexCarriedOutcomeWindow)
			}
		}
		m.askConfirmed = ""
	}
	m.claim, m.unsaved = retired, false
	if m.deps.DeliveryHoldEnds != nil {
		m.deps.DeliveryHoldEnds(m.claim, PendingTaskHold)
	}
	if err == nil {
		m.confirmWork(writtenWork)
	}
	m.completedTask = ""
	m.forgetOutstanding()
	m.clearRestoredDoubt()
	switch {
	case errors.Is(err, ErrNoSuchDelivery):
		m.log.Warn("supervise: the store holds no such delivery; the refusal is of a retirement it has already made",
			"delivery", p.ID, "error", err)
		m.oweWrite("RetireDelivery", err)
		m.recorded(ctx, err)
		return nil
	case err != nil:
		m.oweWrite("RetireDelivery", err)
		m.owedWrite.completion = completion
		m.owedWrite.retire = p.ID
		m.recorded(ctx, err)
		return err
	}
	m.retirementLanded(ctx, retired.State)
	if m.claim.GitHubRole.Pending != nil {
		if err := m.restoreGitHubRole(ctx); err != nil {
			m.log.Warn("supervise: restore the GitHub role after retiring the delivery", "delivery", p.ID, "error", err)
		}
	}
	return nil
}

func (m *Machine) retirementLanded(ctx context.Context, state ClaimState) {
	m.rowWritten(state)
	if m.owedWrite != nil {
		m.owedWrite.retire = ""
	}
	m.settleOwedWrite(ctx, "RetireDelivery")
	m.recorded(ctx, nil)
	if state == StateIdle && m.claim.ServedEntry > 0 && claim.IsTreeArchitect(m.claim.Role, m.claim.Issue, m.claim.Tree) {
		m.report(m.current(), state)
	}
}

func (m *Machine) saved(err error) error {
	m.unsaved = err != nil
	return err
}

func (m *Machine) putPending(ctx context.Context) error {
	return m.saved(m.writeFailed("PutDelivery", m.putDelivery(ctx, *m.claim.Pending)))
}

func (m *Machine) streaming(ctx context.Context, conn runtime.Conn) (streaming, answered bool) {
	asking, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
	defer cancel()
	state, err := conn.GetState(asking)
	if err != nil {
		m.log.Warn("supervise: the agent could not say whether it is in a turn", "error", err)
		return false, false
	}
	return state.IsStreaming, true
}

var sendUnstored = storeFailureLines{
	failed:  "supervise: the daemon's store did not record the send before its prompt; the prompt was not sent and the delivery waits",
	stopped: "supervise: the daemon's stop cut short the record of the send before its prompt; the prompt was not sent and the delivery waits",
}

func (m *Machine) startSend(ctx context.Context, conn runtime.Conn) error {
	if m.claim.Pending.TaskLaunch == nil {
		if err := m.currentWorkingCopy(ctx); err != nil {
			return err
		}
	}
	d := *m.claim.Pending
	token, generation := m.claim.Token, m.claim.Generation
	prompted := runtime.NewSend(d.ID)
	prompted.TaskLaunch = d.TaskLaunch
	live := m.issued
	m.issued = m.issuedWith(d.ID, prompted.ID, generation)
	if err := m.putPending(ctx); err != nil {
		m.issued = live
		m.logStoreFailure(ctx, err, slog.LevelWarn, sendUnstored, "delivery", d.ID, "send", prompted.ID)
		return nil
	}
	prompt := m.composePrompt(d)
	if d.TaskLaunch == nil && m.deps.ReportTaskText != nil {
		prompt += m.deps.ReportTaskText(ctx, m.claim, d)
	}
	recordsPrompt := m.recordsWorkerEvents() && m.claim.Session != ""
	var workerEvent workerevent.Event
	if recordsPrompt {
		m.rememberSend(recordedSend{id: prompted.ID, session: m.claim.Session})
		workerEvent = m.promptEvent(d, prompted)
	}
	if p := m.claim.Pending; p != nil && p.ID == d.ID {
		p.Prompted = true
	}
	send := &sending{id: d.ID, request: prompted.ID, generation: generation}
	m.send, m.lastSend, m.helloDuringSend, m.heldSend, m.replaced, m.refusedEarly = send, send, false, "", "", nil
	m.shimCopy.wrote(d.ID, generation, d.News)
	if seq := conn.Sequence(); seq > m.sentThrough {
		m.sentThrough = seq
	}
	m.goroutines++
	go func() {
		working := m.worker()
		var err error
		if m.answeredBeforePrompt(send) {
			err = errSendAnswered
		}
		if err == nil && recordsPrompt {
			written := m.writePromptEvent(working, workerEvent, d, prompt)
			switch {
			case m.answeredBeforePrompt(send):
				err = errSendAnswered
				if written == nil {
					m.recordPromptResult(working, workerEvent, err)
				}
			case written != nil:
				err = fmt.Errorf("%w: record the prompt of send %s: %w", runtime.ErrWorkerEventUnavailable, prompted.ID, written)
			}
		}
		if err == nil {
			sending, cancel := context.WithTimeout(working, m.deps.Timeouts.RPC)
			err = conn.Prompt(sending, prompted, prompt)
			cancel()
			if recordsPrompt {
				m.mu.Lock()
				m.sendAnswered(prompted.ID, err)
				m.mu.Unlock()
				m.recordPromptResult(working, workerEvent, err)
			}
		}
		if m.sendAsked != nil {
			m.sendAsked()
		}
		var ev Event = PromptAcked{Claim: token, Generation: generation, DeliveryID: d.ID, SendID: prompted.ID, send: send}
		if err != nil {
			ev = PromptRefused{Claim: token, Generation: generation, DeliveryID: d.ID, SendID: prompted.ID, Err: err, send: send}
		}
		if handleErr := m.Handle(working, ev); handleErr != nil {
			m.log.Log(working, DecisionErrorLevel(handleErr), "supervise: prompt outcome", "delivery", d.ID, "error", handleErr)
		}
		m.finishGoroutine()
	}()
	return nil
}

func (m *Machine) composePrompt(d Delivery) string {
	prompt, carried := d.message(m.claim, m.deps.CommentReviews)
	m.carried.abandoned = m.carried.abandoned || carried.abandoned
	m.carried.ended = m.carried.ended || carried.ended
	return prompt
}

var errSendAnswered = errors.New("an answer of the task reached the send before its prompt was written, so the prompt was not sent")

func (m *Machine) answeredBeforePrompt(send *sending) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !send.resulted {
		return false
	}
	m.log.Info("supervise: an answer of the task reached its send before the prompt was written; the prompt is not sent",
		"delivery", send.id)
	return true
}

func (m *Machine) currentWorkingCopy(ctx context.Context) error {
	p := m.claim.Pending
	task, news, err := m.workingCopyNow(ctx, *p)
	if err != nil {
		return err
	}
	if task == p.Task && bytes.Equal(news, p.News) {
		return nil
	}
	if err := m.rewritePending(ctx, task, p.Kept, news); err != nil {
		return err
	}
	m.log.Info("supervise: the working copy this task names was written again for the process it goes to; the task is sent naming the workspace that process works",
		"delivery", p.ID, "issue", m.claim.Issue)
	return nil
}

type rolePhase struct {
	generation uint64
	entry      int64
	commits    bool
	read       bool
}

func (m *Machine) roleEntry() int64 {
	if p := m.claim.Pending; p != nil {
		return p.Entry
	}
	return 0
}

func (m *Machine) roleCommits(ctx context.Context) (bool, error) {
	entry := m.roleEntry()
	if kept := m.committing; kept.read && kept.generation == m.claim.Generation && kept.entry == entry {
		return kept.commits, nil
	}
	reading, cancel := m.bounded(ctx)
	commits, err := m.deps.RoleCommits.InPhase(reading, m.claim.Issue, m.claim.Role)
	cancel()
	if err != nil {
		return false, fmt.Errorf("whether the %s commits in its phase on %s: %w", m.claim.Role, m.claim.Issue, err)
	}
	m.committing = rolePhase{generation: m.claim.Generation, entry: entry, commits: commits, read: true}
	return commits, nil
}

func (m *Machine) reviewsRecordedHead(ctx context.Context) (bool, error) {
	commits, err := m.roleCommits(ctx)
	if err != nil {
		return false, err
	}
	if !plan.ReviewWorker(m.claim.Role, commits) {
		return false, nil
	}
	c := m.claim
	if m.deps.TaskProcessHeld == nil || c.Locator == nil ||
		(c.Pending != nil && c.Pending.TaskLaunch == nil && !c.Pending.Relaunch()) {
		return true, nil
	}
	held, err := m.deps.TaskProcessHeld(ctx, c)
	return !held && err == nil, err
}

func (m *Machine) confirmCarrying(ctx context.Context, news []byte) error {
	p := m.claim.Pending
	p.ConfirmedAt = m.deps.Clock.Now()
	p.credit(news)
	m.claim.Handshake = m.claim.Handshake.confirmed(*p)
	m.disarm(TimerTurn)
	m.askFirst = false
	m.clearRestoredDoubt()
	m.claim.Budgets.PromptFailures, m.claim.Budgets.PromptRetires = 0, 0
	p.SendFailures, p.LastSendFailureAt, p.LastSendError = 0, time.Time{}, ""
	if a := &m.claim.Abandoned; m.carried.abandoned && a.Tells() {
		a.Told, a.ToldBy = true, p.ID
		m.log.Info("supervise: a turn took the prompt that told the agent of the session its claim abandoned",
			"delivery", p.ID, "session", a.Session)
	}
	if e := &m.claim.EndedWork; m.carried.ended && e.Tells() {
		e.Told, e.ToldBy = true, p.ID
		m.log.Info("supervise: a turn took the prompt that told the agent what its relaunch ended",
			"delivery", p.ID, "cause", e.Cause, "ended", e.Generation)
	}
	method := m.pendingWriteMethod()
	if err := m.saved(m.claimWriteFailed(method, m.putClaimAndPending(ctx))); err != nil {
		return err
	}
	if m.deps.TaskConfirmed != nil {
		m.deps.TaskConfirmed(m.current())
	}
	return nil
}

type turnBasis int

const (
	turnNone turnBasis = iota
	turnByPrompt
	turnBySend
	turnByTurnTimer
	turnByUnansweredPrompt
	turnByQuestion
	turnByAsk
)

func (m *Machine) turnAnswers(ctx context.Context) (news []byte, basis turnBasis) {
	p := m.claim.Pending
	switch {
	case p != nil && m.asked.delivery == p.ID:
		return bytes.Clone(m.asked.news), turnByAsk
	case m.awaitsResult():
		return m.turnNews(), turnByPrompt
	case m.sendUnanswered() && p != nil && m.send.id == p.ID:
		return m.creditNews(p), turnBySend
	case m.sendUnanswered():
		return nil, turnBySend
	}
	news = m.acknowledgedNews(p)
	if _, awaiting := m.timers[TimerTurn]; awaiting {
		return news, turnByTurnTimer
	}
	if p != nil && m.unansweredPrompt.delivery == p.ID {
		return news, turnByUnansweredPrompt
	}
	if m.askFirst && (p == nil || !m.askFirstNeverTakes(*p)) && !m.gitHubDeliveryWasNotIssued(p) {
		return news, turnByQuestion
	}
	return news, turnNone
}

func (m *Machine) acknowledgedNews(p *Delivery) []byte {
	if p == nil || len(p.Carried) == 0 {
		return nil
	}
	return m.creditNews(p)
}

func (m *Machine) confirmByQuestion(ctx context.Context, news []byte) error {
	return m.confirmInDoubt(ctx, news, doubtEventQuestion)
}

func (m *Machine) confirmInDoubt(ctx context.Context, news []byte, event string) error {
	err := m.confirmCarrying(ctx, news)
	if m.refusal == nil {
		m.doubtConfirmation(m.claim.Pending.ID, event)
	}
	return err
}

func (m *Machine) settle(ctx context.Context) error {
	if p := m.claim.Pending; m.endUnreported && p != nil && (p.TaskLaunch != nil || p.Relaunch() || p.ID == m.passedTask) {
		m.endWakes = true
	}
	if err := m.retireEndedDelivery(ctx); err != nil {
		return err
	}
	m.reportEnd()
	return nil
}

func (m *Machine) reportEnd() {
	if !m.endUnreported || m.claim.State != StateIdle || m.resultPending() || m.owedWrite != nil && m.owedWrite.retire != "" {
		return
	}
	wakes := m.endWakes || m.agentRun()
	if m.claim.Pending != nil && m.claim.Pending.TaskLaunch == nil && !m.agentRun() {
		return
	}
	m.endUnreported, m.endWakes = false, false
	if wakes {
		m.publish()
		m.report(m.current(), StateIdle)
	}
}

func (m *Machine) retireEndedDelivery(ctx context.Context) error {
	p := m.claim.Pending
	if p == nil {
		return nil
	}
	if m.unsaved {
		if err := m.saved(m.writeFailed(m.pendingWriteMethod(), m.putClaimAndPending(ctx))); err != nil {
			m.log.Warn("supervise: the pending delivery is still not written", "delivery", p.ID, "error", err)
			if m.refusal != nil {
				return err
			}
		}
	}
	if p.TaskLaunch != nil {
		return nil
	}
	turnOver := !p.ConfirmedAt.IsZero() && m.claim.State != StateWorking && !m.resultPending() && !m.podReplacementHolds()
	ended := m.endRetires != "" && p.ID == m.endRetires
	if !turnOver && !ended {
		if !p.ConfirmedAt.IsZero() || p.CheckLook.Look <= 0 || m.send != nil ||
			(m.claim.State != StateQueued && !IsGone(m.claim.State)) {
			return nil
		}
		holds, err := m.lookHolds(ctx, *p)
		if err != nil {
			return err
		}
		if holds {
			return nil
		}
	}
	completed := turnOver && !ended && p.Ran && m.completedTask == p.ID &&
		!IsGone(m.claim.State) && !m.claim.answeredOpenRound()
	if err := m.retirePendingWithCompletion(ctx, completed, turnOver && !ended); err != nil {
		return err
	}
	if ended {
		m.endRetires = ""
	}
	return nil
}

func (m *Machine) sendUnproven() bool {
	if !m.confirmationInDoubt() || m.acknowledgedPrompt() {
		return false
	}
	return m.awaitsResult() || (m.send != nil && m.send.id == m.claim.Pending.ID) || m.restoredDoubtStands()
}

func (m *Machine) promptFailed(ctx context.Context, o runtime.Outcome, read bool) error {
	err := m.takeBackPending(ctx, read)
	m.disownTurn()
	if err != nil {
		return err
	}
	return m.chargePrompt(ctx, o)
}

func (m *Machine) promptAnswered(ctx context.Context, read bool, why string, a taskAnswer) error {
	p := m.claim.Pending
	p.failedSend(m.deps.Clock.Now(), storetext.FarSideError(why))
	err := m.takeBackPending(ctx, read)
	m.disownTurn()
	return errors.Join(err, m.settleAnswer(ctx, a))
}

func (m *Machine) promptAnsweredBusy(ctx context.Context, a taskAnswer) error {
	err := m.takeBackPending(ctx, taskUnread)
	m.disownTurn()
	return errors.Join(err, m.recordBusyTurn(ctx), m.settleAnswer(ctx, a))
}

func (d *Delivery) failedSend(at time.Time, kept string) {
	d.SendFailures++
	d.LastSendFailureAt, d.LastSendError = at, kept
}

func interruptedTask(cause string) string {
	return relaunchSentence(EndedWork{Cause: cause, Turn: true, TaskTurn: true}, true) + "\n\n"
}

const sentAgainTask = "This task is sent to you again because the daemon wrongly read your process as ended; " +
	"your process did not end, so carry on from where your conversation stands.\n\n"

func (c Claim) sentAgain(d Delivery) bool {
	return c.EndedWork.SentAgain != "" && d.ID == c.EndedWork.SentAgain
}

func abandonedTask(c Claim, d *Delivery, last bool) string {
	if c.Role == claim.RoleController {
		return controllerAbandonedTask(c, last)
	}
	branch := ""
	if d == nil || d.RetroRun == 0 {
		branch = "your branch " + d.BranchOf(c.Issue) + " and "
	}
	read := fmt.Sprintf("read the issue, then %sthe handoff records its phases wrote on "+
		"the issue, which `dispatch handoff-read --issue %s --phase <word>` reads (%s)",
		branch, c.Issue, handoffWords())
	another := c.Abandoned.OfAnotherAgent(c.SessionAgent)
	var sentence string
	if another {
		sentence = fmt.Sprintf("You are a new agent on this step. The session this claim ran before this one, %q, was another "+
			"agent's, of an earlier step, and was left behind: %q. You start in a session of your own, and nothing of that "+
			"session is yours: what the earlier steps did is in what they pushed and committed and in what they reported. "+
			"Before you begin, %s.", c.Abandoned.Session, c.Abandoned.Why, read)
		if last {
			sentence += " Then do the task."
		}
	} else {
		sentence = fmt.Sprintf("The session this claim ran before this one, %q, was abandoned where it stood: %q. "+
			"This session is a new one: the turns, tool calls, subagents and background jobs of that session are "+
			"gone, and only what it pushed and committed survives. Before you repeat any of that work, %s, and "+
			"tell the architect your Legion addressing line names what you found, unless that is you or it names none.",
			c.Abandoned.Session, c.Abandoned.Why, read)
		if last {
			sentence += " Then continue the task."
		}
	}
	return sentence + "\n\n"
}

func controllerAbandonedTask(c Claim, last bool) string {
	sentence := fmt.Sprintf("The session this controller ran before this one, %q, was replaced by this one: %q. "+
		"This session is a new one: the turns, tool calls, subagents and background jobs of that session are "+
		"gone, and Envoy messages sent to that session may be lost, so read the daemon's state and the Dispatch "+
		"records your start procedure reads before you act on any of that session's work.",
		c.Abandoned.Session, c.Abandoned.Why)
	if last {
		sentence += " Then continue the task."
	}
	return sentence + "\n\n"
}

func handoffWords() string {
	names := make([]string, 0, len(phase.All))
	for _, p := range phase.All {
		if word, _, ok := phase.Handoff(p); ok {
			names = append(names, word)
		}
	}
	return strings.Join(names, ", ")
}

const outOfMemoryTask = outOfMemoryStatement + outOfMemoryGuidance

const (
	outOfMemoryStatement = "Your pod ran out of memory. Kubernetes ended the container that runs " +
		"every role of this issue, with the reason OOMKilled, and that end is what stopped your turn. "
	outOfMemoryGuidance = "The work that filled the pod can be another role's, not yours. Run a heavy build or a whole test " +
		"suite in CI or where your deployment's instructions say.\n\n"
)

func outOfMemoryNote(ended EndedWork) string {
	if ended.Death == runtime.DeathMemoryLimit {
		return outOfMemoryGuidance
	}
	return outOfMemoryTask
}

func (m *Machine) interrupted(ctx context.Context, why string, outOfMemory bool) error {
	_, err := m.takeBackInterrupted(ctx, why, outOfMemory)
	return err
}

func (m *Machine) takeBackInterrupted(ctx context.Context, why string, outOfMemory bool) (string, error) {
	p := m.claim.Pending
	if p == nil || p.ConfirmedAt.IsZero() {
		return "", nil
	}
	m.log.Warn("supervise: "+why+"; the task is taken back from that turn", "delivery", p.ID)
	next := *p
	next.ConfirmedAt, next.Interrupted, next.OutOfMemory = time.Time{}, true, outOfMemory
	next.credit(nil)
	doubt := m.confirmationInDoubt()
	untold := m.untellInFlight()
	stored := m.stored()
	e := &stored.EndedWork
	keptEarlier := e.Died && e.Generation == m.claim.Generation && e.Earlier != nil
	if keptEarlier {
		ran := m.ranTask == p.ID
		e.TookBack = next.ID
		e.TookBackEarlierTask = e.Earlier.TaskTurn && p.Interrupted && !ran
		e.TookBackEarlierOutOfMemory = e.TookBackEarlierTask && p.OutOfMemory
		if e.Earlier.Told && e.Earlier.ToldBy == p.ID && !ran {
			earlier := *e.Earlier
			earlier.Told, earlier.ToldBy = false, ""
			e.Earlier = &earlier
		}
	}
	var handshakeMoved bool
	if doubt {
		stored.Handshake, handshakeMoved = m.claim.Handshake.unconfirmed(*p)
	}
	method := "PutDelivery"
	var err error
	if untold || handshakeMoved || keptEarlier {
		method = "PutClaimAndDelivery"
		err = m.putClaimAndDelivery(ctx, stored, next)
		m.recorded(ctx, err)
	} else {
		err = m.putDelivery(ctx, next)
	}
	if m.writeFailed(method, err) != nil {
		return method, err
	}
	*p = next
	m.claim.Handshake, m.claim.EndedWork.TookBack = stored.Handshake, stored.EndedWork.TookBack
	m.claim.EndedWork.TookBackEarlierTask = stored.EndedWork.TookBackEarlierTask
	m.claim.EndedWork.TookBackEarlierOutOfMemory = stored.EndedWork.TookBackEarlierOutOfMemory
	m.claim.EndedWork.Earlier = stored.EndedWork.Earlier
	m.forgetOutstanding()
	m.clearRestoredDoubt()
	m.cutTurnOf, m.replaced = next.ID, next.ID
	return method, nil
}

const (
	taskRead   = true
	taskUnread = false
)

const ordinaryEnd = false

func (m *Machine) markRead(p *Delivery) {
	p.DeliveredAt, p.MarkedBy, p.Prompted = m.deps.Clock.Now(), p.ID, true
	if m.prompts.delivery == p.ID && m.prompts.acked != "" {
		p.MarkedBy = m.prompts.acked
	}
	m.markedThrough = m.sentThrough
}

func (m *Machine) clearReadMark(p *Delivery) {
	p.DeliveredAt, p.MarkedBy, p.Prompted = time.Time{}, "", true
	m.markedThrough = 0
	m.copyTurnNews(p)
}

func (m *Machine) markUnread(ctx context.Context) error {
	p := m.claim.Pending
	marked := !p.DeliveredAt.IsZero()
	m.clearReadMark(p)
	if !marked {
		return nil
	}
	return m.putPending(ctx)
}

func (m *Machine) copyTurnNews(p *Delivery) bool {
	if !p.ConfirmedAt.IsZero() {
		return false
	}
	news := m.turnNews()
	changed := !bytes.Equal(p.Carried, news)
	p.credit(news)
	return changed
}

func (d *Delivery) credit(news []byte) {
	d.Carried, d.Ran = news, false
}

func (m *Machine) awaitResult(id string) {
	if m.outstandingPrompt(id) {
		return
	}
	m.outstanding = &awaitedPrompt{id: id}
}

type shimCopy struct {
	id         string
	generation uint64
	news       []byte
	known      bool
}

type ShimRecord struct {
	Generation uint64
	News       []byte
	Known      bool
}

func (c *shimCopy) wrote(id string, generation uint64, news []byte) {
	if c.id != id || c.generation != generation {
		*c = shimCopy{id: id, generation: generation, news: news, known: true}
		return
	}
	if !sameNews(c.news, news) {
		c.known = false
	}
}

func (m *Machine) creditNews(p *Delivery) []byte {
	c := m.shimCopy
	if c.id != p.ID || c.generation != m.claim.Generation {
		return p.News
	}
	if !c.known {
		return nil
	}
	return c.news
}

func (m *Machine) shimRecord(d Delivery) ShimRecord {
	c := m.shimCopy
	if c.id != d.ID || c.generation == 0 || c.generation != m.claim.Generation {
		return ShimRecord{}
	}
	if c.known && sameNews(c.news, d.News) {
		return ShimRecord{Generation: c.generation, News: c.news, Known: true}
	}
	return ShimRecord{Generation: c.generation}
}

func sameNews(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func restoredShimCopy(c Claim) shimCopy {
	p := c.Pending
	if p == nil {
		return shimCopy{}
	}
	if r := p.ShimRecord; r.Generation != 0 && r.Generation == c.Generation {
		return shimCopy{id: p.ID, generation: r.Generation, news: r.News, known: r.Known}
	}
	return shimCopy{id: p.ID, generation: c.Generation, news: p.News, known: true}
}

func (m *Machine) keepHeldPrompt(r PromptRefused) {
	p := m.claim.Pending
	if !m.outstandingPrompt(p.ID) {
		m.outstanding = &awaitedPrompt{id: p.ID, held: true, send: r.SendID}
	}
	m.log.Info("supervise: the prompt's send ran out while the handoff held it; its turn is still the task's",
		"delivery", p.ID, "error", r.Err)
	if m.compacting == nil && p.ConfirmedAt.IsZero() && !m.processGone {
		m.disarm(TimerTurn)
		m.arm(TimerTurn, m.deps.Timeouts.RPC, p.ID)
	}
}

func (m *Machine) takeRefusedEarly(send string) *StreamLateRefusal {
	early := m.refusedEarly
	m.refusedEarly = nil
	if early == nil || early.SendID != send {
		return nil
	}
	return early
}

func (m *Machine) readRefusedEarly(ctx context.Context, early *StreamLateRefusal, err *error) {
	if early == nil || m.refusal != nil {
		return
	}
	m.log.Info("supervise: a refusal of the send's prompt came before the send's outcome; it is read now",
		"delivery", early.DeliveryID, "send", early.SendID)
	pass, fenced := m.fence(ctx, *early)
	if !pass {
		*err = errors.Join(*err, fenced)
		return
	}
	row := table[key{m.claim.State, kindOf(*early)}]
	if row.act == nil {
		return
	}
	from := m.claim.State
	*err = errors.Join(*err, row.act(m, ctx, *early))
	if m.refusal == nil {
		*err = errors.Join(*err, m.outsideRow(row, from))
	}
}

func (m *Machine) heldPrompt() (string, bool) {
	if o := m.outstanding; o != nil && o.held {
		return o.id, true
	}
	return "", false
}

func (m *Machine) refusesHeldSend(r StreamLateRefusal) bool {
	o := m.outstanding
	return o != nil && o.held && o.send != "" && r.DeliveryID == o.id && r.SendID == o.send
}

func (m *Machine) acknowledgedPrompt() bool {
	return m.outstanding != nil && !m.outstanding.held
}

func (m *Machine) forgetOutstanding() {
	m.outstanding = nil
}

func (m *Machine) answered(id string) {
	if m.outstandingPrompt(id) {
		m.outstanding = nil
	}
}

func (m *Machine) promptNews(id string) ([]byte, bool) {
	if o := m.outstanding; o != nil && o.id == id && m.claim.Pending != nil {
		return m.creditNews(m.claim.Pending), true
	}
	return nil, false
}

func (m *Machine) outstandingPrompt(id string) bool {
	o := m.outstanding
	return o != nil && o.id == id
}

func (m *Machine) awaitsResult() bool { return m.outstanding != nil }

func (m *Machine) turnNews() []byte {
	if !m.awaitsResult() || m.claim.Pending == nil {
		return nil
	}
	return m.creditNews(m.claim.Pending)
}

func (m *Machine) takeBackPending(ctx context.Context, read bool) error {
	m.disarm(TimerTurn)
	m.answeredBusy = ""
	if m.awaitsResult() {
		return nil
	}
	p := m.claim.Pending
	cleared, handshakeMoved := m.takeBackConfirmation(p)
	if !read {
		m.clearReadMark(p)
	}
	untold := m.untellBy(p.ID)
	method := "PutDelivery"
	var err error
	if untold || handshakeMoved {
		method = "PutClaimAndDelivery"
		err = m.putClaimAndDelivery(ctx, m.stored(), *p)
		m.recorded(ctx, err)
	} else {
		err = m.putDelivery(ctx, *p)
	}
	if m.saved(m.writeFailed(method, err)) != nil {
		m.carryTakeBack(cleared)
		return err
	}
	return nil
}

func (m *Machine) takeBackConfirmation(p *Delivery) (cleared, handshakeMoved bool) {
	cleared = !p.ConfirmedAt.IsZero()
	handshake, handshakeMoved := m.claim.Handshake.unconfirmed(*p)
	p.ConfirmedAt = time.Time{}
	m.clearRestoredDoubt()
	m.copyTurnNews(p)
	if handshakeMoved {
		m.claim.Handshake = handshake
	}
	return cleared, handshakeMoved
}

func (m *Machine) carryTakeBack(cleared bool) {
	if cleared {
		m.carryPending = true
	}
}

func (m *Machine) untellBy(from string) bool {
	untold := false
	if a := &m.claim.Abandoned; a.Told && a.ToldBy == from {
		a.Told, a.ToldBy, untold = false, "", true
	}
	if e := &m.claim.EndedWork; e.Told && e.ToldBy == from {
		e.Told, e.ToldBy, untold = false, "", true
	}
	if untold {
		m.log.Info("supervise: the confirmation of the prompt that told the agent what became of its earlier work was taken back; the next prompt tells it again",
			"delivery", from)
	}
	if e := m.claim.EndedWork.Earlier; e != nil && e.Told && e.ToldBy == from {
		e.Told, e.ToldBy, untold = false, "", true
	}
	return untold
}

func (m *Machine) confirmationInDoubt() bool {
	p := m.claim.Pending
	return p != nil && !p.ConfirmedAt.IsZero() && m.ranTask != p.ID &&
		(m.sendUnanswered() || m.awaitsResult() || m.restoredDoubtStands())
}

func (m *Machine) restoredDoubtStands() bool {
	p := m.claim.Pending
	return m.restoredDoubt.delivery != "" && p != nil && m.restoredDoubt.delivery == p.ID &&
		!p.ConfirmedAt.IsZero() && m.ranTask != p.ID
}

func (m *Machine) doubtConfirmation(id, event string) {
	m.restoredDoubt = restoredDoubt{delivery: id, event: event}
	m.log.Info(AwaitsResultLine, "delivery", id, "event", event)
}

func (m *Machine) clearRestoredDoubt() {
	m.restoredDoubt = restoredDoubt{}
	m.disarm(TimerRestoredResult)
}

func (m *Machine) untellInFlight() bool {
	if !m.confirmationInDoubt() {
		return false
	}
	return m.untellBy(m.claim.Pending.ID)
}

package supervise

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/jjrevset"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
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
	Task                    string
	Reason                  string
	MinPluginContract       int
	OwnerStep               *OwnerStepRun
	Branch                  string
	WaitID                  string
	Generation              uint64
	Entry                   int64
	Role                    claim.Role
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
	EventID                 string
	PublishKey              string
	PublishedHash           string
	EarlierEventID          string
	EarlierPublishKey       string
	EarlierCarried          []byte
	PublishedGeneration     uint64
	AckedPromptGeneration   uint64
	AckedPromptSend         string
	Replaces                string
	ConfirmedAt             time.Time
	Interrupted             bool
	Prompted                bool
	OutOfMemory             bool
	SendFailures            int
	LastSendFailureAt       time.Time
	LastSendError           string
	IssuedSends             []IssuedSend
	Kept                    []byte
	Resume                  []byte
	News                    []byte
	Carried                 []byte
	Ran                     bool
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

func (s StartAt) Set() bool { return s.Bookmark != "" }

func workingCopyLine(d Delivery) string {
	if d.Phase == "" || !d.StartAt.Set() {
		return ""
	}
	command := shellprefix.Command([]string{"legion", "working-copy", "--branch", d.StartAt.Bookmark, "--base", d.StartAt.Base, "--merged-head", d.StartAt.MergedHead})
	const probe = `legion working-copy --help 2>/dev/null | grep -E '^[[:space:]]*--from[[:space:]]' >/dev/null`
	return fmt.Sprintf("Start your working copy at this change's branch before you change a file: `if %s; then %s; else %s; fi`.\n\n",
		probe, command, startFallback(d.StartAt))
}

func startFallback(s StartAt) string {
	one := func(revset string) string { return shellprefix.Word("exactly(" + revset + ", 1)") }
	leftBehind := shellprefix.Word(`::@ ~ ::(remote_bookmarks() | present(commit_id(` + s.MergedHead + `))) ~ (empty() & description(exact:""))`)
	apart := shellprefix.Word("The copy did not move. Bookmark " + s.Bookmark + " does not stand where origin's does: push it, or set it to origin's, then run this again.")
	upgrade := shellprefix.Word("The copy did not move. This fallback could not confirm that origin is ready. Use a newer Legion binary that lists --from in legion working-copy --help. Run this command again.")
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

func (d Delivery) message(c Claim, comment bool) (string, string, sentences) {
	text, carried := d.Task, sentences{}
	relaunch := d.Relaunch()
	if relaunch && c.EndedWork.Tells() {
		text, carried.ended = RelaunchSentence(c.EndedWork), true
	}
	if c.Role == claim.RoleReviewer && !relaunch && !d.RoundNamed {
		text += reviewround.RoundSentence("")
	}
	guidance := d.stepGuidance()
	switch {
	case c.Role == claim.RoleReviewer && relaunch:
		text += c.ReviewContract(comment)
	case c.Role == claim.RoleReviewer:
		body, round, _ := reviewround.Split(text)
		text = body + guidance + c.ReviewContract(comment) + round
	case commitid.Valid(c.ReviewLaunchHead):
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
		text = MergingTask(text, c.Issue, comment)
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
	switch {
	case d.Replaces == d.ID && d.Replaces != "":
		prefix += copyTask(d.ID)
	case d.Replaces != "":
		prefix += replacesTask(d.Replaces)
	}
	if d.HasBranchStart(c.Role) {
		prefix = workingCopyLine(d) + prefix
	}
	return prefix, text, carried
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
	names := "the pull request, the head and any review that a base merge of yours asked for"
	freshReview := "After pushing a base merge, ask the reviewer for a fresh review of the new head only if the repository requires it. "
	if comment {
		names = "the pull request and the head"
		freshReview = ""
	}
	return task + "\n\nRead GitHub for each assigned pull request. " +
		"Read it in the same turn after a direct merge or when asked to check a possibly missed merge. " +
		"If GitHub confirms the merge, use the `merged_pull_request` form of `handoff_complete`.\n\n" +
		"If Legion says the merge report's run is not current or the completion was already recorded, read the task record. " +
		"End the turn if it records that pull request merged at the reported head or shows the run ended. Otherwise tell the architect. " +
		"If Legion cannot verify the merge on a current run, read GitHub again. " +
		"Retry the same report once only if GitHub still shows that exact merge. Tell the architect if you cannot confirm it or the retry fails.\n\n" +
		"For an open pull request, read its head, base rules, checks and queue. " +
		"Apply the repository's and deployment's routing instructions before choosing a merge route. Follow their checks and refusals before any native GitHub operation. " +
		"Tell the architect if the change cannot build or run without another change or if only a person can give a required review.\n\n" +
		"If the base requires `merge-window`, read its newest run from the required App, or any App if none is named. " +
		"If the read fails or the check has not passed, wait to merge. An advisory check adds no gate. " +
		"`merge-window`, `merge-bot`, and `Dispatch verification` are merge checks. A hold, skipped check, draft run, or `ci-ok` that says the merge window prevented testing gives no CI failure to diagnose. " +
		"Diagnose genuine required CI failures even while a merge check holds the head. " +
		"For a head already in the queue, record the ordinary handoff below. Continue on success or `HANDOFF_ALREADY_RECORDED`. " +
		"Leave queued entries in place. If an entry stays `UNMERGEABLE`, tell the architect once with its pull request, head, base commit and state. " +
		"Declare a wait on that entry. Confirm a reported base conflict with `git merge-tree` before treating it as a conflict.\n\n" +
		"If the base requires `merge-bot`, let Dispatch's merge bot merge it. For a GitHub stack, read the rule on its trunk. " +
		"Do not merge, enqueue or submit it through another route. Wait for GitHub to report the head merged, not for a `merge-bot` run. " +
		"End that wait to diagnose a genuine required CI failure or a staging failure the bot attributes to this head. " +
		"Read the bot's issue comment or the failed CI job's log.\n\n" +
		"If no repository or deployment route applies and this is a GitHub stack, merge one pull request at a time. Let each lower pull request merge through its owner first. " +
		"If a lower pull request has no active owner, ask the architect to resume that work or take yours off the stack. " +
		"When none below is open, use GitHub's `unstack`. Tell the architect which pull requests it removed, then read the pull request again.\n\n" +
		"To record the ordinary handoff, call `handoff_complete` with a summary that names " + names + ". " +
		"Send no `report` or `merged_pull_request` on that call. The call moves nothing. " +
		"Record it before a direct merge or submission to a repository or deployment merge route. " +
		"If `HANDOFF_ALREADY_RECORDED` is followed by another phase reminder, tell the architect that the completion was refused.\n\n" +
		"If the repository or deployment names an alternative route for this base, use that route. Bind the submission to the exact head. " +
		"Do not fall back to a native call if that route refuses. Declare a wait on the route and head until GitHub confirms the merge. " +
		"If a native merge queue applies and the routing instructions permit enqueueing, call `enqueuePullRequest` with `expectedHeadOid` set to that head. " +
		"If `squash_merge_commit_message` is `PR_BODY`, first put `Dispatch: " + issue + "` in the pull request body. " +
		"After GitHub accepts an enqueue, record the ordinary handoff and declare a wait on the queue entry.\n\n" +
		"If direct merging applies and the routing instructions permit it, use `gh pr merge --match-head-commit <head>` with the head you read. Do not enable auto-merge or bypass a rule. " +
		"Use the pull request title and number as the subject and an empty body. " +
		"Read the repository's allowed methods and the base's `allowed_merge_methods`. Exclude merge commits under `required_linear_history`. " +
		"On the default branch, prefer squash, then merge commit, then rebase. " +
		"On other bases, prefer a merge commit first to preserve ancestry. If no method is allowed, tell the architect.\n\n" +
		"Before pushing a base merge, check the merged tree. " +
		freshReview +
		"If a required CI check also fails on the base, fix it in a separate pull request against the base from a branch of your tree. " +
		"Link that pull request to no issue. Send its link to the architect to merge. Wait for the architect to confirm the merge. " +
		"If a job fails outside the repository after the one allowed retry, send both logs to the architect."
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
	id := request.ID
	if request.PhaseAssignment && len(m.workAdvance.IDs) != 0 {
		return &RefusedError{State: m.claim.State, Request: "deliver", Err: ErrDeliveryPending}
	}
	queued := m.given(request)
	replaces := ""
	codex := m.claim.RecordedSessionBackend() == runtime.BackendCodex
	waitWake := request.WaitID != ""
	if pending := m.claim.Pending; pending != nil {
		if (id != "" && pending.ID == id && pending.Task == request.Task) || queued {
			return nil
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
				if m.send != nil {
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
				m.log.Info("supervise: a newer task replaces the daemon's delivery of the relaunch's record, which no publication waits on; it carries the record's sentence in its place",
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
			replaces = pending.ID
			if err := m.retirePendingWithCompletion(ctx, false, false, !request.reportsBack()); err != nil {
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
	d := Delivery{ID: id, Task: request.Task, Reason: request.Reason, MinPluginContract: request.MinPluginContract, OwnerStep: request.OwnerStep,
		Phase: request.Phase, Generation: request.Generation, Kept: request.Kept,
		Resume: request.Resume, News: request.News, NewsOnly: request.NewsOnly, Entry: request.Entry, Role: role,
		PhaseAssignment: request.PhaseAssignment, PhaseAssignmentEntry: request.PhaseAssignmentEntry,
		CheckLook: request.CheckLook, LookID: request.LookID, RetroRun: request.RetroRun, PlanTask: request.PlanTask, WaitID: request.WaitID,
		QueuedAt: m.deps.Clock.Now(), RoundNamed: request.RoundNamed, Branch: request.Branch, Agent: request.Agent, StartAt: request.StartAt,
		Replaces: replaces}
	if request.Row > 0 || request.Entry > 0 || request.PhaseAssignment {
		stored := m.stored()
		if d.reportsBack() {
			stored.Current = nil
		}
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
	if old := m.claim.Pending; old != nil && old.ID != d.ID {
		m.cancelTaskRefusals()
	}
	m.claim.Pending, m.unsaved = &d, false
	if d.reportsBack() {
		m.claim.Current = nil
	}
	if codex {
		m.askRetired = nil
	}
	return nil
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
	if !p.ConfirmedAt.IsZero() || m.send != nil || m.publicationStands(&p) {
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
	return c.answeredOpenRound() && !updatesRound(c.Pending, c.UpdateRound)
}

func (m *Machine) sendPending(ctx context.Context) error {
	return m.sendPendingBy(ctx, m.startSend, false)
}

func (m *Machine) sendPendingBy(ctx context.Context, deliver func(context.Context) error, asking bool) error {
	if _, holds := m.pauseHolds(); holds {
		return nil
	}
	if !SaidReady(m.claim.State) || m.launchWaits() || m.processGone || m.podReplacementHolds() {
		return nil
	}
	if m.compacting != nil {
		return nil
	}
	if m.deps.ProjectReleaseHolds != nil && m.deps.ProjectReleaseHolds() {
		return nil
	}
	if m.claim.answeredOpenRound() {
		return nil
	}
	p := m.claim.Pending
	if p == nil || !p.ConfirmedAt.IsZero() || m.send != nil {
		return nil
	}
	if !asking && m.asked.delivery == p.ID {
		return nil
	}
	if m.gatePluginTask(*p) {
		return nil
	}
	if m.ackedPromptStands(p) {
		if !asking {
			m.checkTaskState(*p)
		}
		return nil
	}
	if !asking && p.AckedPromptGeneration != 0 {
		return m.reofferLegacyPrompt(ctx, p)
	}
	if !asking && m.readRestoredTask(p) {
		m.checkTaskState(*p)
		return nil
	}
	if asking && (m.asked.carried || m.publishOutcomeUnknown(*p) || !m.recoverableThroughAsk(*p)) {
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
	reviews, err := m.reviewsRecordedHead(ctx)
	if err != nil {
		m.log.Warn("supervise: the store did not answer whether this claim's role commits in its phase; the task waits", "delivery", p.ID, "error", err)
		return nil
	}
	if m.deps.DeliveryWaits != nil && m.deps.DeliveryWaits(m.claim, reviews, PendingTaskHold) != nil {
		return nil
	}
	if holds, err := m.reviewHeadHolds(ctx, false); err != nil {
		m.logStoreFailure(ctx, err, slog.LevelWarn, reviewTaskHeadUnread, "delivery", p.ID)
		return nil
	} else if !holds {
		return nil
	}
	if p.ConfirmedAt.IsZero() {
		if card, seen := m.cardOfTask(p); seen {
			return m.takeTask(ctx, card)
		}
	}
	if !asking && m.publicationStands(p) {
		drop, err := m.pendingDrop(ctx, *p)
		if err != nil {
			return err
		}
		if drop != keepsTask {
			return m.dropPendingFor(ctx, drop)
		}
		return nil
	}
	if m.waitsForProviderError(p.ID) {
		return nil
	}
	if _, ok := m.deps.Conns.Conn(m.claim.Token); !ok {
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
		return m.dropPendingFor(ctx, drop)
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
		return deliver(ctx)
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
	return deliver(ctx)
}

func (m *Machine) dropPendingFor(ctx context.Context, drop taskDrop) error {
	p := m.claim.Pending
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
	return m.relaunchAfterDrop(ctx)
}

var (
	reviewTaskHeadUnread = storeFailureLines{
		failed:  "supervise: the record did not answer which head the reviewer's task is for; the task waits",
		stopped: "supervise: the daemon's stop cut short the read of the head the reviewer's task is for; the task waits",
	}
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
	if _, asks := updateRoundOf(p.ID); asks {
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
	if m.deps.TaskText == nil || (p.RetroRun == 0 && (p.Phase == "" || p.Generation == 0)) {
		return *p, nil
	}
	task, news, err := m.deps.TaskText(ctx, m.claim, *p)
	if err != nil {
		return Delivery{}, fmt.Errorf("read the text of the task of %s's held task now: %w", m.claim.Token, err)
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

func (m *Machine) dropPending(ctx context.Context) error {
	return m.retirePending(ctx)
}

var ErrTaskSending = wait.New("the task is on its way to the agent")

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
		"delivery", d.ID, "issue", m.claim.Issue, "phase", p, "entry", d.Entry, "confirmed", !d.ConfirmedAt.IsZero())
	if err := m.retirePending(ctx); err != nil {
		return false, err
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
	}

	if !retire {
		if claimChanged {
			return false, m.persist(ctx)
		}
		return false, nil
	}

	d := m.claim.Pending
	m.log.Info("supervise: the production check look this task was queued for ended; it is retired rather than kept",
		"delivery", d.ID, "issue", m.claim.Issue, "look", look.Look, "reported", reported)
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
	return true, nil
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
	holds, err := m.deps.RetroAfterCloseHolds(ctx, m.claim.Issue, d.RetroRun)
	if err != nil {
		return false, fmt.Errorf("read whether the retro of no phase of run %d of %s is open: %w", d.RetroRun, m.claim.Token, err)
	}
	return holds, nil
}

func (m *Machine) retirePending(ctx context.Context) error {
	return m.retirePendingWithCompletion(ctx, false, false, false)
}

// retirePendingWithCompletion empties the delivery slot. With keepUnreported, a started task that
// still owes its report moves to Claim.Current in the same write.
func (m *Machine) retirePendingWithCompletion(ctx context.Context, completed, turnSettled, keepUnreported bool) error {
	p := m.claim.Pending
	m.disarm(TimerPromptRetry)
	before := m.stored()
	retired := before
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
	if keepUnreported && p.reportsBack() && !p.ConfirmedAt.IsZero() {
		kept := *p
		retired.Current = &kept
	}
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
	retired.WorkAdvance = WorkAdvance{}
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
	m.cancelTaskRefusals()
	if err == nil {
		m.confirmWork(writtenWork)
	}
	m.completedTask, m.cards = "", nil
	switch {
	case errors.Is(err, ErrNoSuchDelivery):
		m.log.Warn("supervise: the store holds no such delivery; the refusal is of a retirement it has already made",
			"delivery", p.ID, "error", err)
		m.oweWrite("RetireDelivery", err)
		m.recorded(ctx, err)
		m.endPendingTaskHold(ctx)
		return nil
	case err != nil:
		m.oweWrite("RetireDelivery", err)
		m.owedWrite.completion = completion
		m.owedWrite.retire = p.ID
		m.recorded(ctx, err)
		return err
	}
	m.retirementLanded(ctx, retired.State)
	return nil
}

func (m *Machine) retirementLanded(ctx context.Context, state ClaimState) {
	m.rowState = state
	if m.owedWrite != nil {
		m.owedWrite.retire = ""
	}
	m.endPendingTaskHold(ctx)
	m.settleOwedWrite(ctx, "RetireDelivery")
	m.recorded(ctx, nil)
}

func (m *Machine) endPendingTaskHold(ctx context.Context) {
	if m.deps.DeliveryHoldEnds != nil {
		c := copyClaim(m.claim)
		AfterTurnCommit(ctx, func(context.Context) { m.deps.DeliveryHoldEnds(c, PendingTaskHold) })
	}
}

func (m *Machine) saved(err error) error {
	m.unsaved = err != nil
	return err
}

func (m *Machine) putPending(ctx context.Context) error {
	return m.saved(m.writeFailed("PutDelivery", m.putDelivery(ctx, *m.claim.Pending)))
}

func (m *Machine) readAgentState(ctx context.Context, conn runtime.Conn) (state runtime.ConnState, answered bool) {
	asking, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
	defer cancel()
	state, err := conn.GetState(asking)
	if err != nil {
		m.log.Warn("supervise: the agent could not say whether it is in a turn", "error", err)
		return runtime.ConnState{}, false
	}
	return state, true
}

func (m *Machine) startSend(ctx context.Context) error {
	if err := m.currentWorkingCopy(ctx); err != nil {
		return err
	}
	d := *m.claim.Pending
	token, generation, session := m.claim.Token, m.claim.Generation, m.claim.Session
	prefix, body, carried := d.message(m.claim, m.deps.CommentReviews)
	message := prefix + body
	hash := textHash(message)
	if p := m.claim.Pending; p != nil && p.ID == d.ID && p.ConfirmedAt.IsZero() && p.EventID != "" &&
		!m.publishOutcomeUnknown(d) && p.PublishedGeneration >= m.sessionFrom && p.PublishedHash != "" && p.PublishedHash != hash {
		p.EarlierPublishKey = taskKey(*p)
		p.PublishKey, p.EarlierEventID, p.EventID = p.ID+"."+hash, p.EventID, ""
		p.EarlierCarried = p.Carried
		m.unsaved = true
		d = *p
	}
	if d.EarlierEventID != "" {
		message = prefix + copyTask(d.ID) + body
	}
	m.carried.abandoned = m.carried.abandoned || carried.abandoned
	m.carried.ended = m.carried.ended || carried.ended
	if p := m.claim.Pending; p != nil && p.ID == d.ID {
		p.Prompted = true
	}
	payload := taskPayload{Task: message, DeliveryID: d.ID, Claim: token, Generation: generation, Replaces: d.Replaces}
	key, news := taskKey(d), d.News
	records := m.recordsWorkerEvents() && session != ""
	var intent workerevent.Event
	if records {
		intent = m.taskWorkerEvent(d.ID, key)
		intent.Kind, intent.Reason = workerevent.Prompt, d.promptReason(m.claim.Role)
	}
	publishing, stop := context.WithCancel(m.worker())
	send := &sending{id: d.ID, generation: generation, holderEpoch: m.holderEpoch, first: m.lastSend == nil, stopPublish: stop}
	m.send, m.lastSend = send, send
	m.goroutines++
	go func() {
		working := m.worker()
		defer stop()
		var err error
		if records {
			if written := m.writePromptEvent(working, intent, d, message); written != nil {
				err = fmt.Errorf("%w: record the task of delivery %s: %w", runtime.ErrWorkerEventUnavailable, d.ID, written)
			}
		}
		var stored notify.Stored
		var result *owedEvent
		if err == nil {
			stored, err = publishTask(publishing, m.deps.Tasks, session, key, payload)
			if records && errors.Is(err, context.DeadlineExceeded) {
				result = m.recordTaskPublishTimeout(working, intent)
			}
		}
		var ev Event
		if err != nil {
			ev = TaskPublishFailed{Claim: token, Generation: generation, DeliveryID: payload.DeliveryID, Err: err, send: send}
		} else {
			ev = TaskPublished{Claim: token, Generation: generation, DeliveryID: payload.DeliveryID, Stored: stored, Key: key,
				Hash: hash, News: news, send: send}
		}
		if handleErr := m.handle(working, ev, nil, nil, nil, result); handleErr != nil {
			m.log.Log(working, DecisionErrorLevel(handleErr), "supervise: send outcome", "delivery", payload.DeliveryID, "error", handleErr)
		}
		m.finishGoroutine()
	}()
	return nil
}

func (m *Machine) composeAskedTask(d Delivery) string {
	prefix, body, carried := d.message(m.claim, m.deps.CommentReviews)
	m.carried.abandoned = m.carried.abandoned || carried.abandoned
	m.carried.ended = m.carried.ended || carried.ended
	return prefix + body
}

func (m *Machine) currentWorkingCopy(ctx context.Context) error {
	p := m.claim.Pending
	if m.deps.WorkingCopy == nil || (p.Phase == "" && p.RetroRun == 0) || p.NewsOnly {
		return nil
	}
	task, news, err := m.deps.WorkingCopy(ctx, m.claim, *p)
	if err != nil {
		return fmt.Errorf("write again the working copy line of the task held for %s: %w", m.claim.Token, err)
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
	return plan.ReviewWorker(m.claim.Role, commits), nil
}

func (m *Machine) confirmCarrying(ctx context.Context, news []byte) error {
	p := m.claim.Pending
	p.ConfirmedAt, p.AckedPromptGeneration, p.AckedPromptSend = m.deps.Clock.Now(), 0, ""
	m.recoverable, m.asked = "", askedTask{}
	m.unknownPublishKey = ""
	p.credit(news)
	m.claim.Handshake = m.claim.Handshake.confirmed(*p)
	p.SendFailures, p.LastSendFailureAt, p.LastSendError = 0, time.Time{}, ""
	if a := &m.claim.Abandoned; m.carried.abandoned && a.Tells() {
		a.Told, a.ToldBy = true, p.ID
		m.log.Info("supervise: the agent took the task that told it of the session its claim abandoned",
			"delivery", p.ID, "session", a.Session)
	}
	if e := &m.claim.EndedWork; m.carried.ended && e.Tells() {
		e.Told, e.ToldBy = true, p.ID
		m.log.Info("supervise: the agent took the task that told it what its relaunch ended",
			"delivery", p.ID, "cause", e.Cause, "ended", e.Generation)
	}
	method := m.pendingWriteMethod()
	if err := m.saved(m.claimWriteFailed(method, m.putClaimAndPending(ctx))); err != nil {
		return err
	}
	if m.deps.TaskConfirmed != nil {
		c := m.current()
		AfterTurnCommit(ctx, func(context.Context) { m.deps.TaskConfirmed(c) })
	}
	return nil
}

func (m *Machine) ackedPromptStands(p *Delivery) bool {
	return p.AckedPromptGeneration != 0 && p.AckedPromptGeneration == m.claim.Generation && p.ConfirmedAt.IsZero()
}

func (m *Machine) settle(ctx context.Context) error {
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
	turnOver := !p.ConfirmedAt.IsZero() && m.claim.State != StateWorking && !m.podReplacementHolds()
	ended := m.endRetires != "" && p.ID == m.endRetires
	if !turnOver && !ended {
		if !p.ConfirmedAt.IsZero() || p.CheckLook.Look <= 0 || m.send != nil ||
			(m.claim.State != StateQueued && m.claim.State != StateFailed) {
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
		m.claim.State != StateFailed && !m.claim.answeredOpenRound()
	if err := m.retirePendingWithCompletion(ctx, completed, turnOver && !ended, turnOver && !ended); err != nil {
		return err
	}
	if ended {
		m.endRetires = ""
	}
	return nil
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
	read := fmt.Sprintf("read the issue, then your branch %s and the handoff records its phases wrote on "+
		"the issue, which `dispatch handoff-read --issue %s --phase <word>` reads (%s)",
		d.BranchOf(c.Issue), c.Issue, handoffWords())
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
	next.renewPublishKey()
	next.credit(nil)
	stored := m.stored()
	e := &stored.EndedWork
	keptEarlier := e.Died && e.Generation == m.claim.Generation && e.Earlier != nil
	if keptEarlier {
		ran := p.Ran
		e.TookBack = next.ID
		e.TookBackEarlierTask = e.Earlier.TaskTurn && p.Interrupted && !ran
		e.TookBackEarlierOutOfMemory = e.TookBackEarlierTask && p.OutOfMemory
		if e.Earlier.Told && e.Earlier.ToldBy == p.ID && !ran {
			earlier := *e.Earlier
			earlier.Told, earlier.ToldBy = false, ""
			e.Earlier = &earlier
		}
	}
	method := "PutDelivery"
	var err error
	if keptEarlier {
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
	m.claim.EndedWork.TookBack = stored.EndedWork.TookBack
	m.claim.EndedWork.TookBackEarlierTask = stored.EndedWork.TookBackEarlierTask
	m.claim.EndedWork.TookBackEarlierOutOfMemory = stored.EndedWork.TookBackEarlierOutOfMemory
	m.claim.EndedWork.Earlier = stored.EndedWork.Earlier
	m.cutTurnOf, m.lapsed = next.ID, next.ID
	return method, nil
}

const (
	taskRead   = true
	taskUnread = false
)

const ordinaryEnd = false

func (d *Delivery) credit(news []byte) {
	d.Carried, d.Ran = news, false
}

func (m *Machine) takeBackPending(ctx context.Context, read bool) error {
	p := m.claim.Pending
	if m.turnsDelivery == p.ID {
		m.turnsDelivery = ""
	}
	cleared, handshakeMoved := m.takeBackConfirmation(p)
	if !read {
		p.DeliveredAt = time.Time{}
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
	p.credit(nil)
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
		m.log.Info("supervise: the take of the task that told the agent what became of its earlier work was undone; the next task tells it again",
			"delivery", from)
	}
	if e := m.claim.EndedWork.Earlier; e != nil && e.Told && e.ToldBy == from {
		e.Told, e.ToldBy, untold = false, "", true
	}
	return untold
}

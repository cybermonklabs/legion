package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// taskStart is one pass over the start of one eligible task. It reads the facts that taskgraph.NextStart
// decides on and carries out the one step that it names. It chooses no step itself: what a step finds or
// fails at is a fact for the next decision.
type taskStart struct {
	w            *workflowRuntime
	client       dispatch.TaskWorkflowClient
	snapshot     dispatch.WorkflowSnapshot
	slot         dispatch.WorkflowTaskSlot
	attempt      dispatch.WorkflowAttempt
	worker       claim.Token
	launch       store.SavedTaskLaunch
	found        bool
	queued       store.LegacyTaskDelivery
	issue, tree  string
	agent        string
	role         claim.Role
	kind         supervise.TaskStart
	outside      bool
	newAttempt   bool
	podPlacement runtime.TaskPodPlacement
	mayLaunch    func(context.Context) (bool, error)

	m *supervise.Machine
	// unpin lets the worker's machine go, and moved lets the worker move to another tree again.
	unpin, moved func()
	c            supervise.Claim
	held         []store.SavedTaskLaunch
	// endedLaunch is the number of the launch that this pass already ended in Dispatch, and byCommand says that
	// its agent got its task by command.
	endedLaunch uint64
	byCommand   bool

	facts           taskgraph.StartFacts
	tmux            *tmux.Runtime
	podRuntime      bool
	podWorktrees    bool
	binding         report.Binding
	bindingErr      error
	served          claimRole
	way             agentWay
	expected        report.Placement
	sandboxWorktree *string
	opening         *report.ResultPullRequest
	plannedCheck    bool
	renamePossible  bool
	reuseRoleType   string
	// session is the session that the launch holds, in the daemon's record or in Dispatch's.
	session string
	// otherReservation says that Dispatch bound the number of the launch to another reservation than the daemon's,
	// so it will refuse to confirm this one.
	otherReservation bool
	// seen is the process of the live session that a confirmation names, read before Dispatch confirms it. An
	// end that clears the claim's locator while Dispatch answers leaves the launch this process to end it by.
	seen          *runtime.Locator
	recoverNotice func(supervise.Claim) bool
	confirmed     report.Confirmation
	// failed is the error that ended the start of this pass.
	failed error
}

// maxStartSteps is far above the steps of any pass: each step that lets a pass go on brings a fact that no
// later decision of the pass asks for again.
const maxStartSteps = 64

func (s *taskStart) run(ctx context.Context) (err error) {
	defer func() { s.release(err) }()
	if s.readLeft(); s.outside {
		if err := s.load(ctx); err != nil {
			return err
		}
	}
	for range maxStartSteps {
		step := taskgraph.NextStart(s.facts)
		if over, err := s.take(ctx, step); over || err != nil {
			return err
		}
	}
	return fmt.Errorf("the start of task %s, attempt %s, launch %d found no end in %d steps", s.slot.Key, s.attempt.ID, s.launch.Launch, maxStartSteps)
}

// take carries out one step and says if the pass is over.
func (s *taskStart) take(ctx context.Context, step taskgraph.StartStep) (over bool, err error) {
	switch step.Do {
	case taskgraph.StartWaits:
		if step.Missing == taskgraph.MissingTurnEnd && s.facts.Left.Settled && !s.facts.AwaitsPod {
			// The turn's end sends the held message of this launch, so it gets its GitHub role now. A wait
			// that settling asks for (a merger's turn before its merge gate, a reported message of another
			// launch) and a worker whose start waits for its pod's update round give no role yet.
			if err := s.bindMessageGitHubRole(ctx, true); err != nil {
				return true, err
			}
		}
		return true, s.wait(ctx, step)
	case taskgraph.ReadPlace:
		return false, s.readPlace(ctx)
	case taskgraph.ReadPredecessor:
		return false, s.readPredecessor(ctx)
	case taskgraph.ReadImportedPull:
		return false, s.readImportedPull(ctx)
	case taskgraph.ReadSessionFit:
		return false, s.readSessionFit(ctx)
	case taskgraph.DropMessage:
		return false, s.dropMessage(ctx)
	case taskgraph.SendMessage:
		if err := s.bindMessageGitHubRole(ctx, true); err != nil {
			return true, err
		}
		return true, s.m.Handle(ctx, supervise.ProjectReleaseCleared{Claim: s.c.Token})
	case taskgraph.StartForMessage:
		return true, s.startForMessage(ctx)
	case taskgraph.RefusePlacement:
		return true, s.refusePlacement(ctx)
	case taskgraph.RefuseRevision:
		return true, s.w.settleRefusedLaunch(ctx, s.client, s.issue, s.snapshot.Revision, s.slot, s.launch,
			fmt.Errorf("the workflow names no commit of %s#%d to start at", s.binding.Repository, s.binding.PullRequest))
	case taskgraph.RefusePodPlace:
		return true, fmt.Errorf("task %s is bound to a pod workspace, which the tmux runtime cannot provide", s.slot.Key)
	case taskgraph.RecordProcess:
		if err := s.w.bootStore.BindTaskProcessSeen(ctx, s.launch, s.c.Generation, s.c.Locator); err != nil {
			return true, err
		}
		s.w.readTaskIssueAgain(s.snapshot.Issue)
		return true, nil
	case taskgraph.ConfirmLaunch:
		return s.confirm(ctx, step)
	case taskgraph.AttachProcess:
		return true, s.attach(ctx, step)
	case taskgraph.AwaitSession:
		_, _, err := s.bindText(ctx, step)
		return true, err
	case taskgraph.ResumeSession, taskgraph.StartProcess, taskgraph.ReplaceSession, taskgraph.RestartProcess:
		return s.start(ctx, step)
	case taskgraph.RefuseLaunch:
		return true, s.w.settleRefusedLaunch(ctx, s.client, s.issue, s.snapshot.Revision, s.slot, s.launch, s.failed)
	case taskgraph.EndMismatch:
		return true, s.endMismatch(ctx)
	case taskgraph.ReturnFailure:
		err := s.w.deferBehindPreviousTree(s.launch, s.snapshot.Revision, s.failed)
		return true, errors.Join(err, s.w.custodyRefusals.refused(ctx, s.c.Token, s.launch, err))
	}
	return s.settleLeft(ctx, step)
}

// taskRole is the role that the task's definition names, before the task of an owner moves to the architect.
func (s *taskStart) taskRole() claim.Role {
	return taskRuntimeRole(cmp.Or(s.attempt.Definition.Role, s.slot.Role))
}

// routesGitHubRole says that the worker's live process takes a Cipher GitHub role step for each task, and
// that the daemon can name the role.
func (s *taskStart) routesGitHubRole() bool {
	return s.c.Locator.HasGitHubRoleRoute() && s.w.outbox.supervisor.deps.GitHubLeaseRole != nil
}

// bindMessageGitHubRole gives the held message of this launch the GitHub role of its task where an earlier
// daemon queued it without one: the machine sends no task message to a process with a Cipher route before
// the message has its role. It runs where the start keeps the message for the task, once the pass has
// settled what earlier launches left: at the end of the running turn, at SendMessage, and before the start
// takes the message over (adopt), which keeps a message whose text is unchanged as it is. A message that the
// start drops gets no role, and neither does one that a tmux check refuses or whose start waits for the
// pod's update round. The machine itself holds a task its agent has not begun while an update round is open
// (podRoundHoldsNextTask), whatever role the task has. live says that the message goes to the live session,
// not to a process this step starts.
func (s *taskStart) bindMessageGitHubRole(ctx context.Context, live bool) error {
	if !s.messageWaitsForGitHubRole() {
		return nil
	}
	role := s.taskRole()
	lease, err := s.taskGitHubLease(ctx, role, live)
	if err != nil {
		return err
	}
	return s.bindMessageGitHubRoleAs(ctx, role, lease)
}

// bindMessageGitHubRoleAs gives the held message of this launch the GitHub role lease of role, which the
// caller already holds.
func (s *taskStart) bindMessageGitHubRoleAs(ctx context.Context, role claim.Role, lease string) error {
	if !s.messageWaitsForGitHubRole() {
		return nil
	}
	launch := s.launch
	if err := s.m.BindTaskGitHubRole(ctx, launch.TaskLaunch, launch.TaskLaunchProof, role, lease); err != nil {
		return err
	}
	s.c = s.m.View().Claim
	return nil
}

// messageWaitsForGitHubRole says that the worker holds the message of this launch with no GitHub role, and
// that its process takes a Cipher GitHub role step.
func (s *taskStart) messageWaitsForGitHubRole() bool {
	p, launch := s.c.Pending, s.launch
	return p != nil && p.TaskLaunch != nil && *p.TaskLaunch == launch.TaskLaunch && p.TaskLaunchProof == launch.TaskLaunchProof &&
		p.GitHubLeaseRole == "" && s.routesGitHubRole()
}

// taskGitHubLease is the Cipher lease role of role, the task's role, for a message of this launch; live says
// that the message goes to the live session, not to a process this step starts. An owner's task runs in the
// architect's session, which main serves with the architect's credential whatever type the task's role has,
// so its message takes the architect's lease and no role file is read for it.
func (s *taskStart) taskGitHubLease(ctx context.Context, role claim.Role, live bool) (string, error) {
	if role != s.role {
		return appauth.LeaseRoleFor(s.role, appauth.Planned{})
	}
	return selectedTaskGitHubRole(ctx, s.w.outbox.supervisor.deps, s.snapshot, s.attempt, role, s.knownRoleType(role, live))
}

// knownRoleType is the type of the task's role that a read the start makes without Cipher routing already
// gave, so that the GitHub role of the task's message needs no read of its own: the fit of the live session
// read this pass (readSessionFit); for a message to the live session, the type that its start recorded
// (runtime.SpawnSpec.RoleType, kept as SessionRun.RoleType), which main's confirmation takes next; then the
// role resolved for the agent's program (read). The session of an outside task records the source's role
// type only where it owns the exact launch, as main's originalTaskLease reads it; otherwise an outside task
// takes only the source's role that read resolved. A built-in role needs no read.
func (s *taskStart) knownRoleType(role claim.Role, live bool) string {
	if claim.IsBuiltin(role) || role != s.role {
		return ""
	}
	session := live && s.c.SessionRun.Role == role && s.c.SessionRun.RoleType != ""
	if s.outside {
		if session && taskSessionOwnsLaunch(s.c, s.launch, s.attempt.TeamRun) {
			return s.c.SessionRun.RoleType
		}
		return string(s.served.def.Type)
	}
	if s.reuseRoleType != "" {
		return s.reuseRoleType
	}
	if session {
		return s.c.SessionRun.RoleType
	}
	return string(s.served.def.Type)
}

func (s *taskStart) hint() intake.IssueHint {
	return intake.IssueHint{Issue: s.snapshot.Issue, Revision: s.snapshot.Revision}
}

// read takes what the snapshot and the daemon's receipts say at this moment. The facts that cost a further
// read stay unread until a decision asks for them.
func (s *taskStart) read(ctx context.Context) error {
	w, rt := s.w, s.w.outbox.supervisor.deps.Runtime
	s.tmux, _ = rt.(*tmux.Runtime)
	_, s.podRuntime = rt.(runtime.TaskPodPlacement)
	worktrees, _ := rt.(interface{ SupportsTaskWorktrees() bool })
	s.podWorktrees = worktrees != nil && worktrees.SupportsTaskWorktrees()
	s.binding, s.bindingErr = taskLaunchBinding(s.snapshot, s.attempt, s.slot, s.launch, s.agent)
	s.expected = taskSessionPlacement(s.snapshot, s.launch, s.attempt)
	s.expected.Repository = cmp.Or(s.expected.Repository, s.binding.Repository)

	s.c = s.m.View().Claim
	serving := s.serving()
	programRole := s.role
	if w.agentProgramOf != nil && !claim.IsBuiltin(s.role) {
		var err error
		if s.served, err = w.servedTaskRole(ctx, w.outbox.supervisor.deps.Specs, serving, s.role, s.snapshot, s.attempt, s.issue, s.binding.Repository); err != nil {
			return err
		}
		programRole = s.served.typeServes
	}
	s.way = nextAgentWay(w.agentProgramOf, rt, s.c.Token, programRole)

	s.opening = openingPullForDefaultCheck(s.snapshot, s.attempt)
	plannedPull := s.opening == nil && taskHasPlannedPull(s.attempt)
	s.plannedCheck = plannedPull && taskChecksPull(s.attempt.Definition)
	renamed := boundTaskLaunchPull(s.snapshot, s.attempt.BoundPull)
	s.renamePossible = plannedPull && s.binding.Revision == "" &&
		(renamed != nil && renamed.Head != "" && !strings.EqualFold(s.binding.Repository, renamed.Repository) ||
			s.attempt.BoundPull == nil && hasRenamedPullHead(s.snapshot, s.binding))

	f := &s.facts
	f.Outside = s.outside
	f.AwaitsPod = waitsForTheSamePod(rt, s.m, s.c)
	f.PodPlaceOnly = s.tmux != nil && s.expected.Workspace == "pod"
	f.Unbound = s.bindingErr != nil
	f.RevisionMissing = s.bindingErr == nil && s.binding.Revision == "" &&
		!(s.renamePossible || s.plannedCheck && identifiedPullHead(s.snapshot, s.binding.PullRequest)) &&
		(s.binding.PullRequest != 0 || s.attempt.PreparedPlacement != nil)
	s.readDispatchLaunch()
	s.readWorker()
	return nil
}

// serving is the worker without the task that an earlier release queued for this attempt, which the start
// takes over.
func (s *taskStart) serving() supervise.Claim {
	c := s.c
	if s.holdsQueued() {
		c.Pending = nil
	}
	return c
}

func (s *taskStart) holdsQueued() bool {
	p := s.c.Pending
	return p != nil && p.TaskLaunch == nil && p.ID == s.queued.ID && string(s.c.Token) == s.queued.Claim &&
		s.c.Issue == s.issue && int64(p.Generation) == s.queued.Generation &&
		cmp.Or(p.Entry, p.PhaseAssignmentEntry) == cmp.Or(s.queued.Entry, s.queued.PhaseAssignmentEntry)
}

func (s *taskStart) readDispatchLaunch() {
	s.session = s.launch.Session
	for _, prior := range s.attempt.Launches {
		if prior.Number != s.launch.Launch || prior.Retired {
			continue
		}
		reportRoute := prior.Placement != nil && prior.ReportWriteRoute == report.DurableWriteRoute
		s.facts.Dispatch = taskgraph.DispatchLaunch{Session: prior.Session, Open: dispatchOpenTaskBinding(prior, s.launch),
			ReportRoute: reportRoute, KeyBound: reportRoute && prior.WorkerKeyBound}
		s.otherReservation = prior.BindingID != "" && prior.BindingID != s.launch.BindingID
		s.session = cmp.Or(prior.Session, s.session)
		return
	}
}

// readWorker takes what the claim says now of the worker, its process and the message it holds.
func (s *taskStart) readWorker() {
	c, launch, f := s.c, s.launch, &s.facts
	f.Worker = taskgraph.StartWorker{State: startWorkerState(c.State), Process: startProcess(c), Session: c.Session,
		OwnsLaunch:   taskSessionOwnsLaunch(c, launch, s.attempt.TeamRun),
		HoldsSession: s.session != "" && c.HoldsSession(s.session), InPodRound: c.InOpenPodRound() && !s.w.taskEnds.waitsForOthers(c.Issue),
		Generation: c.Generation, KeyRegistered: s.m.TaskWorkerKey(c) != ""}
	f.Launch = taskgraph.StartLaunch{Number: launch.Launch, Outside: isOutsideTaskLaunch(launch), Ended: launch.EndedAt != nil,
		Session: launch.Session, Generation: launch.ProcessGeneration, Process: launch.ProcessLocator != nil,
		Prepared:      launch.PreparedPod != nil,
		NoticeDiffers: launch.RecoveryNotice != "" && c.Pending != nil && launch.RecoveryNotice != c.Pending.ID}
	serving := s.serving()
	f.RunsByCommand = s.w.agentRunOrdered(c.Token, c.Generation)
	registers := s.w.outbox.supervisor.deps.Registrar != nil
	f.RunsWithKey = registers && f.RunsByCommand && c.Locator != nil && c.Locator.Sandbox != nil
	serving.Locator = nil
	f.StartsByCommand = supervise.TaskByCommand(serving, s.way.program != "", false)
	f.StartsWithKey = registers && f.StartsByCommand && s.podRuntime
	f.StartsForMessage = configuredByCommand(s.w.agentProgramOf, c)
	f.NeedsNewProcess = s.needsNewProcess()
	switch p := c.Pending; {
	case p == nil:
		f.Message = taskgraph.MessageNone
	case s.holdsQueued():
		f.Message = taskgraph.MessageImported
	case p.TaskLaunch != nil && *p.TaskLaunch == launch.TaskLaunch:
		f.Message = taskgraph.MessageOfLaunch
	case p.TaskLaunch != nil:
		f.Message = taskgraph.MessageOfOtherLaunch
	case p.Relaunch():
		f.Message = taskgraph.MessageRelaunch
	default:
		f.Message = taskgraph.MessageOther
	}
}

func startProcess(c supervise.Claim) taskgraph.Process {
	switch {
	case c.Locator == nil:
		return taskgraph.ProcessNone
	case c.ProcessEndedAt().IsZero():
		return taskgraph.ProcessRuns
	}
	return taskgraph.ProcessEnded
}

func startWorkerState(state supervise.ClaimState) taskgraph.WorkerState {
	switch {
	case state == supervise.StateWorking:
		return taskgraph.WorkerInTurn
	case state == supervise.StateReady || state == supervise.StateIdle:
		return taskgraph.WorkerFree
	case state == supervise.StateQueued:
		return taskgraph.WorkerQueued
	case supervise.IsGone(state):
		return taskgraph.WorkerGone
	}
	return taskgraph.WorkerStarting
}

// needsNewProcess says that only the start of a process gives the agent the commits that the task works on.
// A review task always needs one: the start fetches the head and base that Dispatch recorded for this round
// and sets the LEGION_REVIEW_* variables that review-read reads.
func (s *taskStart) needsNewProcess() bool {
	d := s.attempt.Definition
	producer := len(d.Attests) != 0 && report.IsProducerTask(d.Role, cmp.Or(s.reuseRoleType, s.c.SessionRun.RoleType, d.Type), nil)
	return taskUsesReviewRange(d) || s.binding.PullRequest > 0 && s.renamePossible || s.binding.Revision != "" && producer
}

func (s *taskStart) readPlace(ctx context.Context) error {
	matches := taskSessionPlacementMatches(s.snapshot, s.tree, s.c, s.held, s.launch, s.attempt, s.binding.Repository)
	if matches && s.podWorktrees && s.c.Locator.Sandbox != nil {
		live := ""
		for _, previous := range s.held {
			if previous.ProcessGeneration == s.c.Generation && previous.SandboxWorktree != "" {
				live = previous.SandboxWorktree
				break
			}
		}
		if err := s.readSandboxWorktree(ctx); err != nil {
			return err
		}
		switch {
		case s.expected.Workspace != "worktree":
			matches = s.issuePlaceMatches(live)
		case s.sandboxWorktree != nil:
			matches = live == *s.sandboxWorktree
		default:
			imported, err := s.w.importedTaskWorktree(ctx, s.snapshot, s.attempt, s.issue, s.expected, nil)
			if err != nil {
				return err
			}
			want := taskLaunchSpec{Placement: s.expected, ImportedWorktree: imported}
			matches = live == want.taskWorktree(s.issue).Name
		}
	}
	if s.tmux != nil && s.expected.Workspace == "worktree" && (matches || s.facts.Message == taskgraph.MessageOfLaunch) {
		if err := s.w.verifyTaskPane(ctx, s.tmux, s.snapshot, s.attempt, s.c, s.expected); err != nil {
			return err
		}
	}
	s.facts.Place = taskgraph.PlaceDiffers
	if matches {
		s.facts.Place = taskgraph.PlaceMatches
	}
	return nil
}

func (s *taskStart) issuePlaceMatches(live string) bool {
	agent := taskLaunchSpec{Definition: taskLaunchDefinition(s.snapshot, s.attempt), Placement: s.expected,
		Outside: s.issue != s.snapshot.Issue, Worker: s.c.Token}
	return live == "" || agent.mergeCopyAgent() && live == agent.mergeCopy(s.issue)
}

func (s *taskStart) readSandboxWorktree(ctx context.Context) (err error) {
	if !s.podWorktrees || s.newAttempt || s.sandboxWorktree != nil {
		return nil
	}
	if name := s.launch.SandboxWorktree; name != "" {
		s.sandboxWorktree = &name
		return nil
	}
	s.sandboxWorktree, err = s.w.bootStore.FirstSandboxTaskWorktree(ctx, s.launch.TaskLaunch)
	return err
}

// readPredecessor looks for the launch whose process the held relaunch sentence speaks of. Launches between
// that one and this were reserved for the same sentence and started nothing.
func (s *taskStart) readPredecessor(ctx context.Context) error {
	s.facts.Predecessor = taskgraph.PredecessorUnknown
	c, notice := s.c, s.c.Pending.ID
	ended := s.launch
	for {
		previous := ended.TaskLaunch
		previous.Launch--
		var err error
		ended, err = s.w.bootStore.ReadTaskLaunch(ctx, previous, s.launch.TeamRun)
		if errors.Is(err, store.ErrTaskCustodyChanged) {
			return nil
		}
		if err != nil {
			return err
		}
		if ended.ProcessGeneration != 0 || ended.ProcessLocator != nil {
			break
		}
		if ended.Launch <= 1 || ended.Claim != c.Token || ended.RecoveryNotice != notice ||
			ended.EndedAt == nil || ended.Session != "" {
			return nil
		}
	}
	reservation := s.launch
	if ended.Launch+1 < s.launch.Launch && reservation.RecoveryNotice == "" {
		reservation.RecoveryNotice = notice
	}
	matches := func(current supervise.Claim) bool {
		current.Over = current.Over && s.kind != supervise.RetroAfterClose
		return (taskRecoveryNoticeMatches(current, ended, notice) ||
			taskRecoveryReplacementMatches(current, reservation, ended, notice)) &&
			current.Session == c.Session && current.SessionFile == c.SessionFile && current.Role == c.Role
	}
	s.facts.Predecessor = taskgraph.PredecessorDiffers
	if matches(c) {
		s.facts.Predecessor, s.recoverNotice = taskgraph.PredecessorMatches, matches
	}
	return nil
}

func (s *taskStart) readImportedPull(ctx context.Context) error {
	s.facts.ImportedPull = taskgraph.No
	if s.podRuntime && !s.podWorktrees {
		return nil
	}
	retained, err := s.w.revisionlessImportedPull(ctx, s.snapshot, s.attempt, s.issue, s.launch, s.binding)
	if retained {
		s.facts.ImportedPull = taskgraph.Yes
	}
	return err
}

func (s *taskStart) readSessionFit(ctx context.Context) error {
	spec, err := s.w.selectedTaskLaunchSpec(ctx, s.snapshot, s.attempt, s.issue, report.Placement{Repository: s.binding.Repository})
	if err != nil {
		return err
	}
	spec.Way = &s.way
	mismatch, roleType, err := taskSessionMismatch(ctx, s.w.outbox.supervisor.deps.Specs, s.c, s.role, spec, s.m.LastAnswer().Model)
	if err != nil {
		return err
	}
	otherAgent, err := s.w.podPlaceSessionMismatch(ctx, s.snapshot, s.launch, s.agent)
	if err != nil {
		return err
	}
	s.reuseRoleType = roleType
	s.facts.Fit = taskgraph.SessionFit{Read: true, Mismatch: cmp.Or(otherAgent, mismatch)}
	s.facts.NeedsNewProcess = s.needsNewProcess()
	return nil
}

func (s *taskStart) dropMessage(ctx context.Context) error {
	var err error
	if s.facts.Message == taskgraph.MessageRelaunch {
		err = s.m.DropAgentRelaunch(ctx, true)
	} else {
		err = s.m.DropBoundTaskDelivery(ctx, s.launch.TaskLaunch, s.launch.TaskLaunchProof)
	}
	if err != nil {
		return err
	}
	s.c = s.m.View().Claim
	s.readWorker()
	return nil
}

// wait leaves the task until the fact that the step names arrives. Where nothing else brings that fact, it
// asks for a later look at the issue. It gives no error, because an error would bring each notification of
// the issue back every second.
func (s *taskStart) wait(ctx context.Context, step taskgraph.StartStep) error {
	w, launch := s.w, s.launch
	later, soon := func() {}, func() {}
	if w.taskIssues != nil {
		later = func() { w.taskIssues.deferRead(s.hint()) }
		soon = func() { w.taskIssues.readSoon(s.hint()) }
	}
	switch step.Missing {
	case taskgraph.MissingTurnEnd:
		if s.turnEndsUnreported() {
			later()
		}
	case taskgraph.MissingPodRound:
		if s.facts.Failure == taskgraph.FailureNone && !s.facts.AwaitsPod {
			return nil
		}
		if s.kind != supervise.EndsWithIssue {
			// Only the retro's machine holds this wait, and a pass that ends with no error lets that machine go
			// (letWaitingRetrosGo), so no round would open for it.
			return cmp.Or(s.failed, fmt.Errorf("start %s: %w", s.c.Token, runtime.ErrAwaitingPodRound))
		}
		// Only the pod's update round replaces a pod without the slot, and its end asks for this task again.
		// The later look is for a pod that goes without a round.
		later()
	case taskgraph.MissingPreparation:
		later()
	case taskgraph.MissingFreePod:
		if s.podRuntime && !s.outside {
			later()
		}
	case taskgraph.MissingProcessEnd:
		w.log.Warn("a task waits for what its agent's last process left", "error", s.failed)
		soon()
	case taskgraph.MissingLauncher:
		w.log.Warn("the start of a task ordered a program that the launcher of its pod is too old to run; the task starts again the old way", "error", s.failed)
		soon()
	case taskgraph.MissingCheckout:
		w.deferTaskLaunch(launch, s.snapshot.Revision, "its working copy lacks the commit that it starts at", s.failed)
	case taskgraph.MissingKey:
		// Its registration asks for this task again. The later look is for a registration that went unheard.
		later()
		w.log.Info("a task waits until the broker confirms the key of its agent", "issue", launch.Issue, "task", launch.Task,
			"attempt", launch.Attempt, "launch", launch.Launch, "worker", s.c.Token, "generation", s.c.Generation)
	case taskgraph.MissingMessageEnd:
		if step.Reason != "" {
			s.m.TaskMessageBlocked(step.Reason)
		}
	case taskgraph.MissingSession:
		if step.Unbound {
			later()
		}
		if s.session != "" && !s.outside && launch.ProcessGeneration == 0 && s.c.Locator == nil && w.log != nil {
			w.log.Warn("task launch: the launch holds a session that its worker cannot resume; the launch waits",
				"issue", launch.Issue, "task", launch.Task, "attempt", launch.Attempt, "launch", launch.Launch,
				"launch_session", s.session, "worker", s.c.Token, "worker_state", s.c.State, "worker_session", s.c.Session)
		}
	case taskgraph.MissingReports:
		later()
		// A state that the launcher told before the read was owed brought none.
		if w.taskIssues != nil && w.awaitsReport(launch, s.byCommand) == "" {
			w.taskIssues.retryNow(s.snapshot.Issue)
		}
	case taskgraph.MissingMoveEnd:
		w.deferTaskLaunch(launch, s.snapshot.Revision, "a move ends its worker in a tree its issue left",
			fmt.Errorf("%s in tree %s is ending", s.worker, s.m.View().Claim.Tree))
	case taskgraph.MissingOpenPull:
		pull := s.reviewPull()
		reason := fmt.Errorf("pull request %s#%d closed without merging, so review task %s waits for it to reopen or for the plan to change",
			pull.Repository, pull.Number, s.slot.Key)
		w.deferTaskLaunch(launch, s.snapshot.Revision, "its review pull request closed", reason)
		key := fmt.Sprintf("%s/%s#%d", s.snapshot.Issue, strings.ToLower(pull.Repository), pull.Number)
		return w.noticeTaskLaunchOnce(ctx, s.snapshot.Issue, "pr-closed-unmerged", key,
			record.Notice{Kind: "pr-closed-unmerged", Role: claim.RoleArchitect, Reason: reason.Error()})
	}
	return nil
}

func (s *taskStart) turnEndsUnreported() bool {
	f := s.facts
	return f.Worker.State == taskgraph.WorkerInTurn && !f.RunsByCommand &&
		(f.Message == taskgraph.MessageNone || f.Message == taskgraph.MessageOther || f.Message == taskgraph.MessageImported)
}

func (s *taskStart) startForMessage(ctx context.Context) error {
	if allowed, err := s.mayLaunch(ctx); !allowed || err != nil {
		return err
	}
	err := s.m.StartTaskProcess(ctx, "", false, s.kind, nil)
	if s.w.waitsForFailedPod(s.snapshot, err) {
		return nil
	}
	return s.w.deferBehindPreviousTree(s.launch, s.snapshot.Revision, err)
}

func (s *taskStart) refusePlacement(ctx context.Context) error {
	if owed, moved, err := s.w.taskLaunchOwed(ctx, s.client, s.slot, s.launch); dispatch.Missing(err) || moved || err == nil && !owed {
		return nil
	} else if err != nil {
		return err
	}
	if allowed, err := s.w.taskLaunchAllowed(ctx, s.issue); !allowed || err != nil {
		return err
	}
	return s.w.noticeTaskPlacementRefused(ctx, s.c.Role, s.launch, s.bindingErr)
}

// confirm asks Dispatch to confirm the launch with the binding of the step's way, and checks that the answer
// is for that binding.
func (s *taskStart) confirm(ctx context.Context, step taskgraph.StartStep) (over bool, err error) {
	// A start needs it, and a read that fails after the confirmation would leave a confirmed launch behind.
	if err := s.readSandboxWorktree(ctx); err != nil {
		return true, err
	}
	d := s.attempt.Definition
	attests := len(d.Attests) != 0
	switch step.Way {
	case taskgraph.AttachProcess:
		s.binding.Session, s.seen = s.c.Session, s.c.Locator
		if step.Keyed {
			key := s.m.TaskWorkerKey(s.c)
			if key == "" {
				return true, nil
			}
			s.binding.WorkerKey = &key
		}
	case taskgraph.ResumeSession:
		if !step.SessionUntold {
			s.binding.Session = s.session
		}
	}
	if free := s.facts.Worker.Process == taskgraph.ProcessRuns && s.facts.Worker.State == taskgraph.WorkerFree; step.Way == taskgraph.AttachProcess ||
		step.Way == taskgraph.AwaitSession && free && s.facts.Place == taskgraph.PlaceMatches {
		roleType := cmp.Or(s.reuseRoleType, s.c.SessionRun.RoleType)
		if !claim.IsBuiltin(s.role) && d.RolePrompt == nil {
			s.binding.RoleType = roleType
		}
		if attests {
			s.binding.RoleType = taskBindingRoleType(d, roleType)
		}
	}
	earlier, err := s.w.endEarlierTaskLaunches(ctx, s.attempt, s.launch, s.endedLaunch)
	if earlier.Receipt != nil {
		s.w.readTaskIssueAgain(s.snapshot.Issue)
		return true, nil
	}
	if err == nil && step.Keyed && !s.otherReservation {
		if holds, err := s.holdKeyedProcess(ctx); !holds || err != nil {
			return true, err
		}
	}
	if err == nil {
		s.confirmed, err = confirmTaskLaunch(ctx, s.client, s.launch.TaskLaunch, s.binding)
	}
	if err != nil {
		return true, s.w.launchRefused(ctx, s.client, s.issue, s.snapshot.Revision, s.slot, s.launch, err)
	}
	if err := s.checkConfirmed(ctx); err != nil {
		return true, err
	}
	if step.Way == taskgraph.ResumeSession && s.launch.Session == "" {
		if err := s.w.bootStore.RecordTaskSession(ctx, s.launch, s.session); err != nil {
			return true, err
		}
		s.launch.Session = s.session
	}
	pull := s.reviewPull()
	s.facts.Confirmed, s.facts.PullClosed = true, pull != nil && pull.State == "closed"
	return false, nil
}

// holdKeyedProcess records the process of the key in the launch before Dispatch hears of the key. An answer
// that gets lost then leaves the launch a process to end it by. It answers false when the key is no longer that
// process's.
func (s *taskStart) holdKeyedProcess(ctx context.Context) (bool, error) {
	if s.launch.ProcessLocator == nil {
		if err := s.w.bootStore.BindTaskProcessBeforeBrief(ctx, s.launch, *s.c.Locator); err != nil {
			return false, err
		}
	}
	return s.m.TaskWorkerKey(s.c) == *s.binding.WorkerKey, nil
}

func (s *taskStart) checkConfirmed(ctx context.Context) error {
	p := s.confirmed.Placement
	if p == nil {
		return errors.New("Dispatch returned no task launch placement")
	}
	if s.tmux != nil {
		if p.Workspace == "pod" {
			return fmt.Errorf("task %s was confirmed in a pod workspace, which the tmux runtime cannot provide", s.slot.Key)
		}
		if s.binding.Session != "" && p.Workspace == "worktree" &&
			(s.expected.Workspace != "worktree" || s.expected.PlaceKey != p.PlaceKey || !strings.EqualFold(s.expected.Repository, p.Repository)) {
			if err := s.w.verifyTaskPane(ctx, s.tmux, s.snapshot, s.attempt, s.c, *p); err != nil {
				return err
			}
		}
	}
	if legacyProductionTask(s.slot.Key) && (p.PullRequest <= 0 || p.Repository == "" || !preparedCommit(p.Revision)) {
		return store.ErrTaskCustodyChanged
	}
	opening := s.opening
	byIdentity := s.plannedCheck || s.renamePossible
	renamed := s.attempt.PreparedPlacement == nil && p.Repository != "" &&
		(opening != nil && opening.RepositoryID > 0 && opening.PullID > 0 || byIdentity && p.RepositoryID > 0 && p.PullID > 0)
	revisionMatches := p.Revision == s.binding.Revision
	if s.binding.Revision == "" && byIdentity {
		revisionMatches = preparedCommit(p.Revision)
	}
	if s.binding.PullRequest > 0 && (p.PullRequest != s.binding.PullRequest ||
		!renamed && !strings.EqualFold(p.Repository, s.binding.Repository) || !revisionMatches) {
		return store.ErrTaskCustodyChanged
	}
	if opening != nil && !opening.MatchesIdentity(p.RepositoryID, p.PullID) ||
		s.renamePossible && s.attempt.BoundPull != nil && !s.attempt.BoundPull.MatchesIdentity(p.RepositoryID, p.PullID) {
		return store.ErrTaskCustodyChanged
	}
	return nil
}

func (s *taskStart) reviewPull() *dispatch.WorkflowPull {
	if !taskUsesReviewRange(s.attempt.Definition) {
		return nil
	}
	p := s.confirmed.Placement
	identity := &report.ResultPullRequest{RepositoryID: p.RepositoryID, PullID: p.PullID}
	return taskLaunchPull(s.snapshot, p.Repository, p.PullRequest, identity, p.RepositoryID > 0 && p.PullID > 0)
}

// bindText writes the text of the task and, for an agent that reads its task by command, saves it in
// Dispatch. It answers false when Dispatch refused the text and the launch is settled.
func (s *taskStart) bindText(ctx context.Context, step taskgraph.StartStep) (delivery supervise.RequestDeliver, bound bool, err error) {
	w, launch := s.w, s.launch
	branch, err := w.taskLaunchBranch(ctx, s.snapshot, s.attempt, launch, *s.confirmed.Placement)
	if err != nil {
		return delivery, false, err
	}
	roleType := cmp.Or(s.reuseRoleType, s.c.SessionRun.RoleType)
	if step.ByCommand {
		roleType = string(s.served.def.Type)
	}
	text, err := renderTaskLaunchBrief(s.snapshot, s.attempt, launch, s.confirmed,
		taskTextOptions{CommentReviews: w.outbox.supervisor.deps.CommentReviews, TaskByCommand: step.ByCommand, ServesAs: s.served.typeServes, RoleType: roleType, Runs: s.role, Branch: branch})
	if err != nil {
		return delivery, false, err
	}
	if step.ByCommand {
		if step.Do == taskgraph.AttachProcess || step.Do == taskgraph.AwaitSession {
			if err := w.taskTreeHold(ctx, s.issue, s.m.View().Claim); err != nil {
				return delivery, false, err
			}
		}
		saved, err := w.bindTaskText(ctx, s.client, launch, s.binding, s.snapshot, s.confirmed, text)
		if taskCustodyRefusal(err) {
			w.custodyRefusals.note(w.log, launch.TaskLaunch, err)
			var refused *dispatch.Error
			if errors.As(err, &refused) && refused.Status == http.StatusConflict {
				return delivery, false, errors.Join(fmt.Errorf("bind task text for %s attempt %s launch %d: %w", launch.Issue, launch.Attempt, launch.Launch, err),
					w.custodyRefusals.refused(ctx, s.c.Token, launch, err))
			}
			return delivery, false, w.settleRefusedLaunch(ctx, s.client, s.issue, s.snapshot.Revision, s.slot, launch, err)
		}
		if err != nil {
			return delivery, false, errors.Join(err, w.custodyRefusals.refused(ctx, s.c.Token, launch, err))
		}
		if saved.Placement == nil || *saved.Placement != *s.confirmed.Placement {
			return delivery, false, store.ErrTaskCustodyChanged
		}
		s.confirmed, text = saved, saved.TaskText.Text
	}
	delivery = supervise.RequestDeliver{Claim: s.c.Token, ID: launch.BindingID, Task: text, PlanTask: s.slot.Key,
		TaskLaunch: &s.launch.TaskLaunch, TaskLaunchProof: launch.TaskLaunchProof}
	// A delivery to the live session, or one that takes over the imported message, goes to a process that
	// takes a Cipher GitHub role step, so it carries the role of its task.
	if s.routesGitHubRole() && (s.binding.Session != "" || s.facts.Message == taskgraph.MessageImported) && !step.ByCommand {
		delivery.Role = s.taskRole()
		live := step.Do == taskgraph.AttachProcess || step.Do == taskgraph.AwaitSession
		if delivery.GitHubLeaseRole, err = s.taskGitHubLease(ctx, delivery.Role, live); err != nil {
			return delivery, false, err
		}
	}
	if step.ByCommand && s.facts.Message == taskgraph.MessageImported {
		if err := s.m.AdoptQueuedTaskDelivery(ctx, s.queued.ID, delivery, true); err != nil {
			return delivery, false, err
		}
		s.c = s.m.View().Claim
	}
	return delivery, true, nil
}

// adopt makes the message that the worker holds the message of this launch.
func (s *taskStart) adopt(ctx context.Context, step taskgraph.StartStep, delivery supervise.RequestDeliver) (adopted bool, err error) {
	if !step.Adopt || s.c.Pending == nil || step.ByCommand && s.facts.Message == taskgraph.MessageImported {
		return false, nil
	}
	// The bind below reads the claim again, so the message to take over is named first.
	held := s.c.Pending.ID
	if s.facts.Message == taskgraph.MessageOfLaunch {
		// A delivery that bindText gave the role of its task carries it to the held message; any other
		// message gets the role of its task here.
		if delivery.GitHubLeaseRole != "" {
			err = s.bindMessageGitHubRoleAs(ctx, delivery.Role, delivery.GitHubLeaseRole)
		} else {
			err = s.bindMessageGitHubRole(ctx, step.Do == taskgraph.AttachProcess)
		}
		if err != nil {
			return false, err
		}
	}
	return true, s.m.AdoptQueuedTaskDelivery(ctx, held, delivery, false)
}

// attach gives the task to the live session.
func (s *taskStart) attach(ctx context.Context, step taskgraph.StartStep) error {
	w, m, c := s.w, s.m, s.c
	delivery, bound, err := s.bindText(ctx, step)
	if !bound || err != nil {
		return err
	}
	if s.outside {
		if tracker, ok := w.outbox.supervisor.deps.Runtime.(runtime.TaskScopeTracker); ok {
			if err := tracker.TrackTaskScope(ctx, *c.Locator, c.Generation); err != nil {
				return err
			}
		}
	}
	if !step.Keyed {
		if err := w.bootStore.BindTaskProcessSeen(ctx, s.launch, c.Generation, s.seen); err != nil {
			return err
		}
	}
	// The recorded session opens the send of the kept message, so its text is written first.
	adopted, err := s.adopt(ctx, step, delivery)
	if err != nil {
		return err
	}
	if err := w.bootStore.RecordTaskSession(ctx, s.launch, s.binding.Session); err != nil || step.NoticeOnly {
		return err
	}
	if s.facts.Worker.State == taskgraph.WorkerInTurn {
		// The agent can begin the task in this turn, and the holds of its pod know a task only from a look after
		// its bind. A free worker's next turn brings that look.
		w.readTaskIssueAgain(s.snapshot.Issue)
	}
	if allowed, err := s.mayLaunch(ctx); !allowed || err != nil {
		return err
	}
	if err := w.taskTreeHold(ctx, s.issue, m.View().Claim); err != nil {
		return err
	}
	switch {
	case adopted:
		return m.Handle(ctx, supervise.ProjectReleaseCleared{Claim: c.Token})
	case step.ByCommand:
		return nil
	}
	if err := m.Handle(ctx, delivery); err != nil || s.outside {
		return err
	}
	return w.giveEntryOfTaskLaunch(ctx, m)
}

// start starts a process for the task: in the session of the launch, in the kept session at another commit,
// or in a new one.
func (s *taskStart) start(ctx context.Context, step taskgraph.StartStep) (over bool, err error) {
	w, m := s.w, s.m
	delivery, bound, err := s.bindText(ctx, step)
	if !bound || err != nil {
		return true, err
	}
	spec, err := s.launchSpec(ctx, step)
	if err != nil {
		return true, err
	}
	if step.Do == taskgraph.ReplaceSession || step.Do == taskgraph.RestartProcess {
		if free, err := s.stillFree(ctx); !free || err != nil {
			return true, err
		}
		if allowed, err := s.mayLaunch(ctx); !allowed || err != nil {
			return true, err
		}
		if step.Do == taskgraph.RestartProcess {
			err = m.StopReadyTaskProcess(ctx, s.c)
		} else {
			expected := s.c
			if !step.Adopt {
				expected.Pending = nil
			}
			err = m.EndIncompatibleTaskSession(ctx, expected, s.kind, s.role, step.Reason)
		}
		if err != nil {
			return true, err
		}
	}
	if _, err := s.adopt(ctx, step, delivery); err != nil {
		return true, err
	}
	p := s.confirmed.Placement
	s.binding.Repository, s.binding.Revision, s.binding.PullRequest = p.Repository, p.Revision, p.PullRequest
	prepare := func(ctx context.Context, generation uint64, roleType string) error {
		if err := s.confirmAgain(ctx, roleType); err != nil {
			return err
		}
		return w.bootStore.BindTaskProcess(ctx, s.launch, generation)
	}
	nativeInPod := s.podRuntime && !s.outside
	var bindPod func(context.Context, store.SavedTaskLaunch, runtime.Locator) error
	switch {
	case s.podPlacement != nil:
		slot, _ := s.c.Token.Slot()
		uid, lack, err := s.podPlacement.TaskPodPlacement(ctx, s.issue, slot, s.role)
		if err != nil || uid == "" || lack.Any() {
			return true, err
		}
		spec.PodUID, bindPod = uid, w.bootStore.BindTaskProcessAt
	case nativeInPod || s.podRuntime && (s.attempt.Definition.Type == "production" || taskUsesReviewRange(s.attempt.Definition)):
		bindPod = w.bootStore.BindPreparedTaskPod
	}
	if bindPod != nil {
		prepare = nil
		spec.PreparePod = func(ctx context.Context, loc runtime.Locator, roleType string) error {
			if err := s.confirmAgain(ctx, roleType); err != nil {
				return err
			}
			return bindPod(ctx, s.launch, loc)
		}
	}
	if !step.Notice {
		role := s.role
		if step.Do == taskgraph.ResumeSession {
			role = ""
		}
		return s.started(ctx, spec,
			m.StartTaskProcessInRole(withTaskLaunch(ctx, spec), role, s.launch.BindingID, nativeInPod, s.kind, prepare))
	}
	if notice := s.c.Pending.ID; s.launch.RecoveryNotice != notice {
		if err := w.bootStore.MarkTaskRecoveryNotice(ctx, s.launch, notice); err != nil {
			if errors.Is(err, store.ErrTaskCustodyChanged) {
				return true, nil
			}
			return true, err
		}
		s.launch.RecoveryNotice = notice
	}
	if prepare != nil {
		// The start confirms the launch before it takes the notice, so the process needs no second answer.
		prepare = func(ctx context.Context, generation uint64, _ string) error {
			if err := s.launchHold(ctx); err != nil {
				return err
			}
			return w.bootStore.BindTaskProcess(ctx, s.launch, generation)
		}
	}
	return s.started(ctx, spec,
		m.StartTaskProcessWithRecoveryNotice(withTaskLaunch(ctx, spec), s.role, s.launch.BindingID, nativeInPod, s.kind, s.recoverNotice, s.confirmAgain, prepare))
}

func (s *taskStart) stillFree(ctx context.Context) (bool, error) {
	decided, err := s.w.outbox.inboxDecided(ctx, s.c.Token)
	if err != nil {
		return false, err
	}
	state := s.m.View().Claim.State
	if !decided {
		s.w.deferTaskLaunch(s.launch, s.snapshot.Revision, "its worker has to be replaced and still has events to decide",
			fmt.Errorf("%s is %s, and it has not decided the events in its inbox within %s", s.c.Token, state, inboxBound))
		return false, nil
	}
	if state == supervise.StateWorking {
		s.w.deferTaskLaunch(s.launch, s.snapshot.Revision, "its worker has to be replaced and began a turn",
			fmt.Errorf("%s is %s", s.c.Token, state))
		return false, nil
	}
	return true, nil
}

// launchSpec is what the start of the process is built from, with the placement that Dispatch confirmed.
func (s *taskStart) launchSpec(ctx context.Context, step taskgraph.StartStep) (taskLaunchSpec, error) {
	spec, err := s.w.selectedTaskLaunchSpec(ctx, s.snapshot, s.attempt, s.issue, *s.confirmed.Placement)
	if err != nil {
		return spec, err
	}
	spec.ConfirmedReviewBase, spec.ReviewComparison = &s.confirmed.ReviewBase, s.confirmed.ReviewComparison
	spec.SandboxWorktree, spec.Worker = s.sandboxWorktree, s.c.Token
	if (s.tmux != nil || s.podWorktrees) && spec.usesTaskWorktree() && spec.Placement.Revision == "" && spec.ImportedWorktree == "" {
		return spec, fmt.Errorf("task %s has no recorded worktree revision or matching imported workspace", s.slot.Key)
	}
	if s.podWorktrees && spec.usesTaskWorktree() {
		s.launch.SandboxWorktree = spec.taskWorktree(s.issue).Name
	}
	if !step.ByCommand {
		s.way.program = ""
	}
	spec.Way = &s.way
	return spec, nil
}

func (s *taskStart) launchHold(ctx context.Context) error {
	if err := s.w.taskLaunchHold(ctx, s.issue); err != nil {
		return err
	}
	return s.w.taskTreeHold(ctx, s.issue, s.m.View().Claim)
}

// confirmAgain asks Dispatch for the same launch right before its process starts, now with the type of the
// role that serves it.
func (s *taskStart) confirmAgain(ctx context.Context, roleType string) error {
	actual, confirmed := s.binding, s.confirmed
	actual.RoleType = taskBindingRoleType(s.attempt.Definition, roleType)
	current, err := confirmTaskLaunch(ctx, s.client, s.launch.TaskLaunch, actual)
	if err != nil {
		return err
	}
	if current.Placement == nil || *current.Placement != *confirmed.Placement || current.ReviewBase != confirmed.ReviewBase ||
		current.ReportWriteRoute != confirmed.ReportWriteRoute || !report.SameReviewComparison(current.ReviewComparison, confirmed.ReviewComparison) {
		return store.ErrTaskCustodyChanged
	}
	return s.launchHold(ctx)
}

// started says that the pass is over, or brings the next decision how the start failed.
func (s *taskStart) started(ctx context.Context, spec taskLaunchSpec, err error) (over bool, _ error) {
	if err == nil {
		return true, nil
	}
	if s.outside && errors.Is(err, supervise.ErrLaunchesRanOut) {
		err = errors.Join(err, s.w.noticeTaskLaunchFailure(ctx, s.m.View().Claim, s.launch))
	}
	s.failed, s.facts.Failure, s.facts.Launch.Session = err, s.failureOf(spec, err), s.launch.Session
	return false, nil
}

func (s *taskStart) failureOf(spec taskLaunchSpec, err error) taskgraph.StartFailure {
	reads := s.w.taskIssues != nil
	var refusal taskLaunchRefusal
	switch {
	case errors.Is(err, supervise.ErrStopHolds):
		return taskgraph.FailureStopHolds
	case reads && errors.Is(err, errOwnProcessStays):
		return taskgraph.FailureProcessStays
	case s.w.waitsForFailedPod(s.snapshot, err):
		return taskgraph.FailureFailedPod
	case reads && errors.Is(err, runtime.ErrProgramMissing):
		return taskgraph.FailureOldLauncher
	case errors.As(err, &refusal):
		return taskgraph.FailureRefused
	}
	if onlyTaskStartWait(err) {
		switch {
		case errors.Is(err, runtime.ErrAwaitingPodRound):
			return taskgraph.FailurePodRound
		case errors.Is(err, runtime.ErrReportsWait), errors.Is(err, runtime.ErrTaskPreparation), errors.Is(err, runtime.ErrProcessStartStopped):
			return taskgraph.FailurePreparation
		case errors.Is(err, runtime.ErrTaskPodHeld):
			return taskgraph.FailurePodHeld
		case errors.Is(err, supervise.ErrTaskStartPaced):
			return taskgraph.FailurePaced
		}
		return taskgraph.FailureOther
	}
	revision := s.confirmed.Placement.Revision
	var mismatch runtime.MissingCheckout
	if errors.Is(err, runtime.ErrPreparedCheckoutNeedsScopeProof) || !errors.As(err, &mismatch) || mismatch.CheckoutMismatchRevision() != revision ||
		revision == "" && (spec.ImportedWorktree == "" || s.tmux == nil && !s.podWorktrees) {
		return taskgraph.FailureOther
	}
	return taskgraph.FailureCheckout
}

func (s *taskStart) endMismatch(ctx context.Context) error {
	if err := s.w.bootStore.RecordTaskCheckoutMismatch(ctx, s.launch, s.m.View().Claim.Generation); err != nil {
		return err
	}
	retirement, err := s.w.endTaskCheckoutMismatch(ctx, s.launch)
	if retirement.Receipt != nil {
		s.w.readTaskIssueAgain(s.snapshot.Issue)
	}
	return err
}

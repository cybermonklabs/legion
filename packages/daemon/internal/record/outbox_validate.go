package record

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
)

// validateOutboxPayload refuses a payload no row may carry. issue is the row's key
// (OutboxRow.Issue), which a `pause_stop` row's own Issue is read against.
func validateOutboxPayload(issue string, payload OutboxPayload) error {
	switch value := payload.(type) {
	case StatusWrite:
		// A row whose kind is not one of StatusRowKinds can never be queued, and one stored by an
		// older release is given its kind by migration 20261102003600 before this release reads
		// it: so a kind the outbox has no rule for is a kind somebody added to StatusRowKinds
		// and nowhere else, which fails here rather than reaching the outbox to be judged by
		// another kind's rule.
		if !slices.Contains(StatusRowKinds, value.Kind) {
			return fmt.Errorf("outbox status write has unknown kind %q", value.Kind)
		}
		if value.Status == "" {
			return fmt.Errorf("outbox status write has empty status")
		}
		// A reason is posted on the issue before the status lands: a done write's, and an ordinary
		// move's that nothing else on Dispatch explains (workflow's moveReason: a worker's backward
		// move). A hand-over, a re-assertion or a person's handover repeats or carries out a move
		// whose cause is already on the issue, so it posts none.
		if value.Reason != "" && value.Status != "done" && value.Kind != OrdinaryStatusRow {
			return fmt.Errorf("a %s status write to %s carries a reason; only a done write or the workflow's own move does", value.Kind, value.Status)
		}
	case MessagePost:
		// Each is a refusal Dispatch would make of the upload on every run, or a link that would
		// name no document, so the row is refused before it is queued.
		if artifact := value.Artifact; artifact != nil {
			if !artifactSlug.MatchString(artifact.Name) {
				return fmt.Errorf("a message's artifact is named %q, which is no Dispatch slug: runs of lowercase ASCII letters and digits, each two joined by one dash", artifact.Name)
			}
			if strings.TrimSpace(artifact.Content) == "" {
				return fmt.Errorf("a message's artifact %s holds no content", artifact.Name)
			}
			if len(artifact.Content) > MaxMessageArtifactBytes {
				return fmt.Errorf("a message's artifact %s holds %d bytes, more than the %d of one Dispatch document", artifact.Name, len(artifact.Content), MaxMessageArtifactBytes)
			}
		}
		// The role is how the message is found again (Store.NameUndeliveredHookPrompt), and a
		// message that names no prompt names nothing.
		if prompts := value.HookPrompts; prompts != nil {
			if prompts.Role == "" || len(prompts.Paragraphs) == 0 || value.Artifact != nil {
				return fmt.Errorf("a message of undelivered hook prompts requires its role and at least one prompt, and carries no artifact")
			}
		}
	case GateSeed, LingerClose, IssueBranch, CheckBound, ClaimRelease, DesignNewsReconcile:
	case CoreOutage:
		return value.validate()
	case CorePoint:
		return value.validate()
	case TaskBranch:
		if value.Task == "" {
			return fmt.Errorf("a task's branch row requires the task it makes the branch of")
		}
		for branch, head := range value.Heads {
			if branch == "" || !commitid.Valid(head) {
				return fmt.Errorf("a task's branch row keeps each need's branch, and the join branch, with the full commit id it stood at, not %q at %q", branch, head)
			}
		}
	case WaitDue:
		// The id is the one key of the timer: the run is read by it (Store.RunOfWait), so a row
		// with none would end no wait and wake nobody at every attempt.
		if value.ID == "" {
			return fmt.Errorf("a wait's time names no declaration: a wait_due row requires the id of the wait it ends")
		}
	case TaskPullRequestsClose:
		if len(value.Numbers) == 0 || value.Comment == "" {
			return fmt.Errorf("a close of a task's pull requests requires each pull request it closes and the comment it writes on them")
		}
	case TaskCopyRemove:
		if value.Task == "" {
			return fmt.Errorf("a task copy's removal names the task the plan removed")
		}
		if of, part, ok := claim.BranchTask(value.Branch); !ok || of != issue || part == "" {
			return fmt.Errorf("a task copy's removal names the branch of a task of its issue other than the issue's own; %q is not one of %s", value.Branch, issue)
		}
	case PendingBasisSeed:
		if !value.Step.Valid() || value.ArtifactID == "" || value.BasisArtifactID == "" || value.BasisVersion <= 0 || value.Ask == "" || value.Generation == 0 || value.RegisteredAt.IsZero() {
			return fmt.Errorf("a pending-basis seed names the root's step and document, the ancestor's document and the version its request asks approval of, the request, the generation that registered the step and when it registered")
		}
	case ReparentSeed:
		if value.Parent == "" || value.Tree == "" || value.Ran == "" {
			return fmt.Errorf("a re-parent seed names the root's new parent, the live tree that parent is in and why the root stays a tree of its own")
		}
	case CloseRead:
		if value.Generation == 0 {
			return fmt.Errorf("a read of the checks names the generation it was queued for")
		}
	case CloseWaitPublish:
		if value.Generation == 0 {
			return fmt.Errorf("a publish of the close's wait names the generation whose wait it writes")
		}
	case MergeRead:
		return validMergeRead(issue, value)
	case IssueSuspend:
		if value.Tree == "" || value.Generation == 0 || value.TreeGeneration == 0 {
			return fmt.Errorf("issue suspension requires its tree and both workflow generations")
		}
	case IssueWorkspaceCheck:
		if value.Tree == "" || value.Generation == 0 || value.TreeGeneration == 0 || (value.Role == "") != value.Launcher {
			return fmt.Errorf("a release's workspace check requires its tree, both workflow generations and the role whose shim reads the workspace, and names no role where the pod's launcher reads it")
		}
		if value.Launcher && len(value.CloseRoles) > 0 {
			return fmt.Errorf("a workspace check the pod's launcher reads stops no role, so it names no close roles")
		}
		if value.Close && !value.Launcher {
			return fmt.Errorf("a close's workspace check that stops no role is read by the pod's launcher")
		}
		if value.Launcher && value.Claim != "" {
			return fmt.Errorf("a workspace check the pod's launcher reads is read by no claim's shim, so it names no claim")
		}
		if err := namedClaim(value.Claim, issue); err != nil {
			return err
		}
	case IssueRelease:
		if value.Tree == "" || value.Generation == 0 || value.TreeGeneration == 0 {
			return fmt.Errorf("an issue release requires its tree and both workflow generations")
		}
		if value.ReadScope != "" && value.ReadScope != shimwire.ReadScopeAllHeads && value.ReadScope != shimwire.ReadScopeOrdinary {
			return fmt.Errorf("an issue release names the scope of its workspace read as %q or %q, or names none, not %q",
				shimwire.ReadScopeAllHeads, shimwire.ReadScopeOrdinary, value.ReadScope)
		}
	case WorkspaceRemove:
		if value.Linger == 0 {
			return fmt.Errorf("workspace removal requires the root generation of its linger")
		}
	case Notice:
		if !validNoticeKind(value.Kind) {
			return fmt.Errorf("unknown notice kind %q", value.Kind)
		}
		if err := value.validateObligation(issue); err != nil {
			return err
		}
		if value.Kind == RefreshHeldNotice {
			if err := namedClaim(value.Claim, issue); err != nil {
				return err
			}
		}
		if (value.Kind == "catch-up") != (value.CatchUp != nil) {
			return fmt.Errorf("a %s notice carries a catch-up only when it is one", value.Kind)
		}
		if value.Question != nil {
			return fmt.Errorf("a %s notice carries a question; only a controller's agent-question notice does", value.Kind)
		}
		if err := validAgentDecision(value.Kind, value.AgentDecision); err != nil {
			return err
		}
		decision, spec := SpecDecision(value.Kind)
		if !spec && !basisNoticeKind(value.Kind) && (value.Actor != "" || value.Ref != "") {
			return fmt.Errorf("a %s notice carries an actor or a ref; only a spec decision's does, and a basis notice's", value.Kind)
		}
		// A person's changes request on an ancestor's document is no spec decision, and its notice
		// carries the review as a design-changes-requested notice does, since the outbox asks both
		// again (changesRequestKind).
		if carriesReview(value) && !designReview(decision) && !changesRequestKind(value.Kind) {
			return fmt.Errorf("a %s notice carries a review's mark or document; "+
				"only a design-approved or design-changes-requested notice does, and a basis-changes-requested one", value.Kind)
		}
		if value.Decision != "" || value.Root != "" {
			return fmt.Errorf("a %s notice carries a decision or a root; only a parked-decision controller notice does", value.Kind)
		}
		if catchUp := value.CatchUp; catchUp != nil && catchUp.Kept != nil {
			if err := catchUp.Kept.validate(); err != nil {
				return err
			}
		}
		if value.Update != nil {
			return fmt.Errorf("a %s notice carries an update round; only the controller's update-stalled notice does", value.Kind)
		}
		if value.Pause != nil {
			return fmt.Errorf("a %s notice carries a project pause; only the controller's project-paused and project-resumed notices do", value.Kind)
		}
		if value.Slots != nil {
			return fmt.Errorf("a %s notice carries a slots reading; only the controller's tick notice does", value.Kind)
		}
		if (value.OwnerStep != nil) != (value.Kind == OwnerStepNotice) {
			return fmt.Errorf("a %s notice carries the run of an owner's step only when it is an owner-step, and an owner-step names the run it tells", value.Kind)
		}
		if (value.Kind == VolumeNearFullNotice) != (value.Volume != nil) {
			return fmt.Errorf("a %s notice carries a volume sweep only when it is one", value.Kind)
		}
		if volume := value.Volume; volume != nil && (volume.PodUID == "" || volume.Trimmer == "" || volume.Episode <= 0) {
			return fmt.Errorf("a volume-near-full notice requires the pod it is of, the trimmer that swept it and the episode it was in")
		}
		if err := validateNoticeFailure(value.Kind, value.Failure); err != nil {
			return err
		}
		if err := validateNoticeEscalation(value.Kind, value.Reason, value.Escalation); err != nil {
			return err
		}
		if err := validateNoticeGiveUps(value.Kind, value.Role, value.Count, value.GiveUps); err != nil {
			return err
		}
		if err := validateNoticeStopper(value.Kind, value.StoppedBy); err != nil {
			return err
		}
		if err := validateNoticeHeldSince(value.Kind, value.HeldSince); err != nil {
			return err
		}
		if err := validateNoticeHeldIssue(value.Kind, value.HeldIssue); err != nil {
			return err
		}
	case ControllerNotice:
		if _, classed := ControllerNoticeClass(value.Kind); !classed {
			return fmt.Errorf("unknown controller notice kind %q: it has no class (wake, escalation or alert) in the controller notice table", value.Kind)
		}
		if err := value.validateObligation(); err != nil {
			return err
		}
		if (value.Kind == AgentQuestionNotice) != (value.Question != nil) {
			return fmt.Errorf("a %s controller notice carries a question only when it is an agent-question notice", value.Kind)
		}
		if value.Question != nil && value.Question.ID == "" {
			return fmt.Errorf("an agent-question notice names its question's id")
		}
		if err := validAgentDecision(value.Kind, value.AgentDecision); err != nil {
			return err
		}
		if value.Claim != "" && value.Kind != ProviderErrorsNotice && value.Kind != RefreshHeldAlertNotice {
			return fmt.Errorf("a %s controller notice names a claim; only a provider-errors notice speaks for one claim of its role, and a refresh-held-alert names the held claim", value.Kind)
		}
		// The alert of a role held on another project's issue is keyed by this daemon's project, so
		// the claim it names is of its held issue.
		if err := namedClaim(value.Claim, cmp.Or(value.HeldIssue, issue)); err != nil {
			return err
		}
		if value.Kind == ParkedDecisionNotice {
			if !validDecisionKind(value.Decision) || value.Root == "" || value.Ref == "" || !PersonActor(value.Actor) {
				return fmt.Errorf("a parked-decision notice needs a known decision, its tree's root, the decision's Dispatch reference and the person who made it")
			}
		} else if value.Decision != "" || value.Actor != "" || value.Ref != "" || value.Root != "" {
			return fmt.Errorf("a %s controller notice carries a decision, an actor, a ref or a root; only a parked-decision does", value.Kind)
		}
		if carriesReview(Notice(value)) && (value.Kind != ParkedDecisionNotice || !designReview(value.Decision)) {
			return fmt.Errorf("a %s controller notice carries a review's mark or document; only a "+
				"parked-decision notice relaying a design approval or changes request does",
				value.Kind)
		}
		if (value.Kind == UpdateStalledNotice) != (value.Update != nil) {
			return fmt.Errorf("a %s notice carries an update round only when it is one", value.Kind)
		}
		if update := value.Update; update != nil && (update.Round == "" || len(update.Waiting) == 0) {
			return fmt.Errorf("an update-stalled notice requires its round and the claims it waits on")
		}
		if value.Kind != TickNotice && len(value.Held) > 0 {
			return fmt.Errorf("a %s notice carries held issues only when it is a tick", value.Kind)
		}
		if value.Kind != TickNotice && value.Slots != nil {
			return fmt.Errorf("a %s notice carries a slots reading only when it is a tick", value.Kind)
		}
		pauseKind := value.Kind == ProjectPausedNotice || value.Kind == ProjectResumedNotice
		if pauseKind != (value.Pause != nil) {
			return fmt.Errorf("a %s notice carries a project pause only when it is a project-paused or a project-resumed notice", value.Kind)
		}
		if pause := value.Pause; pause != nil {
			if value.Reason != "" {
				return fmt.Errorf("a %s notice carries its reason in its pause, not beside it", value.Kind)
			}
			if err := pause.validate(value.Kind); err != nil {
				return err
			}
		}
		if value.Volume != nil {
			return fmt.Errorf("a %s controller notice carries a volume sweep; a filling issue pod's volume is its own architect's to read", value.Kind)
		}
		if err := validateNoticeFailure(value.Kind, value.Failure); err != nil {
			return err
		}
		if err := validateNoticeEscalation(value.Kind, value.Reason, value.Escalation); err != nil {
			return err
		}
		if err := validateNoticeStopper(value.Kind, value.StoppedBy); err != nil {
			return err
		}
		if err := validateNoticeHeldSince(value.Kind, value.HeldSince); err != nil {
			return err
		}
		if err := validateNoticeHeldIssue(value.Kind, value.HeldIssue); err != nil {
			return err
		}
		if value.Kind == ArchitectStalledNotice && value.Reason == "" {
			return fmt.Errorf("an architect-stalled notice carries the reason that names its arm, the root and what the record says")
		}
		if err := validateNoticeGiveUps(value.Kind, value.Role, value.Count, value.GiveUps); err != nil {
			return err
		}
	case SuperviseRequest:
		if !validSuperviseOp(value.Op) {
			return fmt.Errorf("unknown supervise operation %q", value.Op)
		}
		if err := value.validateObligation(); err != nil {
			return err
		}
		if err := namedClaim(value.Claim, value.ClaimIssue(issue)); err != nil {
			return err
		}
		if value.Op == "start" && value.Tree == "" {
			return fmt.Errorf("supervise start requires tree")
		}
		if value.Op == "start" && value.Role == "" {
			return fmt.Errorf("supervise start requires role")
		}
		if value.Branch != "" {
			key, slug, ok := claim.BranchTask(value.Branch)
			if value.Op != "start" || (value.Task == "" && !value.News) || !ok || slug == "" || key != issue {
				return fmt.Errorf("a supervise %s on %s names branch %q; only a start of a task or a start for news can name a task branch of its own issue", value.Op, issue, value.Branch)
			}
		}
		if (value.Op == "tree_close") != (value.Linger != 0) {
			return fmt.Errorf("a tree close, and only a tree close, names the root generation of its linger")
		}
		if value.Op == "retire_task" && (value.Role == "" || value.Phase == "" || value.Task != "" || value.NeedsSlot) {
			return fmt.Errorf("a supervise retire_task names the role and the phase whose task it retires, and carries no task")
		}
		if value.ResumeTask && (value.Op != "start" || value.Task == "" || value.Phase == "") {
			return fmt.Errorf("a supervise resume task requires a start with a task and a phase")
		}
		if value.ResendEntry && (value.Op != "start" || value.Task == "" || value.Phase == "") {
			return fmt.Errorf("a supervise start that resends the entry its role's row names requires a start with a task and a phase")
		}
		if value.NeedsSlot && (value.Op != "start" || value.Task == "" || value.Phase == "") {
			return fmt.Errorf("a supervise start held for an admission slot requires a start with a task and a phase")
		}
		if value.Relaunch && (value.Op != "start" || value.Task != "" || value.Phase == "" || value.NeedsSlot) {
			return fmt.Errorf("the relaunch half of a start carries a phase and no task, and waits for no slot")
		}
		if value.Op == "retire_look" && (!worksCheck(value.Role) || value.CheckLook <= 0 || value.CheckOpenedAt.IsZero() || value.Phase != "" || value.Task != "") {
			return fmt.Errorf("a supervise retire_look names the implementer or the tester, the look and the time its check opened, and carries no phase and no task")
		}
		if value.CheckLook != 0 && (value.CheckLook < 0 || (value.Op != "start" && value.Op != "retire_look") || !worksCheck(value.Role) || value.Phase != "") {
			return fmt.Errorf("a supervise check look names a start of the implementer or the tester with no phase, or the retire_look of such a look; no other request carries one")
		}
		if value.LookID != "" && (value.Op != "start" || value.CheckLook == 0) {
			return fmt.Errorf("a supervise %s names a look id; only the start of a look names one", value.Op)
		}
		if value.LookReissue && value.LookID == "" {
			return fmt.Errorf("a supervise %s marks the new task of an open look and names no look id; only a start that names the look id is marked so", value.Op)
		}
		if value.Reported && value.Op != "retire_look" {
			return fmt.Errorf("a supervise %s says the look was reported; only a retire_look says it", value.Op)
		}
		if value.RetroRun != 0 && (value.Op != "start" || !claim.IsRole(value.Role) || value.Phase != "" || value.Entry != 0 ||
			value.CheckLook != 0 || value.News || value.NeedsSlot || value.RetroWake) {
			return fmt.Errorf("a supervise retro run names a start of a role of the issue with no phase, no entry and no look, for neither news nor a slot nor a wake of the root architect")
		}
		if value.RetroWake && !plainArchitectWake(value) {
			return fmt.Errorf("a supervise retro wake names a start of the architect with a wake kind and no phase, no entry, no look and no retro run, for neither news nor a slot")
		}
		if value.ExitWake && (!plainArchitectWake(value) || value.RetroRun != 0 || value.RetroWake || value.FirstMessage) {
			return fmt.Errorf("a supervise exit wake names a start of the architect with a wake kind and no phase, no entry, no look and no retro run, for neither news nor a slot nor a retro's finding nor a first message's start")
		}
		if value.Awaiting != nil && (value.Op != "start" || value.Role != claim.RoleArchitect || value.Task != "" || value.Phase != "" || value.Kept != nil) {
			return fmt.Errorf("a supervise start that carries an answered wait is an architect's start with no task, no phase and no kept decisions")
		}
		if value.News && (value.Op != "start" || value.Task != "" || value.Entry != 0 || value.RuleResume || value.CheckLook != 0 ||
			(value.Phase == "") != (value.Role == claim.RoleArchitect)) {
			return fmt.Errorf("a supervise start for news alone carries no task and no entry, and names the phase of the holder it tells, or none for an architect")
		}
		if value.ReleaseResume && (value.Op != "start" || value.Phase != "" || value.Entry != 0 || value.CheckLook != 0 || value.News) {
			return fmt.Errorf("a supervise release resume names a start with no phase, no entry, no look and no news")
		}
		if value.Kept != nil {
			if value.Op != "start" || value.Task == "" {
				return fmt.Errorf("only a supervise start with a task names the decisions it kept")
			}
			if err := value.Kept.validate(); err != nil {
				return err
			}
		}
		if value.Op == "pause_stop" && (value.Pause <= 0 || !claim.IsRole(value.Role)) {
			return fmt.Errorf("a pause's stop names its pause and the role it stops; it names pause %d and role %q", value.Pause, value.Role)
		}
		if value.Issue != "" && (value.Op != "pause_stop" || !claim.IsIssueKey(value.Issue) || claim.IsIssueKey(issue)) {
			return fmt.Errorf("a supervise %s names the issue %q on a row keyed by %q; only a pause's stop keyed by its project names its claim's issue, and that is an issue key",
				value.Op, value.Issue, issue)
		}
		if value.Op == "pause_stop" && value.Issue == "" && !claim.IsIssueKey(issue) {
			return fmt.Errorf("a pause's stop keyed by %q, which is no issue key, names the issue of the claim it stops", issue)
		}
		if value.Pause < 0 || (value.Pause != 0 && value.Op != "pause_stop" && value.Op != "start") {
			return fmt.Errorf("a supervise %s names pause %d; only a pause's stop and a start name one", value.Op, value.Pause)
		}
		if value.WakeKind != "" && (value.Op != "start" || !validWakeKind(value.WakeKind)) {
			return fmt.Errorf("a supervise %s names the wake kind %q; only a start names one, and it is one of the pods wake kinds", value.Op, value.WakeKind)
		}
		if value.WakeKind == pods.WakePause && value.Pause == 0 {
			return fmt.Errorf("a start for a %s wake names the pause that owed it", value.WakeKind)
		}
		if value.WakeDetail != "" && value.WakeKind == "" {
			return fmt.Errorf("a supervise %s names a wake detail and no wake kind; only a wake's start names one", value.Op)
		}
		if value.TurnStart != nil && value.Op != "suspend" {
			return fmt.Errorf("a supervise %s names a turn start; only a left pod's close's suspend names one", value.Op)
		}
		if at := value.StartAt; at != nil && (value.Op != "start" || at.Bookmark == "" || at.Base == "") {
			return fmt.Errorf("a supervise %s names where the working copy starts, and only a start names it, with the bookmark and the base", value.Op)
		}
		if value.AfterSignOff && !signOffStart(value) {
			return fmt.Errorf("a supervise %s of the %s in phase %q is marked as the merger's start after the owner's sign-off; only a start of the merger in merging that carries a task and its entry, or a pause's start of that merger with no phase, no entry and no task, is marked so",
				value.Op, value.Role, value.Phase)
		}
		if value.FirstMessage && !firstMessageStart(value) {
			return fmt.Errorf("a supervise %s of the %s is marked as a first message's start; only a start of a role message's wake that names its detail, with no phase, no task and no entry, for neither news nor a slot nor a fresh session nor a retro's wake nor a sign-off, is marked so",
				value.Op, value.Role)
		}
	case RoleMessage:
		if value.Role == "" {
			return fmt.Errorf("role message requires role")
		}
		if value.Body == "" {
			return fmt.Errorf("role message requires body")
		}
		if c := value.Conflict; c != nil {
			if _, _, valid := claim.Token(value.Role).Cut(); !valid || c.Generation == 0 ||
				c.Phase == "" || c.Repo == "" || c.Number <= 0 || c.Head == "" {
				return fmt.Errorf("conflict notice requires a claim token, generation, phase, repository, pull request and head")
			}
		}
	case GatedStepsPublish:
		if value.Project == "" {
			return fmt.Errorf("a gated-steps publish requires the project whose row it writes")
		}
		for _, step := range value.Steps {
			if !step.Valid() {
				return fmt.Errorf("a gated-steps publish names %q, which is no design-gate step", step)
			}
		}
	case ProjectControllerPublish:
		if !claim.IsProjectKey(issue) {
			return fmt.Errorf("a project controller publication requires a bare project key, got %q", issue)
		}
	// Dispatch refuses each of these as 400 INVALID_ISSUE, which the executor's rule retries
	// rather than ends, so a row carrying one would be sent for as long as the issue lives:
	// the enqueue is where such a set stops.
	case DesignGatesPublish:
		if value.Issue == "" {
			return fmt.Errorf("a design-gates publish requires the issue whose gates it writes")
		}
		named := make(map[DesignStep]bool, len(value.Gates))
		for _, gate := range value.Gates {
			if !gate.Step.Valid() {
				return fmt.Errorf("a design-gates publish names %q, which is no design-gate step", gate.Step)
			}
			if gate.ArtifactID == "" {
				return fmt.Errorf("a design-gates publish names no document for the %s step", gate.Step)
			}
			if named[gate.Step] {
				return fmt.Errorf("a design-gates publish names the %s step twice", gate.Step)
			}
			named[gate.Step] = true
		}
	case RoleHoldersPublish:
		if value.Issue == "" {
			return fmt.Errorf("a role-holders publish requires the issue whose role sessions it writes")
		}
	// A state row's message is what Dispatch writes its observations from, so each state row, the
	// claim writes' among them, is checked here by the checks package stateevent holds for its kind
	// (Change.Validate, Admission.Validate, Boot.Validate): checks of the row's own fields, not of
	// the whole message.
	case StateChange:
		if err := stateevent.Change(value).Validate(); err != nil {
			return err
		}
	case StateAdmission:
		if err := stateevent.Admission(value).Validate(); err != nil {
			return err
		}
	case StateBoot:
		if err := stateevent.Boot(value).Validate(); err != nil {
			return err
		}
	case WorkerEvent:
		if err := value.validate(); err != nil {
			return err
		}
	case CheckWakeDue:
		if value.Look <= 0 {
			return fmt.Errorf("check wake requires the look it was named at")
		}
		if value.Reason == "" {
			return fmt.Errorf("check wake requires the reason it wakes the check")
		}
		if value.RecheckHold && (value.OpenedAt.IsZero() || !value.WakeAt.IsZero()) {
			return fmt.Errorf("a check hold recheck must name its opening and no ordinary wake")
		}
	case CheckLook:
		if value.Look <= 0 {
			return fmt.Errorf("check look bound requires the look it bounds")
		}
	case RetroBound:
		if value.Generation == 0 {
			return fmt.Errorf("retro bound requires the run it bounds")
		}
	case PhaseEnded:
		if !claim.IsRole(value.Role) || value.Role == claim.RoleArchitect {
			return fmt.Errorf("a phase-ended message goes to the worker whose phase ended, never to an architect, which its awaiting-children notice tells; %q is neither", value.Role)
		}
		if err := namedClaim(value.Claim, issue); err != nil {
			return err
		}
		if value.From == "" || value.From == phase.AwaitingChildren || value.To != phase.AwaitingChildren {
			return fmt.Errorf("a phase-ended message names the phase that ended and awaiting_children, the phase the parent waits in; it names %q and %q", value.From, value.To)
		}
		if value.Reason == "" {
			return fmt.Errorf("a phase-ended message carries the open children that hold the parent")
		}
		if dropped := value.MergeForward; dropped != nil && (dropped.Head == "" || dropped.Base == "") {
			return fmt.Errorf("a phase-ended message that names a dropped merge forward names its head and its base; it names head %q and base %q", dropped.Head, dropped.Base)
		}
		// The role is one a merge forward's ask goes to (MergeForwardReaches on MergeForwardAsk),
		// the role asked (MergeForward.Asked), which awaitChildren writes on every dropped merge
		// forward (DroppedMergeForward.Role): a row with another role, or none, would address its
		// message to no role that was asked.
		if dropped := value.MergeForward; dropped != nil && !MergeForwardReaches(MergeForwardAsk, dropped.Role) {
			return fmt.Errorf("a phase-ended message that names a dropped merge forward names the role it was asked of, the implementer, the merger or a role the issue's plan defines; it names %q", dropped.Role)
		}
	case HookPrompt:
		if value.Hook == "" {
			return fmt.Errorf("a hook prompt carries the name of the hook that fired it")
		}
		if !claim.IsRole(value.Role) || value.Role == claim.RoleArchitect {
			return fmt.Errorf("a hook prompt goes to a phase worker of the issue, never to an architect, whose own wake the daemon writes as a notice; %q is neither", value.Role)
		}
		if err := namedClaim(value.Claim, issue); err != nil {
			return err
		}
		// A move back is one by the order of the issue's task (workflow's Walk.MovesBack), which need
		// not be today's, so the pair is any pair the daemon counts (phase.MovePairs): two different
		// workflow phases, or step-step.
		if !phase.IsMovePair(value.From, value.To) {
			return fmt.Errorf("a hook prompt names the move back that fired it; %q to %q is no move back", value.From, value.To)
		}
		if value.Count <= 0 {
			return fmt.Errorf("a hook prompt counts the move that fired it, so its count is one or more; it is %d", value.Count)
		}
		if value.Prompt == "" {
			return fmt.Errorf("a hook prompt carries the hook's own words, which the daemon puts in front of the role")
		}
	case CapPrompt:
		if !claim.IsRole(value.Role) || value.Role == claim.RoleArchitect {
			return fmt.Errorf("a kept prompt to a task's agent goes to an agent of a task's step, never to an architect, whom the daemon tells by notice; %q is neither", value.Role)
		}
		// The claim is one of the row's own issue (claim.Token.Cut), whose role topic the prompt
		// is published to.
		if of, _, ok := value.Claim.Cut(); !ok || !strings.HasSuffix(of, "-"+strings.ToLower(issue)) {
			return fmt.Errorf("a kept prompt to the %s names the claim of an agent of %s; it names %q", value.Role, issue, value.Claim)
		}
		if value.Body == "" {
			return fmt.Errorf("a kept prompt to a task's agent carries the words its agent is told")
		}
	case UpdateAsk:
		if !claim.IsRole(value.Role) {
			return fmt.Errorf("an update ask goes to a role whose process runs in the issue's pod, the architect among them; %q is no role", value.Role)
		}
		if err := namedClaim(value.Claim, issue); err != nil {
			return err
		}
		if value.Round == "" {
			return fmt.Errorf("an update ask names the round it asks for")
		}
		if value.Text == "" {
			return fmt.Errorf("an update ask carries the text the sweep built for its round")
		}
	case MergeQueueRead:
		if value.Number < 1 || value.Head == "" {
			return fmt.Errorf("a merge-queue read names the pull request it reads and the head that left the queue; it names #%d at %q", value.Number, value.Head)
		}
	case MergeQueueRemoval:
		if value.Number < 1 || value.Head == "" {
			return fmt.Errorf("a merge-queue removal names the pull request that left the queue and the head it left at; it names #%d at %q", value.Number, value.Head)
		}
	case ConflictConfirm:
		if value.Number < 1 || value.Head == "" {
			return fmt.Errorf("a conflict confirm names the pull request it reads again and the head the first read found conflicting; it names #%d at %q", value.Number, value.Head)
		}
		if value.FirstReadAt.IsZero() {
			return fmt.Errorf("a conflict confirm names when the first read it reads again was made; its read of #%d at %q names no time", value.Number, value.Head)
		}
	case ForwardMergeRead:
		if value.ID == "" || value.Number < 1 || value.Generation == 0 || value.Head == "" {
			return fmt.Errorf("a forward-merge read names its identity, generation, pull request and new head; it names %q, %d, #%d at %q",
				value.ID, value.Generation, value.Number, value.Head)
		}
	case MergeForwardMessage:
		if _, known := mergeForwardRoles[value.Step]; !known {
			return fmt.Errorf("a merge-forward message is an ask, a hold, a landed or a review, or a withdrawal; %q is none of them", value.Step)
		}
		if !MergeForwardReaches(value.Step, value.Role) {
			return fmt.Errorf("a merge-forward ask goes to the implementer or the merger, a hold or a landed to the planner, the tester, the reviewer or the merger, a review to the reviewer, and a withdrawal to the implementer, each but the review also to a role the issue's plan defines; a %s to %q is none of these", value.Step, value.Role)
		}
		if err := namedClaim(value.Claim, issue); err != nil {
			return err
		}
		if value.Head == "" || value.Base == "" || value.Phase == "" || value.PullRequest < 1 {
			return fmt.Errorf("a merge-forward message names the head, the base branch, the phase the issue stays in and the pull request; it names %q, %q, %q and #%d", value.Head, value.Base, value.Phase, value.PullRequest)
		}
		if value.Step == MergeForwardHold || value.Step == MergeForwardLanded {
			if value.Phase == phase.Step {
				// A row names no step of the task, so at step the worker it goes to, the role of the
				// open run (MergeForwardWorker), must be a role the issue's plan defines, the only
				// kind of role that runs as step.
				if !claim.IsPlanRoleName(value.Role) {
					return fmt.Errorf("a merge-forward hold or landed naming %q goes to the role of the running step, a role the issue's plan defines; a %s goes to %q", value.Phase, value.Step, value.Role)
				}
			} else if !roleRunsAs(value.Role, value.Phase) {
				// Outside step the worker of a phase is a role whose step runs as that phase,
				// whichever run works it (MergeForwardWorker): the row holds no run and no plan, so the
				// role it names must run as the phase it names.
				return fmt.Errorf("a merge-forward hold or landed goes to the worker of the phase it names; a %s naming %q goes to a role whose step runs as %s, and %q runs as another", value.Step, value.Phase, value.Phase, value.Role)
			}
		}
		// The merger is asked only in merging. Another role's ask stays valid in merging: the ask of
		// the implementation step's agent is owed there too, and a row that sends it again names the
		// phase the issue stands at (workflow's mergeForwardMessageOf).
		if value.Step == MergeForwardAsk && value.Role == claim.RoleMerger && value.Phase != phase.Merging {
			return fmt.Errorf("a merge-forward ask goes to the merger only while the issue stands in merging; this one names %q", value.Phase)
		}
		landing := value.Step == MergeForwardLanded || value.Step == MergeForwardReview
		if landing != (value.Landed != "") {
			return fmt.Errorf("a merge-forward landed or review names the head that landed, and an ask or a hold names none; a %s names %q", value.Step, value.Landed)
		}
		if mergeForwardReason(value.Why, value.Base, nil) == "" && (value.Why != "" || !landing) {
			return fmt.Errorf("a merge-forward ask or hold names why the daemon acted, as one of R0's reasons, and a landed or a review names one of them or none; a %s names %q", value.Step, value.Why)
		}
		if value.Step != MergeForwardAsk && value.SentLaunch != 0 {
			return fmt.Errorf("only a merge-forward ask sent again at a launch names the launch it was sent at; a %s names %d", value.Step, value.SentLaunch)
		}
	case AgentMessage:
		if !claim.IsRole(value.Role) {
			return fmt.Errorf("a message for a released agent names the agent's role on the issue; %q is no role", value.Role)
		}
		if err := namedClaim(value.Claim, issue); err != nil {
			return err
		}
		if value.Session == "" || value.Text == "" {
			return fmt.Errorf("a message for a released agent names the session it was handed off for and carries the text the agent is told")
		}
		if value.Decision != nil && value.Decision.ID == "" {
			return fmt.Errorf("a decision a message for a released agent carries names the decision's id")
		}
	// The rest of what Dispatch takes is Dispatch's to judge, and a value it refuses ends the row
	// with a warning (the outbox's permanentRefusal). These two it would not: an empty id
	// addresses the route's parent path, which Dispatch's router answers NOT_FOUND "no route for
	// …", the one answer the row waits on for ever; and a write without the step's identity is
	// refused only when it is the record's first, so the same defect would make a record on one
	// run and none on another.
	// A rating is held whole here too, though Dispatch's rating route would refuse half of one: the
	// workflow (rateRetro) writes the rating and its reason as one value, so a rating of 0 or an
	// empty reason, which is what a stored row naming only one of the two reads as, is a defect of
	// the daemon, refused where it is queued rather than found by a warning after the completion
	// that carried it committed. The experiment and the variant of the record's issue are held
	// whole for the same reason: they are one value, which a row naming one of them alone breaks.
	// So are the repository and the number of the pull request the run worked on, whose number
	// Dispatch takes from 1 alone, and whose repository it takes in the owner/name form GitHub
	// allows alone: a pair it refuses is a 400 STEP_INPUT that ends the row, and the run's end would
	// be lost with it.
	// Dispatch strips a trailing .git without regard to case before checking the name.
	// It therefore rejects names such as acme/.GIT even though ghrepo.Parse accepts them.
	case StepRecord:
		if _, err := uuid.Parse(value.ID); err != nil {
			return fmt.Errorf("a step record names no uuid as its id; it names %q", value.ID)
		}
		if value.Task == "" || value.Kind == "" || value.Role == "" {
			return fmt.Errorf("a step record carries its task, kind and role on every write; it carries %q, %q and %q", value.Task, value.Kind, value.Role)
		}
		// The words and the place rule are Dispatch's own (steprecord, from contracts): one it
		// refuses is a 400 STEP_INPUT that ends the row, and the run would have no record.
		if !steprecord.PlaceHolds(value.Kind, value.Step) {
			return fmt.Errorf("a step record's step %d is no place of a run of kind %q", value.Step, value.Kind)
		}
		if value.Result != nil && !slices.Contains([]string{steprecord.ResultPassed, steprecord.ResultFailed, steprecord.ResultStopped}, *value.Result) {
			return fmt.Errorf("a step record's result %q is no result of a run", *value.Result)
		}
		if value.PlanRating != nil && (value.PlanRating.Rating == 0 || value.PlanRating.Reason == "") {
			return fmt.Errorf("a step record carries the rating of the plan with its reason or neither; it carries the rating %d with the reason %q",
				value.PlanRating.Rating, value.PlanRating.Reason)
		}
		if value.StepExperiment != nil && (value.StepExperiment.Experiment == "" || value.StepExperiment.Variant == "") {
			return fmt.Errorf("a step record carries the experiment of its issue with its variant or neither; it carries the experiment %q with the variant %q",
				value.StepExperiment.Experiment, value.StepExperiment.Variant)
		}
		if pull := value.StepPullRequest; pull != nil {
			if pull.Repo == "" || pull.Number < 1 {
				return fmt.Errorf("a step record names its pull request's repository with its number or neither, the number 1 or more; it names the repository %q with the number %d",
					pull.Repo, pull.Number)
			}
			if _, err := ghrepo.Parse("a step record's pull request repository", pull.Repo); err != nil {
				return err
			}
		}
		// Dispatch refuses a whole write whose set model or answers break its rules (400
		// STEP_INPUT), which ends the row, and the step's end would never land. The workflow
		// builds both within those rules, so a write outside them is a defect of the daemon. A set
		// model of "" is left out, as Dispatch takes any text field sent as "".
		if value.SetModel != nil && *value.SetModel != "" && !steprecord.AgentTextHolds(*value.SetModel) {
			return fmt.Errorf("a step record's set model %q is not an agent's text Dispatch takes", *value.SetModel)
		}
		if value.Profile != nil && *value.Profile != "" && !steprecord.AgentTextHolds(*value.Profile) {
			return fmt.Errorf("a step record's profile %q is not an agent's text Dispatch takes", *value.Profile)
		}
		if err := answersHold(value.Answers); err != nil {
			return err
		}
	// The rest of a plan Dispatch judges, as it judges a step record's; its id is held here for the
	// same reason a step record's is.
	case PlanRecord:
		if _, err := uuid.Parse(value.ID); err != nil {
			return fmt.Errorf("a plan record names no uuid as its id; it names %q", value.ID)
		}
	// An attestation names its key and its whole fact on every write, as task_attestations holds
	// them (PutAttestation refuses a row without its heads, step or verdict), and the id of the
	// attesting run's step record, which Dispatch takes as a uuid, or "" where the store found no
	// run (queueAttestationRecord), which its publication ends without a write. A row breaking
	// either is a defect of the daemon, refused where it is queued. The rest Dispatch judges.
	case AttestationRecord:
		if value.Generation == 0 || value.Task == "" || value.Attester == "" || value.Place < 1 {
			return fmt.Errorf("an attestation record names its generation, task, attester and place; it names %d, %q, %q and %d",
				value.Generation, value.Task, value.Attester, value.Place)
		}
		if value.Step != "" {
			if _, err := uuid.Parse(value.Step); err != nil {
				return fmt.Errorf("an attestation record names the attesting run's step record by its uuid, or none; it names %q", value.Step)
			}
		}
		if value.SourceHead == "" || value.ReadHead == "" || !slices.Contains([]string{"pass", "fail", "read"}, value.Verdict) {
			return fmt.Errorf("an attestation record carries both heads and a verdict of pass, fail or read; it carries %q, %q and %q",
				value.SourceHead, value.ReadHead, value.Verdict)
		}
	case GatewayClass:
		if err := value.Validate(); err != nil {
			return err
		}
	case PullRequestLinkRead:
		if value.Repo == "" || value.Number < 1 {
			return fmt.Errorf("a linked pull request's read names the repository and the number of the pull request it reads; it names %q#%d",
				value.Repo, value.Number)
		}
	case PullRequestBranchRead:
		if value.Generation == 0 || value.Repo == "" || value.Number < 1 || len(value.Branches) == 0 || slices.Contains(value.Branches, "") {
			return fmt.Errorf("a branch read names the generation, the pull request that closed and each branch it reads; it names generation %d, %q#%d and %q",
				value.Generation, value.Repo, value.Number, value.Branches)
		}
	case StackedCarryRead:
		if value.Repo == "" || value.Branch == "" || value.Base == "" || value.After.IsZero() || value.Commit == "" || value.Number < 1 || value.Head == "" {
			return fmt.Errorf("a stacked carry read names the repository, the wait's pull request branch, base and time, the waiting merge's commit, and the pull request that merged and its head; it names %q, %q on %q at %v, %q, #%d and %q",
				value.Repo, value.Branch, value.Base, value.After, value.Commit, value.Number, value.Head)
		}
	default:
		return fmt.Errorf("unknown outbox payload %T", payload)
	}
	return nil
}

// carriesReview says whether n carries anything of a person's review of a design document:
// Dispatch's mark of it (Review) or the document it is of (Artifact). The two travel together,
// so one rule of the kinds that may carry them holds both.
func carriesReview(n Notice) bool {
	return n.Review.Seq != 0 || !n.Review.At.IsZero() || n.Artifact != ""
}

// designReview says whether decision is a person's review of a design document, an approval or a
// changes request: the two decisions whose notice, and whose relay to the controller, may carry
// the review's mark and document (carriesReview).
func designReview(decision DecisionKind) bool {
	return decision == DecisionDesignApproved || decision == DecisionDesignChangesRequested
}

// validateNoticeFailure holds a notice's failure record to the two kinds that report a claim's
// failure: the hold a phase worker's failed claim puts its issue in and the worker-died that
// names the death (workflow's claimFailed). Both arms of the switch above call it, because a
// controller notice of either kind is a converted copy of the architect's (workflow's
// noticeWithController), and a rule written in one arm alone would take the copy of a notice the
// other refused.
//
// A notice of either kind carrying no record is valid and stays valid: the escalation's held
// notice and the re-admission's report a hold rather than a failure (workflow's retryOrEscalate,
// HeldNotice), a failure the daemon recorded no cause for names none, and a record Published
// never drops is a record no re-hold of these kinds can be refused for want of.
func validateNoticeFailure(kind NoticeKind, failure *NoticeFailure) error {
	if failure == nil {
		return nil
	}
	if kind != "held" && kind != "worker-died" {
		return fmt.Errorf("a %s notice names a claim failure; only a held or a worker-died notice does", kind)
	}
	if failure.Cause == "" {
		return fmt.Errorf("a %s notice naming a claim failure names the cause it failed under", kind)
	}
	return nil
}

// validateNoticeEscalation holds the architect's own words for an escalation to the one notice
// that carries them: the held notice of that escalation, which names it in reason (workflow's
// retryOrEscalate). Both arms of the switch above call it, as they call validateNoticeFailure
// and for the same reason — the controller reads a converted copy of the architect's notice.
//
// The rule is positive rather than a list of the kinds that may not carry it: an escalation
// that named no reason carries none, and every other notice carries none at all.
func validateNoticeEscalation(kind NoticeKind, reason, escalation string) error {
	if escalation == "" {
		return nil
	}
	if kind != "held" || reason != string(HoldEscalated) {
		return fmt.Errorf("a %s notice with reason %q carries the architect's words for an escalation; only a held notice of an escalation does", kind, reason)
	}
	return nil
}

// validateNoticeGiveUps holds a notice's count and named give-ups to the intake-gave-up notice,
// which counts one give-up or more, names between one and min(Count, giveUpNoticeNames) of them,
// each by its record's positive id, and carries no role, since it is the controller's alone.
// Every other kind carries neither. Both arms of the switch above call it, as they call
// validateNoticeFailure: a Notice can never be of this kind, so there it refuses any count.
func validateNoticeGiveUps(kind NoticeKind, role claim.Role, count int, giveUps []NoticeGiveUp) error {
	if kind != IntakeGaveUpNotice {
		if count != 0 || len(giveUps) > 0 {
			return fmt.Errorf("a %s notice carries a count or names give-ups; only an intake-gave-up notice does", kind)
		}
		return nil
	}
	if count < 1 {
		return fmt.Errorf("an intake-gave-up notice counts one give-up or more, not %d", count)
	}
	if most := min(count, giveUpNoticeNames); len(giveUps) < 1 || len(giveUps) > most {
		return fmt.Errorf("an intake-gave-up notice that counts %d names between 1 and %d of them, not %d", count, most, len(giveUps))
	}
	for _, giveUp := range giveUps {
		if giveUp.ID <= 0 {
			return fmt.Errorf("an intake-gave-up notice names each give-up by its positive record id, not %d", giveUp.ID)
		}
	}
	if role != "" {
		return fmt.Errorf("an intake-gave-up notice carries no role, not %q: it is the controller's alone", role)
	}
	return nil
}

// validateNoticeStopper holds the claim of the architect that stopped a task to the one notice
// that carries it: the task-stopped notice of its owner's stop_task (workflow's taskStopped),
// which the daemon's executor publishes only to an architect that is not that claim. Both arms
// of the switch above call it, as they call validateNoticeFailure and for the same reason.
func validateNoticeStopper(kind NoticeKind, stoppedBy claim.Token) error {
	if stoppedBy != "" && kind != "task-stopped" {
		return fmt.Errorf("a %s notice names the architect that stopped its task; only a task-stopped notice does", kind)
	}
	return nil
}

// validateNoticeHeldSince holds the start of a held refresh to the two kinds that tell of one,
// each of which names it: the refresh-held notice and the refresh-held-alert. Both arms of the
// switch above call it, as they call validateNoticeFailure and for the same reason.
func validateNoticeHeldSince(kind NoticeKind, heldSince *time.Time) error {
	tells := kind == RefreshHeldNotice || kind == RefreshHeldAlertNotice
	if !tells && heldSince != nil {
		return fmt.Errorf("a %s notice carries the start of a held refresh; only a refresh-held or a refresh-held-alert notice does", kind)
	}
	if tells && (heldSince == nil || heldSince.IsZero()) {
		return fmt.Errorf("a %s notice names the start of the hold it tells", kind)
	}
	return nil
}

// validateNoticeHeldIssue holds the issue of a role held on another project's issue to the one
// kind that names it, the refresh-held-alert, whose row is then keyed by the daemon's project. Both
// arms of the switch above call it, as they call validateNoticeHeldSince.
func validateNoticeHeldIssue(kind NoticeKind, heldIssue string) error {
	if heldIssue == "" {
		return nil
	}
	if kind != RefreshHeldAlertNotice {
		return fmt.Errorf("a %s notice names the issue of a held role; only a refresh-held-alert does", kind)
	}
	if !claim.IsIssueKey(heldIssue) {
		return fmt.Errorf("a refresh-held-alert names the held issue %q, which is no issue key", heldIssue)
	}
	return nil
}

// namedClaim refuses a claim a row of issue names that is no agent's claim token (claim.Token.Cut)
// or is a claim of another issue, so such a row is never written; a row that names none passes. The
// claim's project is the executor's to check (SuperviseRequest.ClaimOf).
func namedClaim(named claim.Token, issue string) error {
	if named == "" {
		return nil
	}
	project, _ := named.Project()
	_, agent, ok := named.Cut()
	if !ok {
		return fmt.Errorf("a row names the claim it acts on by an agent's claim token on an issue; %q is none", named)
	}
	if want, err := claim.AgentToken(project, issue, agent); err != nil || want != named {
		return fmt.Errorf("a row names the claim %q, which is not of the issue %q", named, issue)
	}
	return nil
}

// superviseOps is every supervise operation a row may carry (SuperviseOp), the one list of them.
var superviseOps = []SuperviseOp{"start", "suspend", "release", "step_stop", "tree_close", "issue_close", "retire_task", "retire_look", "pause_stop"}

// SuperviseOps is every supervise operation a row may carry, in a fixed order: a reader that must
// decide each of them walks this list rather than one of its own, which a new operation would
// leave short.
func SuperviseOps() []SuperviseOp {
	return slices.Clone(superviseOps)
}

func validSuperviseOp(op SuperviseOp) bool {
	return slices.Contains(superviseOps, op)
}

// validWakeKind says whether kind is one of the pods wake kinds a resume records, the one
// vocabulary a start's WakeKind is held to.
func validWakeKind(kind string) bool {
	switch kind {
	case pods.WakeDelivery, pods.WakeChecks, pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic, pods.WakeBackstop, pods.WakePause,
		pods.WakeWaitTime:
		return true
	default:
		return false
	}
}

// validAgentDecision checks that a notice of kind carries a decision's account when, and only
// when, it is an agent-decision notice, and that the account names its decision's id.
func validAgentDecision(kind NoticeKind, decision *AgentDecision) error {
	if (kind == AgentDecisionNotice) != (decision != nil) {
		return fmt.Errorf("a %s notice carries a decision only when it is an agent-decision notice", kind)
	}
	if decision != nil && decision.ID == "" {
		return fmt.Errorf("an agent-decision notice names its decision's id")
	}
	return nil
}

// worksCheck says whether role may work a production check's look: the two values a check's
// record can hold, the migration's default (implementer) and the one value the project's
// `production_check` setting takes (tester). An architect's look is refused.
func worksCheck(role claim.Role) bool {
	return role == claim.RoleImplementer || role == claim.RoleTester
}

// plainArchitectWake says whether value is a start of the architect with a wake kind and no phase,
// no entry and no look, for neither news nor a slot: the shape a retro's wake
// (SuperviseRequest.RetroWake) and an exit's wake (SuperviseRequest.ExitWake) each take.
func plainArchitectWake(value SuperviseRequest) bool {
	return value.Op == "start" && value.Role == claim.RoleArchitect && value.WakeKind != "" && value.Phase == "" &&
		value.Entry == 0 && value.CheckLook == 0 && !value.News && !value.NeedsSlot
}

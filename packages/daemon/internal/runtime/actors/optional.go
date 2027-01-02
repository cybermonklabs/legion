package actors

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// workspaceReadBudget is the default bound of a workspace read, as the daemon's slow-command
// timeout is by default.
const workspaceReadBudget = 2 * time.Minute

var (
	_ runtime.TaskProcessFinder        = (*Runtime)(nil)
	_ runtime.IssuePodReader           = (*Runtime)(nil)
	_ runtime.WorkerImageReader        = (*Runtime)(nil)
	_ runtime.LaunchSessionNamer       = (*Runtime)(nil)
	_ runtime.LaunchConfirmer          = (*Runtime)(nil)
	_ runtime.IssueVolumeReader        = (*Runtime)(nil)
	_ runtime.PodWorkspaceReader       = (*Runtime)(nil)
	_ runtime.TaskScopeEndReader       = (*Runtime)(nil)
	_ runtime.NativeTaskScopeEndReader = (*Runtime)(nil)
	_ runtime.TaskScopeStopper         = (*Runtime)(nil)
	_ runtime.TaskPodPlacement         = (*Runtime)(nil)
	_ runtime.UnansweredReportReader   = (*Runtime)(nil)
)

// keep records the owner's live record for the reads that take no context.
func (r *Runtime) keep(owner Owner) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if owner.Deleting() {
		delete(r.known, owner.Key)
		return
	}
	r.known[owner.Key] = owner
}

func (r *Runtime) knownIssue(issue string) (Owner, bool, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	owner, ok := r.known[issue]
	return owner, ok, ok || r.loaded
}

// IssuePod is the UID of the issue's actor, the pod UID of its launchers. It is read when this
// runtime has read the owner records, or knows the issue's actor.
func (r *Runtime) IssuePod(issue string) (string, bool) {
	owner, ok, read := r.knownIssue(issue)
	if !ok {
		return "", read
	}
	return owner.UID, true
}

// WorkerImageReference is the template of the issue's actor: what it runs.
func (r *Runtime) WorkerImageReference(issue string) (string, bool) {
	owner, ok, _ := r.knownIssue(issue)
	if !ok || owner.Template == "" {
		return "", false
	}
	return owner.Template, true
}

// IssueKeepsVolume is true: an actor keeps its volume for its whole life.
func (r *Runtime) IssueKeepsVolume(string, time.Time) bool { return true }

// LaunchSession is the session the locator's start gave its agent.
func (r *Runtime) LaunchSession(loc runtime.Locator) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	named, ok := r.sessions[loc.Claim]
	if !ok || named.incarnation != loc.Incarnation {
		return "", false
	}
	return named.session, true
}

// UnansweredReports is how many reports the locator's role launcher saved that Dispatch has not
// answered, from the state the launcher last told, as a pod's launcher tells it. A launcher that
// is not connected tells nothing, so the count is known, as none, only once the actor no longer
// stands: its record is closed or intended deleted, and nobody sends what its volume held. An
// actor that stands, as a suspended one whose launchers connect again at its resume, is unknown.
// The launcher link's saved list (holds) is a request to the actor, which a read with no context
// does not send.
func (r *Runtime) UnansweredReports(loc runtime.Locator) (count int, known bool) {
	if loc.Actor == nil {
		return 0, true
	}
	if state, connected := r.launchers.State(loc.Claim, loc.Actor.UID); connected {
		return state.UnansweredReports, !state.UnsentReportsUnknown
	}
	return 0, !r.actorStands(loc.Actor.UID)
}

// actorStands says whether a live record, not intended deleted, may name the actor uid: true
// while this runtime has not read every record and does not know one that names it.
func (r *Runtime) actorStands(uid string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, owner := range r.known {
		if owner.UID == uid {
			return true
		}
	}
	return !r.loaded
}

// ConfirmLaunch confirms the locator's start from its role launcher: the launcher reports that
// generation running, or ended. A launcher that reports a later generation has moved on.
func (r *Runtime) ConfirmLaunch(ctx context.Context, loc runtime.Locator) error {
	if err := r.checkOwnLocator(loc); err != nil {
		return err
	}
	generation := loc.Actor.RoleGeneration
	confirming, cancel := context.WithTimeout(ctx, launchBound)
	defer cancel()
	if _, err := r.launchers.Await(confirming, loc.Claim, loc.Actor.UID); err != nil {
		return fmt.Errorf("confirm %s generation %d: its launcher in actor %s is not connected: %w", loc.Claim, generation, loc.Actor.Name, err)
	}
	state, _ := r.launchers.State(loc.Claim, loc.Actor.UID)
	switch {
	case state.Child != nil && state.Child.Generation == generation, state.LastExit != nil && state.LastExit.Generation == generation:
		return nil
	case state.Child != nil && state.Child.Generation > generation, state.LastExit != nil && state.LastExit.Generation > generation:
		return fmt.Errorf("confirm %s generation %d: its launcher runs a later generation: %w", loc.Claim, generation, runtime.ErrLaunchRecordMovedOn)
	}
	return fmt.Errorf("confirm %s generation %d: its launcher reports no start of it: %w", loc.Claim, generation, runtime.ErrLaunchRecordMovedOn)
}

// FindTaskProcess is the locator of the claim's generation in its actor, when its launcher
// reports that generation running or ended: the one the spawn of that generation recorded, which
// says whether it runs an outside task, or else a locator built afresh, which says it does not,
// since the launcher does not report that.
func (r *Runtime) FindTaskProcess(ctx context.Context, token claim.Token, generation uint64) (runtime.Locator, bool, error) {
	kind, key, err := ownerOf(r.project, token)
	if err != nil {
		return runtime.Locator{}, false, err
	}
	owner, ok, err := r.owners.Live(ctx, kind, key)
	if err != nil || !ok || owner.UID == "" || owner.Deleting() {
		return runtime.Locator{}, false, err
	}
	state, connected := r.launchers.State(token, owner.UID)
	if !connected {
		return runtime.Locator{}, false, fmt.Errorf("the launcher of %s has not reported its process in actor %s", token, owner.Name)
	}
	if state.Child != nil && state.Child.Generation == generation || state.LastExit != nil && state.LastExit.Generation == generation {
		slot, _ := token.Slot()
		loc := r.locatorFor(token, claim.Role(slot), owner, generation)
		if recorded, ok := r.recorded(token); ok && recorded.Incarnation == loc.Incarnation {
			return recorded, true, nil
		}
		return loc, true, nil
	}
	return runtime.Locator{}, false, nil
}

// TaskPodPlacement is the issue's live actor, and what it lacks: a slot its launcher neither serves
// nor can add (actorSlots), and a role none of those slots names, as a pod lacks a role none of its
// launchers runs.
func (r *Runtime) TaskPodPlacement(ctx context.Context, issue string, slot claim.Agent, role claim.Role) (string, runtime.PodLack, error) {
	owner, ok, err := r.owners.Live(ctx, OwnerIssue, issue)
	if err != nil || !ok || owner.Deleting() {
		return "", runtime.PodLack{}, err
	}
	var served []string
	if link := r.links.Link(owner.UID, owner.UID); link != nil && !link.Closed() {
		served = link.Roles()
	}
	slots := withServed(r.actorSlots(ctx, OwnerIssue, issue, slot, role), served)
	return owner.UID, runtime.PodLack{Slot: !slices.Contains(slots, slot), Role: !slices.Contains(slots, claim.Agent(role))}, nil
}

// NativeIssuePod is the UID of the issue's live actor, or empty for none.
func (r *Runtime) NativeIssuePod(ctx context.Context, issue string) (string, error) {
	owner, ok, err := r.owners.Live(ctx, OwnerIssue, issue)
	if err != nil || !ok || owner.Deleting() {
		return "", err
	}
	return owner.UID, nil
}

// NativeTaskScopeEnd says whether the role launcher proves the generation's process scope ended,
// from the launcher's own drained report. An actor with no live record, or a record of another
// actor, is runtime.ErrPodGone. A launcher that restarted is not read as proof: it reads no actor
// state (plan v348), so launchRecordedAt is not used.
func (r *Runtime) NativeTaskScopeEnd(ctx context.Context, loc runtime.Locator, generation uint64, _ *time.Time) (bool, error) {
	if err := r.checkOwnLocator(loc); err != nil {
		return false, err
	}
	if loc.Actor.RoleGeneration != generation {
		return false, fmt.Errorf("native task %s: the locator does not name the requested role generation", loc.Claim)
	}
	owner, ok, err := r.owners.ByUID(ctx, loc.Actor.UID)
	switch {
	case err != nil:
		return false, fmt.Errorf("native task %s: cannot read the owner record of actor %s: %w", loc.Claim, loc.Actor.UID, err)
	case !ok || owner.Name != loc.Actor.Name:
		return false, runtime.ErrPodGone
	}
	return r.launchers.NativeScopeEnded(loc.Claim, loc.Actor.UID, generation, false), nil
}

// ReadPreparedTaskStart reads, after a restart, what became of a task start that the daemon prepared
// in an actor (loc, with the launcher connection it was prepared on, PreparedOn) and whose process
// the claim did not record, as the Agent Sandbox runtime reads one prepared in a pod. It is found
// while the role's launcher runs or last ran the generation. It is absent when the actor has no
// owner record, or a record of another actor, and when the same launcher, on a later connection than
// the start was prepared on, holds no start of the generation and answers a stop that proves the
// generation's scope ended. Otherwise it is neither: the connection the start was prepared on, or a
// launcher that is not connected, proves nothing.
func (r *Runtime) ReadPreparedTaskStart(ctx context.Context, loc runtime.Locator) (found, absent bool, err error) {
	if err := r.checkOwnLocator(loc); err != nil {
		return false, false, err
	}
	owner, ok, err := r.owners.ByUID(ctx, loc.Actor.UID)
	switch {
	case err != nil:
		return false, false, fmt.Errorf("prepared task %s: cannot read the owner record of actor %s: %w", loc.Claim, loc.Actor.UID, err)
	case !ok || owner.Name != loc.Actor.Name:
		return false, true, nil
	}
	generation := loc.Actor.RoleGeneration
	running, exited, empty := r.launchers.PreparedTaskStart(loc.Claim, loc.Actor.UID, generation, loc.PreparedOn)
	switch {
	case running || exited:
		return true, false, nil
	case empty == nil:
		return false, false, nil
	}
	proving, cancel := context.WithTimeout(ctx, launchBound+r.stopGrace)
	defer cancel()
	return false, r.launchers.ProvePreparedTaskScopeEnd(proving, empty, r.stopFrame(generation)), nil
}

// ReadLegacyTaskStart answers that no legacy task start is absent: the daemon saved a locator with
// each task start it ever prepared in an actor, so no actor holds a start saved without one.
func (r *Runtime) ReadLegacyTaskStart(context.Context, claim.Token) (bool, error) {
	return false, nil
}

// TaskScopeEnd says whether the generation's process scope has ended, from its launcher's report.
// An actor with no live record has ended every scope in it.
func (r *Runtime) TaskScopeEnd(ctx context.Context, loc runtime.Locator, generation uint64) (bool, error) {
	if err := r.checkOwnLocator(loc); err != nil {
		return false, err
	}
	if loc.Actor.RoleGeneration != generation {
		return false, fmt.Errorf("task %s: a different role generation was recorded", loc.Claim)
	}
	state, connected := r.launchers.State(loc.Claim, loc.Actor.UID)
	if connected {
		return state.LastExit != nil && state.LastExit.Generation == generation && state.LastExit.ScopeEnded, nil
	}
	owner, ok, err := r.owners.ByUID(ctx, loc.Actor.UID)
	if err != nil {
		return false, fmt.Errorf("task %s: cannot read the owner record of actor %s: %w", loc.Claim, loc.Actor.UID, err)
	}
	return !ok || owner.Name != loc.Actor.Name, nil
}

// StopTaskScope ends the generation's process scope through its launcher, and returns nil only
// when the launcher proves it ended.
func (r *Runtime) StopTaskScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	ended, err := r.TaskScopeEnd(ctx, loc, generation)
	if err != nil {
		return err
	}
	if ended {
		r.forgetIf(loc)
		return nil
	}
	stopping, cancel := context.WithTimeout(ctx, launchBound+r.stopGrace)
	defer cancel()
	command := r.stopFrame(generation)
	command.ID = rand.Text()
	command.ProveScope = true
	if err := r.launchers.Stop(stopping, loc.Claim, loc.Actor.UID, command); err != nil {
		return err
	}
	r.forgetIf(loc)
	return nil
}

// PodWorkspaceWork reads the issue's workspace, with every head, through a ready role launcher of
// its actor, and leaves out the commits origin holds (leaveOutOriginHeld).
func (r *Runtime) PodWorkspaceWork(ctx context.Context, issue string, mergedHeads []string) (runtime.WorkspaceWork, error) {
	owner, ok, err := r.owners.Live(ctx, OwnerIssue, issue)
	switch {
	case err != nil:
		return runtime.WorkspaceWork{}, fmt.Errorf("read %s's workspace: read its actor: %w", issue, err)
	case !ok || owner.UID == "":
		return runtime.WorkspaceWork{}, fmt.Errorf("read %s's workspace: the issue has no actor", issue)
	}
	work, err := r.readWorkspace(ctx, issue, owner, mergedHeads)
	if err != nil {
		return work, err
	}
	return r.leaveOutOriginHeld(ctx, issue, mergedHeads, work, func(heads []string) (runtime.WorkspaceWork, error) {
		return r.readWorkspace(ctx, issue, owner, heads)
	}), nil
}

// readWorkspace is one read of the issue's workspace in the owner's actor, with mergedHeads.
func (r *Runtime) readWorkspace(ctx context.Context, issue string, owner Owner, mergedHeads []string) (runtime.WorkspaceWork, error) {
	none := runtime.WorkspaceWork{PodUID: owner.UID}
	session := r.readySession(issue, owner.UID)
	if session == nil {
		return none, fmt.Errorf("read %s's workspace: no role launcher of actor %s is connected", issue, owner.Name)
	}
	id := rand.Text()
	budget := runtime.WorkspaceReadBudget(ctx, workspaceReadBudget)
	frame := shimwire.WorkspaceWork{ID: id, Issue: issue, TimeoutMs: int(budget.Milliseconds()), AllHeads: true, MergedHeads: mergedHeads}
	if err := frame.Validate(); err != nil {
		return none, fmt.Errorf("read %s's workspace: %w", issue, err)
	}
	bounded, cancel := context.WithTimeout(ctx, budget+helloBound)
	defer cancel()
	answer, _, err := r.launchers.RequestSession(bounded, session, frame, id)
	if err != nil {
		return none, fmt.Errorf("read %s's workspace through launcher %s: %w", issue, session.Token, err)
	}
	result, ok := answer.(shimwire.WorkspaceWorkResult)
	if !ok {
		return none, fmt.Errorf("read %s's workspace through launcher %s: answered by a %s frame", issue, session.Token, answer.FrameType())
	}
	if result.OK && !result.AllHeads {
		return none, fmt.Errorf("read %s's workspace through launcher %s: the launcher did not read every head", issue, session.Token)
	}
	work, refused, err := runtime.WorkspaceWorkOf(result)
	switch {
	case err != nil:
		return none, fmt.Errorf("read %s's workspace through launcher %s: %w", issue, session.Token, err)
	case refused != "":
		return none, fmt.Errorf("read %s's workspace through launcher %s: the launcher refused: %w", issue, session.Token, errors.New(refused))
	}
	work.PodUID = owner.UID
	work.MergedHeads = mergedHeads
	return work, nil
}

// readySession is a ready role launcher session of the issue in the actor uid, in slot order.
func (r *Runtime) readySession(issue, uid string) *launcherconn.Session {
	var best *launcherconn.Session
	for _, session := range r.launchers.Sessions() {
		if session.Issue != issue || session.PodUID != uid || !session.Ready() || !r.launchers.Current(session) {
			continue
		}
		if best == nil || session.Token < best.Token {
			best = session
		}
	}
	return best
}

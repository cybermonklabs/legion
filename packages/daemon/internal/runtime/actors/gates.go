package actors

import (
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var _ runtime.IssuePodPrograms = (*Runtime)(nil)

func (r *Runtime) launcherGates(spec runtime.SpawnSpec, owner Owner, session *launcherconn.Session) (string, error) {
	if spec.AgentProgram == "" && spec.ResumeSession != "" && !spec.ResumeByAgent && runtime.Of(spec.Backend) != runtime.BackendClaude &&
		!r.launchers.ResumesBySession(spec.Claim, owner.UID) {
		return "resume session " + spec.ResumeSession + " by its id", fmt.Errorf(
			"actor %s (uid %s): its role launcher has not said in its hello that it can look a session up by its id, so it was sent nothing: %w",
			owner.Name, owner.UID, runtime.ErrSessionLookupUnavailable)
	}
	if task := spec.TaskWorktree; task != nil && !session.TaskWorktrees {
		err := fmt.Errorf("actor %s (uid %s): its role launcher cannot open an assigned task worktree", owner.Name, owner.UID)
		if task.Revision != "" {
			err = &workspace.TaskCheckoutUnavailable{Revision: task.Revision, Err: err}
		}
		return "prepare its assigned worktree", err
	}
	return "", nil
}

func (r *Runtime) checkAgentRun(spec runtime.SpawnSpec, session *launcherconn.Session, frame shimwire.LauncherStart) error {
	err := r.launchers.CheckAgentRun(spec.Claim, session, frame)
	if errors.Is(err, runtime.ErrProgramMissing) {
		err = errors.Join(supervise.ErrLaunchWaits, err)
	}
	return err
}

// PodLacksProgram names the actor of the claim whose role launcher is connected and takes no run
// of program, from what it said in its hello (runtime.IssuePodPrograms): the actor keeps that
// launcher for its life. The daemon's contract reads of a pod's image, merged heads, review commits
// and SHA-256 review heads, need no answer here: no role starts in an actor whose image did not
// confirm this daemon's contract (judgeImage).
func (r *Runtime) PodLacksProgram(token claim.Token, program string) (string, bool) {
	_, key, err := ownerOf(r.project, token)
	if err != nil {
		return "", false
	}
	r.mu.Lock()
	owner, known := r.known[key]
	r.mu.Unlock()
	if !known || owner.UID == "" || !r.launchers.LacksProgram(token, owner.UID, program) {
		return "", false
	}
	return owner.Name, true
}

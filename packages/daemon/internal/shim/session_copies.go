package shim

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// releaseBeforeBudget bounds the lock's wait and the commands before the checkout of
// checkOutForReleaseBefore; the checkout itself runs within workspace.CheckoutTimeout.
const releaseBeforeBudget = 2 * time.Minute

// checkOutForReleaseBefore checks the issue's own workspace out whole (workspace.ProvisionShared)
// before the shim says hello and starts the agent, at a launch that names an issue and its
// workspace and no agent session (workspace.AgentEnv): a launch a daemon of the release before
// made, after a rollback, in a pod this release made, which keeps this image. That daemon's roles
// work in the issue's workspace, which this release provisions with no file, and its task of the
// issue's own branch names no `legion working-copy` that would check it out. A launch whose
// checkout fails ends with the failure, which the daemon reads as a failed launch: an agent in a
// workspace with no file builds nothing, and jj tracks no file it writes there. A workspace already
// whole is left as it is.
func (s *shim) checkOutForReleaseBefore() error {
	issue := shimwire.EnvValue(s.cfg.Env, "LEGION_ISSUE")
	if issue == "" || shimwire.EnvValue(s.cfg.Env, "LEGION_WORKSPACE") == "" || shimwire.EnvValue(s.cfg.Env, workspace.AgentEnv) != "" {
		return nil
	}
	// The runner starts every jj with the git it names (workspace's execRunner).
	git, err := exec.LookPath("git")
	if err != nil {
		return fmt.Errorf("worker-shim: git is not on PATH (%s); no git for the jj that checks the issue's workspace out", os.Getenv("PATH"))
	}
	opened, done, err := s.openWorkspace(releaseBeforeBudget)
	if err != nil {
		return err
	}
	defer done()
	run := workspace.NewRunner(s.children.Starter(), releaseBeforeBudget, map[string]string{"git": git, "jj": opened.jj})
	if _, _, err := workspace.ProvisionShared(opened.ctx, s.commands, run, opened.dir, claim.IssueBranch(issue), func(line string) { s.log.Printf("[worker-shim] %s", line) }); err != nil {
		return fmt.Errorf("worker-shim: check out the issue's workspace %s for a role a daemon of the release before launched: %w", opened.dir, err)
	}
	return nil
}

// holdSession takes the lease of the shim's agent session on its working copies
// (workspace.HoldSession) for the shim's life, before its agent makes any copy, and returns the
// function that lets it go: the removal of the generation before of the same agent
// (removeOwnCopies) and the daemon's removal of its copy of a task a later plan removed
// (workspace.RemoveTaskCopy) remove nothing while it is held, and one that is running is waited
// for, as long as the shim's ctx lasts. A shim told no workspace, issue or agent has no copies to
// lease. A lease it cannot take, where LEGION_WORKSPACE is no issue's workspace or is not there, is
// logged and the agent starts without it: that removal opens the same file and fails too, so it
// removes nothing. Only ctx's end during the wait ends the launch.
func (s *shim) holdSession(ctx context.Context) (func(), error) {
	dir, agent := shimwire.EnvValue(s.cfg.Env, "LEGION_WORKSPACE"), shimwire.EnvValue(s.cfg.Env, workspace.AgentEnv)
	if dir == "" || agent == "" {
		return func() {}, nil
	}
	held, err := workspace.HoldSession(ctx, dir, claim.Agent(agent), func(line string) { s.log.Printf("[worker-shim] %s", line) })
	if err != nil && ctx.Err() == nil {
		s.log.Printf("[worker-shim] hold no lease on the working copies of %s: %v; the agent starts without it", agent, err)
		return func() {}, nil
	}
	return held, err
}

// removeOwnCopies removes each working copy of the shim's agent session (workspace.AgentEnv)
// beside the issue's workspace that holds nothing origin does not hold, once its agent has exited
// and the shim has let go of its session lease (holdSession), so a tmux host keeps a session's
// copies only while the session runs or while a copy holds unpushed work, which the session's next
// launch finds as it was. A later session of the same agent that holds the lease keeps every copy
// (workspace.RemoveSessionCopies). The read snapshots each copy under its lock before it decides.
// A shim told no workspace, issue or agent has none to remove, and a failed removal is logged and
// leaves the copy for the issue's removal.
func (s *shim) removeOwnCopies() {
	dir, issue, agent := shimwire.EnvValue(s.cfg.Env, "LEGION_WORKSPACE"), shimwire.EnvValue(s.cfg.Env, "LEGION_ISSUE"), shimwire.EnvValue(s.cfg.Env, workspace.AgentEnv)
	if dir == "" || issue == "" || agent == "" {
		return
	}
	jj, jjErr := exec.LookPath("jj")
	git, gitErr := exec.LookPath("git")
	if err := errors.Join(jjErr, gitErr); err != nil {
		s.log.Printf("[worker-shim] the working copies of %s stay: %v", agent, err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), workspace.CommandTimeout)
	defer cancel()
	run := workspace.NewRunner(s.children.Starter(), workspace.CommandTimeout, map[string]string{"git": git, "jj": jj})
	removed, err := workspace.RemoveSessionCopies(ctx, run, dir, issue, claim.Agent(agent), func(line string) { s.log.Printf("[worker-shim] %s", line) })
	for _, copy := range removed {
		s.log.Printf("[worker-shim] removed the working copy %s of %s, which held nothing unpushed", copy, agent)
	}
	if err != nil {
		s.log.Printf("[worker-shim] %v", err)
	}
}

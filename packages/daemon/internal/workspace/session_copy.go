package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

// copyWorkRevset is the work one working copy holds that origin does not: WorkRevset read from
// that copy's own working copy alone.
const copyWorkRevset = `(::@ ~ ::(remote_bookmarks() | tags())) ~ (empty() & description(exact:""))`

// AgentEnv names the agent session a role's process is, the name its claim token ends in
// (claim.Token.Slot), in every role's environment: `legion working-copy` makes that session's own
// working copies with it, and the session's end removes them (RemoveSessionCopies).
const AgentEnv = "LEGION_AGENT"

// SlowCommandTimeoutEnv carries the deployment's positive slow-command timeout as a Go duration.
// If it is absent, `legion working-copy` uses its default command budget.
const SlowCommandTimeoutEnv = "LEGION_SLOW_COMMAND_TIMEOUT"

// agentCopyMarker stands between the name of a branch's working copy (<KEY> for the issue's own
// branch, <KEY>.<part> for a task's, workspaceName) and the agent session whose copy it is, in
// the copy's directory and jj workspace name: <KEY>.agent.<agent>. Each agent session works in a
// copy of its own, a workspace of the issue's shared clone, so its edits reach another session
// only as commits it pushes. An agent's name holds no dot (claim.IsRole), so the last marker of a
// name ends its branch's part, and no task's part ends with it: a slug holds no dot, and a later
// give's part ends in digits.
const agentCopyMarker = ".agent."

// CopyName is the name of agent's own working copy of the branch whose working copy name is name
// (<KEY> or <KEY>.<part>): the name Location takes in place of an issue key for the copy's
// directory, lower-cased, beside the issue's workspace (copyLocation).
func CopyName(name string, agent claim.Agent) string { return name + agentCopyMarker + string(agent) }

// CopyDir is the directory of the working copy agent, an agent session of the issue, works the
// branch branch in, derived from the directory of the issue's own workspace, issueWorkspace (a
// role's LEGION_WORKSPACE), the branch and the agent, never from a path anyone sends: the
// directory beside the issue's that copyLocation names. issueWorkspace must be a workspace
// Location names, and branch one of its issue's: a branch of another issue is refused, and so is
// a name no agent can take.
func CopyDir(issueWorkspace, branch string, agent claim.Agent) (string, error) {
	issue, err := locationOf(issueWorkspace)
	if err != nil {
		return "", err
	}
	located, err := copyLocation(issue, branch, agent)
	if err != nil {
		return "", err
	}
	return located.Dir, nil
}

// copyLocation is the working copy agent works branch in, beside issue, the issue's own workspace:
// a workspace of the same clone, in the same directory of workspaces, named for the branch's
// working copy (taskLocation) and the agent (agentCopyMarker), on the branch's bookmark. It is a
// copy that starts at its branch and nowhere else (Workspace.TaskCopy): the issue's provisioning
// made the issue's own branch in the clone, and the daemon makes a task's on GitHub at its start.
func copyLocation(issue Workspace, branch string, agent claim.Agent) (Workspace, error) {
	if !copyAgent(agent) {
		return Workspace{}, fmt.Errorf("%q names no agent session of an issue, so it has no working copy", agent)
	}
	if branch == "" {
		located := issue
		located.Dir = filepath.Join(filepath.Dir(issue.Dir), CopyName(filepath.Base(issue.Dir), agent))
		located.TaskCopy = true
		return located, nil
	}
	located, err := taskLocation(issue, branch)
	if err != nil {
		return Workspace{}, err
	}
	located.Dir = filepath.Join(filepath.Dir(located.Dir), CopyName(filepath.Base(located.Dir), agent))
	located.TaskCopy = true
	return located, nil
}

// copyAgent is whether agent can have working copies: a name of the role grammar (claim.IsRole),
// which holds no dot, and none of the words the copy layout reserves, removing and lock, as the
// task slugs reserve them (claim.TaskBranch), whose copy's name would read as another copy's
// removal aside (removingSuffix) or lock (taskCopyLockSuffix).
func copyAgent(agent claim.Agent) bool {
	return claim.IsRole(claim.Role(agent)) && !strings.Contains(string(agent), ".") && agent != "removing" && agent != "lock"
}

// agentOfCopy splits name, the name of a working copy's directory beside its issue's, into the name
// of the working copy of the branch it is a copy of (<key> or <key>.<part>) and the agent session
// whose own copy it is. A name whose part after its last agentCopyMarker names no agent (copyAgent)
// names none, "": the shared copy of a task's branch an earlier release made, of a task whose slug
// is agent, at a later give, <key>.agent.2.
func agentOfCopy(name string) (string, claim.Agent) {
	if cut := strings.LastIndex(name, agentCopyMarker); cut >= 0 && copyAgent(claim.Agent(name[cut+len(agentCopyMarker):])) {
		return name[:cut], claim.Agent(name[cut+len(agentCopyMarker):])
	}
	return name, ""
}

// copyNamed is the working copy beside issue whose directory's name is name, and whether name is
// one: an agent session's copy of the issue's own branch or of a task's (copyLocation), or the
// shared copy of a task's branch an earlier release made (taskLocation), each with the removal
// aside a Remove cut short left (removingSuffix) read as the copy itself, and the agent read from
// the name as agentOfCopy reads it. issue's own directory is no copy of it.
func copyNamed(issue Workspace, name string) (Workspace, bool) {
	name = strings.TrimSuffix(name, removingSuffix)
	key := filepath.Base(issue.Dir)
	base, agent := agentOfCopy(name)
	branch := issue.Bookmark
	if part, ok := strings.CutPrefix(base, key+"."); ok {
		branch += "." + part
	} else if base != key || agent == "" {
		return Workspace{}, false
	}
	located, err := taskLocation(issue, branch)
	if agent != "" && err == nil {
		located, err = copyLocation(issue, branch, agent)
	}
	if err != nil || !located.TaskCopy || located.Dir != filepath.Join(filepath.Dir(issue.Dir), name) {
		return Workspace{}, false
	}
	return located, true
}

// TaskLocations is the working copy of branch, a task's own branch of issue's plan, of each agent
// of agents, and the shared copy an earlier release made of it: what the removal of the working
// copies of a task a later version of the plan removed hands RemoveTaskCopy (the daemon's
// removeTaskCopy). It reads no file, so a copy that is not there is one RemoveTaskCopy removes as
// nothing. issue must be a working copy Location names, and branch a task's own branch of its
// issue: a branch of another issue is refused, and so is the issue's own, whose copies go only with
// the issue's removal.
func TaskLocations(issue Workspace, branch string, agents []claim.Agent) ([]Workspace, error) {
	if !located(issue) {
		return nil, fmt.Errorf("the workspace %#v is not a workspace Location names", issue)
	}
	shared, err := taskLocation(issue, branch)
	if err != nil {
		return nil, err
	}
	if !shared.TaskCopy {
		return nil, fmt.Errorf("branch %s is the issue's own, whose working copies go with the issue", branch)
	}
	copies := []Workspace{shared}
	for _, agent := range agents {
		own, err := copyLocation(issue, branch, agent)
		if err != nil {
			return nil, err
		}
		copies = append(copies, own)
	}
	return copies, nil
}

// SessionCopies is the directory of each working copy agent's session made beside the issue's own
// workspace issueWorkspace (copyLocation), its copy of the issue's own branch and of each task's,
// in name order, read from that one directory as TaskCopies reads it. issueWorkspace must be a
// workspace Location names, on its issue's own branch, issue.
func SessionCopies(issueWorkspace, issue string, agent claim.Agent) ([]string, error) {
	located, err := issueLocation(issueWorkspace, issue)
	if err != nil {
		return nil, err
	}
	copies, err := TaskCopies(located)
	if err != nil {
		return nil, err
	}
	var own []string
	for _, copy := range copies {
		if strings.HasSuffix(copy.Dir, agentCopyMarker+string(agent)) {
			own = append(own, copy.Dir)
		}
	}
	return own, nil
}

// issueLocation is the workspace Location names at dir for issue, on the issue's own branch as
// its key is written (locationOf reads the key back lower-cased from the directory).
func issueLocation(dir, issue string) (Workspace, error) {
	located, err := locationOf(dir)
	if err != nil {
		return Workspace{}, err
	}
	if filepath.Base(located.Dir) != strings.ToLower(issue) {
		return Workspace{}, fmt.Errorf("the workspace %s is not the issue %s's own", dir, issue)
	}
	located.Bookmark = Bookmark(issue)
	return located, nil
}

// sessionLeaseSuffix follows the name of agent's copy of the issue's own branch (CopyName of the
// issue's key) in the name of the file whose flock is the lease of that agent's live session on
// all its working copies (HoldSession). No copy is at that name: it ends in `.lock`, which ends no
// task's branch (claim's notSlugs) and no agent (copyAgent), and an agent's name holds no dot.
const sessionLeaseSuffix = ".session.lock"

// sessionLease is the file of agent's session lease beside the issue's workspace issue.
func sessionLease(issue Workspace, agent claim.Agent) string {
	return filepath.Join(filepath.Dir(issue.Dir), CopyName(filepath.Base(issue.Dir), agent)+sessionLeaseSuffix)
}

// HoldSession takes the lease of agent's live session on its working copies beside the issue's
// workspace issueWorkspace, a shared flock of the session's lease file, and returns the function
// that lets it go. A tmux pane's shim holds it from its launch until its agent has exited, where
// the generation before of the same agent can still be removing its copies, or the daemon can be
// removing its copy of a task a later plan removed: RemoveSessionCopies and RemoveTaskCopy take the
// lease exclusive and without waiting, and remove nothing while a session holds it, so no removal
// deletes a copy a live session made or uses. A lease a removal holds is waited for, every
// taskCopyLockPoll until ctx ends, and the wait is told in log before it begins. The flock belongs
// to this call's own open file, so the kernel lets it go when its holder exits.
func HoldSession(ctx context.Context, issueWorkspace string, agent claim.Agent, log func(string)) (func(), error) {
	issue, err := locationOf(issueWorkspace)
	if err != nil {
		return nil, err
	}
	path := sessionLease(issue, agent)
	file, err := rolefile.OpenRegular(unix.AT_FDCWD, path, path, unix.O_RDONLY|unix.O_CREAT, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the lease of %s's session on its working copies, %s: %w", agent, path, err)
	}
	took, err := tryFlockHow(file, unix.LOCK_SH)
	if err == nil && !took {
		log(fmt.Sprintf("A removal of working copies of %s holds the exclusive lease %s; this session waits for it", agent, path))
		tick := time.NewTicker(taskCopyLockPoll)
		defer tick.Stop()
		for err == nil && !took {
			select {
			case <-ctx.Done():
				err = fmt.Errorf("wait for the lease of %s's session on its working copies, %s: %w", agent, path, context.Cause(ctx))
			case <-tick.C:
				took, err = tryFlockHow(file, unix.LOCK_SH)
			}
		}
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}

// SessionCopiesRemovalBound is how long role-init's removal of an ended session's clean copies
// (RemoveSessionCopies) may run. It is sized from what one copy's removal takes, a snapshot, a read
// of what it holds and Remove's three jj commands, five in all, and the delete of its tree:
// measured under gVisor at 3 CPUs on a clone of cybermonklabs/legion with its whole history and
// 10,095 branches, one copy of 33,923 files took 2.26 to 2.27 s, the delete alone 0.38 s; whole jj
// commands in such a clone in a contended issue pod take 2.2 to 4.9 s (docs/deployment.md), so one
// copy can take 25 s there. Twice that for a session's usual two copies, the issue's branch and its
// task's, and twice again for margin, is 100 s, rounded up to two minutes. A removal this bound
// ends leaves the copies it did not reach, which the agent's next removal or the issue's takes.
const SessionCopiesRemovalBound = 2 * time.Minute

// SessionCopiesRemovalAllowance is how long the daemon's stop of a generation waits past its grace
// for that removal, once role-init has reported the shim's end (internal/launcher's endGeneration,
// and the daemon's wait for the stop's answer): the bound, plus 10 s for the jj command the bound
// ends to take procgroup's SIGTERM and SIGKILL and for role-init to exit after it.
const SessionCopiesRemovalAllowance = SessionCopiesRemovalBound + 10*time.Second

// RemoveSessionCopies removes each working copy of agent's session beside the issue's own
// workspace issueWorkspace (SessionCopies) once the session has ended and the copy holds nothing
// origin does not hold, so a pod's disk holds a copy only while its session runs or while the copy
// holds unpushed work: a copy with work stays for the session's next launch, whose `legion
// working-copy` finds it as it was. It first takes agent's session lease exclusive, without
// waiting (HoldSession), and holds it across the listing and every removal: a later session of the
// same agent that holds the lease keeps every copy, which the log says, and one that launches while
// the removal runs waits for it. The caller lets go of any lease of its own first. Each copy is
// then read under its own lock (lockTaskCopy), which a `legion working-copy` of the same copy
// takes, and the read snapshots the copy before it asks what it holds (copyWorkRevset). The
// removal itself is Remove's, under the clone's lock (CloneLock). It answers the directories it
// removed, and the first error it met, after trying every copy.
func RemoveSessionCopies(ctx context.Context, run Runner, issueWorkspace, issue string, agent claim.Agent, log func(string)) ([]string, error) {
	located, err := issueLocation(issueWorkspace, issue)
	if err != nil {
		return nil, err
	}
	path := sessionLease(located, agent)
	lease, err := rolefile.OpenRegular(unix.AT_FDCWD, path, path, unix.O_RDONLY|unix.O_CREAT, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the lease of %s's session on its working copies, %s: %w", agent, path, err)
	}
	defer func() { _ = lease.Close() }()
	if took, err := tryFlockHow(lease, unix.LOCK_EX); err != nil {
		return nil, err
	} else if !took {
		log(fmt.Sprintf("a later session of %s holds the lease %s on its working copies; they stay", agent, path))
		return nil, nil
	}
	copies, err := SessionCopies(issueWorkspace, issue, agent)
	if err != nil {
		return nil, err
	}
	var removed []string
	var first error
	for _, dir := range copies {
		gone, err := removeSessionCopy(ctx, run, located, dir, log)
		if err != nil {
			first = errors.Join(first, fmt.Errorf("remove the working copy %s of %s's session: %w", dir, agent, err))
			continue
		}
		if gone {
			removed = append(removed, dir)
		}
	}
	return removed, first
}

// removeSessionCopy removes the working copy at dir beside issue when it holds nothing origin does
// not hold (removeIdleCopy), and answers whether it did.
func removeSessionCopy(ctx context.Context, run Runner, issue Workspace, dir string, log func(string)) (bool, error) {
	copy, ok := copyNamed(issue, filepath.Base(dir))
	if !ok {
		return false, fmt.Errorf("%s is no working copy of %s", dir, issue.Dir)
	}
	held, err := removeIdleCopy(ctx, run, copy, CloneLock(copy.Clone), log)
	if err != nil {
		return false, err
	}
	if held != "" {
		log(fmt.Sprintf("The working copy %s holds work origin does not hold (commit %s); it stays for its session's next launch", copy.Dir, held))
		return false, nil
	}
	return true, nil
}

// removeIdleCopy removes copy, a working copy beside its issue's (copyNamed), unless it holds work
// origin does not hold, and answers the commit of that work, "" once it removed the copy. It reads
// the copy under its own lock (lockTaskCopy), which a `legion working-copy` of the same copy takes,
// and snapshots the copy before it asks what it holds (copyWorkRevset), since Remove abandons each
// commit only the copy reaches. The removal itself is Remove's, under store. A copy that is not
// there holds nothing, and Remove removes it as nothing.
func removeIdleCopy(ctx context.Context, run Runner, copy Workspace, store sync.Locker, log func(string)) (string, error) {
	unlock, err := lockTaskCopy(ctx, copy.Dir, log)
	if err != nil {
		return "", err
	}
	defer unlock()
	if _, err := os.Lstat(copy.Dir); err == nil {
		if _, err := RunCheckedIn(ctx, run, copy, []string{"jj", "log", "-r", "@", "--no-graph", "-T", "commit_id"}); err != nil {
			return "", err
		}
		held, err := RunCheckedIn(ctx, run, copy, []string{"jj", "log", "--ignore-working-copy", "-r", copyWorkRevset, "--no-graph", "-T", `commit_id ++ "\n"`, "--limit", "1"})
		if err != nil {
			return "", err
		}
		if commit := strings.TrimSpace(held.Stdout); commit != "" {
			return commit, nil
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return "", Remove(ctx, run, copy, store)
}

// RemoveTaskCopy removes copy, a working copy of the branch of a task a later version of the plan
// removed (TaskLocations: an agent session's own, or the shared one an earlier release made),
// unless a session may still work in it or it holds work origin does not hold, and answers why it
// stays, "" once it removed it (the daemon's removeTaskCopy). An agent session's own copy is
// removed only under that agent's session lease, taken exclusive and without waiting, as
// RemoveSessionCopies takes it: a session of the agent holds the lease shared from its launch until
// its agent exits (HoldSession), between its turns and in a turn on any delivery alike, so its copy
// stays, and that session's own end removes it once it holds nothing unpushed (RemoveSessionCopies).
// A session that launches while the removal runs waits for the lease. Any copy that holds work
// origin does not hold stays too (removeIdleCopy), for its session's next launch, and goes with
// the issue's removal (RemoveIssue). The removal itself is Remove's, under store. Where the
// directory of workspaces beside the issue's is not there, no session made a copy, a lease or a
// lock there, and Remove removes the copy as nothing.
func RemoveTaskCopy(ctx context.Context, run Runner, copy Workspace, store sync.Locker, log func(string)) (string, error) {
	issue, agent, err := taskCopyOf(copy)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(filepath.Dir(copy.Dir)); errors.Is(err, fs.ErrNotExist) {
		return "", Remove(ctx, run, copy, store)
	} else if err != nil {
		return "", err
	}
	if agent != "" {
		path := sessionLease(issue, agent)
		lease, err := rolefile.OpenRegular(unix.AT_FDCWD, path, path, unix.O_RDONLY|unix.O_CREAT, 0o600)
		if err != nil {
			return "", fmt.Errorf("open the lease of %s's session on its working copies, %s: %w", agent, path, err)
		}
		defer func() { _ = lease.Close() }()
		took, err := tryFlockHow(lease, unix.LOCK_EX)
		if err != nil {
			return "", err
		}
		if !took {
			return fmt.Sprintf("a session of %s holds the lease %s on its working copies", agent, path), nil
		}
	}
	held, err := removeIdleCopy(ctx, run, copy, store, log)
	if err != nil || held == "" {
		return "", err
	}
	return fmt.Sprintf("it holds work origin does not hold (commit %s)", held), nil
}

// taskCopyOf is the issue's own working copy beside copy, and the agent session whose own copy copy
// is, "" for the shared copy an earlier release made (agentOfCopy). copy must be a working copy of
// a task's own branch, at the directory and of the clone Location names for it, which copyNamed
// reads back from the directory's name beside the issue's.
func taskCopyOf(copy Workspace) (Workspace, claim.Agent, error) {
	key, part, ok := claim.BranchTask(copy.Bookmark)
	if !ok || part == "" {
		return Workspace{}, "", fmt.Errorf("the working copy %s is on %q, which is no task's own branch", copy.Dir, copy.Bookmark)
	}
	issue, err := Location(stateDirOf(copy.Dir), copy.Repo, key)
	if err != nil {
		return Workspace{}, "", err
	}
	if located, ok := copyNamed(issue, filepath.Base(copy.Dir)); !ok || located.Dir != copy.Dir || located.Clone != copy.Clone {
		return Workspace{}, "", fmt.Errorf("%s is no working copy of a task's branch beside %s", copy.Dir, issue.Dir)
	}
	_, agent := agentOfCopy(filepath.Base(copy.Dir))
	return issue, agent, nil
}

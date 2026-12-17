package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

// taskCopyLockSuffix follows the directory of a task's working copy in the name of the file whose
// flock is that working copy's lock (LockTaskCopy), beside it.
const taskCopyLockSuffix = ".lock"

// taskCopyLockPoll is how often LockTaskCopy tries the lock of a task's working copy while another
// holder keeps it. A holder keeps it through a checkout, which takes seconds or minutes, or through
// an adoption's commands, which take seconds, so a try every tenth of a second adds at most that to
// the wait, and costs one flock.
const taskCopyLockPoll = 100 * time.Millisecond

// LockTaskCopy takes the lock of the working copy of a task at dir, across processes and within
// one, and returns the function that lets it go. It is the one lock of that working copy that
// Legion's provisions, adoptions and workspace reads run under; a role's own jj commands do not
// take it. Every provision of the working copy (ProvisionLockedTask) runs under it and takes it no
// second time: its caller takes it before any jj or git command on the working copy and before the
// clone's lock (CloneLock). A role's adoption in the working copy (internal/shim's adoptionDir) is
// that caller: it takes it before any jj or git command on the working copy, holds it across its
// provision and across every command of its own, and lets it go once its last one has ended, so a
// second adoption of the same working copy waits for it, holding nothing and running no command.
// The workspace read's snapshot of the working copy (SnapshotTaskWorkingCopies) only tries it
// (tryLockTaskCopy). The lock is an exclusive flock of the file <dir>.lock, taken through an open
// file of this call's own. A flock belongs to the open file it was taken through, so two holders in
// one process exclude each other as two processes do, and the kernel lets it go when its holder
// exits, so a killed provision or adoption leaves nothing held.
//
// The file is beside the working copy, never the working copy's directory nor a file inside it: the
// first provision of a working copy finds no directory to lock, since the add (createWorkspace)
// makes it, and a file inside it would be a file of the task's tree, which jj snapshots into the
// task's commit. Nor is it under the clone's git directory, where every `*.lock` file is a git lock
// the stale-lock sweeps remove (GitLocksOf). Beside the working copy, the file is in the
// directory of the issue's working copies, which the issue's provisioning made before any task's
// provision runs, and no working copy is at its name: no task's branch is another task's branch and
// this suffix (TestNoTaskBranchIsAnotherWithASuffixOfAWorkingCopy), since `lock` is no slug and a
// later give's number is digits. Nothing removes the file: a file removed while a holder held its
// flock would let a second holder flock a new file at the same path.
//
// Every role of the issue can write that directory, so the file is opened as rolefile.OpenRegular
// opens a file a role can write, and created when it is not there: a symlink at its place is
// refused rather than followed, and a fifo or a device is refused rather than waited on. A file that
// cannot be opened, or a flock the kernel refuses (ENOLCK, its lock records spent), is an error
// naming the file, and the caller refuses with it: no provision of a working copy and no adoption
// in it runs without its lock.
//
// A wait for the lock is told in log before it begins, so the log says why a provision or an
// adoption stands still. The wait ends with ctx, and is then refused, naming the working copy, its
// lock's file and ctx's reason. It tries the lock every taskCopyLockPoll rather than waiting in one
// flock, for the reason CloneLocker.LockContext gives: a flock(2) that waits ends only at a signal.
func LockTaskCopy(ctx context.Context, dir string, log func(string)) (func(), error) {
	file, err := openTaskCopyLock(dir)
	if err != nil {
		return nil, fmt.Errorf("open the lock of the working copy %s, without which no provision of it or adoption in it runs: %w", dir, err)
	}
	took, err := tryFlock(file)
	if err == nil && !took {
		log(fmt.Sprintf("Another holder keeps the lock of the working copy %s: an adoption in it, through its provision or its own commands, or a workspace read's snapshot of it; this caller waits for the lock of its working copy, a flock of %s", dir, file.Name()))
		tick := time.NewTicker(taskCopyLockPoll)
		defer tick.Stop()
		for err == nil && !took {
			select {
			case <-ctx.Done():
				err = fmt.Errorf("wait for the lock of the working copy %s, a flock of %s: %w", dir, file.Name(), context.Cause(ctx))
			case <-tick.C:
				took, err = tryFlock(file)
			}
		}
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return func() { unlockTaskCopy(file) }, nil
}

// tryLockTaskCopy takes the lock of the working copy of a task at dir without waiting
// (LockTaskCopy), returning the function that lets it go. A lock held by another holder, such as a
// role's adoption in the working copy, through its provision's checkout (ProvisionLockedTask) and
// its own commands, is returned as an error rather than waited on: the workspace read
// (SnapshotTaskWorkingCopies) takes this before snapshotting a task's working copy so it never
// waits on jj's working-copy lock while holding jj's git import and export lock of the whole clone,
// nor on this lock while a shim's read holds the workspace lock of the issue's own working copy,
// and treats a busy lock as a read that cannot be made, which keeps the pod except in an update
// round over a drift that breaks it.
func tryLockTaskCopy(dir string) (func(), error) {
	file, err := openTaskCopyLock(dir)
	if err != nil {
		return nil, fmt.Errorf("open the lock of the working copy %s, without which no snapshot of it runs: %w", dir, err)
	}
	took, err := tryFlock(file)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if !took {
		path := file.Name()
		_ = file.Close()
		return nil, fmt.Errorf("the working copy %s is locked (a flock of %s is held by another holder); refusing to snapshot it", dir, path)
	}
	return func() { unlockTaskCopy(file) }, nil
}

// openTaskCopyLock opens (creating if absent) the regular lock file beside dir without following
// symlinks or blocking on fifos/devices.
func openTaskCopyLock(dir string) (*os.File, error) {
	path := dir + taskCopyLockSuffix
	return rolefile.OpenRegular(unix.AT_FDCWD, path, path, unix.O_RDONLY|unix.O_CREAT, 0o600)
}

// tryFlock takes an exclusive flock of file when no other open file holds one, waiting for
// nothing, and reports whether it took it. A flock the kernel refuses for another reason is an
// error naming the file.
func tryFlock(file *os.File) (bool, error) {
	err := flockFD(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, unix.EWOULDBLOCK):
		return false, nil
	default:
		return false, fmt.Errorf("flock %s, the lock of a task's working copy: %w", file.Name(), err)
	}
}

// unlockTaskCopy gives back the flock tryFlock took on file with LOCK_UN, then closes it. A close
// alone would leave the flock held while a child that any goroutine forked still holds a copy of
// the descriptor, until its exec closes it, and the next provision or snapshot would find the
// working copy locked by no holder.
func unlockTaskCopy(file *os.File) {
	_ = flockFD(int(file.Fd()), unix.LOCK_UN)
	_ = file.Close()
}

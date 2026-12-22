---
title: "A flock handed from one call to the next inside one process is given back with LOCK_UN: a close alone leaves it held while any forked child still shares the file"
category: daemon
tags:
  - flock
  - fork
  - close-on-exec
  - open-file-description
  - flaky-tests
  - legion-gh
date: 2026-12-16
status: active
module: packages/daemon/cmd/legion/gh_relay_keys.go
applies_when:
  - One call of a process takes a flock and a later call of the same process reads LOCK_NB's EWOULDBLOCK as "another call holds it"
  - A lock is given back by closing its file, in a process that also starts subprocesses (os/exec, git, gh, jj), or in a test package whose parallel tests do
  - A test of a lock handoff fails now and then under load with the lock "held" by nobody the test can name
related_issues:
  - "INFRA-6469"
  - "cybermonklabs/legion#9590"
  - "cybermonklabs/legion#9657"
  - "cybermonklabs/legion#9801"
---

# A flock handed between calls in one process is given back with LOCK_UN

## Symptom

`TestACallEndingAsTheNextOpensItsLockLeavesTheAttemptHeld` failed on CI (cybermonklabs/legion run
49710130011, job 153133619938) with `B took {ID:67d24f27b13e9dd2 …} (earlier false, <nil>); want A's
attempt b27ad7111264a3e7, taken again`. Call A of `legion gh`'s keyed-write journal had ended, so its
attempt lock should have been free. B found the lock held anyway, took the attempt for a send in
progress, and journaled a fresh attempt.

## Cause

`ghKeyedWrite.done` gave the attempt lock back by closing its file. A flock belongs to the open file
description, not to the descriptor (flock(2): the lock goes on "an explicit LOCK_UN operation on any of
these duplicate file descriptors, or when all such file descriptors have been closed"). A child that any
goroutine forks gets a copy of every descriptor, and keeps those copies until its exec closes them
(`os.OpenFile` sets close-on-exec). The window also runs past the fork call's return: the kernel resumes
a vfork parent before it closes the child's close-on-exec descriptors (see the Bun learning below). The
cmd/legion test package runs many parallel tests that start git, jj and gh, so one of those children
sometimes held A's lock when B tried it.

Measured on a build pod (Job `infra-legion-lockflake-cfvmk`, 8 CPUs, no gVisor): with a test that runs
`true` from 8 goroutines beside it, the unchanged test failed 1534 of 2000 times on main. Under 64 busy
loops on 8 CPUs, 412 of 1000 failed. A child process holding a copy of A's file failed it 20 of 20 times,
with CI's text.

## Fix

Unlock before closing, on every path that gives back a lock that a later call reads as "held".
cybermonklabs/legion#9801 does it for the attempt lock:

```go
func ghGiveBackAttempt(file *os.File) {
	_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	_ = file.Close()
}
```

LOCK_UN acts on the open file description, so it frees the lock at once, whatever child still holds a
copy. With that release the same runs gave 0 of 2000, 0 of 1000 under load, and 20 of 20 passes with
the planted child.

Most of the repository's flocks were already given back this way (`ghWithDirLock` in `gh_state.go`,
the registry, the Envoy cipher locks). Three relied on the close: this attempt lock, and in
`packages/daemon/internal/workspace` the shared clone's lock (`CloneLocker.Unlock`) and the lock of a
task's working copy (`lockTaskCopy`, `tryLockTaskCopy`). The daemon forks git, jj and tmux all the
time, and the next `TryLock` or snapshot would read a copy left in a child as another holder. All
three now unlock first.

## Testing it

Each regression test keeps a close-on-exec duplicate of the holder's descriptor open across the
release (`unix.FcntlInt(fd, unix.F_DUPFD_CLOEXEC, 0)`), as a forked child does, and requires that the
next caller still takes the lock. A duplicate is the same open file description as a fork's copy, so
the tests are deterministic and need no subprocess. The relay's test failed 20 of 20 times on main.

## Prevention

Where a lock is handed from one call to another inside one process, and the next call reads a
non-blocking refusal as a fact about other callers, give it back with an explicit unlock. A close gives
it back only when the last copy of the file closes, and the process does not control every copy.

## Related

- `docs/solutions/testing/bun-spawn-vfork-window-wait-for-the-child-to-pass-exec.md`: the same kernel
  behaviour seen from a test that spawns the child itself. There the product's release was right and the
  test waited for the child to pass its exec. Here the forks come from code the lock's owner does not
  control, so the release is fixed.
- `docs/solutions/testing/widen-the-contender-count-before-calling-a-race-unreproducible.md`: the load
  recipe that makes such a window show.

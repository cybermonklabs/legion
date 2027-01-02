"""Runs CodeGraph's init or index under the pod's full-build lock.

usage: codegraph-build-lock.py CLI ARG..., where ARG is the command line of a full build as CodeGraph's parser reads
it: past any --color or --no-color, which it drops wherever they stand, and before one -- also past --color=..., the
command is init or index, or install with its init flag (-i or --init), which builds the working directory's index
once it has wired the agents

The lock is the one @bopstack/pi-codegraph and the warm-up take: an exclusive flock(2) on CODEGRAPH_BUILD_LOCK, else
codegraph/build.lock under XDG_STATE_HOME, else under .local/state in $HOME, else in the home directory of the user's
passwd entry. A Legion pod sets CODEGRAPH_BUILD_LOCK for every role and for the warm-up, since each role has an
XDG_STATE_HOME of its own.

It opens the file as the others do: it creates the file and its directory, opens it without following a symbolic
link or waiting on a FIFO, and takes it only when it is one regular file with one name. When that fresh open cannot
take the lock and the caller holds it already, the build runs at once under the caller's lock. The caller says so in
CODEGRAPH_BUILD_LOCK_FD, FD:DEVICE:INODE of the descriptor that holds it (pi-codegraph passes its lock as descriptor
3), which this checks with fstat and a flock(2) that does not wait; without that, a descriptor this process inherited
of the same file counts when fdinfo lists the lock for its own open file description, which gVisor does not do.
Otherwise it waits for the lock up to CODEGRAPH_BUILD_WAIT seconds (900,
pi-codegraph's wait) with flock(1), names the holder from the record in the file, and refuses with exit 75 when the
wait ends, in pi-codegraph's words. When its caller goes away during the wait, it gives up and builds nothing, as
CodeGraph's CLI stops itself when its parent changes. Once it holds the lock, it checks that the path still names
the locked file, and waits on a file that replaced it, up to three times.

It runs the CLI as its child, so that the lock lasts as long as the build: the CLI gets no descriptor but its
standard input, output and error, so no descriptor of a lock reaches it, not even a second one of the caller's
(exec 4>&3), nor one of a file that the lock path no longer names. So no process that the CLI leaves behind keeps a
lock, and the CLI gets SIGKILL when this process dies. On a lock of its own it writes its record, the CLI's PID, the
action, the start in ms and the checkout, and empties it at the end. It stops the CLI when its caller goes away, and
passes on SIGTERM, SIGINT and SIGHUP, each with SIGCONT so that a stopped CLI gets it; a CLI that has not ended 10 s
after that gets SIGKILL. CodeGraph's own locks name the CLI, not this process, so when CODEGRAPH_BUILD_CHILD_FILE names
a file, it writes the CLI's PID there for a caller that finds those locks by their PID, as Legion's warm-up does.

A lock on the file serializes builds only while the path names that file. When another process replaces the file, a
build that opens the new one finds it free, also while a caller still holds the lock on the old one and does not look
at the path again; a check of the path after the lock cannot see that caller. So once this process holds the lock on
the file, its own or its caller's, it also takes an exclusive flock(2) on the file's directory, waits for it within
the same CODEGRAPH_BUILD_WAIT, and holds it for the build: every build takes it, whatever file it locked, so a build
waits for the one before it. That holds while the directory outlives the builds, as /legion/scratch/state/.codegraph
does in a Legion pod: the volume trimmer keeps it. While the CLI runs, it checks four times a second that the path
still names a file whose lock it holds. When another file replaced it, it says so at once and tries the lock on the
new file as well, without waiting, so that a process that takes only the file's lock finds it held; it holds at most
HELD_FILES of them, since the directory's lock alone makes a later build wait. It checks the path again when the CLI
ends, lets the directory's lock go and then the files', and exits as the CLI did.

The lock order is total: the file, then the directory. A process that holds the directory's lock never waits for a
lock on a file (Holds.take tries once), so no two builds wait for each other. A flock(2) that fails for another reason
than a lock held elsewhere (a file system without it) refuses the build, as a lock it cannot take does.
"""

import ctypes
import errno
import fcntl
import os
import pwd
import re
import select
import shutil
import signal
import stat
import subprocess
import sys
import time

EX_TEMPFAIL = 75
PR_SET_PDEATHSIG = 1
POLL = 0.25  # seconds between the checks of the caller, the lock path and a stopped CLI
SYS_CLOSE_RANGE = 436  # close_range(2), the same number on x86_64 and arm64
STOP_GRACE = 10  # seconds that a CLI has to end after a signal, before it gets SIGKILL
HELD_FILES = 4  # the most lock files whose lock a build holds, the first one and those that replaced it
cli, argv = sys.argv[1], sys.argv[2:]
# The process that ran codegraph: the launcher execs this helper, so its parent is the caller. It is read before any
# wait, so a caller that goes away during the wait is seen.
caller = os.getppid()
# The caller's word for the descriptor that holds its lock, as FD:DEVICE:INODE (see handed_over). It is not passed on,
# so that the CLI and what it runs never take it for their own.
handoff = os.environ.pop("CODEGRAPH_BUILD_LOCK_FD", None)
# Where the caller wants the PID of the CLI's process, which this process forks (see build), so CodeGraph's locks name
# it and not this process: Legion's warm-up finds the locks of its own build by that PID. It is not passed on either.
child_file = os.environ.pop("CODEGRAPH_BUILD_CHILD_FILE", None)
libc = ctypes.CDLL(None, use_errno=True)
# Python turns SIGINT into an exception and a traceback; a codegraph that its caller interrupts just ends. A SIGINT
# that the caller ignores stays ignored.
if signal.getsignal(signal.SIGINT) is signal.default_int_handler:
    signal.signal(signal.SIGINT, signal.SIG_DFL)


def command_at(words):
    """The index of the command in words as CodeGraph 1.6.4 reads it: it drops --color and --no-color from its whole
    command line, then its parser reads one -- as the end of the options. The launcher passes --color=... before the
    command on to this helper too, where CodeGraph refuses it as an unknown option."""
    at = 0
    while at < len(words) and (words[at] in ("--color", "--no-color") or words[at].startswith("--color=")):
        at += 1
    if at < len(words) and words[at] == "--":
        at += 1
        while at < len(words) and words[at] in ("--color", "--no-color"):
            at += 1
    return at


# commander's negativeNumberArg: an operand, not an option, for init and index, which have no option like a number.
NEGATIVE = re.compile(r"-([0-9]+|[0-9]*\.[0-9]+)(e[+-]?[0-9]+)?")


def path_of(words):
    """The path that init or index works on, as commander gives their [path] operand (none of their options takes a
    value), past the color flags that CodeGraph drops: the first argument that is not an option, or the argument after
    the first --, whatever it is; - and a negative number are operands. None: there is none, and CodeGraph works on the
    working directory. intercept.mjs's pathOf reads it the same way."""
    words = [word for word in words if word not in ("--color", "--no-color")]
    for i, word in enumerate(words):
        if word == "--":
            return words[i + 1] if i + 1 < len(words) else None
        if len(word) > 1 and word.startswith("-") and not NEGATIVE.fullmatch(word):
            continue
        return word
    return None


at = command_at(argv)
action, args = argv[at], argv[at + 1 :]
if action == "install":
    # install --init runs init on the working directory once it has wired the agents.
    action, root = "init", os.getcwd()
else:
    # The checkout, as CodeGraph reads it: its path operand, else the working directory.
    operand = path_of(args)
    root = os.getcwd() if operand is None else os.path.abspath(operand)


def give_up(reason):
    print(f"codegraph: did not {action} {root}: {reason}", file=sys.stderr, flush=True)
    sys.exit(EX_TEMPFAIL)


def say(text):
    print(f"codegraph: {text}", file=sys.stderr, flush=True)


def die_with_parent():
    """In a child of this process, before it execs: the child gets SIGKILL when this process dies."""
    zero = ctypes.c_ulong(0)
    libc.prctl(PR_SET_PDEATHSIG, ctypes.c_ulong(signal.SIGKILL), zero, zero, zero)


def close_inherited_descriptors():
    """In the CLI's child, before it execs: closes every descriptor above standard error, as subprocess does with
    close_fds, or exits 75 when it cannot.

    A caller may hold its lock on more than one descriptor, as after exec 4>&3: each shares the open file description
    that holds the lock, so a process that the CLI leaves behind with any of them keeps the lock. The caller's lock can
    also be on a file that the lock path no longer names, when another process replaced it before this one opened the
    path. It lets no lock go, since this process keeps its own descriptors.

    close_range(2) closes them up to the highest number that a descriptor can have, also one above a limit on open
    files that a process lowered after it opened it. Where the kernel lacks close_range(2) or a sandbox refuses it,
    it closes each descriptor that /proc/self/fd lists; when it cannot list them either, it builds nothing rather than
    let the CLI keep one.
    """
    if libc.syscall(ctypes.c_long(SYS_CLOSE_RANGE), ctypes.c_uint(3), ctypes.c_uint(0xFFFFFFFF), ctypes.c_uint(0)) == 0:
        return
    refused = os.strerror(ctypes.get_errno())
    try:
        names = os.listdir("/proc/self/fd")
    except OSError as error:
        print(
            f"codegraph: did not {action} {root}: it could not close its descriptors before it ran the CLI: "
            f"close_range(2) failed ({refused}), and it could not list /proc/self/fd ({error.strerror or error})",
            file=sys.stderr,
            flush=True,
        )
        os._exit(EX_TEMPFAIL)
    for name in names:
        if int(name) > 2:
            try:
                os.close(int(name))
            except OSError:
                pass  # the descriptor that listed the directory, closed by now


def run_cli():
    """Execs the CLI with the arguments as they were given, in the child that build forked."""
    try:
        os.execv(cli, [cli, *argv])
    except OSError as error:
        print(f"codegraph: cannot run {cli}: {error.strerror or error}", file=sys.stderr, flush=True)
    os._exit(127)


def lock_path():
    if os.environ.get("CODEGRAPH_BUILD_LOCK"):
        return os.environ["CODEGRAPH_BUILD_LOCK"]
    state = os.environ.get("XDG_STATE_HOME")
    if not state:
        home = os.environ.get("HOME")
        if not home:
            try:
                home = pwd.getpwuid(os.getuid()).pw_dir
            except KeyError:
                give_up(
                    f"none of CODEGRAPH_BUILD_LOCK, XDG_STATE_HOME and HOME is set, and user {os.getuid()} has no "
                    "passwd entry, so it cannot find the pod's build lock"
                )
        state = os.path.join(home, ".local", "state")
    return os.path.join(state, "codegraph", "build.lock")


path = lock_path()
directory = os.path.dirname(path) or "."


def same_file(a, b):
    return (a.st_dev, a.st_ino) == (b.st_dev, b.st_ino)


def at_path():
    try:
        return os.lstat(path)
    except OSError:
        return None


def holds_lock(fd):
    """Whether fd's own open file description holds an exclusive flock(2) lock, as the kernel lists it in fdinfo.

    Raises OSError when it cannot read that list.
    """
    with open(f"/proc/self/fdinfo/{fd}") as info:
        return any(line.split()[2:5:2] == ["FLOCK", "WRITE"] for line in info if line.startswith("lock:"))


def handed_over(locked):
    """The descriptor that the caller named in CODEGRAPH_BUILD_LOCK_FD as the one that holds the lock, or None.

    The caller found that locked, a fresh open of the checked path, cannot take the lock. A kernel that lists no
    flock(2) lock in fdinfo, as gVisor does, leaves inherited no way to see that the caller holds it, so the caller
    names the descriptor, with the device and inode of its file. This takes it only when fstat of that descriptor gives
    that device and inode, it is not this process's own open, the file is the one at the path, and a flock(2) on it
    that does not wait succeeds: the lock belongs to the open file description, so that flock succeeds only for the
    description that holds the lock, or for a lock that its holder let go of since, which the caller's description then
    holds for the build. Otherwise it says why it refuses the handoff and finds none, so that the check of fdinfo and
    the wait go on as without it.
    """
    if handoff is None:
        return None
    try:
        number, device, inode = (int(part) for part in handoff.split(":"))
    except ValueError:
        number = None
    if number is None or number < 0:
        say(f"refuses the handoff CODEGRAPH_BUILD_LOCK_FD={handoff!r}: it is not FD:DEVICE:INODE")
        return None
    if number == locked:
        say(f"refuses the handoff of descriptor {number}: it is this process's own open of the lock file")
        return None
    try:
        named = os.fstat(number)
    except OSError as error:
        say(f"refuses the handoff of descriptor {number}: fstat of it failed ({error.strerror or error})")
        return None
    if (named.st_dev, named.st_ino) != (device, inode):
        say(
            f"refuses the handoff of descriptor {number}: it is device {named.st_dev} inode {named.st_ino}, not the "
            f"device {device} inode {inode} that its caller named"
        )
        return None
    if not same_file(named, os.fstat(locked)):
        say(f"refuses the handoff of descriptor {number}: it is not the file at the pod's build lock {path}")
        return None
    try:
        fcntl.flock(number, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        say(f"refuses the handoff of descriptor {number}: another open file description holds the lock")
        return None
    except OSError as error:
        say(f"refuses the handoff of descriptor {number}: flock(2) on it failed ({error.strerror or error})")
        return None
    return number


def inherited(locked):
    """An inherited descriptor of the file that locked names whose own open file description holds the lock, or None.

    The caller found that locked, a fresh open of the checked path, cannot take the lock. A descriptor of the same
    file without the lock, or with a lock of another open file description, does not count, and this never locks a
    caller's descriptor: flock on it would take a free lock for the caller's open file description, which outlives
    the build. When it cannot list its descriptors it says so and finds none, so that it waits as for any holder;
    when it cannot read whether a descriptor of the file holds the lock, it refuses, since it would wait on its own
    caller's lock.
    """
    named = os.fstat(locked)
    try:
        names = os.listdir("/proc/self/fd")
    except OSError as error:
        say(
            f"could not check its inherited descriptors for the pod's build lock {path} in /proc/self/fd "
            f"({error.strerror or error}), so it waits as for any holder"
        )
        return None
    for name in names:
        fd = int(name)
        if fd == locked:
            continue
        try:
            if not same_file(os.fstat(fd), named):
                continue
        except OSError:
            continue
        try:
            if holds_lock(fd):
                return fd
        except OSError as error:
            give_up(
                f"it could not read /proc/self/fdinfo/{fd} ({error.strerror or error}), so it could not check whether "
                f"its descriptor {fd} of the pod's build lock {path} holds that lock for its caller"
            )
    return None


def not_one_file(info):
    if stat.S_ISREG(info.st_mode) and info.st_nlink == 1:
        return None
    if stat.S_ISREG(info.st_mode):
        return "it has more than one name"
    kinds = {
        stat.S_IFIFO: "a FIFO",
        stat.S_IFDIR: "a directory",
        stat.S_IFLNK: "a symbolic link",
        stat.S_IFSOCK: "a socket",
        stat.S_IFCHR: "a character device",
        stat.S_IFBLK: "a block device",
    }
    return "it is " + kinds.get(stat.S_IFMT(info.st_mode), "not a regular file")


class Refused(Exception):
    """The file at the lock path is not one that the lock may be taken on; the message says why."""


def open_lock():
    """Opens the lock file as pi-codegraph does: (fd, writable). Raises Refused when the file may not be used."""
    safe = os.O_NOFOLLOW | os.O_NONBLOCK | os.O_CLOEXEC
    try:
        os.makedirs(directory, exist_ok=True)
        try:
            reason = not_one_file(os.lstat(path))
        except FileNotFoundError:
            reason = None
        if reason:
            raise Refused(reason)
        try:
            fd, writable = os.open(path, os.O_RDWR | os.O_CREAT | safe, 0o666), True
        except PermissionError:
            fd, writable = os.open(path, os.O_RDONLY | safe), False
    except OSError as error:
        named = {errno.ELOOP: "it is a symbolic link", errno.EISDIR: "it is a directory"}
        raise Refused(named.get(error.errno, error.strerror or str(error))) from None
    reason = not_one_file(os.fstat(fd))
    if reason:
        os.close(fd)
        raise Refused(reason)
    if writable:
        try:
            os.fchmod(fd, 0o666)  # other users' sessions may open it too
        except OSError:
            pass
    return fd, writable


def unlocked(reason):
    give_up(f"it could not take the pod's build lock {path}: {reason}")


def lives(pid):
    try:
        os.kill(pid, 0)
        return True
    except PermissionError:
        return True
    except OSError:
        return os.path.isdir(f"/proc/{pid}")


def holder(fd):
    """Names the holder from the record in the file, as pi-codegraph does."""
    try:
        record = os.pread(fd, 65536, 0).decode(errors="replace").rstrip("\n")
    except OSError:
        record = ""
    pid, _, rest = record.partition("\n")
    act, _, rest = rest.partition("\n")
    checkout = rest.partition("\n")[2]
    if pid.isdigit() and int(pid) > 0 and lives(int(pid)):
        return f"PID {pid} has run codegraph {act} of {checkout}"
    return "its holder left no live record"


def caller_left():
    give_up(f"its caller, PID {caller}, went away while it waited for the pod's build lock {path}")


def for_flock():
    """In flock(1)'s process, before it execs: it dies with this process, and it gets SIGALRM, which ends its -w wait.
    A process inherits the signals that its parent blocks, so under a caller that blocks SIGALRM the wait would not
    end."""
    die_with_parent()
    signal.pthread_sigmask(signal.SIG_UNBLOCK, (signal.SIGALRM,))


def wait_for_lock(fd, seconds):
    """flock(1) -w on fd: 0 once it holds the lock, 75 at the end of the wait. Gives up when the caller goes away.

    flock(1) times the wait itself, from its own start, and this waits for it to answer: a second clock here would end
    the wait early when a loaded machine starts flock(1) late, and refuse a lock that was let go during the wait."""
    waiting = subprocess.Popen(
        [flock, "-x", "-w", f"{seconds:.3f}", "-E", "75", str(fd)],
        pass_fds=(fd,),
        stdin=subprocess.DEVNULL,
        preexec_fn=for_flock,
    )
    while True:
        try:
            return waiting.wait(timeout=POLL)
        except subprocess.TimeoutExpired:
            pass
        if os.getppid() != caller:
            waiting.kill()
            waiting.wait()
            caller_left()


flock = shutil.which("flock")
if not flock:
    give_up(f"there is no flock(1) to take the pod's build lock {path}")
try:
    wait = int(os.environ.get("CODEGRAPH_BUILD_WAIT") or 900)
except ValueError:
    give_up(f"CODEGRAPH_BUILD_WAIT is {os.environ['CODEGRAPH_BUILD_WAIT']!r}, not a whole number of seconds")
deadline = time.monotonic() + wait
tries = 0
callers = None  # the caller's descriptor that holds the lock, when it does
while True:
    tries += 1
    try:
        fd, writable = open_lock()
    except Refused as refusal:
        unlocked(str(refusal))
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        callers = handed_over(fd)
        if callers is None:
            callers = inherited(fd)
        if callers is not None:
            os.close(fd)
            break
        left = max(deadline - time.monotonic(), 0.001)
        say(f"waits up to {max(round(left), 1)}s for the pod's build lock {path} to {action} {root}: {holder(fd)}")
        taken = wait_for_lock(fd, left)
        if taken == 75:
            give_up(f"another build held the pod's build lock {path} for all {wait}s it waited ({holder(fd)})")
        if taken != 0:
            unlocked(f"flock(1) exited {taken}")
    except OSError as error:
        unlocked(f"flock(2) failed: {error.strerror or error}")
    # A lock on a file that the path no longer names serializes nothing: another process replaced it.
    now = at_path()
    if now is not None and same_file(now, os.fstat(fd)):
        break
    os.close(fd)
    if tries >= 3:
        unlocked(f"another process replaced that file {tries} times while it waited for it")


def lock_directory():
    """The descriptor of the lock file's directory, once this process holds its exclusive flock(2) lock. Another build
    holds it while it runs, and by the lock order that build already holds the lock on a file, its own or its
    caller's; this process waits for it up to the rest of CODEGRAPH_BUILD_WAIT. The directory's lock has no record of
    its holder. The descriptor closes on exec, so the CLI keeps no copy of it."""
    try:
        fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY)
    except OSError as error:
        unlocked(f"it could not open the lock's directory {directory}: {error.strerror}")
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        return fd
    except BlockingIOError:
        pass
    except OSError as error:
        unlocked(f"flock(2) on the lock's directory {directory} failed: {error.strerror or error}")
    left = max(deadline - time.monotonic(), 0.001)
    say(
        f"waits up to {max(round(left), 1)}s for the build that holds the lock on {directory} to end, to {action} "
        f"{root}: the lock on the directory has no record of its holder"
    )
    taken = wait_for_lock(fd, left)
    if taken == 75:
        give_up(f"another build held the lock on {directory} for all {wait}s it waited")
    if taken != 0:
        unlocked(f"flock(1) exited {taken}")
    return fd


directory_lock = lock_directory()
# A caller that went away while this process waited for a lock gets no build.
if os.getppid() != caller:
    caller_left()


def write_record(fd, pid):
    try:
        os.ftruncate(fd, 0)
        os.pwrite(fd, f"{pid}\n{action}\n{time.time_ns() // 1_000_000}\n{root}\n".encode(), 0)
    except OSError:
        pass  # a waiter then names no holder; the lock itself still holds


def replaced():
    say(
        f"the pod's build lock {path} was replaced during this {action} of {root}: another build may have run at the "
        f"same time. Re-run codegraph index {root} if the results look wrong."
    )


class Holds:
    """The files whose lock this build holds, as [fd, stat, whether it wrote its record there], and the watch of the
    lock path: a file that replaced them is reported once and, while the CLI runs, locked as well when it is free."""

    def __init__(self, fd, recorded, child):
        self.files = [[fd, os.fstat(fd), recorded]]
        self.child = child
        self.seen = "held"  # the (st_dev, st_ino) at the path last reported, None for no file, or "held"
        self.blocked = False
        self.full = False

    def names(self, info):
        return info is not None and any(same_file(info, held) for _, held, _ in self.files)

    def watch(self, take):
        now = at_path()
        if self.names(now):
            self.seen = "held"
            return
        seen = None if now is None else (now.st_dev, now.st_ino)
        if seen != self.seen:
            self.seen, self.blocked = seen, False
            replaced()
        if take:
            self.take()

    def take(self):
        if len(self.files) >= HELD_FILES:
            if not self.full:
                self.full = True
                say(
                    f"holds the lock on {HELD_FILES} files that the path {path} named and takes no more; a build that "
                    f"locks a newer one waits for this {action} of {root} on the lock of {directory}"
                )
            return
        try:
            fd, writable = open_lock()
        except Refused as refusal:
            if not self.blocked:
                self.blocked = True
                say(f"could not take the pod's build lock on the new file at {path} as well: {refusal}")
            return
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            # Another process locked the new file first. A build that it starts waits for this one on the directory's
            # lock, which this process holds; and this process does not wait for the file, by the lock order.
            if not self.blocked:
                self.blocked = True
                say(
                    f"another process holds the pod's build lock on the new file at {path} ({holder(fd)}); a build "
                    f"that it starts waits for this {action} of {root} to end"
                )
            os.close(fd)
            return
        except OSError as error:
            if not self.blocked:
                self.blocked = True
                say(f"could not take the pod's build lock on the new file at {path} as well: flock(2) failed: {error}")
            os.close(fd)
            return
        info = os.fstat(fd)
        now = at_path()
        if now is None or not same_file(now, info):
            os.close(fd)  # replaced again; the next check sees the file now at the path
            return
        self.files.append([fd, info, writable])
        if writable:
            write_record(fd, self.child)
        self.seen = "held"
        say(f"took the pod's build lock on the new file at {path} as well, so no other build starts before this ends")

    def release(self):
        now = at_path()
        for fd, info, recorded in self.files:
            if recorded and now is not None and same_file(now, info):
                try:
                    os.ftruncate(fd, 0)
                except OSError:
                    pass
            os.close(fd)


def tell_child(pid):
    """Writes the CLI's PID to the file that CODEGRAPH_BUILD_CHILD_FILE named. A file that it cannot write costs the
    caller only the search for the CLI's locks, so the build goes on."""
    try:
        fd = os.open(child_file, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW | os.O_CLOEXEC, 0o600)
        try:
            os.write(fd, f"{pid}\n".encode())
        finally:
            os.close(fd)
    except OSError as error:
        say(f"could not write the CLI's PID {pid} to {child_file}: {error}")


def die_by(number):
    """Ends this process by the signal that ended the CLI."""
    try:
        signal.signal(number, signal.SIG_DFL)
    except (OSError, ValueError):
        pass  # SIGKILL and SIGSTOP cannot be caught: their action is the default already
    os.kill(os.getpid(), number)
    sys.exit(128 + number)


def build(fd, owned, writable):
    """Runs the CLI as a child under the lock on fd, then exits as it did.

    owned: this process took the lock on its own open of the file, rather than finding it held on its caller's
    descriptor, which it keeps for the build and leaves to the caller.
    """
    parent = os.getpid()
    child = os.fork()
    if child == 0:
        try:
            die_with_parent()
            if os.getppid() != parent:
                os._exit(EX_TEMPFAIL)
            # CodeGraph's own launcher hands this PID to the CLI's watch on its host, as it hands its parent's when
            # the caller runs it directly.
            os.environ.setdefault("CODEGRAPH_HOST_PPID", str(caller))
            close_inherited_descriptors()
            run_cli()
        finally:
            os._exit(127)
    if child_file:
        tell_child(child)
    stopped = []  # the time of the first stop, once one came
    killed = False

    def stop(number):
        if not stopped:
            stopped.append(time.monotonic())
        for sent in (number, signal.SIGCONT):
            try:
                os.kill(child, sent)
            except ProcessLookupError:
                pass

    # The handlers come before the record, so that a caller that reads the record may signal this process.
    for number in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        if signal.getsignal(number) != signal.SIG_IGN:
            signal.signal(number, lambda number, _frame: stop(number))
    holds = Holds(fd, owned and writable, child)
    if owned and writable:
        write_record(fd, child)
    ended = os.pidfd_open(child)
    while not select.select([ended], [], [], POLL)[0]:
        if not stopped and os.getppid() != caller:
            stop(signal.SIGTERM)
        if stopped and not killed and time.monotonic() - stopped[0] >= STOP_GRACE:
            os.kill(child, signal.SIGKILL)
            killed = True
        holds.watch(take=True)
    status = os.waitpid(child, 0)[1]
    # No check during the build sees a file replaced after the last one, so it checks once more.
    holds.watch(take=False)
    # The lock order, backwards: the directory's lock, then the files'.
    os.close(directory_lock)
    holds.release()
    code = os.waitstatus_to_exitcode(status)
    if code < 0:
        die_by(-code)
    sys.exit(code)


if callers is not None:
    build(callers, owned=False, writable=False)
build(fd, owned=True, writable=writable)

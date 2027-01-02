"""Rows for codegraph-launcher.sh and codegraph-build-lock.py, the worker image's codegraph.

Each row runs this directory's launcher as bin/codegraph, with its lock helper beside a fake CodeGraph CLI in
../libexec, as worker.Dockerfile installs them, on a pod build lock of the row's own. The fake CLI drops color flags as
CodeGraph 1.6.4 does, prints a usage line and runs nothing for -h or --help before any --, records each build it
starts as "<action> <pid> <checkout>" in the builds file, and writes "start <checkout>" and "end <checkout>" to the
events file. In a checkout that holds a file named hold it runs until the scene's release file exists; in one that
holds a file named deaf it ignores SIGTERM, and in one that holds a file named orphan it leaves a sleep behind, whose
PID it writes to orphan.pid. The scene's flock records each call's arguments, then runs the real flock(1).
"""

import contextlib
import json
import os
import re
import shlex
import shutil
import signal
import sqlite3
import subprocess
import sys
import tempfile
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
# Seconds that a row waits for a state that it expects. Each build starts python3 for the lock helper, and on a loaded
# machine (load 230 on 16 CPUs where these rows were written) one python3 start took 4 to 6 s, so a row that read after
# 10 s found a build that had not yet printed anything. The wait only bounds how long a row reads: a row passes on what
# the build says and does (its wait message, the order of the builds), never because the wait ran out.
WAIT = 30

FLOCK_STUB = """#!/bin/sh
printf '%s %s\\n' "$$" "$*" >> @FLOCKS@
exec @FLOCK@ "$@"
"""

FAKE_CLI = r"""#!/bin/sh
# CodeGraph 1.6.4 drops --color and --no-color wherever they stand, and refuses --color=<value> as an unknown option.
for arg do
	shift
	case $arg in
	--color | --no-color) ;;
	--color=*)
		echo "error: unknown option '$arg'" >&2
		exit 1
		;;
	*) set -- "$@" "$arg" ;;
	esac
done
# commander takes the argument after an option of install that needs a value as that value, whatever it is, and -t or
# -l takes the rest of a group of one-letter flags: install -t -h -i prints no help and runs init, install -tpi and
# install -t -i run none. These are the forms that the rows use.
value=
for arg do
	if [ -n "$value" ]; then
		value=
		continue
	fi
	case $arg in
	--) break ;;
	-t | -l | -yl | -it | --target | --location | --print-config) value=1 ;;
	-h | --help)
		echo "Usage: codegraph [options] [command]"
		exit 0
		;;
	esac
done
# One -- ends the options, and the command follows it. install builds the working directory's index with its init flag,
# unless it returns first: its action handles --print-config with a value other than "" (the last one given), then
# --refresh, before it reads the flag.
[ "${1-}" != "--" ] || shift
if [ "${1-}" = install ]; then
	init=
	refresh=
	printconfig=
	shift
	while [ $# -gt 0 ]; do
		case $1 in
		--init | -i | -yi | -iy | -it) init=1 ;;
		--refresh) refresh=1 ;;
		--print-config=*) printconfig=${1#--print-config=} ;;
		--print-config) printconfig=${2-} ;;
		esac
		case $1 in
		-t | -l | -yl | -it | --target | --location | --print-config) shift ;;
		esac
		[ $# -eq 0 ] || shift
	done
	[ -n "$init" ] && [ -z "$refresh" ] && [ -z "$printconfig" ] || exit 0
	set -- init "$PWD"
fi
case $1 in
status | sync | query | search | callers | callees | impact | node | explore | files | affected | context)
	printf '%s\n' "$*" >> @READS@
	;;
esac
case $1 in
status)
	if [ -e "$2/.codegraph/state" ]; then
		printf '{"initialized":true,"index":{"state":"%s"}}\n' "$(cat "$2/.codegraph/state")"
	else
		printf '{"initialized":false}\n'
	fi
	;;
init | index)
	[ ! -e "$2/deaf" ] || trap '' TERM
	printf '%s %s %s\n' "$1" "$$" "$2" >> @BUILDS@
	printf 'start %s\n' "$2" >> @EVENTS@
	[ -z "${CODEGRAPH_BUILD_LOCK_FD+set}" ] || printf '%s\n' "$CODEGRAPH_BUILD_LOCK_FD" > "$2/handoff-seen"
	[ -z "${CODEGRAPH_BUILD_CHILD_FILE+set}" ] || printf '%s\n' "$CODEGRAPH_BUILD_CHILD_FILE" > "$2/child-file-seen"
	if [ -e "$2/orphan" ]; then
		/bin/sleep 60 < /dev/null > /dev/null 2>&1 &
		echo "$!" > "$2/orphan.pid"
	fi
	tries=0
	while [ -e "$2/hold" ] && [ ! -e @RELEASE@ ]; do
		tries=$((tries + 1))
		[ "$tries" -le 2400 ] || exit 1
		/bin/sleep 0.05
	done
	mkdir -p "$2/.codegraph"
	: > "$2/.codegraph/codegraph.db"
	echo complete > "$2/.codegraph/state"
	printf 'end %s\n' "$2" >> @EVENTS@
	;;
esac
"""

# codegraph-base's classify, as the launcher runs it before a read without an index: a checkout with the file listed is
# one that its local lists name, and one with the file bucket-listed one that only the buckets' list names, which it
# reads with --refresh. Its index-ready DB, the launcher's test of an index before a read or a sync: a nonempty file
# stands for a database with CodeGraph's schema, and an empty one for the database that an interrupted init leaves.
# Its read records its arguments.
BASE_STUB = """#!/bin/sh
if [ "$1" = index-ready ]; then
	[ -s "$2" ]
	exit
fi
if [ "$1" = read ]; then printf 'base %s\\n' "$*" >> @READS@; exit 0; fi
[ "$1" = classify ] || exit 2
shift
refresh=
if [ "${1-}" = --refresh ]; then
	refresh=1
	shift
fi
[ ! -e "${1:-.}/listed" ] || exit 0
[ -z "$refresh" ] || [ ! -e "${1:-.}/bucket-listed" ] || exit 0
exit 10
"""

# codegraph-base's intercept: it records whether it ran under the pod's build lock, whether it ran before a read
# (CODEGRAPH_BASE_INTERCEPT_READ) and its arguments. Its checkout is the first argument that is a directory, else the
# working directory. In a checkout with the file listed or bucket-listed, init makes the index in its last argument
# when that is a directory, or exits 3 (base-missing) in one with the file base-missing. In any other checkout it execs
# the CLI with its arguments, or exits 10 before a read.
INTERCEPT_STUB = """#!/bin/sh
if @FLOCK@ -n -E 75 @LOCK@ true; then held=free; else held=held; fi
printf 'intercept %s%s %s\\n' "$held" "${CODEGRAPH_BASE_INTERCEPT_READ:+ read}" "$*" >> @READS@
checkout=
last=
for last do
	[ -n "$checkout" ] || [ ! -d "$last" ] || checkout=$last
done
checkout=${checkout:-$PWD}
if [ ! -e "$checkout/listed" ] && [ ! -e "$checkout/bucket-listed" ]; then
	[ -z "${CODEGRAPH_BASE_INTERCEPT_READ-}" ] || exit 10
	exec @CLI@ "$@"
fi
[ -d "$last" ] || exit 0
[ ! -e "$last/base-missing" ] || exit 3
mkdir -p -- "$last/.codegraph" && : > "$last/.codegraph/codegraph.db"
"""

HOLD = """exec 9<> "$1" && "$2" -x -n 9 &&
printf '%s\\ninit\\n%s000\\n%s\\n' "$$" "$(date +%s)" "$3" > "$1" && echo held && read -r line"""

# The image's lock helper with failures planted that no unprivileged test can cause: no passwd entry for the user
# (no-passwd), an unreadable /proc/self/fd (no-fd-list), unreadable fdinfo (no-fdinfo), fdinfo without its lock: rows,
# as gVisor writes it (gvisor-fdinfo), a flock(2) that the file system does not support (no-flock), a kernel without
# close_range(2) (no-close-range) or a holder that lets the lock go just after the helper's first flock(2) finds it
# held (lets-go: the helper's first open of the lock file at LOCK is descriptor 20, CODEGRAPH_BUILD_LOCK_FD names it,
# and its first flock that does not wait fails as held); none plants nothing. MODES joins modes with commas.
# usage: python3 -I fault-harness.py MODES HELPER CLI ARG...
FAULT_HARNESS = """import builtins, ctypes, errno, io, os, pwd, runpy, sys

modes, helper = sys.argv[1], sys.argv[2]
for mode in modes.split(","):
    if mode == "no-passwd":
        def getpwuid(uid):
            raise KeyError(f"getpwuid(): uid not found: {uid}")
        pwd.getpwuid = getpwuid
    elif mode == "no-fd-list":
        listdir = os.listdir
        def unlistable(path="."):
            if str(path) == "/proc/self/fd":
                raise PermissionError(13, "Permission denied", path)
            return listdir(path)
        os.listdir = unlistable
    elif mode == "no-fdinfo":
        opener = builtins.open
        def unreadable(file, *args, **kwargs):
            if str(file).startswith("/proc/self/fdinfo/"):
                raise PermissionError(13, "Permission denied", file)
            return opener(file, *args, **kwargs)
        builtins.open = unreadable
    elif mode == "gvisor-fdinfo":
        fdinfo_opener = builtins.open
        def lockless(file, *args, **kwargs):
            if not str(file).startswith("/proc/self/fdinfo/"):
                return fdinfo_opener(file, *args, **kwargs)
            with fdinfo_opener(file, *args, **kwargs) as info:
                return io.StringIO("".join(line for line in info if not line.startswith("lock:")))
        builtins.open = lockless
    elif mode == "no-flock":
        import fcntl
        def unsupported(fd, operation):
            raise OSError(errno.EOPNOTSUPP, os.strerror(errno.EOPNOTSUPP))
        fcntl.flock = unsupported
    elif mode == "lets-go":
        import fcntl
        own, real_open, real_flock, lock_path = 20, os.open, fcntl.flock, os.environ["LOCK"]
        info = os.stat(lock_path)
        os.environ["CODEGRAPH_BUILD_LOCK_FD"] = f"{own}:{info.st_dev}:{info.st_ino}"
        pending = {"open": True, "flock": True}
        def opens_at_own(path, flags, *args, **kwargs):
            fd = real_open(path, flags, *args, **kwargs)
            if pending["open"] and str(path) == lock_path:
                pending["open"] = False
                os.dup2(fd, own, inheritable=False)
                os.close(fd)
                return own
            return fd
        def lets_go(fd, operation):
            if pending["flock"] and operation & fcntl.LOCK_NB:
                pending["flock"] = False
                if fd != own:
                    sys.exit(f"fault-harness: the helper's first flock(2) is on descriptor {fd}, not {own}")
                raise BlockingIOError(errno.EWOULDBLOCK, os.strerror(errno.EWOULDBLOCK))
            return real_flock(fd, operation)
        os.open, fcntl.flock = opens_at_own, lets_go
    elif mode == "no-close-range":
        CDLL = ctypes.CDLL
        class WithoutCloseRange:
            def __init__(self, *args, **kwargs):
                self.libc = CDLL(*args, **kwargs)
            def __getattr__(self, name):
                return getattr(self.libc, name)
            def syscall(self, number, *args):
                if getattr(number, "value", number) == 436:
                    ctypes.set_errno(errno.ENOSYS)
                    return -1
                return self.libc.syscall(number, *args)
        ctypes.CDLL = WithoutCloseRange
    elif mode != "none":
        sys.exit(f"fault-harness: no mode {mode}")
sys.argv = [helper, *sys.argv[3:]]
runpy.run_path(helper, run_name="__main__")
"""


def said(path):
    """The text of the file at path, or "" before it exists."""
    try:
        with open(path, errors="replace") as text:
            return text.read()
    except FileNotFoundError:
        return ""


def touch(path):
    with open(path, "a"):
        pass


def handoff(path, fd, inode=0):
    """CODEGRAPH_BUILD_LOCK_FD, as pi-codegraph sets it, naming descriptor fd of the file at path, which it creates;
    inode is added to the file's inode, to name another one."""
    os.makedirs(os.path.dirname(path), exist_ok=True)
    touch(path)
    info = os.stat(path)
    return {"CODEGRAPH_BUILD_LOCK_FD": f"{fd}:{info.st_dev}:{info.st_ino + inode}"}


def proc_stat(pid):
    """pid's state and parent PID from /proc, or ("", 0) once pid is gone."""
    try:
        with open(f"/proc/{pid}/stat", "rb") as file:
            stat = file.read()
    except OSError:
        return "", 0
    fields = stat[stat.rindex(b")") + 1 :].split()
    if len(fields) < 2:
        return "", 0
    return fields[0].decode(), int(fields[1])


def running(pid):
    state, _ = proc_stat(pid)
    return state not in ("", "Z")


def blocked_in_flock(pid):
    """Whether pid runs flock(1) and sleeps, as it does while it waits for a lock."""
    try:
        with open(f"/proc/{pid}/stat", "rb") as file:
            stat = file.read()
    except OSError:
        return False
    start, end = stat.find(b"("), stat.rfind(b")")
    if start < 0 or end < start:
        return False
    fields = stat[end + 1 :].split()
    return stat[start + 1 : end] == b"flock" and bool(fields) and fields[0] == b"S"


def holds_within(limit, done):
    """Whether done() holds within limit seconds; it reads done every 50 ms."""
    deadline = time.monotonic() + limit
    while not done():
        if time.monotonic() > deadline:
            return False
        time.sleep(0.05)
    return True


def signal_of(code):
    """The signal that ended a command whose return code is code, or 0."""
    return -code if code is not None and code < 0 else 0


def actions(builds):
    return [f"{action} {checkout}" for action, _, checkout in builds]


def replaced_during(lock, checkout):
    """What the image's codegraph says when the lock's path no longer names a file whose lock it holds: it checks
    during the build and once more at its end, and a second build may have run in between."""
    return (
        f"the pod's build lock {lock} was replaced during this init of {checkout}: another build may have run at the "
        f"same time. Re-run codegraph index {checkout} if the results look wrong."
    )


def renamed(lock):
    os.rename(lock, lock + ".moved")


# What a row does to the lock file while a build holds it: (name, change, whether the file is replaced).
LOCK_CHANGES = (
    ("renamed", renamed, True),
    ("removed", os.remove, True),
    ("CONTROL: left in place", lambda lock: None, False),
)


class Command:
    """A process that a scene started in a process group of its own, with its stderr in a file."""

    def __init__(self, argv, popen, stderr_path):
        self.argv, self.popen, self.stderr_path = argv, popen, stderr_path

    @property
    def pid(self):
        return self.popen.pid

    def stderr(self):
        return said(self.stderr_path)

    def ended_within(self, limit):
        try:
            self.popen.wait(limit)
            return True
        except subprocess.TimeoutExpired:
            return False

    def wait(self, limit=2 * WAIT):
        """The command's return code, negative for a signal; a command that runs past limit fails the row."""
        if not self.ended_within(limit):
            raise AssertionError(
                f"{self.argv} still ran {limit}s after the row waited for it; stderr:\n{self.stderr()}"
            )
        return self.popen.returncode


class Scene:
    """A pod build lock of its own, the image's codegraph on PATH (or with launcher False, the fake CLI there) and the
    processes a row starts. error records a failure and lets the row go on; the scene fails the row at its end."""

    def __init__(self, launcher=True, base=False):
        self.tmp = tempfile.mkdtemp(prefix="codegraph-lock.", dir=os.environ.get("TEST_TMPDIR") or None)
        self.lock = os.path.join(self.tmp, "codegraph-full-build.lock")
        self.builds, self.events, self.flocks, self.release, self.reads = (
            os.path.join(self.tmp, name) for name in ("builds", "events", "flocks", "release", "reads")
        )
        self.bin, self.libexec = os.path.join(self.tmp, "bin"), os.path.join(self.tmp, "libexec")
        self.codegraph = os.path.join(self.bin, "codegraph")
        self.errors, self.commands, self.cleanups = [], [], []
        self.flock = shutil.which("flock")
        if not self.flock:
            raise AssertionError("flock is not on PATH, and the image's codegraph takes the pod's build lock with it")
        python3 = shutil.which("python3")
        if not python3:
            raise AssertionError("python3 is not on PATH, and the image's codegraph runs its lock helper with it")
        # git, where the test run has it, for the launcher's reads in a listed checkout.
        git = shutil.which("git")
        self.path = ":".join(
            [self.bin, os.path.dirname(python3), os.path.dirname(self.flock), *([os.path.dirname(git)] if git else []), "/usr/bin", "/bin"]
        )
        quoted = {
            "@BUILDS@": self.builds,
            "@EVENTS@": self.events,
            "@RELEASE@": self.release,
            "@FLOCKS@": self.flocks,
            "@FLOCK@": self.flock,
            "@READS@": self.reads,
            "@LOCK@": self.lock,
            "@CLI@": os.path.join(self.libexec, "codegraph"),
        }

        def fill(body):
            for mark, value in quoted.items():
                body = body.replace(mark, shlex.quote(value))
            return body

        os.makedirs(self.bin)
        files = {os.path.join(self.bin, "flock"): fill(FLOCK_STUB)}
        if launcher:
            os.makedirs(self.libexec)
            files[os.path.join(self.libexec, "codegraph")] = fill(FAKE_CLI)
            for name, to in (
                ("codegraph-launcher.sh", self.codegraph),
                ("codegraph-build-lock.py", os.path.join(self.libexec, "codegraph-build-lock.py")),
            ):
                with open(os.path.join(HERE, name)) as source:
                    files[to] = source.read()
            if base:
                os.makedirs(os.path.join(self.libexec, "codegraph-base"))
                files[os.path.join(self.libexec, "codegraph-base", "codegraph-base")] = fill(BASE_STUB)
                files[os.path.join(self.libexec, "codegraph-base", "intercept")] = fill(INTERCEPT_STUB)
        else:
            files[self.codegraph] = fill(FAKE_CLI)
        for path, body in files.items():
            with open(path, "w") as file:
                file.write(body)
            os.chmod(path, 0o700)

    def __enter__(self):
        return self

    def __exit__(self, kind, value, traceback):
        touch(self.release)
        for command in self.commands:
            try:
                os.killpg(command.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            try:
                command.popen.wait(10)
            except subprocess.TimeoutExpired:
                pass
        for cleanup in reversed(self.cleanups):
            cleanup()
        shutil.rmtree(self.tmp, ignore_errors=True)
        if kind is None and self.errors:
            raise AssertionError("\n".join(self.errors))
        return False

    def error(self, message):
        self.errors.append(message)

    def checkout(self, name, *files):
        checkout = os.path.join(self.tmp, "work", name)
        for file in (".git/HEAD", *files):
            os.makedirs(os.path.dirname(os.path.join(checkout, file)), exist_ok=True)
            touch(os.path.join(checkout, file))
        return checkout

    def start(self, env, *argv):
        """Starts argv with the scene's PATH, HOME, TMPDIR and build lock; env replaces or adds entries."""
        variables = {"PATH": self.path, "HOME": self.tmp, "TMPDIR": self.tmp, "CODEGRAPH_BUILD_LOCK": self.lock}
        variables.update(env or {})
        stderr_path = os.path.join(self.tmp, f"stderr.{len(self.commands)}")
        with open(stderr_path, "w") as stderr:
            popen = subprocess.Popen(
                list(argv),
                env=variables,
                stdin=subprocess.DEVNULL,
                stdout=subprocess.DEVNULL,
                stderr=stderr,
                start_new_session=True,
            )
        command = Command(list(argv), popen, stderr_path)
        self.commands.append(command)
        return command

    def direct(self, env, *args):
        """Starts the image's codegraph as an agent's shell does."""
        return self.start(env, self.codegraph, *args)

    def harness(self, env, prefix, mode, *args):
        """Starts the image's lock helper with the fake CLI and args, as the launcher runs it for init or index,
        through FAULT_HARNESS with mode, after the shell words prefix; the scene's lock and flock(1) are in LOCK and
        FLOCK for prefix."""
        harness = os.path.join(self.tmp, "fault-harness.py")
        with open(harness, "w") as file:
            file.write(FAULT_HARNESS)
        variables = {"LOCK": self.lock, "FLOCK": self.flock, **(env or {})}
        return self.start(
            variables,
            "/bin/sh",
            "-c",
            prefix + 'exec python3 -I "$@"',
            "caller",
            harness,
            mode,
            os.path.join(self.libexec, "codegraph-build-lock.py"),
            os.path.join(self.libexec, "codegraph"),
            *args,
        )

    def hold(self, root):
        return self.hold_at(self.lock, root)

    def hold_at(self, lock, root):
        """Starts a process apart from the scene's builders that takes the lock at lock as pi-codegraph does and writes
        the holder record, naming itself and root: (its PID, a function that lets the lock go)."""
        os.makedirs(os.path.dirname(lock), exist_ok=True)
        holder = subprocess.Popen(
            ["/bin/sh", "-c", HOLD, "holder", lock, self.flock, root], stdin=subprocess.PIPE, stdout=subprocess.PIPE
        )
        released = []

        def release():
            if not released:
                released.append(True)
                holder.stdin.close()
                holder.wait(10)
                holder.stdout.close()

        self.cleanups.append(release)
        line = holder.stdout.readline()
        if line != b"held\n":
            raise AssertionError(f"the holder did not take the build lock {lock}: it said {line!r}")
        return holder.pid, release

    def started(self):
        """The builds that the fake CLI recorded, as (action, pid, checkout)."""
        builds = []
        for line in said(self.builds).splitlines():
            fields = line.split(" ", 2)
            if len(fields) != 3 or not fields[1].isdigit():
                raise AssertionError(f"the fake codegraph recorded {line!r}, want <action> <pid> <checkout>")
            builds.append((fields[0], int(fields[1]), fields[2]))
        return builds

    def happened(self):
        return said(self.events).splitlines()

    def read_log(self):
        """What the fake CLI's reads, sync and status, and the intercept stub, recorded, in order."""
        return said(self.reads).splitlines()

    def waits_for_the_lock(self, nth=1):
        """Whether the image's codegraph is blocked in its nth flock -w, rather than starting a build; it reads until
        one of them happens."""
        deadline = time.monotonic() + WAIT
        while True:
            if self.started():
                return False
            waits = 0
            for line in said(self.flocks).splitlines():
                fields = line.split()
                if "-w" not in fields:
                    continue
                waits += 1
                if waits >= nth and fields[0].isdigit() and blocked_in_flock(int(fields[0])):
                    return True
            if time.monotonic() > deadline:
                raise AssertionError(f"neither wait {nth} for the build lock nor a build came within {WAIT}s")
            time.sleep(0.05)

    def competing_flock(self, path=None):
        """The exit of flock -n -E 75 on path, the lock file by default."""
        return subprocess.run([self.flock, "-n", "-E", "75", path or self.lock, "true"], check=False).returncode

    def first_build(self, command):
        """The fake CLI's first build, once it records one; a command that exits without one fails the row."""
        deadline = time.monotonic() + WAIT
        while True:
            builds = self.started()
            if builds:
                return builds[0]
            if command.popen.poll() is not None:
                raise AssertionError(
                    f"codegraph exited ({command.popen.returncode}) and built nothing; stderr:\n{command.stderr()}"
                )
            if time.monotonic() > deadline:
                raise AssertionError(f"codegraph started no build within {WAIT}s; stderr:\n{command.stderr()}")
            time.sleep(0.05)

    def recorded(self, pid):
        """Waits until the lock file's record names pid, as the image's codegraph writes it once its CLI runs and its
        signal handlers are set."""

        def names():
            return said(self.lock).startswith(f"{pid}\n")

        if not holds_within(10, names):
            raise AssertionError(f"the lock file {self.lock} named no build {pid} in 10 s")

    def orphan(self, checkout):
        """The PID of the sleep that the fake CLI left behind in checkout, which the scene's cleanup ends."""
        orphan = int(said(os.path.join(checkout, "orphan.pid")).strip())

        def end():
            try:
                os.kill(orphan, signal.SIGKILL)
            except ProcessLookupError:
                pass

        self.cleanups.append(end)
        return orphan


def descriptors_of(pid, path):
    """The descriptors of pid that refer to the file at path."""
    want = os.stat(path)
    directory = f"/proc/{pid}/fd"
    try:
        entries = os.listdir(directory)
    except OSError as error:
        entries, failure = [], error
    else:
        failure = None
    if len(entries) < 3:
        raise AssertionError(
            f"CONTROL: listed {len(entries)} descriptors of PID {pid} in {directory} ({failure}), want at least its "
            "standard input, output and error"
        )
    held = []
    for entry in entries:
        try:
            info = os.stat(os.path.join(directory, entry))
        except OSError:
            continue
        if (info.st_dev, info.st_ino) == (want.st_dev, want.st_ino):
            held.append(entry)
    return held


class TheImagesCodegraph(unittest.TestCase):
    def test_prepends_the_preload_on_all_launcher_paths_when_installed(self):
        with Scene() as s:
            with open(os.path.join(s.libexec, "codegraph"), "w") as file:
                file.write('#!/bin/sh\nprintf "%s" "$NODE_OPTIONS" >&2\n')
            env = {"NODE_OPTIONS": "--stack-trace-limit=41"}
            absent = s.direct(env, "status")
            self.assertEqual(absent.wait(), 0)
            self.assertEqual(absent.stderr(), env["NODE_OPTIONS"])
            preload = os.path.join(s.libexec, "cgcow", "preload.cjs")
            os.makedirs(os.path.dirname(preload))
            touch(preload)
            for args in [("--help",), ("status",), ("init", s.checkout("fresh"))]:
                with self.subTest(args=args):
                    command = s.direct(env, *args)
                    self.assertEqual(command.wait(), 0)
                    self.assertEqual(command.stderr(), f'--require="{preload}" {env["NODE_OPTIONS"]}')

    def test_runs_a_full_build_only_under_the_pods_build_lock(self):
        with Scene() as s:
            checkout = s.checkout("fresh")
            elsewhere = os.path.join(s.tmp, "work", "elsewhere")
            holder, release = s.hold(elsewhere)
            status = s.direct(None, "status", checkout)
            if status.wait() != 0:
                raise AssertionError(
                    "CONTROL: codegraph status, which builds nothing, failed while the lock was held; stderr:\n"
                    + status.stderr()
                )
            command = s.direct(None, "init", checkout)
            if not s.waits_for_the_lock():
                raise AssertionError(
                    f"a direct codegraph init started {actions(s.started())} while PID {holder} held the pod's "
                    "build lock"
                )
            release()
            if command.wait() != 0:
                raise AssertionError(f"codegraph init failed; stderr:\n{command.stderr()}")
            if actions(s.started()) != [f"init {checkout}"]:
                s.error(
                    f"once the holder let the lock go, codegraph built {actions(s.started())}, want init {checkout}"
                )
            want = (
                f"codegraph: waits up to 900s for the pod's build lock {s.lock} to init {checkout}: PID {holder} "
                f"has run codegraph init of {elsewhere}\n"
            )
            if want not in command.stderr():
                s.error(f"codegraph did not say {want!r}; stderr:\n{command.stderr()}")

    def test_refuses_at_the_end_of_its_wait_and_names_the_holder(self):
        """The refusal's words name the wait it was given, so the row times the call too: a flock(1) that gave up
        early would say the same words."""
        with Scene() as s:
            checkout = s.checkout("fresh")
            elsewhere = os.path.join(s.tmp, "work", "elsewhere")
            holder, _ = s.hold(elsewhere)
            started = time.monotonic()
            command = s.direct({"CODEGRAPH_BUILD_WAIT": "1"}, "index", checkout)
            code = command.wait()
            took = time.monotonic() - started
            if took < 0.9:
                s.error(
                    f"codegraph index refused after {took:.2f}s, before its 1s wait ended; stderr:\n{command.stderr()}"
                )
            if code != 75:
                s.error(
                    f"codegraph index exited {code} while another process held the lock past its 1s wait, want 75; "
                    f"stderr:\n{command.stderr()}"
                )
            if s.started():
                s.error(f"codegraph built {actions(s.started())} while another process held the pod's build lock")
            want = (
                f"codegraph: did not index {checkout}: another build held the pod's build lock {s.lock} for all 1s it "
                f"waited (PID {holder} has run codegraph init of {elsewhere})\n"
            )
            if want not in command.stderr():
                s.error(f"codegraph did not say {want!r}; stderr:\n{command.stderr()}")

    def test_waits_for_a_flock_that_a_loaded_machine_starts_late(self):
        """flock(1) times its -w wait from its own start, and on a loaded machine it can start seconds after the image's
        codegraph ran it. The image's codegraph waits for its answer, so a lock let go during the wait is taken, not
        refused. The row's flock(1) starts 7 s late."""
        with Scene() as s:
            checkout = s.checkout("held", "hold")
            _, release = s.hold(os.path.join(s.tmp, "work", "elsewhere"))
            with open(os.path.join(s.bin, "flock"), "w") as late:
                real = shlex.quote(s.flock)
                late.write(f'#!/bin/sh\ncase " $* " in *" -w "*) /bin/sleep 7 ;; esac\nexec {real} "$@"\n')
            command = s.direct({"CODEGRAPH_BUILD_WAIT": "1"}, "init", checkout)
            if not holds_within(WAIT, lambda: "waits up to" in command.stderr()):
                s.error(f"codegraph did not wait for the lock that another process held; stderr:\n{command.stderr()}")
            release()
            s.first_build(command)
            touch(s.release)
            if (code := command.wait()) != 0:
                s.error(f"codegraph init exited {code}, want 0 once the lock was let go; stderr:\n{command.stderr()}")
            if "did not answer" in command.stderr():
                s.error(f"codegraph gave up on flock(1) before it answered; stderr:\n{command.stderr()}")

    def test_refuses_at_the_end_of_its_wait_when_its_caller_blocks_sigalrm(self):
        """flock(1) ends its -w wait on SIGALRM, and a process inherits the signals that its parent blocks. The image's
        codegraph lets SIGALRM reach flock(1), so a caller that blocks it gets the refusal at the end of the wait, not a
        wait that does not end."""
        for name, mask in (
            ("a caller that blocks SIGALRM", "signal.pthread_sigmask(signal.SIG_BLOCK, (signal.SIGALRM,))"),
            ("CONTROL: a caller that blocks no signal", "pass"),
        ):
            with self.subTest(name), Scene() as s:
                checkout = s.checkout("fresh")
                holder, _ = s.hold(os.path.join(s.tmp, "work", "elsewhere"))
                caller = f"import os, signal, sys\n{mask}\nos.execv(sys.argv[1], sys.argv[1:])"
                command = s.start(
                    {"CODEGRAPH_BUILD_WAIT": "1"}, sys.executable, "-c", caller, s.codegraph, "index", checkout
                )
                if not command.ended_within(WAIT):
                    s.error(
                        f"codegraph index still waited {WAIT}s into its 1s wait for the lock that PID {holder} held; "
                        f"stderr:\n{command.stderr()}"
                    )
                    continue
                if (code := command.wait()) != 75:
                    s.error(
                        f"codegraph index exited {code} at the end of its wait, want 75; stderr:\n{command.stderr()}"
                    )
                if s.started():
                    s.error(f"codegraph built {actions(s.started())} while PID {holder} held the pod's build lock")

    def test_writes_the_pid_of_its_cli_where_its_caller_asks(self):
        """CodeGraph's locks name the CLI, which the image's codegraph runs as its child, so Legion's warm-up asks for
        the CLI's PID in CODEGRAPH_BUILD_CHILD_FILE to find the locks of its own build. The variable does not reach the
        CLI. A file that it cannot write, or a symbolic link at its path, costs no build."""
        for case in ("a file", "CONTROL: no variable", "a missing directory", "a symbolic link"):
            with self.subTest(case), Scene() as s:
                checkout = s.checkout("fresh")
                child_file, target = os.path.join(s.tmp, "child"), os.path.join(s.tmp, "target")
                if case == "a missing directory":
                    child_file = os.path.join(s.tmp, "missing", "child")
                if case == "a symbolic link":
                    with open(target, "w") as file:
                        file.write("untouched\n")
                    os.symlink(target, child_file)
                env = {} if case.startswith("CONTROL") else {"CODEGRAPH_BUILD_CHILD_FILE": child_file}
                command = s.direct(env, "index", checkout)
                if (code := command.wait()) != 0:
                    s.error(f"codegraph index exited {code}, want 0; stderr:\n{command.stderr()}")
                builds = s.started()
                if len(builds) != 1 or builds[0][1] == command.pid:
                    s.error(f"the builds were {builds}, want one by a child of PID {command.pid}")
                    continue
                cli = builds[0][1]
                if os.path.exists(os.path.join(checkout, "child-file-seen")):
                    s.error("the CLI got CODEGRAPH_BUILD_CHILD_FILE, want it kept from the CLI")
                if case == "a file":
                    mode = os.stat(child_file).st_mode & 0o777 if os.path.exists(child_file) else None
                    if (said(child_file), mode) != (f"{cli}\n", 0o600):
                        s.error(
                            f"{child_file} holds {said(child_file)!r} in mode {mode}, want {cli}, the CLI, in mode 600"
                        )
                if case.startswith("CONTROL") and os.path.lexists(child_file):
                    s.error(f"codegraph wrote {child_file} with no CODEGRAPH_BUILD_CHILD_FILE")
                if case in ("a missing directory", "a symbolic link"):
                    want = f"codegraph: could not write the CLI's PID {cli} to {child_file}: "
                    if want not in command.stderr():
                        s.error(f"codegraph did not say {want!r}; stderr:\n{command.stderr()}")
                if case == "a symbolic link" and said(target) != "untouched\n":
                    s.error(f"codegraph wrote {said(target)!r} through the symbolic link at {child_file}")

    def test_runs_at_once_under_a_lock_its_caller_holds(self):
        """pi-codegraph passes the lock it holds to the CLI as descriptor 3, and the warm-up holds its own on
        descriptor 4. The image's codegraph runs the CLI as its child under that lock, and writes no record into the
        caller's file."""
        for fd in ("3", "4"):
            with self.subTest(f"on descriptor {fd}"), Scene() as s:
                checkout = s.checkout("held", "hold")
                script = f'exec {fd}<> "$1" && "$2" -x -n {fd} && exec "$3" init "$4"'
                command = s.start(
                    {"CODEGRAPH_BUILD_WAIT": "1"},
                    "/bin/sh",
                    "-c",
                    script,
                    "caller",
                    s.lock,
                    s.flock,
                    s.codegraph,
                    checkout,
                )
                _, pid, _ = s.first_build(command)
                _, parent = proc_stat(pid)
                if parent != command.pid:
                    s.error(
                        f"the build {pid} ran as a child of PID {parent}, want the image's codegraph, which the caller "
                        f"execed as PID {command.pid}"
                    )
                if (code := s.competing_flock()) != 75:
                    s.error(f"during the build, a competing flock -n exited {code}, want 75")
                if (record := said(s.lock)) != "":
                    s.error(f"during a build under its caller's lock, the lock file held {record!r}, want no record")
                touch(s.release)
                if command.wait() != 0:
                    s.error(f"codegraph init failed; stderr:\n{command.stderr()}")
                if "waits up to" in command.stderr():
                    s.error(f"codegraph waited for a lock its caller held; stderr:\n{command.stderr()}")
        with self.subTest("CONTROL: a descriptor of the lock file that does not hold the lock"), Scene() as s:
            checkout = s.checkout("fresh")
            holder, _ = s.hold(os.path.join(s.tmp, "work", "elsewhere"))
            command = s.start(
                {"CODEGRAPH_BUILD_WAIT": "1"},
                "/bin/sh",
                "-c",
                'exec 9< "$1" && exec "$2" init "$3"',
                "caller",
                s.lock,
                s.codegraph,
                checkout,
            )
            if (code := command.wait()) != 75:
                s.error(
                    f"codegraph init exited {code} with the lock file open on descriptor 9 while PID {holder} held the "
                    f"lock, want 75; stderr:\n{command.stderr()}"
                )
            if s.started():
                s.error(f"codegraph built {actions(s.started())} while PID {holder} held the pod's build lock")

    def test_locks_its_own_open_of_a_free_lock_file_that_its_caller_has_open(self):
        """A caller's descriptor of the free lock file holds no lock. The image's codegraph takes the lock on its own
        open of the file, so the lock ends with the build: flock on the caller's descriptor would take it for the
        caller's open file description, which outlives the build."""
        with Scene() as s:
            checkout = s.checkout("held", "hold")
            touch(s.lock)
            ended, leave = os.path.join(s.tmp, "build-ended"), os.path.join(s.tmp, "caller-leaves")
            command = s.start(
                None,
                "/bin/sh",
                "-c",
                'exec 9< "$1" && "$2" init "$3"; code=$?; : > "$4"; '
                'while [ ! -e "$5" ]; do /bin/sleep 0.05; done; exit "$code"',
                "caller",
                s.lock,
                s.codegraph,
                checkout,
                ended,
                leave,
            )
            s.first_build(command)
            if (code := s.competing_flock()) != 75:
                s.error(f"during the build, a competing flock -n exited {code}, want 75")
            touch(s.release)
            if not holds_within(WAIT, lambda: os.path.exists(ended)):
                raise AssertionError(
                    f"the caller noted no end of codegraph init in {WAIT}s; stderr:\n{command.stderr()}"
                )
            if (code := s.competing_flock()) != 0:
                s.error(
                    "after the build, while the caller still held its read-only descriptor of the lock file, a "
                    f"competing flock -n exited {code}, want 0: the lock outlived the build"
                )
            touch(leave)
            if command.wait() != 0:
                s.error(f"codegraph init failed; stderr:\n{command.stderr()}")

    def test_refuses_a_symbolic_link_at_the_lock_path_also_when_its_caller_holds_the_target(self):
        """The image's codegraph checks the lock path before it counts an inherited descriptor as its caller's lock:
        a symbolic link at the path refuses the build, as it does without such a descriptor."""
        for name, script in (
            (
                "with the link's target locked on the caller's descriptor 3",
                'exec 3<> "$1" && "$2" -x -n 3 && exec "$3" init "$4"',
            ),
            ("CONTROL: without an inherited descriptor", 'exec "$3" init "$4"'),
        ):
            with self.subTest(name), Scene() as s:
                checkout = s.checkout("fresh")
                target = os.path.join(s.tmp, "lock-target")
                touch(target)
                os.symlink(target, s.lock)
                command = s.start(
                    {"CODEGRAPH_BUILD_WAIT": "1"},
                    "/bin/sh",
                    "-c",
                    script,
                    "caller",
                    target,
                    s.flock,
                    s.codegraph,
                    checkout,
                )
                if (code := command.wait()) != 75:
                    s.error(f"codegraph init exited {code} with a symbolic link at the lock path, want 75")
                if s.started():
                    s.error(f"codegraph built {actions(s.started())} with a symbolic link at the lock path")
                want = (
                    f"codegraph: did not init {checkout}: it could not take the pod's build lock {s.lock}: it is a "
                    "symbolic link\n"
                )
                if want not in command.stderr():
                    s.error(f"codegraph did not say {want!r}; stderr:\n{command.stderr()}")

    def test_names_its_build_in_the_record_at_the_default_path(self):
        with Scene() as s:
            s.lock = os.path.join(s.tmp, ".local", "state", "codegraph", "build.lock")
            checkout = s.checkout("held", "hold")
            command = s.direct({"CODEGRAPH_BUILD_LOCK": ""}, "init", checkout)
            _, pid, _ = s.first_build(command)
            if (code := s.competing_flock()) != 75:
                s.error(f"during a direct build, a competing flock -n on {s.lock} exited {code}, want 75")
            # The launcher writes the record once the CLI's process exists.
            if not holds_within(WAIT, lambda: said(s.lock).startswith(f"{pid}\n")):
                raise AssertionError(
                    f"no record named the build {pid} in {WAIT}s; the lock file holds {said(s.lock)!r}"
                )
            raw = said(s.lock)
            record = raw.split("\n")
            if len(record) != 5 or record[1] != "init" or record[3] != checkout or record[4] != "":
                s.error(
                    f"the holder record is {raw!r}, want the build's own PID {pid}, init, its start in ms and "
                    f"{checkout}"
                )
            elif not record[2].isdigit() or abs(time.time() - int(record[2]) / 1000) > 600:
                s.error(f"the holder record's start is {record[2]!r}, want this build's start in ms since the epoch")
            touch(s.release)
            if command.wait() != 0:
                raise AssertionError(f"codegraph init failed; stderr:\n{command.stderr()}")
            if (code := s.competing_flock()) != 0:
                s.error(f"CONTROL: once the build ended, a competing flock -n exited {code}, want 0")
            if (raw := said(s.lock)) != "":
                s.error(f"once the build ended, the holder record was {raw!r}, want it empty")

    def test_says_when_it_cannot_read_its_descriptors(self):
        """A hardened /proc or a sandbox can make the kernel's lists of a process's descriptors unreadable;
        FAULT_HARNESS plants that failure. Without the list, the image's codegraph says so and waits as for any
        holder. Without fdinfo for a descriptor of the lock file, it cannot tell whether its caller holds the lock,
        and refuses at once rather than wait on its caller's lock."""
        with self.subTest("an unreadable /proc/self/fd"), Scene() as s:
            checkout = s.checkout("fresh")
            elsewhere = os.path.join(s.tmp, "work", "elsewhere")
            holder, _ = s.hold(elsewhere)
            command = s.harness({"CODEGRAPH_BUILD_WAIT": "1"}, "", "no-fd-list", "init", checkout)
            if (code := command.wait()) != 75:
                s.error(f"codegraph init exited {code}, want 75; stderr:\n{command.stderr()}")
            for want in (
                (
                    f"codegraph: could not check its inherited descriptors for the pod's build lock {s.lock} in "
                    "/proc/self/fd (Permission denied), so it waits as for any holder\n"
                ),
                (
                    f"codegraph: did not init {checkout}: another build held the pod's build lock {s.lock} for all 1s "
                    f"it waited (PID {holder} has run codegraph init of {elsewhere})\n"
                ),
            ):
                if want not in command.stderr():
                    s.error(f"codegraph did not say {want!r}; stderr:\n{command.stderr()}")
            if "Traceback" in command.stderr():
                s.error(f"codegraph printed a traceback; stderr:\n{command.stderr()}")
        with self.subTest("unreadable fdinfo of the caller's descriptor"), Scene() as s:
            checkout = s.checkout("fresh")
            command = s.harness(
                {"CODEGRAPH_BUILD_WAIT": "5"}, 'exec 3<> "$LOCK" && "$FLOCK" -x -n 3 && ', "no-fdinfo", "init", checkout
            )
            code = command.wait()
            # Python's start takes seconds on a loaded machine, so the row reads whether it waited, not how long it ran.
            if "waits up to" in command.stderr():
                s.error(f"codegraph init waited on its caller's lock; stderr:\n{command.stderr()}")
            if code != 75:
                s.error(f"codegraph init exited {code}, want 75; stderr:\n{command.stderr()}")
            want = (
                f"codegraph: did not init {checkout}: it could not read /proc/self/fdinfo/3 (Permission denied), so it "
                f"could not check whether its descriptor 3 of the pod's build lock {s.lock} holds that lock for its "
                "caller\n"
            )
            if want not in command.stderr():
                s.error(f"codegraph did not say {want!r}; stderr:\n{command.stderr()}")
            if s.started():
                s.error(f"codegraph built {actions(s.started())}")
        with self.subTest("CONTROL: no failure planted, under the caller's lock"), Scene() as s:
            checkout = s.checkout("held", "hold")
            command = s.harness(
                {"CODEGRAPH_BUILD_WAIT": "5"}, 'exec 3<> "$LOCK" && "$FLOCK" -x -n 3 && ', "none", "init", checkout
            )
            s.first_build(command)
            touch(s.release)
            if command.wait() != 0:
                s.error(f"codegraph init failed; stderr:\n{command.stderr()}")

    def test_takes_the_lock_that_its_caller_hands_over(self):
        """gVisor, the runtime of an issue pod, lists no flock(2) lock in fdinfo, so the image's codegraph cannot read
        there that its caller holds the lock. pi-codegraph names the descriptor that holds it in CODEGRAPH_BUILD_LOCK_FD
        as FD:DEVICE:INODE. The build runs at once under that lock only when the descriptor has that device and inode,
        is of the file at the lock path and its own open file description holds the lock; the CLI does not get the
        variable. FAULT_HARNESS drops the lock: rows from fdinfo as gVisor does (gvisor-fdinfo)."""
        held = 'exec 3<> "$LOCK" && "$FLOCK" -x -n 3 && '
        for modes in ("gvisor-fdinfo", "none"):
            with self.subTest(f"{modes}: the caller hands over its lock on descriptor 3"), Scene() as s:
                checkout = s.checkout("held", "hold")
                command = s.harness({"CODEGRAPH_BUILD_WAIT": "5", **handoff(s.lock, 3)}, held, modes, "init", checkout)
                s.first_build(command)
                if (code := s.competing_flock()) != 75:
                    s.error(f"during the build, a competing flock -n exited {code}, want 75")
                touch(s.release)
                if command.wait() != 0:
                    s.error(f"codegraph init failed; stderr:\n{command.stderr()}")
                for words in ("waits up to", "refuses the handoff"):
                    if words in command.stderr():
                        s.error(f"codegraph said {words!r} under its caller's lock; stderr:\n{command.stderr()}")
                if os.path.exists(seen := os.path.join(checkout, "handoff-seen")):
                    s.error(f"the CLI got CODEGRAPH_BUILD_LOCK_FD={said(seen).strip()!r}, want it unset")
        with (
            self.subTest("CONTROL: gvisor-fdinfo, the caller holds its lock on descriptor 3 and names none"),
            Scene() as s,
        ):
            checkout = s.checkout("fresh")
            command = s.harness({"CODEGRAPH_BUILD_WAIT": "1"}, held, "gvisor-fdinfo", "init", checkout)
            if (code := command.wait()) != 75:
                s.error(f"codegraph init exited {code}, want 75; stderr:\n{command.stderr()}")
            if "waits up to" not in command.stderr():
                s.error(
                    f"codegraph did not wait on the lock it could not see its caller hold; stderr:\n{command.stderr()}"
                )
            if s.started():
                s.error(f"codegraph built {actions(s.started())}")
        with (
            self.subTest("none: descriptor 3 named with another inode, then the caller's lock found in fdinfo"),
            Scene() as s,
        ):
            checkout = s.checkout("held", "hold")
            command = s.harness({"CODEGRAPH_BUILD_WAIT": "5", **handoff(s.lock, 3, 1)}, held, "none", "init", checkout)
            s.first_build(command)
            touch(s.release)
            if command.wait() != 0:
                s.error(f"codegraph init failed; stderr:\n{command.stderr()}")
            if "refuses the handoff of descriptor 3: it is device" not in command.stderr():
                s.error(f"codegraph did not refuse the handoff of another inode; stderr:\n{command.stderr()}")
        other = 'exec 4<> "$LOCK.other" && '
        for name, prefix, elsewhere, named, want in (
            (
                "not FD:DEVICE:INODE",
                held,
                False,
                lambda s: {"CODEGRAPH_BUILD_LOCK_FD": "3"},
                "it is not FD:DEVICE:INODE",
            ),
            (
                "a closed descriptor",
                held + "exec 9>&- && ",
                False,
                lambda s: handoff(s.lock, 9),
                "descriptor 9: fstat of it failed",
            ),
            (
                "descriptor 3 named with another inode",
                held,
                False,
                lambda s: handoff(s.lock, 3, 1),
                "descriptor 3: it is device",
            ),
            (
                "descriptor 4 of another file, named by its device and inode, while another process holds the lock",
                other,
                True,
                lambda s: handoff(s.lock + ".other", 4),
                "descriptor 4: it is not the file at the pod's build lock",
            ),
            (
                "descriptor 3 of the lock file without the lock, while another process holds it",
                'exec 3<> "$LOCK" && ',
                True,
                lambda s: handoff(s.lock, 3),
                "descriptor 3: another open file description holds the lock",
            ),
        ):
            with self.subTest(f"gvisor-fdinfo, refused: {name}"), Scene() as s:
                checkout = s.checkout("fresh")
                variables = {"CODEGRAPH_BUILD_WAIT": "1", **named(s)}
                if elsewhere:
                    s.hold(os.path.join(s.tmp, "work", "elsewhere"))
                command = s.harness(variables, prefix, "gvisor-fdinfo", "init", checkout)
                if (code := command.wait()) != 75:
                    s.error(f"codegraph init exited {code}, want 75; stderr:\n{command.stderr()}")
                for words in (want, "waits up to"):
                    if words not in command.stderr():
                        s.error(f"codegraph did not say {words!r}; stderr:\n{command.stderr()}")
                if "refuses the handoff" not in command.stderr() or "Traceback" in command.stderr():
                    s.error(f"codegraph did not refuse the handoff in its words; stderr:\n{command.stderr()}")
                if s.started():
                    s.error(f"codegraph built {actions(s.started())} on a handoff it refuses")
        with self.subTest("gvisor-fdinfo,lets-go: its own open of the lock named, as a holder lets go"), Scene() as s:
            # A flock on its own open of the lock would take a lock let go of since, and the build would then run with
            # that descriptor closed and no lock; it takes the lock as when it waits for any holder.
            checkout = s.checkout("held", "hold")
            os.makedirs(os.path.dirname(s.lock), exist_ok=True)
            touch(s.lock)
            # Descriptors that the caller leaves open, as a test runner may, do not move the helper's open (20).
            prefix = "exec 3</dev/null 4</dev/null && "
            command = s.harness({"CODEGRAPH_BUILD_WAIT": "5"}, prefix, "gvisor-fdinfo,lets-go", "init", checkout)
            s.first_build(command)
            if (code := s.competing_flock()) != 75:
                s.error(f"during the build, a competing flock -n exited {code}, want 75")
            touch(s.release)
            if command.wait() != 0:
                s.error(f"codegraph init failed; stderr:\n{command.stderr()}")
            want = "refuses the handoff of descriptor 20: it is this process's own open of the lock file"
            if want not in command.stderr():
                s.error(f"codegraph did not say {want!r}; stderr:\n{command.stderr()}")

    def test_finds_the_lock_without_a_passwd_entry(self):
        """The image's codegraph reads the lock path as pi-codegraph does, and reads the user's passwd entry only when
        neither XDG_STATE_HOME nor HOME is set; FAULT_HARNESS plants a user without one."""
        with self.subTest("XDG_STATE_HOME set and HOME empty"), Scene() as s:
            state = os.path.join(s.tmp, "state")
            s.lock = os.path.join(state, "codegraph", "build.lock")
            checkout = s.checkout("held", "hold")
            command = s.harness(
                {"CODEGRAPH_BUILD_LOCK": "", "HOME": "", "XDG_STATE_HOME": state}, "", "no-passwd", "init", checkout
            )
            _, pid, _ = s.first_build(command)
            s.recorded(pid)
            if (code := s.competing_flock()) != 75:
                s.error(f"during the build, a competing flock -n on {s.lock} exited {code}, want 75")
            touch(s.release)
            if command.wait() != 0:
                s.error(f"codegraph init failed; stderr:\n{command.stderr()}")
        with self.subTest("none of CODEGRAPH_BUILD_LOCK, XDG_STATE_HOME and HOME set"), Scene() as s:
            checkout = s.checkout("fresh")
            command = s.harness({"CODEGRAPH_BUILD_LOCK": "", "HOME": ""}, "", "no-passwd", "init", checkout)
            if (code := command.wait()) != 75:
                s.error(f"codegraph init exited {code}, want 75; stderr:\n{command.stderr()}")
            want = (
                f"codegraph: did not init {checkout}: none of CODEGRAPH_BUILD_LOCK, XDG_STATE_HOME and HOME is set, "
                f"and user {os.getuid()} has no passwd entry, so it cannot find the pod's build lock\n"
            )
            if want not in command.stderr():
                s.error(f"codegraph did not say {want!r}; stderr:\n{command.stderr()}")
            if s.started():
                s.error(f"codegraph built {actions(s.started())}")

    def test_names_the_working_directory_when_it_refuses_a_build_without_a_path(self):
        """The warm-up runs codegraph init or index in the checkout with no path, and counts a refusal only by the line
        that names its action and its checkout, as the helper reads the working directory: without symbolic links."""
        with Scene() as s:
            checkout = s.checkout("fresh")
            holder, _ = s.hold(os.path.join(s.tmp, "work", "elsewhere"))
            command = s.start(
                {"CODEGRAPH_BUILD_WAIT": "1"}, "/bin/sh", "-c", 'cd "$1" && exec "$2" index', "caller", checkout,
                s.codegraph,
            )
            if (code := command.wait()) != 75:
                s.error(f"codegraph index exited {code} while PID {holder} held the lock, want 75")
            want = f"codegraph: did not index {os.path.realpath(checkout)}: "
            if not any(line.startswith(want) for line in command.stderr().splitlines()):
                s.error(f"codegraph index said no line that starts with {want!r}; stderr:\n{command.stderr()}")

    def test_takes_a_lock_path_relative_to_its_working_directory(self):
        """A CODEGRAPH_BUILD_LOCK without a directory names a file in the working directory, as pi-codegraph reads it;
        the lock's directory is then the working directory."""
        with Scene() as s:
            checkout = s.checkout("held", "hold")
            lock = os.path.join(s.tmp, "build.lock")
            command = s.start(
                {"CODEGRAPH_BUILD_LOCK": "build.lock"}, "/bin/sh", "-c", 'cd "$1" && exec "$2" init "$3"', "caller",
                s.tmp, s.codegraph, checkout,
            )
            s.first_build(command)
            for path in (lock, s.tmp):
                if (code := s.competing_flock(path)) != 75:
                    s.error(f"during the build, a competing flock -n on {path} exited {code}, want 75")
            touch(s.release)
            if (code := command.wait()) != 0:
                s.error(f"codegraph init exited {code}; stderr:\n{command.stderr()}")

    def test_refuses_when_flock_fails(self):
        """A file system without flock(2) fails the lock with an error other than a lock held elsewhere; FAULT_HARNESS
        plants that failure. The image's codegraph refuses the build, as for a lock it cannot take."""
        with Scene() as s:
            checkout = s.checkout("fresh")
            command = s.harness({"CODEGRAPH_BUILD_WAIT": "1"}, "", "no-flock", "init", checkout)
            if (code := command.wait()) != 75:
                s.error(f"codegraph init exited {code}, want 75; stderr:\n{command.stderr()}")
            want = (
                f"codegraph: did not init {checkout}: it could not take the pod's build lock {s.lock}: flock(2) "
                "failed: Operation not supported\n"
            )
            if want not in command.stderr():
                s.error(f"codegraph did not say {want!r}; stderr:\n{command.stderr()}")
            if "Traceback" in command.stderr():
                s.error(f"codegraph printed a traceback; stderr:\n{command.stderr()}")
            if s.started():
                s.error(f"codegraph built {actions(s.started())}")

    def test_two_roles_and_the_warm_up_share_the_lock_that_the_pod_names(self):
        """Each role of a Legion pod has an XDG_STATE_HOME of its own, and the warm-up has only HOME. The pod sets
        CODEGRAPH_BUILD_LOCK for all of them, and the image's codegraph reads it before either."""
        with Scene() as s:
            checkout = s.checkout("fresh")
            holder, _ = s.hold(os.path.join(s.tmp, "work", "elsewhere"))
            roles = {
                "a second role": {"XDG_STATE_HOME": os.path.join(s.tmp, "state", "tester")},
                "the warm-up": {"HOME": os.path.join(s.tmp, "warm-up")},
            }
            for name, env in roles.items():
                command = s.direct({"CODEGRAPH_BUILD_WAIT": "1", **env}, "init", checkout)
                if (code := command.wait()) != 75:
                    s.error(
                        f"{name}'s codegraph init exited {code} while PID {holder} held the lock that the pod names, "
                        f"want 75; stderr:\n{command.stderr()}"
                    )
            if s.started():
                s.error(f"codegraph built {actions(s.started())} while PID {holder} held the lock")
            command = s.direct({"CODEGRAPH_BUILD_LOCK": "", **roles["a second role"]}, "init", checkout)
            if (code := command.wait()) != 0 or actions(s.started()) != [f"init {checkout}"]:
                s.error(
                    f"CONTROL: without CODEGRAPH_BUILD_LOCK, a second role's codegraph init exited {code} and built "
                    f"{actions(s.started())}, want init {checkout} at once on a lock of its own; stderr:\n"
                    f"{command.stderr()}"
                )


class TheImagesCodegraphReadsItsCommandLine(unittest.TestCase):
    """The image's codegraph reads its command line as CodeGraph 1.6.4 does, and takes the pod's build lock for
    each full build that it names."""

    def test_takes_the_pods_build_lock_after_a_color_flag_or_an_end_of_options(self):
        """CodeGraph drops --color and --no-color from its whole command line before it reads the command, and its
        parser reads one -- before the command as the end of the options, so neither must let a build skip the pod's
        build lock."""
        for flags in (
            [],
            ["--no-color"],
            ["--color=always"],
            ["--color", "--no-color"],
            ["--"],
            ["--no-color", "--"],
            ["--", "--no-color"],
        ):
            name = " ".join(flags) + " init" if flags else "CONTROL: plain init"
            with self.subTest(name), Scene() as s:
                checkout = s.checkout("fresh")
                holder, release = s.hold(os.path.join(s.tmp, "work", "elsewhere"))
                args = [*flags, "init", checkout]
                command = s.direct({"CODEGRAPH_BUILD_WAIT": "1"}, *args)
                if (code := command.wait()) != 75:
                    s.error(
                        f"codegraph {args} exited {code} while PID {holder} held the pod's build lock past its 1s "
                        f"wait, want 75; stderr:\n{command.stderr()}"
                    )
                if s.started():
                    s.error(f"codegraph {args} built {actions(s.started())} while PID {holder} held the lock")
                want = (
                    f"codegraph: did not init {checkout}: another build held the pod's build lock {s.lock} for all 1s "
                    "it waited"
                )
                if want not in command.stderr():
                    s.error(f"codegraph {args} did not say {want!r}; stderr:\n{command.stderr()}")
                release()
                # Once the lock is free, the CLI gets the arguments as they were given.
                command = s.direct(None, *args)
                code = command.wait()
                if "--color=always" in flags:
                    if code != 1 or "unknown option '--color=always'" not in command.stderr():
                        s.error(
                            f"with the lock free, codegraph {args} exited {code}, want CodeGraph's own refusal of "
                            f"--color=always (1); stderr:\n{command.stderr()}"
                        )
                    continue
                if code != 0:
                    raise AssertionError(
                        f"with the lock free, codegraph {args} exited {code}; stderr:\n{command.stderr()}"
                    )
                if actions(s.started()) != [f"init {checkout}"]:
                    s.error(f"with the lock free, codegraph {args} built {actions(s.started())}, want init {checkout}")

    def test_prints_its_help_at_once_while_the_lock_is_held(self):
        """-h or --help before any -- prints CodeGraph's help and builds nothing, so it runs at once, also while
        another process holds the lock. After --, it names the checkout, and the build waits for the lock. As the
        value of an option of install, as in install -t -h -i, it is no help either, and the build waits too."""
        for args, helps in (
            (["init", "--help"], True),
            (["index", "-h"], True),
            (["--no-color", "init", "fresh", "--help"], True),
            (["install", "-t", "pi", "--help"], True),
            (["install", "-t", "--", "-h", "-i"], True),
            (["init", "--", "--help"], False),
            (["install", "-t", "-h", "-i"], False),
            (["install", "-t", "--no-color", "-h", "-i"], False),
        ):
            name = " ".join(args) if helps else "CONTROL: " + " ".join(args)
            with self.subTest(name), Scene() as s:
                holder, _ = s.hold(os.path.join(s.tmp, "work", "elsewhere"))
                out = os.path.join(s.tmp, "out")
                command = s.start(
                    {"CODEGRAPH_BUILD_WAIT": "1"},
                    "/bin/sh",
                    "-c",
                    'out=$1; shift; exec "$@" > "$out"',
                    "caller",
                    out,
                    s.codegraph,
                    *args,
                )
                code = command.wait()
                printed = said(out)
                if helps and (code != 0 or "Usage: codegraph" not in printed):
                    s.error(
                        f"codegraph {args} exited {code} and printed {printed!r} while PID {holder} held the lock, "
                        f"want CodeGraph's help and 0; stderr:\n{command.stderr()}"
                    )
                if not helps and code != 75:
                    s.error(
                        f"codegraph {args} exited {code} while PID {holder} held the lock past its 1s wait, want 75"
                    )
                if s.started():
                    s.error(f"codegraph {args} built {actions(s.started())}")

    def test_takes_the_pods_build_lock_for_install_with_its_init_flag(self):
        """codegraph install -i, or --init, runs init on the working directory once it has wired the agents, so it
        waits for the pod's build lock; install without it builds nothing and runs at once. commander, CodeGraph's
        parser, takes the argument after -t, -l, --target, --location and --print-config as their value, whatever it
        is, and -t or -l takes the rest of a group of one-letter flags (commander 14.0.3, as CodeGraph 1.6.4 ships it,
        reads install -t -h -i as the target -h with init, and install -tpi as the target pi with none). install's
        action returns for --print-config with a value other than "", and for --refresh, before it reads its init flag
        (bin/codegraph.js), so with either it builds nothing and runs at once, whatever its flags."""
        for flags, builds in (
            (["-i"], True),
            (["--init"], True),
            (["-yi"], True),
            (["-y", "-i"], True),
            (["-it", "pi"], True),
            (["-t", "-h", "-i"], True),
            (["--target", "-h", "--init"], True),
            (["-t", "--", "-i"], True),
            (["-i", "--print-config", ""], True),
            (["--print-config", "claude", "--print-config=", "-i"], True),
            (["--target", "--refresh", "-i"], True),
            (["-l", "--print-config", "-i"], True),
            (["-tpi"], False),
            (["-t", "-i"], False),
            (["-yl", "-i"], False),
            (["--print-config", "-i"], False),
            (["--init", "--refresh"], False),
            (["--refresh", "-yi"], False),
            (["-i", "--print-config", "claude"], False),
            (["--print-config=claude", "--init"], False),
            (["-y"], False),
        ):
            args = ["install", *flags]
            name = " ".join(args) if builds else ("CONTROL: " if flags == ["-y"] else "no init: ") + " ".join(args)
            with self.subTest(name), Scene() as s:
                checkout = s.checkout("fresh")
                holder, release = s.hold(os.path.join(s.tmp, "work", "elsewhere"))

                def run(env):
                    return s.start(
                        env, "/bin/sh", "-c", 'cd "$1" && shift && exec "$@"', "caller", checkout, s.codegraph, *args
                    )

                command = run({"CODEGRAPH_BUILD_WAIT": "1"})
                code = command.wait()
                if not builds:
                    if code != 0 or s.started() or "waits up to" in command.stderr():
                        s.error(
                            f"codegraph {args} exited {code} and built {actions(s.started())} while PID {holder} held "
                            f"the lock, want 0 at once and no build; stderr:\n{command.stderr()}"
                        )
                    continue
                if code != 75:
                    s.error(
                        f"codegraph {args} exited {code} while PID {holder} held the pod's build lock past its 1s "
                        f"wait, want 75; stderr:\n{command.stderr()}"
                    )
                if s.started():
                    s.error(f"codegraph {args} built {actions(s.started())} while PID {holder} held the lock")
                want = (
                    f"codegraph: did not init {os.path.realpath(checkout)}: another build held the pod's build lock "
                    f"{s.lock} for all 1s it waited"
                )
                if want not in command.stderr():
                    s.error(f"codegraph {args} did not say {want!r}; stderr:\n{command.stderr()}")
                release()
                command = run(None)
                if (code := command.wait()) != 0:
                    raise AssertionError(
                        f"with the lock free, codegraph {args} exited {code}; stderr:\n{command.stderr()}"
                    )
                if actions(s.started()) not in ([f"init {checkout}"], [f"init {os.path.realpath(checkout)}"]):
                    s.error(f"with the lock free, codegraph {args} built {actions(s.started())}, want init {checkout}")

    def test_names_the_checkout_that_codegraph_reads_when_it_gives_up(self):
        """Its messages name the checkout that CodeGraph's init or index works on, as commander gives their path
        operand after CodeGraph dropped --color and --no-color: the argument after --, whatever it is, and - or a
        negative number, which are operands. Each case gives up, since another process holds the lock."""
        for args, name in (
            (["init", "fresh"], "fresh"),
            (["init", "--", "-listed"], "-listed"),
            (["init", "--yes", "--local-only", "--no-color", "--", "-listed"], "-listed"),
            (["index", "-"], "-"),
            (["init", "-1.5"], "-1.5"),
            (["init", "--", "--color"], None),
        ):
            with self.subTest(" ".join(args)), Scene() as s:
                work = os.path.join(s.tmp, "work")
                os.makedirs(work)
                holder, _ = s.hold(os.path.join(work, "elsewhere"))
                command = s.start(
                    {"CODEGRAPH_BUILD_WAIT": "1"}, "/bin/sh", "-c", 'cd "$1" && shift && exec "$@"', "caller", work,
                    s.codegraph, *args,
                )
                if (code := command.wait()) != 75:
                    s.error(f"codegraph {args} exited {code} while PID {holder} held the lock, want 75")
                checkout = os.path.join(work, name) if name else work
                want = f"codegraph: did not {args[0]} {checkout}: another build held the pod's build lock {s.lock}"
                if want not in command.stderr():
                    s.error(f"codegraph {args} in {work} did not say {want!r}; stderr:\n{command.stderr()}")
                if s.started():
                    s.error(f"codegraph {args} built {actions(s.started())} while PID {holder} held the lock")


class TheImagesCodegraphsCLI(unittest.TestCase):
    """The image's codegraph runs CodeGraph's CLI as its child, so that the build, the CLI and the pod's build lock
    end together, also when its caller goes away or a signal comes."""

    def test_stops_its_build_when_its_caller_goes_away(self):
        """CodeGraph's CLI stops itself when its parent changes. The image's codegraph runs the CLI as its child, so
        it stops the CLI when its own caller goes away."""
        for name, leaves in (("a caller that exits", True), ("CONTROL: a caller that stays", False)):
            with self.subTest(name), Scene() as s:
                checkout = s.checkout("held", "hold")
                gone = os.path.join(s.tmp, "caller-gone")
                command = s.start(
                    None,
                    "/bin/sh",
                    "-c",
                    '"$1" init "$2" & while [ ! -e "$3" ]; do /bin/sleep 0.05; done',
                    "caller",
                    s.codegraph,
                    checkout,
                    gone,
                )
                _, pid, _ = s.first_build(command)
                if leaves:
                    touch(gone)
                    # The fake CLI ends by itself only after two minutes; the image's codegraph looks for its caller
                    # four times a second.
                    if not holds_within(30, lambda: not running(pid)):
                        raise AssertionError(f"the build {pid} still ran 30 s after its caller exited")
                    continue
                if holds_within(4, lambda: not running(pid)):
                    raise AssertionError(
                        f"the build {pid} ended while its caller still ran; stderr:\n{command.stderr()}"
                    )

    def test_builds_nothing_for_a_caller_that_went_away_while_it_waited(self):
        """CodeGraph's CLI stops itself when its parent changes. A caller that goes away while the image's codegraph
        waits for the lock gets no build: the image's codegraph gives up its wait, and does not build once the lock is
        free."""
        for name, leaves in (("a caller that exits during the wait", True), ("CONTROL: a caller that stays", False)):
            with self.subTest(name), Scene() as s:
                checkout = s.checkout("fresh")
                _, release = s.hold(os.path.join(s.tmp, "work", "elsewhere"))
                errs, pid_file, leave = (os.path.join(s.tmp, n) for n in ("codegraph.err", "codegraph.pid", "leave"))
                caller = s.start(
                    None,
                    "/bin/sh",
                    "-c",
                    '"$1" init "$2" 2> "$3" & echo "$!" > "$4"; while [ ! -e "$5" ]; do /bin/sleep 0.05; done; '
                    '[ "$6" = exit ] || wait "$!"',
                    "caller",
                    s.codegraph,
                    checkout,
                    errs,
                    pid_file,
                    leave,
                    "exit" if leaves else "stay",
                )
                if not s.waits_for_the_lock():
                    raise AssertionError(f"codegraph init started {actions(s.started())} while the lock was held")
                codegraph = int(said(pid_file).strip())
                touch(leave)
                if leaves:
                    if caller.wait() != 0:
                        raise AssertionError(f"the caller failed; stderr:\n{caller.stderr()}")
                    if not holds_within(10, lambda: not running(codegraph)):
                        s.error(
                            f"codegraph {codegraph} still waited 10 s after its caller exited; it said:\n{said(errs)}"
                        )
                release()
                if not holds_within(30, lambda: not running(codegraph)):
                    raise AssertionError(f"codegraph {codegraph} still ran 30 s after the holder let the lock go")
                built = actions(s.started())
                if not leaves:
                    if built != [f"init {checkout}"]:
                        s.error(f"once the lock was free, codegraph built {built} for a caller that stayed")
                    continue
                if built:
                    s.error(f"once the lock was free, codegraph built {built} for a caller that had gone")
                want = (
                    f"codegraph: did not init {checkout}: its caller, PID {caller.pid}, went away while it waited for "
                    f"the pod's build lock {s.lock}\n"
                )
                if want not in said(errs):
                    s.error(f"codegraph did not say {want!r}; it said:\n{said(errs)}")

    def test_ends_its_cli_when_it_gets_sigterm(self):
        """A SIGTERM to the image's codegraph ends its CLI: it sends SIGCONT with it, so that a stopped CLI gets it,
        and SIGKILL to a CLI that has not ended 10 s later. The lock goes with the CLI."""
        for name, files, stop, ends in (
            ("a stopped CLI", ["hold"], True, signal.SIGTERM),
            ("a CLI that ignores SIGTERM", ["hold", "deaf"], False, signal.SIGKILL),
            ("CONTROL: a running CLI", ["hold"], False, signal.SIGTERM),
        ):
            with self.subTest(name), Scene() as s:
                checkout = s.checkout("held", *files)
                command = s.direct(None, "init", checkout)
                _, pid, _ = s.first_build(command)
                s.recorded(pid)
                if stop:
                    os.kill(pid, signal.SIGSTOP)
                    if not holds_within(5, lambda: proc_stat(pid)[0] == "T"):
                        raise AssertionError(f"CONTROL: the CLI {pid} did not stop")
                os.kill(command.pid, signal.SIGTERM)
                if not command.ended_within(20):
                    raise AssertionError(
                        f"codegraph {command.pid} still ran 20 s after SIGTERM, with its CLI {pid} in state "
                        f"{proc_stat(pid)[0]!r}, and a competing flock -n exited {s.competing_flock()}"
                    )
                if (got := signal_of(command.popen.returncode)) != ends:
                    s.error(f"codegraph ended by signal {got}, want {ends} as its CLI; stderr:\n{command.stderr()}")
                if running(pid):
                    s.error(f"the CLI {pid} still ran after codegraph ended")
                if (code := s.competing_flock()) != 0:
                    s.error(f"after codegraph ended, a competing flock -n exited {code}, want 0")

    def test_its_lock_ends_with_its_cli(self):
        """The CLI keeps no descriptor whose open file description holds a lock: not the lock that the image's
        codegraph holds, not a second one that its caller passed (exec 4>&3), not the caller's lock on a file that was
        moved away from the lock path before the image's codegraph opened it, not one above a limit on open files that
        the caller lowered after it opened it, and not one of the lock's directory; nor when a hardened /proc hides the
        lists of its descriptors or the kernel lacks close_range(2), which FAULT_HARNESS plants. With neither
        close_range(2) nor /proc/self/fd it builds nothing. So no process that the CLI leaves behind keeps a lock. The
        CLI then holds no lock of its own, so it gets SIGKILL when the image's codegraph dies, and the build and the
        lock still end together."""

        def leaves_no_lock(s, command, checkout, moved):
            if command.wait() != 0:
                raise AssertionError(f"codegraph init failed; stderr:\n{command.stderr()}")
            orphan = s.orphan(checkout)
            if not running(orphan):
                raise AssertionError(f"CONTROL: the sleep {orphan} that the CLI left had already ended")
            for path in (s.lock, s.tmp, *([s.lock + ".moved"] if moved else [])):
                if held := descriptors_of(orphan, path):
                    s.error(f"the sleep {orphan} that the CLI left holds descriptors {held} of {path}, want none")
                if (code := s.competing_flock(path)) != 0:
                    s.error(
                        f"after codegraph init ended, while the sleep {orphan} that its CLI left ran, a competing "
                        f"flock -n on {path} exited {code}, want 0: the sleep kept the lock"
                    )

        for name, script, moved in (
            ("a CLI that leaves a process behind", 'exec "$3" init "$4"', False),
            (
                "CONTROL: a CLI that leaves a process behind, under its caller's lock on descriptor 3",
                'exec 3<> "$1" && "$2" -x -n 3 && exec "$3" init "$4"',
                False,
            ),
            (
                "a CLI that leaves a process behind, under its caller's lock on descriptors 3 and 4 (exec 4>&3)",
                'exec 3<> "$1" && "$2" -x -n 3 && exec 4>&3 && exec "$3" init "$4"',
                False,
            ),
            (
                "a CLI that leaves a process behind, under its caller's lock on descriptors 3 and 4 of a file moved "
                "away from the lock path",
                'exec 3<> "$1" && "$2" -x -n 3 && exec 4>&3 && mv -- "$1" "$1.moved" && exec "$3" init "$4"',
                True,
            ),
            (
                "a CLI that leaves a process behind, under its caller's lock on descriptors 64 and 65 of a file moved "
                "away from the lock path, after its caller lowered its limit on open files to 32",
                'exec 64<> "$1" && "$2" -x -n 64 && exec 65>&64 && mv -- "$1" "$1.moved" && ulimit -n 32 && '
                'exec "$3" init "$4"',
                True,
            ),
        ):
            with self.subTest(name), Scene() as s:
                checkout = s.checkout("orphan", "orphan")
                # The caller execs the image's codegraph, so its descriptors end with it. bash, since dash takes no
                # descriptor above 9 in a redirection.
                command = s.start(
                    {"CODEGRAPH_BUILD_WAIT": "1"},
                    "/bin/bash",
                    "-c",
                    script,
                    "caller",
                    s.lock,
                    s.flock,
                    s.codegraph,
                    checkout,
                )
                leaves_no_lock(s, command, checkout, moved)
        for name, modes in (
            ("an unreadable /proc/self/fd", "no-fd-list"),
            ("unreadable fdinfo", "no-fdinfo"),
            ("a kernel without close_range(2)", "no-close-range"),
            ("a kernel without close_range(2), and unreadable fdinfo", "no-close-range,no-fdinfo"),
        ):
            with self.subTest(
                f"{name}, under its caller's lock on descriptors 3 and 4 of a file moved away from the lock path"
            ), Scene() as s:
                checkout = s.checkout("orphan", "orphan")
                command = s.harness(
                    {"CODEGRAPH_BUILD_WAIT": "1"},
                    'exec 3<> "$LOCK" && "$FLOCK" -x -n 3 && exec 4>&3 && mv -- "$LOCK" "$LOCK.moved" && ',
                    modes,
                    "init",
                    checkout,
                )
                leaves_no_lock(s, command, checkout, True)
        with self.subTest(
            "a kernel without close_range(2) and an unreadable /proc/self/fd, under its caller's lock on descriptors 3 "
            "and 4 of a file moved away from the lock path"
        ), Scene() as s:
            checkout = s.checkout("orphan", "orphan")
            command = s.harness(
                {"CODEGRAPH_BUILD_WAIT": "1"},
                'exec 3<> "$LOCK" && "$FLOCK" -x -n 3 && exec 4>&3 && mv -- "$LOCK" "$LOCK.moved" && ',
                "no-close-range,no-fd-list",
                "init",
                checkout,
            )
            if (code := command.wait()) != 75:
                s.error(f"codegraph init exited {code}, want 75; stderr:\n{command.stderr()}")
            want = (
                f"codegraph: did not init {checkout}: it could not close its descriptors before it ran the CLI: "
                "close_range(2) failed (Function not implemented), and it could not list /proc/self/fd (Permission "
                "denied)\n"
            )
            if want not in command.stderr():
                s.error(f"codegraph did not say {want!r}; stderr:\n{command.stderr()}")
            if s.started():
                s.error(f"codegraph built {actions(s.started())}")
            for path in (s.lock, s.lock + ".moved"):
                if (code := s.competing_flock(path)) != 0:
                    s.error(f"after codegraph init refused, a competing flock -n on {path} exited {code}, want 0")
        with self.subTest("SIGKILL to the image's codegraph"), Scene() as s:
            checkout = s.checkout("held", "hold")
            command = s.direct(None, "init", checkout)
            _, pid, _ = s.first_build(command)
            os.kill(command.pid, signal.SIGKILL)
            command.wait()
            if not holds_within(5, lambda: not running(pid)):
                s.error(f"the CLI {pid} still ran 5 s after the image's codegraph got SIGKILL")
            if (code := s.competing_flock()) != 0:
                s.error(f"after the image's codegraph got SIGKILL, a competing flock -n exited {code}, want 0")

    def test_ends_by_the_signal_that_killed_its_cli(self):
        """The image's codegraph exits as its CLI did, also when the CLI died of a signal that no process can catch."""
        for name, sig in (("SIGKILL", signal.SIGKILL), ("CONTROL: SIGTERM", signal.SIGTERM)):
            with self.subTest(name), Scene() as s:
                checkout = s.checkout("held", "hold")
                command = s.direct(None, "init", checkout)
                _, pid, _ = s.first_build(command)
                s.recorded(pid)
                os.kill(pid, sig)
                if not command.ended_within(20):
                    raise AssertionError(f"codegraph {command.pid} still ran 20 s after {sig.name} ended its CLI {pid}")
                if (got := signal_of(command.popen.returncode)) != sig:
                    s.error(f"codegraph ended by signal {got} after {sig.name} ended its CLI, want the same signal")
                if "Traceback" in command.stderr():
                    s.error(f"codegraph printed a traceback; stderr:\n{command.stderr()}")
                if (code := s.competing_flock()) != 0:
                    s.error(f"after codegraph ended, a competing flock -n exited {code}, want 0")


class TheImagesCodegraphOnAReplacedLockFile(unittest.TestCase):
    """A lock on a file serializes builds only while the lock path names that file. Each build of the image's
    codegraph also holds the lock on the file's directory, so a build that locks a file that replaced another waits
    for the build that holds the old one."""

    def waiting(self, s, checkout):
        return re.compile(
            rf"codegraph: waits up to \d+s for the build that holds the lock on {re.escape(s.tmp)} to end, to init "
            rf"{re.escape(checkout)}: the lock on the directory has no record of its holder\n"
        )

    def blocked(self, s, checkout):
        """What the first build says when another process holds the file that replaced its own."""
        return (
            f"codegraph: another process holds the pod's build lock on the new file at {s.lock} (",
            f"); a build that it starts waits for this init of {checkout} to end\n",
        )

    def ends_in_order(self, s, first, second, *commands):
        """Lets both builds end, and checks that the second started only after the first ended."""
        touch(s.release)
        for command in commands:
            if not command.ended_within(WAIT):
                raise AssertionError(
                    f"{command.argv} still ran {WAIT}s after the builds were let go, so the two builds wait for each "
                    f"other; stderrs:\n" + "\n".join(c.stderr() for c in commands)
                )
            if command.popen.returncode != 0:
                s.error(f"{command.argv} exited {command.popen.returncode}; stderr:\n{command.stderr()}")
        want = [f"start {first}", f"end {first}", f"start {second}", f"end {second}"]
        if (got := s.happened()) != want:
            s.error(f"the builds ran in the order {got}, want {want}: the second build ran beside the first")
        for path in (s.lock, s.tmp):
            if (code := s.competing_flock(path)) != 0:
                s.error(f"CONTROL: once both builds ended, a competing flock -n on {path} exited {code}, want 0")

    def test_locks_the_file_that_replaced_the_one_its_caller_holds(self):
        """A caller that holds the lock on a file that the lock's path no longer names holds nothing that another
        builder sees: the image's codegraph then takes the lock on the file at the path as well."""
        for name, launcher in (("through the image's codegraph", True), ("CONTROL: with the CLI run directly", False)):
            with self.subTest(name), Scene(launcher) as s:
                checkout = s.checkout("held", "hold")
                # The caller locks the file on descriptor 4, as the warm-up does, then moves it aside and runs
                # codegraph.
                command = s.start(
                    None,
                    "/bin/sh",
                    "-c",
                    'exec 4<> "$1" && flock -x -n 4 && mv -- "$1" "$1.moved" && exec "$2" init "$3"',
                    "caller",
                    s.lock,
                    s.codegraph,
                    checkout,
                )
                s.first_build(command)
                # Through the image's codegraph the file at the path is locked; with the CLI alone, nothing holds it.
                want = 75 if launcher else 0
                if (code := s.competing_flock()) != want:
                    s.error(
                        f"during a build whose caller's lock file was moved aside, a competing flock -n on {s.lock} "
                        f"exited {code}, want {want}"
                    )
                touch(s.release)
                if command.wait() != 0:
                    raise AssertionError(f"codegraph init failed; stderr:\n{command.stderr()}")

    def test_waits_for_the_holder_of_a_file_that_replaced_the_one_it_waited_on(self):
        with Scene() as s:
            checkout = s.checkout("fresh")
            _, release_first = s.hold(os.path.join(s.tmp, "work", "first"))
            command = s.direct(None, "init", checkout)
            if not s.waits_for_the_lock():
                raise AssertionError(f"codegraph init started {actions(s.started())} while the lock was held")
            os.remove(s.lock)
            second_root = os.path.join(s.tmp, "work", "second")
            second, release_second = s.hold(second_root)
            release_first()
            if not s.waits_for_the_lock(2):
                raise AssertionError(
                    f"once the holder of the file it waited on let go, codegraph started {actions(s.started())} while "
                    f"PID {second} held the file now at {s.lock}"
                )
            release_second()
            if command.wait() != 0:
                raise AssertionError(f"codegraph init failed; stderr:\n{command.stderr()}")
            if actions(s.started()) != [f"init {checkout}"]:
                s.error(f"once both holders let go, codegraph built {actions(s.started())}, want init {checkout}")
            want = f"PID {second} has run codegraph init of {second_root}"
            if want not in command.stderr():
                s.error(f"codegraph did not name the holder of the new file, {want!r}; stderr:\n{command.stderr()}")

    def test_locks_the_file_that_replaces_its_own_during_its_build(self):
        """A lock on a file that the lock path no longer names keeps no other build out. While its CLI runs, the
        image's codegraph checks the path four times a second: when another file replaced its own, it says so at once
        and takes the lock on the file at the path as well, so that no other build starts beside this one. It does so
        also under a lock that its caller holds."""
        for owner, script in (
            ("its own lock", 'exec "$1" init "$2" 2> "$3"'),
            ("its caller's lock on descriptor 4", 'exec 4<> "$4" && "$5" -x -n 4 && exec "$1" init "$2" 2> "$3"'),
        ):
            for change_name, change, replaced in LOCK_CHANGES:
                with self.subTest(f"{owner}, {change_name}"), Scene() as s:
                    checkout = s.checkout("held", "hold")
                    errs = os.path.join(s.tmp, "codegraph.err")
                    command = s.start(
                        None, "/bin/sh", "-c", script, "caller", s.codegraph, checkout, errs, s.lock, s.flock
                    )
                    _, pid, _ = s.first_build(command)
                    change(s.lock)
                    warning = "codegraph: " + replaced_during(s.lock, checkout)
                    took = (
                        f"codegraph: took the pod's build lock on the new file at {s.lock} as well, so no other build "
                        "starts before this ends\n"
                    )
                    limit = WAIT if replaced else 2
                    warned = holds_within(limit, lambda: warning in said(errs))
                    if warned != replaced:
                        s.error(
                            f"within {limit}s of the lock file being {change_name} during the build {pid}, codegraph "
                            f"said that it was replaced: {warned}, want {replaced}; it said:\n{said(errs)}"
                        )
                    if replaced and not holds_within(limit, lambda: took in said(errs)):
                        s.error(
                            f"within {limit}s of the lock file being {change_name}, codegraph did not say {took!r}; "
                            f"it said:\n{said(errs)}"
                        )
                    if (code := s.competing_flock()) != 75:
                        s.error(
                            f"after the lock file was {change_name} during the build, a competing flock -n on {s.lock} "
                            f"exited {code}, want 75; codegraph said:\n{said(errs)}"
                        )
                    touch(s.release)
                    if command.wait() != 0:
                        raise AssertionError(f"codegraph init failed; it said:\n{said(errs)}")
                    if (count := said(errs).count(warning)) != (1 if replaced else 0):
                        s.error(f"codegraph said {count} times that its lock file was replaced; it said:\n{said(errs)}")
                    if (code := s.competing_flock()) != 0:
                        s.error(f"CONTROL: once codegraph init ended, a competing flock -n exited {code}, want 0")

    def test_a_build_waits_for_one_that_holds_the_file_that_the_lock_path_named_before(self):
        """The first build's codegraph checks the lock path four times a second; stopped, it cannot take a file that
        replaced its own, as it does not between two checks. A second build that locks the new file then waits on
        the directory's lock until the first ends. The first finds the new file held, says so, and does not wait for
        it: the lock order is the file, then the directory."""
        for name, script in (
            ("its own lock", 'exec "$1" init "$2" 2> "$3"'),
            ("its caller's lock on descriptor 4", 'exec 4<> "$4" && "$5" -x -n 4 && exec "$1" init "$2" 2> "$3"'),
        ):
            with self.subTest(f"the first build under {name}"), Scene() as s:
                first, second = s.checkout("first", "hold"), s.checkout("second", "hold")
                errs = os.path.join(s.tmp, "first.err")
                a = s.start(None, "/bin/sh", "-c", script, "caller", s.codegraph, first, errs, s.lock, s.flock)
                s.first_build(a)
                os.kill(a.pid, signal.SIGSTOP)
                s.cleanups.append(lambda: os.kill(a.pid, signal.SIGCONT) if running(a.pid) else None)
                if not holds_within(5, lambda: proc_stat(a.pid)[0] == "T"):
                    raise AssertionError(f"CONTROL: the first build's codegraph {a.pid} did not stop")
                touch(s.lock + ".new")
                os.rename(s.lock + ".new", s.lock)
                b = s.direct(None, "init", second)
                waiting = self.waiting(s, second)

                def answered():
                    return bool(waiting.search(b.stderr())) or len(s.started()) > 1

                if not holds_within(WAIT, answered):
                    s.error(f"the second build neither waited nor built in {WAIT}s; stderr:\n{b.stderr()}")
                elif len(s.started()) > 1:
                    s.error(
                        f"the second build started {actions(s.started())[1:]} beside the first, which held the lock on "
                        f"the file that the path {s.lock} named before; stderr:\n{b.stderr()}"
                    )
                if (code := s.competing_flock()) != 75:
                    s.error(f"while the second build waited, a competing flock -n on {s.lock} exited {code}, want 75")
                os.kill(a.pid, signal.SIGCONT)
                prefix, suffix = self.blocked(s, first)
                if not holds_within(WAIT, lambda: prefix in said(errs) and suffix in said(errs)):
                    s.error(f"the first build did not say {prefix!r}...{suffix!r}; it said:\n{said(errs)}")
                if "codegraph: " + replaced_during(s.lock, first) not in said(errs):
                    s.error(f"the first build did not say that its lock file was replaced; it said:\n{said(errs)}")
                if (got := actions(s.started())) != [f"init {first}"]:
                    s.error(f"before the first build ended, the builds were {got}, want the first alone")
                self.ends_in_order(s, first, second, a, b)

    def test_two_builds_on_two_files_end_one_after_the_other(self):
        """The second build's caller locks a new file on descriptor 4, as the warm-up does, and renames it over the
        lock path, so that no check of the first build finds the new file free. The second build, under its caller's
        lock, waits on the directory's lock; the first tries the new file once and does not wait for it. Neither
        waits for the other: both end once the first build is let go."""
        with Scene() as s:
            first, second = s.checkout("first", "hold"), s.checkout("second", "hold")
            errs = os.path.join(s.tmp, "first.err")
            a = s.start(None, "/bin/sh", "-c", 'exec "$1" init "$2" 2> "$3"', "caller", s.codegraph, first, errs)
            s.first_build(a)
            b = s.start(
                None,
                "/bin/sh",
                "-c",
                ': > "$1.new" && exec 4<> "$1.new" && "$2" -x -n 4 && mv -- "$1.new" "$1" && exec "$3" init "$4"',
                "caller",
                s.lock,
                s.flock,
                s.codegraph,
                second,
            )
            prefix, suffix = self.blocked(s, first)
            if not holds_within(WAIT, lambda: prefix in said(errs) and suffix in said(errs)):
                s.error(f"the first build did not say {prefix!r}...{suffix!r}; it said:\n{said(errs)}")
            waiting = self.waiting(s, second)

            def answered():
                return bool(waiting.search(b.stderr())) or len(s.started()) > 1

            if not holds_within(WAIT, answered):
                s.error(f"the second build neither waited nor built in {WAIT}s; stderr:\n{b.stderr()}")
            elif len(s.started()) > 1:
                s.error(
                    f"the second build started {actions(s.started())[1:]} beside the first under its caller's lock on "
                    f"the file that replaced the first build's; stderr:\n{b.stderr()}"
                )
            if (code := s.competing_flock()) != 75:
                s.error(f"while the second build waited, a competing flock -n on {s.lock} exited {code}, want 75")
            self.ends_in_order(s, first, second, a, b)

    def test_a_build_holds_the_lock_on_at_most_four_files(self):
        """Each time the lock path names a new free file, the first build takes its lock as well, up to four files;
        then it says that it takes no more, since the directory's lock alone makes a later build wait. So a process
        that keeps replacing the file cannot make the build hold a descriptor for each one."""
        with Scene() as s:
            checkout = s.checkout("held", "hold")
            command = s.direct(None, "init", checkout)
            s.first_build(command)

            def lock_files():
                held = []
                for entry in os.listdir(f"/proc/{command.pid}/fd"):
                    try:
                        target = os.readlink(f"/proc/{command.pid}/fd/{entry}")
                    except OSError:
                        continue
                    if os.path.basename(target).startswith(os.path.basename(s.lock)):
                        held.append(target)
                return held

            if len(lock_files()) != 1:
                raise AssertionError(f"CONTROL: before any replacement, the build held {lock_files()}, want the lock")
            took = f"codegraph: took the pod's build lock on the new file at {s.lock} as well"
            full = (
                f"codegraph: holds the lock on 4 files that the path {s.lock} named and takes no more; a build that locks "
                f"a newer one waits for this init of {checkout} on the lock of {s.tmp}\n"
            )
            for moved in range(8):
                before = command.stderr().count(took)
                os.rename(s.lock, f"{s.lock}.moved{moved}")
                if not holds_within(WAIT, lambda: command.stderr().count(took) > before or full in command.stderr()):
                    raise AssertionError(
                        f"after replacement {moved + 1}, the build neither took the new file nor said it takes no "
                        f"more in {WAIT}s; stderr:\n{command.stderr()}"
                    )
                if full in command.stderr():
                    break
            if full not in command.stderr():
                s.error(f"after 8 replacements, the build did not say {full!r}; stderr:\n{command.stderr()}")
            if len(held := lock_files()) > 4:
                s.error(f"after the replacements, the build held {len(held)} lock files, want at most 4: {held}")
            touch(s.release)
            if (code := command.wait()) != 0:
                s.error(f"codegraph init exited {code}; stderr:\n{command.stderr()}")


class TheImagesCodegraphOnAListedCheckout(unittest.TestCase):
    """On an image with codegraph-base, every full build runs codegraph-base's intercept under the pod's build lock in
    place of CodeGraph's CLI, and intercept decides there: in a listed checkout it builds nothing, in any other it execs
    the CLI. A read without an index in a listed checkout runs intercept's init first. Every other command, and every
    command on an image without codegraph-base, runs as before."""

    # The stub's stand-in for an index: a nonempty codegraph.db (BASE_STUB's index-ready).
    INDEX = (".codegraph/codegraph.db", "an index\n")

    def git_checkout(self, s, name, *files):
        """A Git checkout under the scene that holds files: each a path, made empty, or (path, text)."""
        checkout = os.path.join(s.tmp, "work", name)
        os.makedirs(checkout)
        subprocess.run(["git", "init", "-q", checkout], check=True)
        for file in files:
            file, text = file if isinstance(file, tuple) else (file, "")
            os.makedirs(os.path.dirname(os.path.join(checkout, file)), exist_ok=True)
            with open(os.path.join(checkout, file), "a") as out:
                out.write(text)
        return os.path.realpath(checkout)

    def in_dir(self, s, directory, *args):
        return s.start(None, "/bin/sh", "-c", 'cd "$1" && shift && exec "$@"', "caller", directory, s.codegraph, *args)

    def test_runs_intercept_under_the_lock_in_place_of_a_full_build_of_a_listed_checkout(self):
        # @ stands for the checkout; install works on the working directory, the checkout.
        for args in (
            ["init", "@"],
            ["init", "@", "-i"],
            ["index", "@"],
            ["--color", "index", "@", "--force"],
            ["--", "init", "@"],
            ["install", "-yi"],
            ["install", "--init"],
        ):
            for listed, base in ((True, True), (False, True), (True, False)):
                name = " ".join(args) + (" listed" if listed else " CONTROL: unlisted") + ("" if base else " CONTROL: no codegraph-base")
                with self.subTest(name), Scene(base=base) as s:
                    checkout = s.checkout("fresh", *(["listed"] if listed else []))
                    argv = [checkout if arg == "@" else arg for arg in args]
                    command = self.in_dir(s, s.tmp if "@" in args else checkout, *argv)
                    if (code := command.wait()) != 0:
                        s.error(f"codegraph {argv} exited {code}; stderr:\n{command.stderr()}")
                    if listed and base:
                        if s.started():
                            s.error(f"codegraph {argv} in a listed checkout built {actions(s.started())}, want no build")
                        if s.read_log() != [f"intercept held {' '.join(argv)}"]:
                            s.error(f"codegraph {argv} ran {s.read_log()}, want intercept with its arguments under the lock")
                        continue
                    if base:
                        # Intercept found the checkout unlisted and ran the CLI in its place, under the same lock.
                        if s.read_log() != [f"intercept held {' '.join(argv)}"]:
                            s.error(f"codegraph {argv} ran {s.read_log()}, want intercept under the lock, then the CLI")
                    elif s.read_log():
                        s.error(f"codegraph {argv} ran {s.read_log()}, want no intercept")
                    action = "index" if "index" in args else "init"
                    if actions(s.started()) not in ([f"{action} {checkout}"], [f"{action} {os.path.realpath(checkout)}"]):
                        s.error(f"codegraph {argv} built {actions(s.started())}, want {action} {checkout}")

    def test_waits_for_the_pods_build_lock_before_it_runs_intercept(self):
        with Scene(base=True) as s:
            checkout = s.checkout("fresh", "listed")
            holder, release = s.hold(os.path.join(s.tmp, "work", "elsewhere"))
            command = s.direct({"CODEGRAPH_BUILD_WAIT": "1"}, "init", checkout)
            if (code := command.wait()) != 75:
                s.error(f"codegraph init exited {code} while PID {holder} held the lock, want 75; stderr:\n{command.stderr()}")
            if s.read_log():
                s.error(f"codegraph init ran {s.read_log()} while PID {holder} held the lock")
            release()

    def test_gives_the_cgcow_preload_to_codegraph_base_intercept_and_the_cli_on_every_route(self):
        """With the cgcow preload installed, every Node program the launcher starts gets it first in NODE_OPTIONS, on
        each command's own route: codegraph-base's gc-loop (every command), classify and index-ready, intercept (the
        base path, and its pass-through to the CLI in an unlisted checkout), and the CLI after them (stock sync, a
        read) or alone (status). TheImagesCodegraph covers the CLI alone."""
        with Scene(base=True) as s:
            preload = os.path.join(s.libexec, "cgcow", "preload.cjs")
            os.makedirs(os.path.dirname(preload))
            touch(preload)
            log = os.path.join(s.tmp, "node-options")
            touch(log)
            # Each stand-in records its name, its arguments and its NODE_OPTIONS before it does anything else.
            for program in ("codegraph", "codegraph-base/codegraph-base", "codegraph-base/intercept"):
                path = os.path.join(s.libexec, program)
                with open(path) as file:
                    shebang, body = file.read().split("\n", 1)
                with open(path, "w") as file:
                    file.write(f'{shebang}\nprintf \'%s %s|%s\\n\' "${{0##*/}}" "$*" "$NODE_OPTIONS" >> {shlex.quote(log)}\n{body}')

            def runs_since(start):
                """The runs recorded after line start: [(program, command, NODE_OPTIONS)]."""
                with open(log) as file:
                    lines = file.read().splitlines()[start:]
                runs = []
                for line in lines:
                    started, options = line.split("|", 1)
                    program, _, args = started.partition(" ")
                    runs.append((program, next((arg for arg in args.split() if not arg.startswith("-")), ""), options))
                return runs

            env = {"NODE_OPTIONS": "--stack-trace-limit=41"}
            want = f'--require="{preload}" {env["NODE_OPTIONS"]}'
            in_dir = ("/bin/sh", "-c", 'cd "$1" && shift && exec "$@"', "caller")
            gc = ("codegraph-base", "gc-loop")
            for name, argv, route in (
                ("init, listed", (s.codegraph, "init", s.checkout("listed", "listed")), [("intercept", "init")]),
                ("init, unlisted", (s.codegraph, "init", s.checkout("unlisted")), [("intercept", "init"), ("codegraph", "init")]),
                (
                    "sync without an index",
                    (*in_dir, self.git_checkout(s, "synced", "listed"), s.codegraph, "sync"),
                    [("codegraph-base", "classify"), ("intercept", "init"), ("codegraph", "sync")],
                ),
                (
                    "a read without an index",
                    (*in_dir, self.git_checkout(s, "queried", "listed"), s.codegraph, "query", "Thing"),
                    [("codegraph-base", "classify"), ("intercept", "init"), ("codegraph", "query")],
                ),
                (
                    "a read with an index",
                    (*in_dir, self.git_checkout(s, "indexed", "listed", self.INDEX), s.codegraph, "query", "Thing"),
                    [("codegraph-base", "index-ready"), ("codegraph", "query")],
                ),
                (
                    # f3's route (INFRA-6812 R20): an index from a base answers through codegraph-base read.
                    "a read on an index from a base",
                    (
                        *in_dir,
                        self.git_checkout(s, "based", "listed", self.INDEX, (".codegraph/base-receipt.json", "{}\n")),
                        s.codegraph,
                        "query",
                        "Thing",
                    ),
                    [("codegraph-base", "index-ready"), ("codegraph-base", "read")],
                ),
                ("status", (s.codegraph, "status"), [("codegraph", "status")]),
            ):
                with open(log) as file:
                    start = len(file.read().splitlines())
                command = s.start(env, *argv)
                if (code := command.wait()) != 0:
                    s.error(f"{name}: exited {code}; stderr:\n{command.stderr()}")
                # gc-loop starts in the background with every command: wait for it to record its start.
                deadline = time.monotonic() + 10
                while gc not in [run[:2] for run in runs_since(start)] and time.monotonic() < deadline:
                    time.sleep(0.05)
                runs = runs_since(start)
                if sorted(run[:2] for run in runs) != sorted([gc, *route]):
                    s.error(f"{name}: ran {[run[:2] for run in runs]}, want {[gc, *route]} in any order")
                for program, started, options in runs:
                    if options != want:
                        s.error(f"{name}: {program} {started} started with NODE_OPTIONS {options!r}, want {want!r}")

    def test_a_read_in_a_listed_checkout_without_an_index_runs_intercepts_init_first(self):
        for name, files, how, command_args, want_intercept in (
            ("query in a listed checkout without an index", ["listed"], "cwd", ["query", "Thing"], True),
            ("callers from a subdirectory", ["listed", "sub/file.go"], "sub", ["callers", "Thing"], True),
            ("node with -p from elsewhere", ["listed"], "-p", ["node", "Thing"], True),
            ("explore with --path= from elsewhere", ["listed"], "--path=", ["explore", "Thing"], True),
            ("context with -pDIR from elsewhere", ["listed"], "-pDIR", ["context", "Thing"], True),
            ("a base that is missing still runs the read", ["listed", "base-missing"], "cwd", ["impact", "Thing"], True),
            ("a checkout that only the buckets' list names", ["bucket-listed"], "cwd", ["query", "Thing"], True),
            ("a database that an interrupted init left is no index", ["listed", ".codegraph/codegraph.db"], "cwd", ["query", "Thing"], True),
            ("CONTROL: an index is there", ["listed", self.INDEX], "cwd", ["query", "Thing"], False),
            ("CONTROL: unlisted", [], "cwd", ["query", "Thing"], False),
            ("CONTROL: status", ["listed"], "cwd", ["status"], False),
        ):
            with self.subTest(name), Scene(base=True) as s:
                checkout = self.git_checkout(s, "repo", *files)
                elsewhere = os.path.join(s.tmp, "elsewhere")
                os.makedirs(elsewhere)
                if how == "cwd":
                    command = self.in_dir(s, checkout, *command_args)
                elif how == "sub":
                    command = self.in_dir(s, os.path.join(checkout, "sub"), *command_args)
                elif how == "-p":
                    command = self.in_dir(s, elsewhere, *command_args, "-p", checkout)
                elif how == "--path=":
                    command = self.in_dir(s, elsewhere, *command_args, f"--path={checkout}")
                else:
                    command = self.in_dir(s, elsewhere, *command_args, f"-p{checkout}")
                if (code := command.wait()) != 0:
                    s.error(f"codegraph {command_args} exited {code}; stderr:\n{command.stderr()}")
                log = s.read_log()
                read = [line for line in log if not line.startswith("intercept ")]
                if len(read) != 1 or not read[0].startswith(command_args[0]):
                    s.error(f"codegraph {command_args} ran {log}, want the command once")
                intercepts = [line for line in log if line.startswith("intercept ")]
                if want_intercept:
                    # read: the launcher tells intercept that a read follows, so that it builds nothing in a checkout
                    # that it finds unlisted under the lock.
                    if log[:1] != [f"intercept held read init --yes {checkout}"]:
                        s.error(f"codegraph {command_args} ran {log}, want intercept init --yes {checkout} for a read under the lock first")
                elif intercepts:
                    s.error(f"codegraph {command_args} ran {log}, want no intercept")
                if s.started():
                    s.error(f"codegraph {command_args} built {actions(s.started())}, want no build")

    def test_sync_in_a_listed_checkout_without_an_index_runs_intercepts_init_first(self):
        """c-r10: sync in a checkout of a listed repository with no index prepares the index through intercept's init
        under the build lock, as a read does, on the checkout that sync's path operand names (after --, whatever it
        is), else the working directory. intercept's result is the user's: sync runs once it has an index, and a base
        that is missing ends the command with intercept's base-missing (3). @ stands for the checkout."""
        for name, files, cwd, command_args, want in (
            ("sync in a listed checkout without an index", ["listed"], "checkout", ["sync"], "prepared"),
            ("sync of the checkout from elsewhere", ["listed"], "elsewhere", ["sync", "@"], "prepared"),
            ("sync -q of the checkout from elsewhere", ["listed"], "elsewhere", ["sync", "-q", "@"], "prepared"),
            ("sync -- of the checkout from elsewhere", ["listed"], "elsewhere", ["sync", "--", "@"], "prepared"),
            ("--no-color sync from a subdirectory", ["listed", "sub/file.go"], "sub", ["--no-color", "sync"], "prepared"),
            ("a checkout that only the buckets' list names", ["bucket-listed"], "checkout", ["sync"], "prepared"),
            ("a base that is missing", ["listed", "base-missing"], "checkout", ["sync"], "base-missing"),
            ("a base that is missing, from elsewhere", ["listed", "base-missing"], "elsewhere", ["sync", "@"], "base-missing"),
            ("sync over a database that an interrupted init left", ["listed", ".codegraph/codegraph.db"], "checkout", ["sync"], "prepared"),
            ("a base that is missing, over a database that an interrupted init left", ["listed", "base-missing", ".codegraph/codegraph.db"], "checkout", ["sync"], "base-missing"),
            ("CONTROL: an index is there", ["listed", self.INDEX], "checkout", ["sync"], "stock"),
            ("CONTROL: unlisted", [], "checkout", ["sync"], "stock"),
            ("CONTROL: sync of elsewhere, which is no checkout", ["listed"], "checkout", ["sync", "@elsewhere"], "stock"),
        ):
            with self.subTest(name), Scene(base=True) as s:
                checkout = self.git_checkout(s, "repo", *files)
                elsewhere = os.path.join(s.tmp, "elsewhere")
                os.makedirs(elsewhere)
                directory = {"checkout": checkout, "elsewhere": elsewhere, "sub": os.path.join(checkout, "sub")}[cwd]
                argv = [{"@": checkout, "@elsewhere": elsewhere}.get(arg, arg) for arg in command_args]
                command = self.in_dir(s, directory, *argv)
                code = command.wait()
                log = s.read_log()
                syncs = [line for line in log if line.startswith("sync")]
                intercept = f"intercept held read init --yes {checkout}"
                if want == "prepared":
                    if code != 0 or log[:1] != [intercept] or len(syncs) != 1:
                        s.error(f"codegraph {argv} exited {code} and ran {log}, want 0, {intercept!r}, then sync once; stderr:\n{command.stderr()}")
                    if not os.path.exists(os.path.join(checkout, ".codegraph", "codegraph.db")):
                        s.error(f"codegraph {argv} ran sync with no index in {checkout}")
                elif want == "base-missing":
                    if code != 3 or log != [intercept]:
                        s.error(f"codegraph {argv} exited {code} and ran {log}, want intercept's base-missing (3) and no sync; stderr:\n{command.stderr()}")
                elif code != 0 or len(syncs) != 1 or len(log) != 1:
                    s.error(f"codegraph {argv} exited {code} and ran {log}, want sync alone; stderr:\n{command.stderr()}")
                if s.started():
                    s.error(f"codegraph {argv} built {actions(s.started())}, want no build")

    def test_a_read_on_an_index_from_a_base_runs_codegraph_base_read(self):
        """An index that came from a base (its index directory holds base-receipt.json) answers through codegraph-base
        read, which checks the withdrawal marks before the read and before it releases any output (INFRA-6812 R20)."""
        receipt = [".codegraph/codegraph.db", ".codegraph/base-receipt.json"]
        for name, files, base, how, want_base in (
            ("query on an index from a base", ["listed", *receipt], True, "cwd", True),
            ("callers from a subdirectory", ["listed", "sub/file.go", *receipt], True, "sub", True),
            ("CONTROL: an index built here", ["listed", ".codegraph/codegraph.db"], True, "cwd", False),
            ("CONTROL: no codegraph-base", receipt, False, "cwd", False),
        ):
            with self.subTest(name), Scene(base=base) as s:
                checkout = self.git_checkout(s, "repo", *files)
                command = self.in_dir(s, os.path.join(checkout, "sub") if how == "sub" else checkout, "callers", "Thing")
                if (code := command.wait()) != 0:
                    s.error(f"codegraph callers exited {code}; stderr:\n{command.stderr()}")
                # The read's own commands: intercept's init before it (the launcher's prepare) is f1's, tested there.
                log = [line for line in s.read_log() if not line.startswith("intercept ")]
                if want_base:
                    if log != [f"base read {checkout} -- callers Thing"]:
                        s.error(f"codegraph callers ran {log}, want codegraph-base read {checkout} -- callers Thing alone")
                elif len(log) != 1 or not log[0].startswith("callers"):
                    s.error(f"codegraph callers ran {log}, want the CLI's read once")
                if s.started():
                    s.error(f"codegraph callers built {actions(s.started())}, want no build")


# The repositories of codegraph-base's lists, as the image bakes them (base/config.json).
LEGION = {"repositoryId": 1146927990, "repo": "github.com/cybermonklabs/legion", "defaultBranch": "main"}
AGENT_INFRA = {"repositoryId": 1418087578, "repo": "github.com/theorem-labs/agent-infra", "defaultBranch": "main"}
LEGION_ORIGIN = "https://github.com/cybermonklabs/legion.git"
# Git without the machine's or the user's configuration, for the rows' checkouts and for codegraph-base's reads of them.
GIT_ALONE = {"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null"}


def node_binary():
    """The Node that runs codegraph-base, by its real path: a version manager's shim needs an environment of its own."""
    node = shutil.which("node")
    if not node:
        raise AssertionError("node is not on PATH, and codegraph-base runs on it")
    return subprocess.run([node, "-p", "process.execPath"], check=True, capture_output=True, text=True).stdout.strip()


class TheImagesCodegraphWithCodegraphBase(unittest.TestCase):
    """The image's codegraph with codegraph-base itself beside it (base/ in this directory, run on Node, with its fake
    engine and no base in any bucket) and the fake CLI: which full builds run, as codegraph-base reads the checkout's
    origins and its lists (the baked copy, the copy held in the pod store, and the buckets' v1/sources.json on a file://
    backend). In a listed checkout intercept reports base-missing, or present where it has an index, and nothing
    builds; in any other the CLI builds."""

    def scene(self, baked):
        """A scene with codegraph-base and its intercept, and baked as its baked list: (scene, environment)."""
        s = Scene(base=True)
        for name in ("codegraph-base", "intercept"):
            link = os.path.join(s.libexec, "codegraph-base", name)
            os.remove(link)
            os.symlink(os.path.join(HERE, "base", name), link)
        config = os.path.join(s.tmp, "config.json")
        with open(config, "w") as file:
            json.dump({"buckets": {"us-west1": "west", "us-central1": "central"}, "sources": baked}, file)
        self.buckets = os.path.join(s.tmp, "buckets")
        return s, {
            "CODEGRAPH_BASE_NODE": node_binary(),
            "CODEGRAPH_BASE_CONFIG": config,
            "CODEGRAPH_BASE_ENGINE_ROOT": os.path.join(HERE, "base", "test", "fake-engine"),
            "CODEGRAPH_BASE_CLI": os.path.join(s.libexec, "codegraph"),
            "CODEGRAPH_BASES_BUCKETS": "us-west1=west,us-central1=central",
            "CODEGRAPH_BASES_BACKEND": "file://" + self.buckets,
            "CODEGRAPH_BASES_METADATA": "off",
            "CODEGRAPH_BASES_STORE": os.path.join(s.tmp, "store"),
            **GIT_ALONE,
        }

    def bucket_list(self, bucket, sources):
        """Makes sources the live v1/sources.json of bucket on the file:// backend, as the builder writes it."""
        objects = os.path.join(self.buckets, bucket, "objects", "v1", "sources.json")
        os.makedirs(objects, exist_ok=True)
        body = json.dumps(sources).encode()
        generation = str(time.time_ns() // 1000)
        with open(os.path.join(objects, generation), "wb") as file:
            file.write(body)
        with open(os.path.join(objects, generation + ".meta"), "w") as file:
            json.dump({"size": len(body), "crc32c": ""}, file)

    def checkout(self, s, name, origin, *config):
        """A Git checkout under the scene with origin (or none) and each (key, value) of config set in it."""
        checkout = os.path.join(s.tmp, "work", name)
        os.makedirs(checkout)
        env = {**os.environ, **GIT_ALONE}
        subprocess.run(["git", "init", "-q", "--", checkout], check=True, env=env)
        if origin:
            subprocess.run(["git", "-C", checkout, "remote", "add", "origin", origin], check=True, env=env)
        for key, value in config:
            subprocess.run(["git", "-C", checkout, "config", key, value], check=True, env=env)
        return os.path.realpath(checkout)

    def run_in(self, s, env, cwd, *argv):
        command = s.start(env, "/bin/sh", "-c", 'cd "$1" && shift && exec "$@"', "caller", cwd, s.codegraph, *argv)
        return command.wait(), command.stderr()

    def routes(self, s, env, checkout, listed, *args, cwd=None, built=None):
        """Runs the image's codegraph with args (init CHECKOUT by default) in cwd, and errs unless the checkout is
        listed (intercept says base-missing, exit 3, and nothing builds or makes an index), or the CLI built built
        (CHECKOUT by default)."""
        argv = list(args) or ["init", checkout]
        code, stderr = self.run_in(s, env, cwd or s.tmp, *argv)
        if listed:
            state = f"CodeGraph base: base-missing for {LEGION['repo']} "
            if code != 3 or state not in stderr:
                s.error(f"codegraph {argv} exited {code}, want 3 and {state!r}; stderr:\n{stderr}")
            if s.started():
                s.error(f"codegraph {argv} in a listed checkout built {actions(s.started())}, want no build")
            if os.path.exists(os.path.join(checkout, ".codegraph", "codegraph.db")):
                s.error(f"codegraph {argv} made an index in {checkout}, want none without a base")
            return
        if code != 0:
            s.error(f"codegraph {argv} exited {code}; stderr:\n{stderr}")
        if "CodeGraph base:" in stderr:
            s.error(f"codegraph {argv} in an unlisted checkout printed codegraph-base's state; stderr:\n{stderr}")
        if actions(s.started()) != [f"init {built or checkout}"]:
            s.error(f"codegraph {argv} built {actions(s.started())}, want init {built or checkout}")

    def test_builds_nothing_when_the_configured_origin_is_listed_and_git_fetches_from_a_mirror(self):
        mirror = ("url.https://mirror.example.com/cybermonklabs/.insteadOf", "https://github.com/cybermonklabs/")
        for name, origin, config, listed in (
            ("a listed origin that insteadOf sends to a mirror", LEGION_ORIGIN, [mirror], True),
            ("CONTROL: the listed origin", LEGION_ORIGIN, [], True),
            ("CONTROL: an unlisted origin sent to the mirror", "https://github.com/cybermonklabs/other.git", [mirror], False),
        ):
            with self.subTest(name):
                s, env = self.scene({"revision": 1, "sources": [LEGION, AGENT_INFRA]})
                with s:
                    self.routes(s, env, self.checkout(s, "repo", origin, *config), listed)

    def test_builds_nothing_in_a_checkout_that_only_the_regional_buckets_list_names(self):
        baked = {"revision": 1, "sources": [AGENT_INFRA]}
        newer = {"revision": 2, "sources": [LEGION, AGENT_INFRA]}
        for name, origin, lists, listed in (
            ("init of legion, named only by the us-west1 bucket's list", LEGION_ORIGIN, {"west": newer}, True),
            ("CONTROL: init of legion with no list in a bucket", LEGION_ORIGIN, {}, False),
            ("CONTROL: init of a repository the bucket does not name either", "https://github.com/someone/else.git", {"west": newer}, False),
        ):
            with self.subTest(name):
                s, env = self.scene(baked)
                with s:
                    for bucket, sources in lists.items():
                        self.bucket_list(bucket, sources)
                    self.routes(s, env, self.checkout(s, "repo", origin), listed)

    def test_a_read_without_an_index_in_a_checkout_that_only_the_buckets_list_names_runs_intercept_first(self):
        with self.subTest("query"):
            s, env = self.scene({"revision": 1, "sources": [AGENT_INFRA]})
            with s:
                self.bucket_list("west", {"revision": 2, "sources": [LEGION, AGENT_INFRA]})
                checkout = self.checkout(s, "repo", LEGION_ORIGIN)
                code, stderr = self.run_in(s, env, checkout, "query", "Thing")
                state = f"CodeGraph base: base-missing for {LEGION['repo']} "
                if code != 0 or state not in stderr:
                    s.error(f"codegraph query exited {code}, want 0 after intercept's {state!r}; stderr:\n{stderr}")
                if s.read_log() != ["query Thing"] or s.started():
                    s.error(f"codegraph query ran {s.read_log()} and built {actions(s.started())}, want the read alone")

    def test_sync_without_an_index_in_a_listed_checkout_says_base_missing_and_builds_nothing(self):
        """c-r10's sync case: codegraph sync in a checkout of a listed repository with no index and no base for the
        engine reports base-missing (3), builds nothing and makes no index; stock sync, which would only say the
        checkout is not initialized, does not run. The checkout is sync's path operand, else the working directory."""
        for name, origin, where in (
            ("sync in the checkout", LEGION_ORIGIN, "checkout"),
            ("sync CHECKOUT from elsewhere", LEGION_ORIGIN, "elsewhere"),
            ("CONTROL: sync in an unlisted checkout", "https://github.com/someone/else.git", "checkout"),
        ):
            with self.subTest(name):
                s, env = self.scene({"revision": 1, "sources": [LEGION, AGENT_INFRA]})
                with s:
                    checkout = self.checkout(s, "repo", origin)
                    argv = ["sync"] if where == "checkout" else ["sync", checkout]
                    cwd = checkout if where == "checkout" else s.tmp
                    if origin == LEGION_ORIGIN:
                        self.routes(s, env, checkout, True, *argv, cwd=cwd)
                        if s.read_log():
                            s.error(f"codegraph {argv} ran {s.read_log()}, want no stock sync without an index")
                        continue
                    code, stderr = self.run_in(s, env, cwd, *argv)
                    if code != 0 or "CodeGraph base:" in stderr or s.read_log() != ["sync"] or s.started():
                        s.error(f"codegraph {argv} exited {code}, ran {s.read_log()} and built {actions(s.started())}, want stock sync alone; stderr:\n{stderr}")

    def database(self, checkout, tables):
        """A SQLite database at the checkout's .codegraph/codegraph.db with one row in each of tables."""
        os.makedirs(os.path.join(checkout, ".codegraph"))
        with contextlib.closing(sqlite3.connect(os.path.join(checkout, ".codegraph", "codegraph.db"))) as db:
            for table in tables:
                db.execute(f"CREATE TABLE {table} (x TEXT)")
                db.execute(f"INSERT INTO {table} VALUES ('a row')")
            db.commit()

    def test_a_database_without_codegraphs_schema_is_no_index_to_sync_or_a_read(self):
        """Review 3-5: the launcher tests for an index as intercept does (check.mjs indexReady), so a database without
        CodeGraph's schema, as an interrupted init leaves, does not take sync or a read past prepare: in a listed
        checkout with no base, sync reports base-missing (3) and runs no stock sync, and a read reports it and then
        runs. CONTROL: with no file, sync reports base-missing too; over a database with CodeGraph's schema, sync and
        the read run stock alone."""
        state = f"CodeGraph base: base-missing for {LEGION['repo']} "
        for name, tables, argv, want in (
            ("sync over a database that an interrupted init left", ["left_behind"], ["sync"], "base-missing"),
            ("sync CHECKOUT over it from elsewhere", ["left_behind"], ["sync", "@"], "base-missing"),
            ("query over it", ["left_behind"], ["query", "Thing"], "read after base-missing"),
            ("CONTROL: sync with no file", None, ["sync"], "base-missing"),
            ("CONTROL: sync over an index", ["files", "schema_versions", "project_metadata"], ["sync"], "stock"),
            ("CONTROL: query over an index", ["files", "schema_versions", "project_metadata"], ["query", "Thing"], "stock"),
        ):
            with self.subTest(name):
                s, env = self.scene({"revision": 1, "sources": [LEGION, AGENT_INFRA]})
                with s:
                    checkout = self.checkout(s, "repo", LEGION_ORIGIN)
                    if tables is not None:
                        self.database(checkout, tables)
                    command = [checkout if arg == "@" else arg for arg in argv]
                    code, stderr = self.run_in(s, env, s.tmp if "@" in argv else checkout, *command)
                    log = s.read_log()
                    if want == "base-missing" and (code != 3 or state not in stderr or log):
                        s.error(f"codegraph {command} exited {code} and ran {log}, want 3, {state!r} and no stock command; stderr:\n{stderr}")
                    elif want == "read after base-missing" and (code != 0 or state not in stderr or log != [" ".join(command)]):
                        s.error(f"codegraph {command} exited {code} and ran {log}, want 0 after {state!r}, then the read; stderr:\n{stderr}")
                    elif want == "stock" and (code != 0 or "CodeGraph base:" in stderr or log != [" ".join(command)]):
                        s.error(f"codegraph {command} exited {code} and ran {log}, want the stock command alone; stderr:\n{stderr}")
                    if s.started():
                        s.error(f"codegraph {command} built {actions(s.started())}, want no build")
                    if tables is None and os.path.exists(os.path.join(checkout, ".codegraph", "codegraph.db")):
                        s.error(f"codegraph {command} made an index in {checkout}, want none without a base")

    def test_builds_nothing_on_the_reviews_four_command_lines_in_a_listed_checkout(self):
        """The review's reproductions of a stock full build in a listed checkout, through the launcher: a path after --,
        a database without CodeGraph's schema, init below a top level that has an index, and install's init flag after
        an option that takes -- as its value (CodeGraph drops --color first)."""
        for name in ("init -- -listed", "schemaless database", "init in a subdirectory", "install -t --color -- -i"):
            with self.subTest(name):
                s, env = self.scene({"revision": 1, "sources": [LEGION, AGENT_INFRA]})
                with s:
                    self.one_of_the_four(s, env, name)

    def one_of_the_four(self, s, env, name):
        state = f"CodeGraph base: base-missing for {LEGION['repo']} "
        want_code = 3
        if name == "init -- -listed":
            checkout = self.checkout(s, "-listed", LEGION_ORIGIN)
            cwd, argv = os.path.dirname(checkout), ["init", "--yes", "--local-only", "--", "-listed"]
        elif name == "schemaless database":
            checkout = self.checkout(s, "repo", LEGION_ORIGIN)
            os.makedirs(os.path.join(checkout, ".codegraph"))
            with contextlib.closing(sqlite3.connect(os.path.join(checkout, ".codegraph", "codegraph.db"))) as db:
                db.execute("CREATE TABLE left_behind (x TEXT)")
                db.execute("INSERT INTO left_behind VALUES ('an interrupted init')")
                db.commit()
            cwd, argv = checkout, ["init", "--yes"]
        elif name == "init in a subdirectory":
            checkout = self.checkout(s, "repo", LEGION_ORIGIN)
            os.makedirs(os.path.join(checkout, ".codegraph"))
            with contextlib.closing(sqlite3.connect(os.path.join(checkout, ".codegraph", "codegraph.db"))) as db:
                for table in ("files", "schema_versions", "project_metadata"):
                    db.execute(f"CREATE TABLE {table} (x TEXT)")
                db.commit()
            cwd, argv = os.path.join(checkout, "sub"), ["init"]
            os.makedirs(cwd)
            state, want_code = f"CodeGraph base: present for {LEGION['repo']} ", 0
        else:
            checkout = self.checkout(s, "repo", LEGION_ORIGIN)
            cwd, argv = checkout, ["install", "-t", "--color", "--", "-i", "--target", "none", "-y"]
        code, stderr = self.run_in(s, env, cwd, *argv)
        if code != want_code or state not in stderr:
            s.error(f"codegraph {argv} exited {code}, want {want_code} and {state!r}; stderr:\n{stderr}")
        if s.started():
            s.error(f"codegraph {argv} in a listed checkout built {actions(s.started())}, want no build")
        # No index where none may be: the working directory of each, and the checkout that has no base.
        if name != "schemaless database":
            for directory in {cwd, *([checkout] if want_code == 3 else [])}:
                if os.path.exists(os.path.join(directory, ".codegraph", "codegraph.db")):
                    s.error(f"codegraph {argv} made an index in {directory}")


if __name__ == "__main__":
    unittest.main()

#!/usr/bin/env python3
"""Stop a Bazel command while the runner's disk still has room, so its step fails with a reason.

A full root filesystem stops the GitHub runner itself: its worker cannot write its own log, and
GitHub ends the job as failed with no failed step and no log. This watcher stops the Bazel command
first, so the step that ran it fails, names the disk, and the steps after it can still report.

Usage: ci-disk-floor.py PID COMMAND

PID is the `bazel` process that ci-build-and-test.sh starts, from the shell that then becomes it: the
Bazel client itself, or a bazelisk that runs the client as its child and leaves SIGTERM to it. COMMAND
names the phase in the message. The watcher exits when PID exits, at once when both floors are 0, and
at once when PID is no longer its parent. While PID runs, it checks the filesystem at
CI_DISK_FLOOR_PATH (default /). If that path has less than FLOOR_BYTES free or less than
FLOOR_INODES_PERCENT of its inodes free, the watcher sends SIGTERM to PID and its descendants
so the Bazel client cancels the command. It then prints a GitHub error. If PID or one of those
descendants still runs GRACE seconds later, it sends them SIGKILL. CI_DISK_FLOOR_BYTES and
CI_DISK_FLOOR_INODES_PERCENT replace the floors, and 0 turns a floor off. The watcher itself
ignores SIGTERM.
"""

import os
from pathlib import Path
import select
import signal
import sys
import threading
import time

FLOOR_BYTES = 4 << 30
FLOOR_INODES_PERCENT = 1
PERIOD = 0.5
GRACE = 15
REPORT_WAIT = 5


def free(path):
    vfs = os.statvfs(path)
    return vfs.f_bavail * vfs.f_frsize, vfs.f_favail, vfs.f_files


def below(space, floor_bytes, floor_inodes_percent):
    bytes_free, inodes_free, inodes = space
    return bytes_free < floor_bytes or inodes_free * 100 < inodes * floor_inodes_percent


def gib(count):
    return f'{count / (1 << 30):.1f} GiB'


def parent_of(process):
    try:
        stat = Path(f'/proc/{process}/stat').read_bytes()
    except OSError:
        return None
    return int(stat[stat.rindex(b')') + 2:].split()[1])


def walk(pid):
    """Return (descendant, parent) for each descendant of PID, without this watcher, which runs as a
    child of the shell that became PID."""
    children = {}
    for entry in Path('/proc').iterdir():
        if entry.name.isdigit():
            parent = parent_of(entry.name)
            if parent is not None:
                children.setdefault(parent, []).append(int(entry.name))
    found, pending = [], [pid]
    while pending:
        parent = pending.pop()
        for child in children.get(parent, ()):
            if child != os.getpid():
                found.append((child, parent))
                pending.append(child)
    return found


def handles(pid):
    """Open a process file descriptor for each descendant of PID that is still the child it was in the walk."""
    opened = []
    for child, parent in walk(pid):
        try:
            handle = os.pidfd_open(child)
        except ProcessLookupError:
            continue
        if parent_of(child) == parent:
            opened.append(handle)
        else:
            os.close(handle)
    return opened


def send(processes, signum):
    for process in processes:
        try:
            signal.pidfd_send_signal(process, signum)
        except ProcessLookupError:
            pass


def wait_all(processes, seconds):
    """Return whether every process of PROCESSES, given as process file descriptors, ended within SECONDS."""
    waiting = select.poll()
    for process in processes:
        waiting.register(process, select.POLLIN)
    left, deadline = set(processes), time.monotonic() + seconds
    while left:
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            return False
        for process, _ in waiting.poll(max(1, round(remaining * 1000))):
            waiting.unregister(process)
            left.discard(process)
    return True


def report(line, log):
    """Write LINE to the file descriptor LOG with no buffer, so a log that no one reads holds no interpreter lock."""
    data = f'{line}\n'.encode()
    try:
        while data:
            data = data[os.write(log, data):]
    except OSError:
        pass


def announce(line, log):
    """Write LINE from a thread of its own, so a log that no one reads cannot hold up the signals."""
    thread = threading.Thread(target=report, args=(line, log), daemon=True)
    thread.start()
    return thread


def watch(pid, command, path='/', floor_bytes=FLOOR_BYTES, floor_inodes_percent=FLOOR_INODES_PERCENT,
          period=PERIOD, grace=GRACE, measure=free, launcher=False, report_wait=REPORT_WAIT, log=1):
    """Return 'off', 'gone', 'exited', 'stopped' (PID and its descendants ended after SIGTERM) or 'killed'.

    With LAUNCHER, PID must be this watcher's parent: the shell that started it and became the command. The
    messages go to the file descriptor LOG, and the watcher waits at most REPORT_WAIT seconds for them.
    """
    if not floor_bytes and not floor_inodes_percent:
        return 'off'
    try:
        fd = os.pidfd_open(pid)
    except ProcessLookupError:
        return 'gone'
    owned = []
    try:
        if launcher and os.getppid() != pid:
            return 'gone'
        ended = select.poll()
        ended.register(fd, select.POLLIN)
        while not ended.poll(round(period * 1000)):
            space = measure(path)
            if below(space, floor_bytes, floor_inodes_percent):
                break
        else:
            return 'exited'
        owned = handles(pid)
        if ended.poll(0):
            return 'exited'
        try:
            signal.pidfd_send_signal(fd, signal.SIGTERM)
        except ProcessLookupError:
            return 'exited'
        send(owned, signal.SIGTERM)
        bytes_free, inodes_free, inodes = space
        reason = (f'Bazel {command} was stopped because {path} had {gib(bytes_free)} and {inodes_free:,} of '
                  f'{inodes:,} inodes free, under the floor of {gib(floor_bytes)} or {floor_inodes_percent}% of '
                  'inodes. A full disk stops the GitHub runner itself, which ends the job with no failed step '
                  'and no log.')
        escaped = reason.replace('%', '%25').replace('\r', '%0D').replace('\n', '%0A')
        lines = [announce(f'::error title=Runner disk below its floor::{escaped}', log)]
        if wait_all([fd, *owned], grace):
            result = 'stopped'
        else:
            send([fd, *owned], signal.SIGKILL)
            lines.append(announce(f'ci-disk-floor: Bazel {command} still ran {grace} s after SIGTERM, so it and '
                                  'its children were killed.', log))
            result = 'killed'
        deadline = time.monotonic() + report_wait
        for line in lines:
            line.join(max(0, deadline - time.monotonic()))
        return result
    finally:
        for handle in [fd, *owned]:
            os.close(handle)


def floor(name, default):
    value = os.environ.get(name, '')
    return int(value) if value else default


if __name__ == '__main__':
    if len(sys.argv) != 3 or not sys.argv[1].isdigit():
        sys.exit('usage: ci-disk-floor.py PID COMMAND')
    # The time limit and a cancel send SIGTERM to Bazel's whole process group, which holds this watcher too. Bazel's
    # end ends the watcher, so the signal need not, and it would lose a reason that is not written yet.
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    watch(int(sys.argv[1]), sys.argv[2], path=os.environ.get("CI_DISK_FLOOR_PATH", "/"), launcher=True,
          floor_bytes=floor('CI_DISK_FLOOR_BYTES', FLOOR_BYTES),
          floor_inodes_percent=floor('CI_DISK_FLOOR_INODES_PERCENT', FLOOR_INODES_PERCENT))

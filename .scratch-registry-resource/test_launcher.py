#!/usr/bin/env python3
import argparse
import ctypes
import json
import os
import socket
import sys
import time


def proc(pid):
    try:
        with open(f"/proc/{pid}/stat") as stream:
            text = stream.read()
        fields = text[text.rfind(")") + 2:].split()
        with open(f"/proc/{pid}/cmdline", "rb") as stream:
            command = stream.read().decode(errors="replace").replace("\0", " ").strip()
        return dict(pid=int(pid), start_ticks=int(fields[19]), ppid=int(fields[1]),
                    pgrp=int(fields[2]), session=int(fields[3]), state=fields[0],
                    utime_ticks=int(fields[11]), stime_ticks=int(fields[12]),
                    cutime_ticks=int(fields[13]), cstime_ticks=int(fields[14]),
                    rss_pages=int(fields[21]), cmdline=command,
                    read_monotonic_ns=time.monotonic_ns())
    except (OSError, ValueError, IndexError):
        return None


def send(connection, kind, **fields):
    connection.sendall(json.dumps(dict(kind=kind, monotonic_ns=time.monotonic_ns(),
                                      realtime_ns=time.time_ns(), **fields)).encode())


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--socket", required=True)
    parser.add_argument("command", nargs=argparse.REMAINDER)
    args = parser.parse_args()
    command = args.command[1:] if args.command[:1] == ["--"] else args.command
    if not command:
        parser.error("a command is required")
    libc = ctypes.CDLL(None, use_errno=True)
    if libc.prctl(36, 1, 0, 0, 0) != 0:
        raise OSError(ctypes.get_errno(), "PR_SET_CHILD_SUBREAPER")
    connection = socket.socket(socket.AF_UNIX, socket.SOCK_SEQPACKET)
    connection.setsockopt(socket.SOL_SOCKET, socket.SO_PASSCRED, 1)
    connection.connect(args.socket)
    extra = {}
    if os.environ.get("RESOURCE_NAMESPACE_PREFLIGHT") == "1":
        directory = os.path.dirname(args.socket)
        probe_path = os.path.join(directory, "write-probe-" + str(os.getpid()))
        create_errno = None
        try:
            fd = os.open(probe_path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        except OSError as error:
            create_errno = error.errno
        else:
            os.close(fd)
            os.unlink(probe_path)
        extra["socket_preflight"] = dict(directory_create_errno=create_errno,
                                         directory_mount_readonly=bool(os.statvfs(directory).f_flag & os.ST_RDONLY))
    send(connection, "launcher", process=proc(os.getpid()), command=command,
         pid_namespace=os.readlink("/proc/self/ns/pid"), **extra)
    read_fd, write_fd = os.pipe()
    root_pid = os.fork()
    if root_pid == 0:
        connection.close()
        os.close(write_fd)
        released = os.read(read_fd, 1)
        os.close(read_fd)
        if released != b"g":
            os._exit(125)
        environment = os.environ.copy()
        environment.pop("RESOURCE_SUPERVISOR_SOCKET", None)
        try:
            os.execvpe(command[0], command, environment)
        except OSError as error:
            print("resource launcher exec: " + str(error), file=sys.stderr, flush=True)
            os._exit(127)
    os.close(read_fd)
    first = proc(root_pid)
    if first is None:
        os.close(write_fd)
        raise RuntimeError("cannot read the gated root identity")
    send(connection, "root", process=first)
    if connection.recv(32) != b"go":
        os.close(write_fd)
        os.waitpid(root_pid, 0)
        raise RuntimeError("external supervisor did not release root")
    send(connection, "released", root_pid=root_pid)
    os.write(write_fd, b"g")
    os.close(write_fd)
    root_exit = None
    branch_count = 0
    branch_cpu = 0.0
    no_children = False
    while True:
        flags = os.WEXITED | os.WNOWAIT
        if root_exit is not None:
            flags |= os.WNOHANG
        try:
            pending = os.waitid(os.P_ALL, 0, flags)
        except ChildProcessError:
            no_children = True
            break
        if pending is None:
            break
        terminal = proc(pending.si_pid)
        pid, status, usage = os.wait4(pending.si_pid, 0)
        exitcode = os.waitstatus_to_exitcode(status)
        branch_count += 1
        branch_cpu += usage.ru_utime + usage.ru_stime
        send(connection, "branch_wait", pid=pid, process=terminal, status=status,
             exitcode=exitcode, user_s=usage.ru_utime, system_s=usage.ru_stime,
             maxrss_kib=usage.ru_maxrss)
        if pid == root_pid:
            root_exit = exitcode
    if root_exit is None:
        raise RuntimeError("root was reaped without a terminal status")
    send(connection, "launcher_done", root_exit=root_exit, children_none=no_children,
         branch_count=branch_count, branch_cpu_s=branch_cpu)
    connection.close()
    return root_exit if root_exit >= 0 else 128 - root_exit


if __name__ == "__main__":
    sys.exit(main())

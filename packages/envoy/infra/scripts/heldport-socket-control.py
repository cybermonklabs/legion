#!/usr/bin/env python3
"""Temporary control, never merged: the holder heldport-socket-control.sh starts before go test.

It serves the abstract unix socket --socket names (SOCK_SEQPACKET), writes one line to stdout once
it listens, "ready pid=<pid> socket=@<name>", and accepts one connection: the hook of
host/heldportwrapper/socketcontrol_test.go, which sends a copy of the held TCP socket by
SCM_RIGHTS with a JSON request naming the test process and the socket's inode. The holder checks
that SO_PEERCRED names the process the request names and that the copy is that listening loopback
socket. It opens /proc/self/fd/<received> with O_PATH | O_CLOEXEC, checks the new descriptor
reads socket:[<inode>] and has O_PATH, closes the socket it received, checks the O_PATH descriptor
is then its only descriptor that reads socket:[<inode>], and acknowledges with JSON. It keeps that
O_PATH descriptor until a line, or the end, of stdin releases it, which the script sends once go
test has exited, so the descriptor outlasts the test's verdict. At release it records whether the
descriptor still reads socket:[<inode>] and the rows of /proc/net/tcp and tcp6 of that inode, then
closes it. It waits only on events: a poll with no timeout, a blocking receive and read.

Each step appends one JSON line to --record. Exits 0 when the handshake completed and, at
release, the O_PATH descriptor still read socket:[<inode>] and no TCP row had that inode; 3 when
stdin released it before any connection came; 1 when a check failed, which the record's "refused"
line names; and 2 on a usage error.
"""
import argparse
import array
import fcntl
import json
import os
import select
import socket
import stat
import struct
import sys


class Refused(Exception):
    """A check of the handshake or of the forcing failed."""


def ancestors():
    """This process's parent, its parent, and so on to the first process, with each one's name."""
    chain = []
    pid = os.getpid()
    while pid > 1:
        with open(f"/proc/{pid}/stat", encoding="utf-8", errors="replace") as handle:
            text = handle.read()
        # The command's name is in parentheses and may hold spaces: the parent is the second
        # field after the last ')'.
        pid = int(text[text.rindex(")") + 1:].split()[1])
        if pid < 1:
            break
        try:
            with open(f"/proc/{pid}/comm", encoding="utf-8", errors="replace") as handle:
                name = handle.read().strip()
        except OSError as error:
            name = f"unread: {error}"
        chain.append({"pid": pid, "comm": name})
    return chain


def holders(link):
    """The descriptors of this process that /proc/self/fd reads as link, in order."""
    found = []
    for name in os.listdir("/proc/self/fd"):
        try:
            target = os.readlink(f"/proc/self/fd/{name}")
        except FileNotFoundError:
            continue  # the directory descriptor listdir held, closed since
        if target == link:
            found.append(int(name))
    return sorted(found)


def tcp_rows(inode):
    """The rows of /proc/net/tcp and /proc/net/tcp6 whose tenth field, the inode, is inode."""
    rows = []
    for table in ("/proc/net/tcp", "/proc/net/tcp6"):
        try:
            with open(table, encoding="utf-8") as handle:
                lines = handle.read().splitlines()[1:]
        except FileNotFoundError:
            if table.endswith("6"):
                continue  # a kernel without IPv6 has no tcp6 table
            raise
        for line in lines:
            fields = line.split()
            if len(fields) > 9 and fields[9] == str(inode):
                rows.append(line.strip())
    return rows


def handshake(conn, note):
    """Takes the one request on conn and returns (pin, inode, link, received, peer): the O_PATH
    descriptor it leaves this process, the socket's inode and /proc link, the descriptor the
    received socket had, and the pid SO_PEERCRED names. Raises Refused, and leaves no descriptor of
    the socket, when a check fails."""
    peer_pid, peer_uid, peer_gid = struct.unpack(
        "3i", conn.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, struct.calcsize("3i")))
    rights = array.array("i")
    # Room for two descriptors, so one more than the request should carry is seen, not cut.
    message, ancillary, flags, _ = conn.recvmsg(
        4096, socket.CMSG_SPACE(2 * rights.itemsize), socket.MSG_CMSG_CLOEXEC)
    for level, kind, data in ancillary:
        if level == socket.SOL_SOCKET and kind == socket.SCM_RIGHTS:
            rights.frombytes(data[: len(data) - len(data) % rights.itemsize])
    received = list(rights)
    note("received", peer_pid=peer_pid, peer_uid=peer_uid, peer_gid=peer_gid,
         request=message.decode("utf-8", errors="replace"), descriptors=received, flags=flags)
    if len(received) != 1:
        for fd in received:
            os.close(fd)
        raise Refused(f"the request carried descriptors {received}, not exactly one")
    fd = received[0]
    try:
        sock = socket.socket(fileno=fd)  # owns fd from here: closing sock closes it
    except OSError:
        os.close(fd)
        raise
    pin = None
    try:
        if flags & (socket.MSG_TRUNC | socket.MSG_CTRUNC):
            raise Refused(f"recvmsg cut the request short (flags {flags:#x})")
        request = json.loads(message)
        if not isinstance(request, dict):
            raise Refused(f"the request {request!r} is no JSON object")
        inode, sender = request.get("inode"), request.get("pid")
        if not isinstance(inode, int) or not isinstance(sender, int):
            raise Refused(f"the request {request!r} names no inode and pid")
        if sender != peer_pid:
            raise Refused(f"the request names process {sender}, and SO_PEERCRED process {peer_pid}")
        link = f"socket:[{inode}]"
        info = os.fstat(fd)
        if not stat.S_ISSOCK(info.st_mode) or info.st_ino != inode:
            raise Refused(f"the received descriptor {fd} has mode {info.st_mode:o} and inode "
                          f"{info.st_ino}, not those of the socket of inode {inode}")
        received_link = os.readlink(f"/proc/self/fd/{fd}")
        if received_link != link:
            raise Refused(f"the received descriptor {fd} reads {received_link}, not {link}")
        if sock.family != socket.AF_INET or sock.type != socket.SOCK_STREAM:
            raise Refused(f"the received socket is {sock.family!r} {sock.type!r}, not a TCP socket")
        if sock.getsockopt(socket.SOL_SOCKET, socket.SO_ACCEPTCONN) != 1:
            raise Refused("the received socket does not listen")
        address = sock.getsockname()
        if address[0] != "127.0.0.1":
            raise Refused(f"the received socket is bound to {address}, not to a loopback port")

        pin = os.open(f"/proc/self/fd/{fd}", os.O_PATH | os.O_CLOEXEC)
        pin_link = os.readlink(f"/proc/self/fd/{pin}")
        pin_flags = fcntl.fcntl(pin, fcntl.F_GETFL)
        pin_inode = os.fstat(pin).st_ino
        note("pinned", received_fd=fd, pin_fd=pin, pin_link=pin_link, pin_flags=f"{pin_flags:o}",
             pin_inode=pin_inode, address=list(address))
        if pin_link != link or pin_inode != inode or not pin_flags & os.O_PATH:
            raise Refused(f"the O_PATH descriptor {pin} reads {pin_link}, inode {pin_inode}, "
                          f"flags {pin_flags:o}, not {link} with O_PATH")

        sock.close()
        left = holders(link)
        note("closed the received socket", received_fd=fd, holders=left)
        if left != [pin]:
            raise Refused(f"once the received socket closed, this process holds {link} on "
                          f"descriptors {left}, not only on its O_PATH descriptor {pin}")
    except BaseException:
        sock.close()
        if pin is not None:
            os.close(pin)
        raise
    return pin, inode, link, fd, peer_pid


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--socket", required=True,
                        help="the abstract socket's name, without its leading @ or NUL")
    parser.add_argument("--record", required=True, help="the JSON-lines file each step appends to")
    args = parser.parse_args()

    record = open(args.record, "a", encoding="utf-8")

    def note(event, **fields):
        record.write(json.dumps({"event": event, "holder": os.getpid(), **fields}, sort_keys=True) + "\n")
        record.flush()

    def release():
        line = sys.stdin.readline()
        return line.strip() or "end of stdin"

    try:
        server = socket.socket(socket.AF_UNIX, socket.SOCK_SEQPACKET)
        server.bind("\0" + args.socket)
        server.listen(1)
        note("listening", socket="@" + args.socket, ancestors=ancestors())
    except OSError as error:
        note("refused", reason=f"serve @{args.socket}: {error}")
        return 1
    print(f"ready pid={os.getpid()} socket=@{args.socket}", flush=True)

    # Wait for the test's connection, or for a release that comes before any.
    poller = select.poll()
    poller.register(server.fileno(), select.POLLIN)
    poller.register(sys.stdin.fileno(), select.POLLIN)
    if server.fileno() not in dict(poller.poll()):
        note("released", handshake=False, release=release())
        return 3

    conn, _ = server.accept()
    server.close()  # one handshake: a second connection is refused
    pin = None
    try:
        pin, inode, link, received, peer = handshake(conn, note)
        ack = {"pid": os.getpid(), "peer_pid": peer, "received_fd": received, "pin_fd": pin,
               "inode": inode, "link": link}
        message = json.dumps(ack).encode()
        sent = conn.send(message)
        if sent != len(message):
            raise Refused(f"sent {sent} of the acknowledgment's {len(message)} bytes")
        note("acknowledged", ack=ack)
    except Exception as error:  # every failure is recorded, and the test reads no acknowledgment
        if pin is not None:
            os.close(pin)
        note("refused", reason=f"{type(error).__name__}: {error}")
        conn.close()
        note("released", handshake=False, release=release())
        return 1
    conn.close()

    # Keep the O_PATH descriptor until the script releases it, after go test's verdict.
    why = release()
    try:
        pin_link = os.readlink(f"/proc/self/fd/{pin}")
    except OSError as error:
        pin_link = f"unread: {error}"
    rows = tcp_rows(inode)
    note("released", handshake=True, release=why, pin_fd=pin, pin_link=pin_link, tcp_rows=rows)
    os.close(pin)
    if pin_link != link:
        note("refused", reason=f"at release the O_PATH descriptor {pin} reads {pin_link}, not {link}")
        return 1
    if rows:
        note("refused", reason=f"at release the TCP tables still list {link}: {rows}")
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())

#!/usr/bin/env python3
"""Listens on each of a list of ports on each of a list of addresses until SIGTERM or SIGINT.

Usage: hold-ports.py <ready-file> <address>[,<address>...] <port>[,<port>...]

Each socket binds as Docker binds a host port, with SO_REUSEADDR (moby v28.0.4,
libnetwork/drivers/bridge/port_mapping_linux.go:625-631), so this binds exactly where Docker's
bind could succeed; it then listens, and Linux refuses a later bind that shares the address and
port with a listening socket, SO_REUSEADDR or not. Where the bind fails as in use, another socket
already refuses Docker's bind there for the same reason: the port is written as busy, and taken
as soon as that socket lets it go.

<ready-file> gets one line for each address and port, `<address> <port> held` or
`<address> <port> busy`, once every port is held or busy. Any other failure exits 1, naming the
address and port.
"""

import errno
import os
import signal
import socket
import sys

STOP = {signal.SIGTERM, signal.SIGINT}


def bind(address: str, port: int) -> socket.socket | None:
    family = socket.AF_INET6 if ":" in address else socket.AF_INET
    sock = socket.socket(family, socket.SOCK_STREAM)
    sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    if family == socket.AF_INET6:
        # Docker binds [::] with IPV6_V6ONLY, so this holds the IPv6 address alone, as Docker's
        # own binding does; 0.0.0.0 gets its own socket when Docker binds it too.
        sock.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
    try:
        sock.bind((address, port))
        sock.listen()
    except OSError as error:
        sock.close()
        if error.errno == errno.EADDRINUSE:
            return None
        raise
    return sock


def main() -> int:
    ready = sys.argv[1]
    addresses = sys.argv[2].split(",")
    ports = [int(port) for port in sys.argv[3].split(",")]
    signal.pthread_sigmask(signal.SIG_BLOCK, STOP)
    held = []
    busy = []
    lines = []
    for address in addresses:
        for port in ports:
            try:
                sock = bind(address, port)
            except OSError as error:
                print(f"hold-ports: cannot hold {address} port {port}: {error}", file=sys.stderr)
                return 1
            if sock is None:
                busy.append((address, port))
                lines.append(f"{address} {port} busy\n")
            else:
                held.append(sock)
                lines.append(f"{address} {port} held\n")
    with open(ready + ".tmp", "w", encoding="utf-8") as out:
        out.writelines(lines)
    os.rename(ready + ".tmp", ready)
    while busy:
        if signal.sigtimedwait(STOP, 0.05) is not None:
            return 0
        for address, port in list(busy):
            sock = bind(address, port)
            if sock is not None:
                held.append(sock)
                busy.remove((address, port))
                print(f"hold-ports: took {address} port {port} once it was free", file=sys.stderr, flush=True)
    signal.sigwait(STOP)
    return 0


if __name__ == "__main__":
    sys.exit(main())

#!/usr/bin/env python3
"""Hold one target's loopback ports until the caller closes stdin.

The sockets bind without listening. On Linux, a server that sets SO_REUSEADDR
(SeaweedFS's Go listeners and Bun's stub server) can bind and listen beside
the holder. Other binds of port 0 cannot get a held port during startup.

Order: SeaweedFS master, filer, volume, and S3 (HTTP then gRPC for each),
followed by the stub static server.
"""

import socket
import sys


def main():
    sockets = []
    try:
        for _ in range(9):
            listener = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
            sockets.append(listener)
            listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            listener.bind(("127.0.0.1", 0))
        print(*(listener.getsockname()[1] for listener in sockets), flush=True)
        sys.stdin.read(1)
    finally:
        for listener in sockets:
            listener.close()


if __name__ == "__main__":
    main()

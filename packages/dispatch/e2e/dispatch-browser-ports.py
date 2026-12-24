#!/usr/bin/env python3
"""Pick distinct loopback ports for one browser target's servers.

Order: Seaweed master, master gRPC, filer, filer gRPC, volume, volume gRPC,
S3, S3 gRPC, stub static server. All sockets remain bound until every port
is selected. The caller must start its servers immediately; these programs do
not accept inherited listeners, so a bind can still fail after release.
"""

import socket


def main():
    sockets = []
    try:
        for _ in range(9):
            listener = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
            sockets.append(listener)
            listener.bind(("127.0.0.1", 0))
        print(*(listener.getsockname()[1] for listener in sockets))
    finally:
        for listener in sockets:
            listener.close()


if __name__ == "__main__":
    main()

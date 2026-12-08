#!/usr/bin/env python3
"""The origin of the pull request #7766 proof's c-mise fault cases.

    origin.py <payload dir> <plan file> <log file> <port file>

It serves the route the tool-fallback rig's origin serves for a release asset,
`/github/<owner>/<repo>/releases/download/<tag>/<file>`, which is where the CI_TOOLS_GITHUB_BASE
seam (`.github/scripts/ci-tools.sh#ci_tools_github_url`) and install-mise's MISE_URL_REPLACEMENTS
send a github.com release URL, and where the case's stand-in curl sends jdx/mise-action's own
download of mise. The rig's origin serves only the names of .github/ci-tools.yaml's rows and
changes a byte on every GET while its control file names a row; these cases need two things it
does not do: the archive jdx/mise-action fetches (a name no row holds) and a body changed on the
first GET alone. So this origin serves any staged file by its name, as the plan file says, read
again on every request:

  whole           the staged bytes
  zeros           as many zero bytes as the staged file holds: bytes of the right size that do
                  not unpack and are not the pinned ones
  abort           no answer: the connection is reset, as a refused or dropped connection reads
  flip-first-get  the first GET of the name has its last byte changed; every later GET, and every
                  HEAD, is answered as `whole` answers it

A name with no staged file answers 404. Every request is one log line, its method kept apart:
`<METHOD> <path> status=<status> bytes=<bytes sent> served=<what was served>`.
"""

import http.server
import json
import os
import socket
import socketserver
import struct
import sys
import threading
from pathlib import Path

payload, plan_file, log_file, port_file = (Path(argument) for argument in sys.argv[1:5])
lock = threading.Lock()
gets = {}
CHUNK = 64 * 1024


def plan():
    try:
        return json.loads(plan_file.read_text())
    except FileNotFoundError:
        return {}


class Handler(http.server.BaseHTTPRequestHandler):
    def name(self):
        path = self.path.split("?", 1)[0]
        if not path.startswith("/github/"):
            return None
        return path.rsplit("/", 1)[-1]

    def log_line(self, status, count, served):
        with lock, open(log_file, "a") as log:
            log.write(f"{self.command} {self.path.split('?', 1)[0]} status={status} bytes={count} served={served}\n")

    def missing(self):
        body = b"pr7766 origin: no staged file of this name\n"
        self.log_line(404, len(body) if self.command == "GET" else 0, "404")
        self.send_response(404)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if self.command == "GET":
            self.wfile.write(body)

    def abort(self):
        self.log_line(0, 0, "aborted")
        self.connection.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
        self.connection.close()
        self.close_connection = True

    def answer(self, head):
        name = self.name()
        file = payload / name if name else None
        if file is None or not file.is_file():
            self.missing()
            return
        mode = plan().get(name, "whole")
        if mode == "abort":
            self.abort()
            return
        size = file.stat().st_size
        if head:
            self.log_line(200, 0, f"head-of-{mode}")
            self.send_response(200)
            self.send_header("Content-Length", str(size))
            self.send_header("Content-Type", "application/octet-stream")
            self.end_headers()
            return
        served = "whole"
        flip = None
        if mode == "zeros":
            served = "zeros"
        elif mode == "flip-first-get":
            with lock:
                gets[name] = gets.get(name, 0) + 1
                first = gets[name] == 1
            if first:
                served, flip = "flipped", size - 1
        self.log_line(200, size, served)
        self.send_response(200)
        self.send_header("Content-Length", str(size))
        self.send_header("Content-Type", "application/octet-stream")
        self.end_headers()
        sent = 0
        with open(file, "rb") as handle:
            while sent < size:
                chunk = handle.read(min(CHUNK, size - sent))
                if not chunk:
                    break
                if served == "zeros":
                    chunk = bytes(len(chunk))
                elif flip is not None and sent <= flip < sent + len(chunk):
                    chunk = bytearray(chunk)
                    chunk[flip - sent] ^= 0x01
                self.wfile.write(chunk)
                sent += len(chunk)

    def do_GET(self):
        self.answer(head=False)

    def do_HEAD(self):
        self.answer(head=True)

    def log_message(self, *args):
        """The log above is this origin's one record."""


class Origin(socketserver.ThreadingTCPServer):
    allow_reuse_address = True
    daemon_threads = True


with Origin(("127.0.0.1", 0), Handler) as server:
    temporary = f"{port_file}.{os.getpid()}.tmp"
    with open(temporary, "w") as handle:
        handle.write(f"{server.server_address[1]}\n")
    os.replace(temporary, port_file)
    server.serve_forever()

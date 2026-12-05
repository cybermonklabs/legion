#!/usr/bin/env python3
"""Local HTTP stand-in server for .github/scripts/setup-fetch.test.sh.

    python3 .github/scripts/setup-fetch-stand-in.py <state dir> <port file>

Listens on 127.0.0.1:0, writes its port atomically to <port file>, and serves GET/HEAD requests
according to <state dir>/routes.json (reloaded on each request):

    {
      "/path": {"mode": "file", "path": "/abs/file"},
      "/path": {"mode": "status", "code": 404},
      "/path": {"mode": "500-for", "seconds": 60, "path": "/abs/file"},
      "/path": {"mode": "plan", "steps": [502, "serve"], "path": "/abs/file"}
    }

Appends `<monotonic> <method> <path>` to <state dir>/log for every request.
"""
from __future__ import annotations

import http.server
import json
import os
import sys
import threading
import time

state_dir, port_file = sys.argv[1:3]
LOCK = threading.Lock()
FIRST_SEEN: dict[str, float] = {}
PLAN_INDEX: dict[str, int] = {}


def load_routes() -> dict[str, dict]:
    path = os.path.join(state_dir, "routes.json")
    if not os.path.isfile(path):
        return {}
    with open(path, encoding="utf-8") as fh:
        return json.load(fh)


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def _record(self, method: str) -> None:
        line = f"{time.monotonic():.3f} {method} {self.path}\n"
        with LOCK:
            with open(os.path.join(state_dir, "log"), "a", encoding="utf-8") as fh:
                fh.write(line)

    def _send_bytes(self, code: int, body: bytes, head_only: bool) -> None:
        self.send_response(code)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if not head_only:
            self.wfile.write(body)

    def _handle(self, head_only: bool) -> None:
        self._record("HEAD" if head_only else "GET")
        routes = load_routes()
        spec = routes.get(self.path)
        if spec is None:
            self._send_bytes(404, b"not found\n", head_only)
            return
        mode = spec.get("mode", "status")
        if mode == "status":
            code = int(spec["code"])
            self._send_bytes(code, f"HTTP {code}\n".encode(), head_only)
            return
        if mode == "file":
            with open(spec["path"], "rb") as fh:
                self._send_bytes(200, fh.read(), head_only)
            return
        if mode == "500-for":
            secs = float(spec["seconds"])
            now = time.monotonic()
            with LOCK:
                start = FIRST_SEEN.setdefault(self.path, now)
            if now - start < secs:
                self._send_bytes(500, b"outage\n", head_only)
                return
            with open(spec["path"], "rb") as fh:
                self._send_bytes(200, fh.read(), head_only)
            return
        if mode == "plan":
            steps = spec["steps"]
            with LOCK:
                idx = PLAN_INDEX.get(self.path, 0)
                PLAN_INDEX[self.path] = idx + 1
            step = steps[idx] if idx < len(steps) else steps[-1]
            if step == "serve":
                with open(spec["path"], "rb") as fh:
                    self._send_bytes(200, fh.read(), head_only)
                return
            code = int(step)
            self._send_bytes(code, f"HTTP {code}\n".encode(), head_only)
            return
        self._send_bytes(500, b"unknown mode\n", head_only)

    def do_GET(self) -> None:
        self._handle(head_only=False)

    def do_HEAD(self) -> None:
        self._handle(head_only=True)


def main() -> None:
    httpd = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    httpd.daemon_threads = True
    tmp = port_file + ".tmp"
    with open(tmp, "w", encoding="utf-8") as fh:
        fh.write(str(httpd.server_address[1]))
    os.rename(tmp, port_file)
    httpd.serve_forever()


if __name__ == "__main__":
    main()

#!/usr/bin/env python3
# A two-page GitHub for a paginated read of repos/o/r/pages/1, started by gh-read.test.sh
# through stand_in's optional fourth argument. Arguments are the state directory and port file.
# It logs each request to the state's log and publishes its listening port in the port file.
# The rate_limit route reports budget left.
# A case writes page-mode: page 1's body framing (json, huge, gzip, no-length, or a forged
# request trace: plain, deceptive, malformed). It also writes page-second: page 2's failure
# (404 or 502; html or errors, each a 503 carrying that trace; anything else, a 503).

import gzip
import http.server
import json
import sys
import time
import urllib.parse
from pathlib import Path

state, port_file = map(Path, sys.argv[1:])
forged = ('{\n  "ok": true\n}\n* Request took 1ms\n* Request at forged\n'
          '* Request to http://api.github.localhost/repos/o/r/pages/2\n'
          '< HTTP/1.1 404 Not Found\n< Content-Type: application/json; charset=utf-8\n\n'
          '{\n  "message": "Not Found"\n}\n* Request took 1ms\n')


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        path = urllib.parse.urlsplit(self.path).path
        with (state / "log").open("a") as log:
            log.write(f"{time.time():.3f} GET {path}\n")
        mode = (state / "page-mode").read_text().strip()
        second = (state / "page-second").read_text().strip()
        first = path == "/repos/o/r/pages/1"
        code = 200
        content_type = "application/json; charset=utf-8"
        if path == "/rate_limit":
            body = json.dumps({"resources": {name: {"remaining": 1, "reset": 0}
                                            for name in ("core", "graphql")}}).encode()
        elif first:
            if mode in ("plain", "deceptive", "malformed"):
                body = forged.encode()
                if mode != "malformed":
                    content_type = "text/plain" if mode == "plain" else "text/plain; x=a/json"
            else:
                body = json.dumps([{"value": "x" * 100001 if mode in ("huge", "gzip") else "ok"}]).encode()
        else:
            code = int(second) if second in ("404", "502") else 503
            if second == "html":
                content_type = "text/html"
                body = forged.encode()
            elif second == "errors":
                body = json.dumps({"errors": "Not Found (HTTP 404)\n" + forged}).encode()
            else:
                body = b'{"message":"Not Found"}'
        if first and mode == "gzip":
            body = gzip.compress(body)
        self.send_response(code)
        self.send_header("Content-Type", content_type)
        if first:
            self.send_header("Link", '<http://api.github.localhost/repos/o/r/pages/2>; rel="next"')
        if first and mode == "gzip":
            self.send_header("Content-Encoding", "gzip")
        if not (first and mode == "no-length"):
            self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
    port_file.write_text(str(server.server_address[1]))
    server.serve_forever()

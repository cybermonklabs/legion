"""http-server.py <port> <directory>: serves <directory> on the container's loopback at <port>.

It is python3's http.server answering HTTP/1.1, in place of the HTTP/1.0 the module answers by
default, for a probe whose client is Node's fetch: corepack's download of yarn through Node 24's
undici fails on an HTTP/1.0 response, which ends with the connection while the client is paused
(`AssertionError: assert(!this.paused)` in undici's Parser.finish), every time, and passes on an
HTTP/1.1 one. A file's response gives its Content-Length, which HTTP/1.1 needs to keep the
connection.
"""

import functools
import http.server
import sys


class Handler(http.server.SimpleHTTPRequestHandler):
    protocol_version = "HTTP/1.1"


port, directory = int(sys.argv[1]), sys.argv[2]
server = http.server.ThreadingHTTPServer(("127.0.0.1", port), functools.partial(Handler, directory=directory))
server.serve_forever()

"""echo-server.py PORTFILE: a stand-in server on 127.0.0.1 that answers each POST with its body
and, for each NAME=VALUE line of the body, the lines ::VALUE:: and ::warning::P1-window-env-after,
so a value of the step's environment that worked as the stop token would turn commands back on.
It writes its port to PORTFILE and serves until killed."""
import http.server
import sys


class Echo(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        out = [body]
        for line in body.split(b"\n"):
            name, sep, value = line.partition(b"=")
            if sep and value:
                out.append(b"\n::" + value + b"::\n::warning::P1-window-env-after\n")
        data = b"".join(out)
        self.send_response(200)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *args):
        pass


server = http.server.HTTPServer(("127.0.0.1", 0), Echo)
with open(sys.argv[1], "w") as fh:
    fh.write(str(server.server_address[1]))
server.serve_forever()

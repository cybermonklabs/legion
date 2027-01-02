"""A relay in front of the test Keycloak that can hand Dispatch a correctly signed ID token
of another issuer or for another client, to check that Dispatch refuses both.

Usage: python3 token-relay.py <issuer.json> <mode file>

It listens on a port of 127.0.0.1 that the kernel picks, prints one JSON line
{"relay", "issuer", "pid"} and forwards every request to Keycloak with its Host unchanged, so
Keycloak names the relay's address as the issuer. The mode file holds one word, read at each
request: "pass" forwards every request as it is; "issuer" sends the sign-in's authorization
and token requests to the second realm, whose keys and issuer Dispatch does not trust;
"audience" sends them as the second client of the same realm.
"""

import base64
import http.client
import json
import os
import sys
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HOP_BY_HOP = {"connection", "keep-alive", "transfer-encoding", "te", "trailer", "upgrade", "proxy-connection"}


def main() -> None:
    if len(sys.argv) != 3:
        print("usage: python3 token-relay.py <issuer.json> <mode file>", file=sys.stderr)
        sys.exit(2)
    with open(sys.argv[1], encoding="utf-8") as handle:
        issuer = json.load(handle)
    mode_file = sys.argv[2]
    upstream = urllib.parse.urlsplit(issuer["base"])
    realm = issuer["realm"]
    other_realm = issuer["other_issuer"].rsplit("/", 1)[1]
    with open(issuer["other_client_secret_file"], encoding="utf-8") as handle:
        other_secret = handle.read().strip()
    other_basic = "Basic " + base64.b64encode(
        f"{urllib.parse.quote(issuer['other_client_id'], safe='')}:{urllib.parse.quote(other_secret, safe='')}".encode()
    ).decode()
    auth_path = f"/realms/{realm}/protocol/openid-connect/auth"
    token_path = f"/realms/{realm}/protocol/openid-connect/token"

    def token_record(current: str, status: int, data: bytes) -> dict:
        record: dict = {"relay_token": current, "token_status": status}
        try:
            answer = json.loads(data)
        except ValueError:
            return record
        if "error" in answer:
            record["error"] = answer["error"]
        parts = str(answer.get("id_token", "")).split(".")
        if len(parts) != 3:
            return record
        header, claims = (json.loads(base64.urlsafe_b64decode(part + "=" * (-len(part) % 4))) for part in parts[:2])
        record.update(
            kid=header.get("kid"),
            alg=header.get("alg"),
            iss=claims.get("iss"),
            aud=claims.get("aud"),
            azp=claims.get("azp"),
            username=claims.get("cognito:username"),
            groups=claims.get("cognito:groups"),
        )
        return record

    def mode() -> str:
        try:
            with open(mode_file, encoding="utf-8") as handle:
                return handle.read().strip() or "pass"
        except FileNotFoundError:
            return "pass"

    class Relay(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, format: str, *args: object) -> None:
            sys.stderr.write("token-relay: " + (format % args) + "\n")

        def forward(self) -> None:
            length = int(self.headers.get("Content-Length") or 0)
            body = self.rfile.read(length) if length else None
            split = urllib.parse.urlsplit(self.path)
            path, query = split.path, split.query
            headers = {name: value for name, value in self.headers.items() if name.lower() not in HOP_BY_HOP}
            current = mode()
            if current == "issuer" and path in (auth_path, token_path):
                path = path.replace(f"/realms/{realm}/", f"/realms/{other_realm}/", 1)
                self.log_message("issuer swap: %s -> %s", split.path, path)
            elif current == "audience" and path == auth_path:
                fields = urllib.parse.parse_qsl(query, keep_blank_values=True)
                query = urllib.parse.urlencode(
                    [(name, issuer["other_client_id"] if name == "client_id" else value) for name, value in fields]
                )
                self.log_message("audience swap: authorization request for %s", issuer["other_client_id"])
            elif current == "audience" and path == token_path and self.command == "POST":
                headers = {name: value for name, value in headers.items() if name.lower() != "authorization"}
                headers["Authorization"] = other_basic
                self.log_message("audience swap: token request as %s", issuer["other_client_id"])
            target = path + ("?" + query if query else "")
            connection = http.client.HTTPConnection(upstream.hostname, upstream.port, timeout=60)
            try:
                connection.request(self.command, target, body=body, headers=headers)
                answer = connection.getresponse()
                data = answer.read()
            finally:
                connection.close()
            if self.command == "POST" and split.path == token_path:
                print(json.dumps(token_record(current, answer.status, data)), flush=True)
            self.send_response(answer.status, answer.reason)
            for name, value in answer.getheaders():
                if name.lower() not in HOP_BY_HOP and name.lower() != "content-length":
                    self.send_header(name, value)
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        do_GET = forward
        do_POST = forward
        do_PUT = forward
        do_DELETE = forward
        do_HEAD = forward
        do_OPTIONS = forward

    server = ThreadingHTTPServer(("127.0.0.1", 0), Relay)
    port = server.server_address[1]
    print(
        json.dumps({"relay": f"http://127.0.0.1:{port}", "issuer": f"http://127.0.0.1:{port}/realms/{realm}", "pid": os.getpid()}),
        flush=True,
    )
    server.serve_forever()


if __name__ == "__main__":
    main()

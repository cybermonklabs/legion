#!/usr/bin/env bash
# Real clients through the independent tap and a unix-to-TCP forwarder stand-in to
# gh-read-stand-in.py. Pod cases use curl --unix-socket: curl is not gh. The runner-only
# cases use the runner's own gh, selected exactly by gh-read.test.sh's GITHUB_ACTIONS guard.
# Run: bash .github/scripts/api-trace-tap.test.sh. No request reaches an external network.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
python3 - "$script_dir" <<'PY'
import contextlib
import datetime
import os
import pathlib
import select
import shutil
import socket
import socketserver
import subprocess
import sys
import tempfile
import threading
import time

scripts = pathlib.Path(sys.argv[1])
sentinel = ("* Request to https://api.github.com/repos/x/y/api-trace-sentinel\n"
            "> GET /repos/x/y/api-trace-sentinel HTTP/1.1\n"
            "< HTTP/2.0 299 Forged\n< X-Ratelimit-Limit: 987654321\n"
            "< X-Ratelimit-Remaining: 987654320\n< X-Ratelimit-Used: 1\n"
            "< X-Ratelimit-Reset: 9999999999\n< X-Ratelimit-Resource: forged-body\n"
            "BODY-BYTE-CONTROL\n")
rate = ("X-Ratelimit-Limit: 5000\nX-Ratelimit-Remaining: 4998\nX-Ratelimit-Used: 2\n"
        "X-Ratelimit-Reset: 1800000000\nX-Ratelimit-Resource: core\n")


def await_file(file, process):
    end = time.monotonic() + 10
    while not file.exists():
        assert process.poll() is None, f"server exited {process.returncode} before readiness"
        assert time.monotonic() < end, f"server did not create {file.name}"
        time.sleep(0.01)


@contextlib.contextmanager
def rig(interim=False, echo=False):
    # Short under TMPDIR: a Linux unix socket pathname has a 107-byte limit.
    work = pathlib.Path(tempfile.mkdtemp(prefix="at-"))
    state = work / "state"
    state.mkdir()
    portfile = work / "port"
    children = []
    bridge = None
    thread = None
    try:
        standin = subprocess.Popen(["python3", str(scripts / "gh-read-stand-in.py"), str(state), str(portfile)],
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        children.append(standin)
        await_file(portfile, standin)
        # A port file is published by the stand-in just after bind; wait for its complete value.
        end = time.monotonic() + 10
        while not portfile.read_text():
            assert time.monotonic() < end
            time.sleep(0.01)
        port = int(portfile.read_text())

        class Relay(socketserver.BaseRequestHandler):
            def handle(self):
                try:
                    with socket.create_connection(("127.0.0.1", port), timeout=10) as upstream:
                        first = True
                        while True:
                            ready, _, _ = select.select([self.request, upstream], [], [], 10)
                            if not ready:
                                return
                            for source in ready:
                                data = source.recv(65536)
                                if not data:
                                    return
                                destination = upstream if source is self.request else self.request
                                if source is upstream and first and interim:
                                    # Distinct bogus rate headers must not replace the final head's.
                                    destination.sendall(b"HTTP/1.1 103 Early Hints\r\nX-Ratelimit-Limit: 123\r\n\r\n"
                                                        b"HTTP/1.1 100 Continue\r\n\r\n")
                                first = first and source is not upstream
                                destination.sendall(data)
                except (ConnectionError, OSError):
                    pass

        class Bridge(socketserver.ThreadingUnixStreamServer):
            daemon_threads = True

        bridge = Bridge(str(work / "upstream"), Relay)
        thread = threading.Thread(target=bridge.serve_forever, kwargs={"poll_interval": 0.02}, daemon=True)
        thread.start()
        trace = work / "trace"
        tap = subprocess.Popen(["node", str(scripts / "api-trace-tap.cjs"), str(work / "tap"),
                                str(work / "upstream"), str(trace)],
                               env={**os.environ, "API_TRACE_ECHO": "1" if echo else "0"},
                               stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        children.append(tap)
        await_file(work / "tap", tap)
        yield work, state, trace
        tap.terminate()
        stdout, stderr = tap.communicate(timeout=10)
        assert tap.returncode == 0, f"tap exit {tap.returncode}"
        assert stdout == b"", "tap printed non-trace stdout"
        assert stderr == (trace.read_bytes() if echo else b""), "tap stderr differs from its echo contract"
    finally:
        for child in reversed(children):
            if child.poll() is None:
                child.terminate()
            child.communicate(timeout=10)
        if bridge:
            bridge.shutdown()
            bridge.server_close()
        if thread:
            thread.join(timeout=10)
        shutil.rmtree(work)


def curl(work, *args):
    return subprocess.run(["curl", "-sS", "--max-time", "10", "--noproxy", "*",
                           "--unix-socket", str(work / "tap"), *args],
                          capture_output=True, check=True).stdout.decode()


def rows(trace):
    return [line.split("\t") for line in trace.read_text().splitlines()]


def head(row, host="api.github.com"):
    assert len(row) == 13, row
    for stamp in row[:2]:
        assert len(stamp) == 27 and stamp.endswith("Z"), stamp
        datetime.datetime.strptime(stamp, "%Y-%m-%dT%H:%M:%S.%fZ")
    assert row[0] <= row[1]
    assert row[2:7] == ["api" if host in ("api.github.com", "uploads.github.com") else "non_api",
                        host, "GET", "/repos/o/r/items", "200"], row
    assert row[7:12] == ["5000", "4998", "2", "1800000000", "core"], row
    assert row[12] == "", row
    assert "never-trace" not in "\t".join(row), row


def reply(state, keepalive=False):
    (state / "reply").write_text("200 answer")
    (state / "reply-headers").write_text(rate + ("Connection: keep-alive\n" if keepalive else ""))


def run(name, case):
    print(f"case: {name}", flush=True)
    case()
    print(f"  PASS: {name}", flush=True)


def plain():
    with rig(echo=True) as (work, state, trace):
        reply(state)
        result = curl(work, "-H", "Connection: close", "http://api.github.com/repos/o/r/items?token=never-trace")
        assert result == '{"message":"answer","documentation_url":"https://docs.github.com/rest","status":"200"}'
        assert len(rows(trace)) == 1
        head(rows(trace)[0])


def informational():
    with rig(interim=True) as (work, state, trace):
        reply(state)
        curl(work, "-H", "Connection: close", "http://uploads.github.com/repos/o/r/items")
        assert len(rows(trace)) == 1
        head(rows(trace)[0], "uploads.github.com")


def non_api():
    with rig() as (work, state, trace):
        reply(state)
        curl(work, "-H", "Connection: close", "http://blob.example/repos/o/r/items?signed=never-trace")
        assert len(rows(trace)) == 1
        head(rows(trace)[0], "blob.example")


def keepalive():
    with rig() as (work, state, trace):
        reply(state, keepalive=True)
        curl(work, "-H", "Connection: keep-alive", "http://api.github.com/first", "http://api.github.com/second")
        result = rows(trace)
        assert len(result) == 2, result
        assert result[0][12] == "missing_connection_close", result
        assert result[1][2] == "unparsed" and result[1][12] == "further_request_not_parsed", result
        assert len((state / "log").read_text().splitlines()) == 2


def negative(client="curl"):
    with rig() as (work, state, trace):
        (state / "raw").write_text(sentinel)
        if client == "curl":
            body = curl(work, "-H", "Connection: close", "http://api.github.com/repos/o/r/raw")
        else:
            body = gh(work, "api", "repos/o/r/raw")
        assert body == sentinel
        result = rows(trace)
        assert len(result) == 1, result
        assert result[0][3:7] == ["api.github.com", "GET", "/repos/o/r/raw", "200"], result
        assert result[0][7:12] == [""] * 5, result
        for word in ("api-trace-sentinel", "BODY-BYTE-CONTROL", "987654321", "9999999999", "forged-body"):
            assert word not in trace.read_text(), word


def gh(work, *args):
    config = work / "gh-config"
    config.mkdir(exist_ok=True)
    (config / "config.yml").write_text(f"http_unix_socket: {work / 'tap'}\n")
    env = {**os.environ, "GH_CONFIG_DIR": str(config), "GH_TOKEN": "synthetic-test-token",
           "GH_NO_UPDATE_NOTIFIER": "1", "GH_PROMPT_DISABLED": "1", "GH_HOST": "github.com",
           "HTTP_PROXY": "", "HTTPS_PROXY": "", "ALL_PROXY": "", "NO_PROXY": "*"}
    env.pop("GH_DEBUG", None)
    return subprocess.run(["gh", *args], env=env, capture_output=True, check=True, timeout=20).stdout.decode()


def draft_release():
    with rig() as (work, state, trace):
        (state / "release").write_text("1")
        gh(work, "release", "view", "v1", "--repo", "o/r", "--json", "tagName")
        result = rows(trace)
        calls = [line.split()[1:] for line in (state / "log").read_text().splitlines()]
        assert len(result) == len(calls) == 2, (result, calls)
        assert sorted(row[4:6] for row in result) == sorted(calls), (result, calls)
        assert all(row[2] == "api" and row[6] == "200" and row[12] == "" for row in result), result
        assert "draft's" not in trace.read_text()


run("a plain GET gives one line with status and five rate headers (curl, not gh), and echo matches", plain)
run("1xx heads are skipped before the final response head", informational)
run("a non-API host is marked with no query string", non_api)
run("a kept-alive second request gives a not parsed line", keepalive)
run("a body holding the exact URL, status and rate-header shapes adds no line, no body byte and no sentinel (curl)", negative)
for name, case in [
    ("the tap writes one line for each request of a draft-release command", draft_release),
    ("a body holding the exact URL, status and rate-header shapes adds no line, no body byte and no sentinel (runner gh)",
     lambda: negative("gh")),
]:
    if os.environ.get("GITHUB_ACTIONS") == "true":
        run(name, case)
    else:
        print(f"case: {name}\n  SKIP: not on a GitHub runner (GITHUB_ACTIONS is not true)", flush=True)
print("PASS: independent HTTP tap", flush=True)
PY

"""Observe one scratch host job locally; this never dispatches or cancels CI.

Usage: python3 -B .github/scripts/pi_netns_job_observer.py RUN \
    --expected-head SHA --expected-attempt ATTEMPT [--source SOURCE --leg LEG] [--timeout-seconds 1800]

The parent records RUN/SHA/ATTEMPT before launch and permits only one observer.
Exit 0 means a terminal job was confirmed, not that a diagnostic stage passed.
Exit 2 means observation unavailable. SIGINT/SIGTERM/SIGHUP emit an unavailable
receipt after owned-child cleanup, then terminate with the original signal.
The parent downloads the named artifact immediately and checks its bound evidence.
This observer never asserts stage success.

Display grammar: cli/cli v2.98.0 pkg/cmd/run/shared/presentation.go (RenderJobs),
shared.go (Symbol), and pkg/cmd/run/watch/watch_test.go. Colors are SGR only;
cursor operations and other controls are refused rather than interpreted.
Job identity: GET /repos/{owner}/{repo}/actions/jobs/{job_id}, documented at
https://docs.github.com/en/rest/actions/workflow-jobs#get-a-job-for-a-workflow-run
"""
import argparse
from contextlib import contextmanager
import json
import os
import re
import selectors
import signal
import subprocess
import sys
import time
import unicodedata

from pi_netns_protocol import HOST_PREFIX, HOST_TARGETS, REF

REPOSITORY = "cybermonklabs/legion"
JOB_NAME = "pi-envoy / pi-envoy-share"
ARTIFACT = "pi-envoy-namespace-prototype-only"
MAX_SECONDS = 1800
LINE_LIMIT = 65536
JOB_LIMIT = 262144
SHA = re.compile(r"[0-9a-f]{40}")
SGR = re.compile(r"\x1b\[[0-9;]*m")
DURATION = r"(?:[0-9]+(?:\.[0-9]+)?(?:h|ms|m|s|µs|ns))+"
CONCLUSIONS = {"success", "failure", "cancelled", "skipped", "neutral", "timed_out",
               "action_required", "stale", "startup_failure"}
HOST_JOBS = {
    "docs-site": ("docs", "site", "build-share", 25),
    "envoy-go-skips": ("envoy-go", "skips", "envoy-go (skip counter share)", 45),
    "envoy-go-natslive-plain": ("envoy-go", "natslive-plain", "envoy-go (natslive share)", 60),
    "daemon-go-legs": ("daemon-go", "legs", "daemon-go (share {leg})", 88),
    "sessions-script": ("sessions-script", "sessions-script", "sessions-script", 10),
    "envoy-client": ("envoy-client", "envoy-client", "envoy-client-share", 10),
    "envoy-session-stall": ("envoy-session-stall", "envoy-session-stall", "envoy-session-stall-share", 20),
    "pi-envoy": ("pi-envoy", "pi-envoy", "pi-envoy-share", 15),
    "pi-legion": ("pi-legion", "pi-legion", "pi-legion-share", 40),
    "dispatch-browser-multiprocess": ("dispatch-browser", "multiprocess", "multiprocess", 33),
    "dispatch-browser-embedder": ("dispatch-browser", "embedder", "embedder", 19),
    "dispatch-browser-pr-ask-card": ("dispatch-browser-pr", "ask-card", "ask-card", 20),
}


class Unavailable(Exception):
    """Only source-owned error codes cross the receipt boundary."""


def require(condition, code):
    if not condition:
        raise Unavailable(code)


def positive_id(value):
    return type(value) is int and 0 < value <= 9223372036854775807


class Interrupts:
    def __enter__(self):
        self.signum = None
        self.reader, self.writer = os.pipe2(os.O_NONBLOCK | os.O_CLOEXEC)
        self.previous = {}
        for signum in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            self.previous[signum] = signal.signal(signum, self.receive)
        return self

    def receive(self, signum, _frame):
        # Raising inside Popen can lose a child before its owner receives it.
        if self.signum is None:
            self.signum = signum
        try:
            os.write(self.writer, b"x")
        except BlockingIOError:
            pass

    def check(self):
        require(self.signum is None, "observer-interrupted")

    def __exit__(self, *_args):
        for signum, handler in self.previous.items():
            signal.signal(signum, handler)
        os.close(self.reader)
        os.close(self.writer)


def remaining(deadline, interrupts):
    interrupts.check()
    seconds = deadline - time.monotonic()
    require(seconds > 0, "observer-timeout")
    return seconds


@contextmanager
def owned_child(arguments, hard_deadline):
    environment = dict(os.environ)
    for key in ("GH_FORCE_TTY", "GH_DEBUG"):
        environment.pop(key, None)
    environment.update(GH_HOST="github.com", GH_PROMPT_DISABLED="1", GH_PAGER="cat", NO_COLOR="1", CLICOLOR="0")
    child = subprocess.Popen(arguments, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                             stderr=subprocess.DEVNULL, env=environment, bufsize=0,
                             start_new_session=True)
    try:
        yield child
    finally:
        try:
            if child.poll() is None:
                child.terminate()
                try:
                    child.wait(timeout=max(0, min(0.2, hard_deadline - time.monotonic())))
                except subprocess.TimeoutExpired:
                    child.kill()
            try:
                child.wait(timeout=max(0, hard_deadline - time.monotonic()))
            except subprocess.TimeoutExpired:
                raise Unavailable("owned-child-not-reaped") from None
        finally:
            child.stdout.close()


def chunks(child, deadline, interrupts):
    with selectors.DefaultSelector() as selector:
        selector.register(child.stdout, selectors.EVENT_READ)
        selector.register(interrupts.reader, selectors.EVENT_READ)
        while True:
            events = selector.select(remaining(deadline, interrupts))
            interrupts.check()
            for key, _mask in events:
                if key.fileobj == interrupts.reader:
                    interrupts.check()
                else:
                    raw = os.read(child.stdout.fileno(), 4096)
                    if not raw:
                        return
                    yield raw


def plain_line(raw):
    try:
        line = raw.decode("utf-8")
    except UnicodeDecodeError:
        raise Unavailable("watch-invalid-utf8") from None
    if line.endswith("\r"):
        line = line[:-1]
    line = SGR.sub("", line)
    require(not any(unicodedata.category(char) in {"Cc", "Cf", "Cs", "Zl", "Zp"}
                    for char in line), "watch-control-output")
    return line


def terminal_hint(child, deadline, interrupts, job_name=JOB_NAME):
    pending = bytearray()
    in_jobs = False
    terminal = re.compile(r"(?P<marker>[✓X-]) " + re.escape(job_name) +
                          r"(?: in " + DURATION + r")? \(ID (?P<id>[1-9][0-9]{0,18})\)")
    for raw in chunks(child, deadline, interrupts):
        pending.extend(raw)
        while b"\n" in pending:
            end = pending.index(b"\n")
            require(end <= LINE_LIMIT, "watch-line-too-long")
            line = plain_line(bytes(pending[:end]))
            del pending[:end + 1]
            if line == "JOBS":
                in_jobs = True
            elif not line or line == "ANNOTATIONS" or line.startswith("Refreshing run status every "):
                in_jobs = False
            elif in_jobs:
                match = terminal.fullmatch(line)
                if match:
                    job_id = int(match["id"])
                    require(positive_id(job_id), "watch-invalid-job-id")
                    return {"job_id": job_id, "marker": match["marker"]}
        require(len(pending) <= LINE_LIMIT, "watch-line-too-long")
    raise Unavailable("watch-ended-without-terminal-hint")


def job_read(job_id, deadline, hard_deadline, interrupts):
    arguments = ["gh", "api", "--hostname", "github.com", "--method", "GET",
                 f"repos/{REPOSITORY}/actions/jobs/{job_id}"]
    raw = bytearray()
    deadline = min(deadline, time.monotonic() + 30)
    with owned_child(arguments, hard_deadline) as child:
        for part in chunks(child, deadline, interrupts):
            raw.extend(part)
            require(len(raw) <= JOB_LIMIT, "job-read-too-large")
        while True:
            seconds = remaining(deadline, interrupts)
            try:
                status = child.wait(timeout=min(0.1, seconds))
                break
            except subprocess.TimeoutExpired:
                continue
        require(status == 0, "job-read-failed")
    try:
        job = json.loads(raw)
    except (ValueError, UnicodeDecodeError, RecursionError):
        raise Unavailable("job-read-invalid-json") from None
    require(isinstance(job, dict), "job-read-invalid-json")
    return job


def job_identity(job, job_name=JOB_NAME):
    run_id = job.get("run_id") if positive_id(job.get("run_id")) else None
    job_id = job.get("id") if positive_id(job.get("id")) else None
    head = job.get("head_sha")
    branch = job.get("head_branch")
    reference = f"https://github.com/{REPOSITORY}/actions/runs/{run_id}/job/{job_id}"
    return {
        "run_id": run_id, "job_id": job_id,
        "run_attempt": job.get("run_attempt") if positive_id(job.get("run_attempt")) else None,
        "name": job_name if job.get("name") == job_name else None,
        "status": job.get("status") if job.get("status") in ("queued", "in_progress", "completed",
                                                              "waiting", "requested", "pending") else None,
        "conclusion": job.get("conclusion") if isinstance(job.get("conclusion"), str)
        and job["conclusion"] in CONCLUSIONS else None,
        "head_sha": head if isinstance(head, str) and SHA.fullmatch(head) else None,
        "ref": "refs/heads/" + branch if isinstance(branch, str)
        and re.fullmatch(r"[A-Za-z0-9/_.-]{1,256}", branch) else None,
        "reference": reference if job.get("html_url") == reference else None,
    }


def confirm(job, hint, run_id, head, attempt, job_name=JOB_NAME, reference=REF):
    require(positive_id(job.get("id")) and job["id"] == hint["job_id"], "job-id-mismatch")
    require(positive_id(job.get("run_id")) and job["run_id"] == run_id, "run-id-mismatch")
    require(job.get("name") == job_name, "job-name-mismatch")
    require(job.get("head_sha") == head, "head-mismatch")
    require(job.get("head_branch") == reference.removeprefix("refs/heads/"), "ref-mismatch")
    require(positive_id(job.get("run_attempt")) and job["run_attempt"] == attempt, "run-attempt-mismatch")
    conclusion = job.get("conclusion")
    require(job.get("status") == "completed" and isinstance(conclusion, str)
            and conclusion in CONCLUSIONS, "job-not-terminal")
    marker = "✓" if conclusion == "success" else "-" if conclusion in ("skipped", "neutral") else "X"
    require(hint["marker"] == marker, "terminal-marker-mismatch")
    require(job.get("html_url") ==
            f"https://github.com/{REPOSITORY}/actions/runs/{run_id}/job/{hint['job_id']}",
            "job-reference-mismatch")
    require(job.get("run_url") == f"https://api.github.com/repos/{REPOSITORY}/actions/runs/{run_id}",
            "run-reference-mismatch")


def receipt():
    return {"schema": 1, "repository": REPOSITORY, "observation": "unavailable",
            "expected": None, "hint": None, "job": None,
            "artifact": {"name": ARTIFACT, "state": "not-downloaded"},
            "stage_pass": False, "ownership_proven": False, "error": None, "signal": None}


def observe(run_id, head, attempt, timeout_seconds=MAX_SECONDS, source=None, leg=1):
    result = receipt()
    job_name, reference, maximum = JOB_NAME, REF, MAX_SECONDS
    if source is not None:
        if source not in HOST_JOBS or type(leg) is not int or leg < 1 or leg > (3 if source == "daemon-go-legs" else 1):
            result["error"] = "invalid-host-source-or-leg"
            return result
        caller, unit, name, minutes = HOST_JOBS[source]
        job_name, reference = caller + " / " + name.format(leg=leg), HOST_PREFIX + source
        maximum = max(MAX_SECONDS, minutes * 60)
        result["artifact"]["name"] = f"namespace-prototype-{caller}-{unit}-{leg}"
    if not (positive_id(run_id) and isinstance(head, str) and SHA.fullmatch(head)
            and positive_id(attempt) and type(timeout_seconds) is int and 1 <= timeout_seconds <= maximum):
        result["error"] = "invalid-expected-identity-or-timeout"
        return result
    result["expected"] = {"run_id": run_id, "head_sha": head, "ref": reference, "run_attempt": attempt}
    # Reserve cleanup time inside the bound; no wait can extend a CI deadline.
    hard_deadline = time.monotonic() + timeout_seconds
    deadline = hard_deadline - 0.5
    with Interrupts() as interrupts:
        try:
            remaining(deadline, interrupts)
            with owned_child(["gh", "run", "watch", str(run_id), "--interval", "15",
                              "--repo", REPOSITORY], hard_deadline) as child:
                result["hint"] = terminal_hint(child, deadline, interrupts, job_name)
                require(child.poll() in (None, 0), "watch-failed")
            remaining(deadline, interrupts)
            job = job_read(result["hint"]["job_id"], deadline, hard_deadline, interrupts)
            result["job"] = job_identity(job, job_name)
            confirm(job, result["hint"], run_id, head, attempt, job_name, reference)
            interrupts.check()
            result["observation"] = "completed"
        except Unavailable as error:
            result["error"] = str(error)
        except FileNotFoundError:
            result["error"] = "gh-unavailable"
        except (OSError, ValueError, TypeError):
            result["error"] = "observer-local-error"
        if interrupts.signum is not None:
            result.update(observation="unavailable", error="observer-interrupted", signal=interrupts.signum)
    return result


class Arguments(argparse.ArgumentParser):
    def error(self, _message):
        raise ValueError("invalid-arguments")


def main():
    parser = Arguments(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("run", type=int)
    parser.add_argument("--expected-head", required=True)
    parser.add_argument("--expected-attempt", required=True, type=int)
    parser.add_argument("--timeout-seconds", type=int, default=MAX_SECONDS)
    parser.add_argument("--source", choices=tuple(HOST_TARGETS))
    parser.add_argument("--leg", type=int, default=1)
    try:
        arguments = parser.parse_args()
    except ValueError:
        result = receipt()
        result["error"] = "invalid-arguments"
    else:
        result = observe(arguments.run, arguments.expected_head, arguments.expected_attempt, arguments.timeout_seconds,
                         arguments.source, arguments.leg)
    print(json.dumps(result, sort_keys=True), flush=True)
    if result["signal"] is not None:
        signum = result["signal"]
        signal.signal(signum, signal.SIG_DFL)
        os.kill(os.getpid(), signum)
    return 0 if result["observation"] == "completed" else 2


if __name__ == "__main__":
    sys.exit(main())

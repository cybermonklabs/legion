#!/usr/bin/env python3
"""Stop a re-run of a CI job from building again after its build ran out of time.

.github/actions/rerun-gate runs this before a job's setup. On a run's first attempt it does nothing.
On a re-run it finds this job's newest earlier attempt whose "Build and test" step passed or failed,
and reads that step's own log. When the step ended at its time budget, this attempt stops before it
builds. Any other failure is re-run as before.

The step ran out of time when the runner's closing line, the last exit line, says that it exited 124. ci_bazel_exit in
ci-build-and-test.sh ends the step with 124 after the budget ended a Bazel command or left one no time,
and with the status of the failure otherwise, so no text that a test or Bazel prints can make a step
look expired. A script from before ci_bazel_exit gave 124 only when the budget ended its first failed
command, so its other expiries still re-run. The step also ran out of time when GitHub stopped "Build
and test" at its own timeout, with no exit code, after the whole budget that ci_bazel_prepare in the
step's script sets and GitHub shows at the step's start. The duration alone is not evidence: a build
can fail on a test a few seconds before its budget.

A re-run still builds when the time may have gone to a failure outside the build: ci_bazel_exit keeps
the status of a command that ended with one of Bazel's codes for such a failure, GitHub says that the
runner was shutting down, or, before the budget ran out, a line reports a remote service failure,
Bazel's server dying or a full disk. In a step that exited 124, the last line about the budget is
timeout's, which ci-build-and-test.sh prints after Bazel has exited, or its own budget line; what
follows it, such as the failed-target recorder's errors, is not Bazel's, and no line that a test prints
can come after it. GitHub's timeout comes with no such line, so then every line counts.
A failed test's own output, which Bazel copies between its "Test output for" line and a line of 80 "=",
is not Bazel's; when Bazel stopped before it closed that output, the lines after its start count. So a
test's text can make a re-run build, but it cannot make a step that did not run out of time look
expired. A lost runner leaves no closing line, so its re-run builds as UNKNOWN. A runner that is only
slow leaves no mark, so its re-run is stopped like a slow build's. When this cannot read what it needs,
it says UNKNOWN and the re-run builds.
"""

import json
import os
import re
import signal
import sys
import urllib.request
from datetime import datetime
from typing import NamedTuple

BUILD = "Build and test"
DEADLINE = 120  # seconds for every read together
STAMP = re.compile(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z")
CLOSED = re.compile(r"##\[error\]Process completed with exit code (\d+)\.")
TIMED_OUT = re.compile(r"##\[error\]The action '(.*)' has timed out after \d+ minutes\.")
CANCELED = "##[error]The operation was canceled."
HEADER_END = "##[endgroup]"
PREPARE = re.compile(r"\bci_bazel_prepare (\d+)\b")
# Lines in which Bazel reports a failure outside the build: of the remote services (whose token can also run out),
# of its own server, or of the runner's disk.
INFRA_LINE = re.compile(r"^(?:WARNING|ERROR): .*(?:Remote Cache:|remote execution capabilities|Remote Execution"
                        r"|Found transient remote cache error|do not exist remotely|(?<!\S)(?:"
                        r"UNAVAILABLE|DEADLINE_EXCEEDED|RESOURCE_EXHAUSTED|UNAUTHENTICATED|PERMISSION_DENIED):(?:\s|$))"
                        r"|^Server terminated abruptly|No space left on device")
# The lines that ci-build-and-test.sh prints after the budget ended a Bazel command: timeout's, then its own, except
# after tests that the budget stopped.
BUDGET_ENDED = re.compile(r"timeout: sending signal \w+ to command .bash.|##\[error\]Bazel build budget expired .*")
# GitHub's line when the runner stops a step because the runner itself is shutting down.
SHUTDOWN = re.compile(r"##\[error\]The runner has received a shutdown signal\b.*")
# Bazel copies a failed test's own log between these lines; that text is the test's, not Bazel's. The end is
# 80 "=", and a test's own lines of "=" (unittest prints 70) do not end it.
TEST_OUTPUT, TEST_OUTPUT_END = "==================== Test output for ", re.compile(r"={80}")
COLOR = re.compile(r"\x1b\[[0-9;]*[A-Za-z]")


class Verdict(NamedTuple):
    stop: bool
    message: str


class Ending(NamedTuple):
    expired: bool  # the budget ended the step, and nothing shows an infrastructure failure
    why: str = ""  # how the budget ended it, or the infrastructure failure that lets a re-run build


class Unreadable(Exception):
    """The log does not show how the step ended."""


def texts(log):
    """The log's lines without GitHub's timestamps, and without blank lines."""
    lines = []
    for line in log.lstrip("\ufeff").splitlines():
        stamp, _, text = line.partition(" ")
        text = COLOR.sub("", text if STAMP.fullmatch(stamp) else line)
        if text.strip():
            lines.append(text.rstrip())
    return lines


def ending(log, seconds=None):
    """Whether the budget ended the step whose own log this is, from its log and how long it ran."""
    lines = texts(log)
    closing = []
    while lines and (CLOSED.fullmatch(lines[-1]) or TIMED_OUT.fullmatch(lines[-1]) or lines[-1] == CANCELED):
        closing.insert(0, lines.pop())
    if not closing:
        raise Unreadable("its log has no closing line from the runner")
    header = lines.index(HEADER_END) + 1 if HEADER_END in lines else 0
    budget = next((int(match.group(1)) for match in map(PREPARE.search, lines[:header]) if match), None)
    how = expiry(closing, seconds, budget)
    if not how:
        return Ending(False)
    output = bazels(lines[header:])
    if any(SHUTDOWN.fullmatch(line) for line in output):
        return Ending(False, "the runner was shutting down")
    failure = next((line for line in before_the_stop(output, closing) if INFRA_LINE.search(line)), None)
    if failure:
        return Ending(False, f'its log shows a failure outside the build: "{failure[:200]}"')
    return Ending(True, how)


def before_the_stop(output, closing):
    """Bazel's lines from before the budget stopped it. After exit 124, ci-build-and-test.sh printed its last budget
    line once Bazel had exited. GitHub's timeout comes with no such line, and a test's output can print one."""
    if not any(map(CLOSED.fullmatch, closing)):
        return output
    ends = [index for index, line in enumerate(output) if BUDGET_ENDED.fullmatch(line)]
    return output[:ends[-1]] if ends else output


def bazels(lines):
    """The lines outside a failed test's own output. The lines of an output that Bazel did not close count."""
    kept, inside = [], None
    for line in lines:
        if inside is not None:
            if TEST_OUTPUT_END.fullmatch(line):
                inside = None
            else:
                inside.append(line)
        elif line.startswith(TEST_OUTPUT):
            inside = []
        else:
            kept.append(line)
    return kept + (inside or [])


def expiry(closing, seconds, budget):
    """How the budget ended the step, or None, from the runner's closing lines and how long the step ran."""
    codes = [int(match.group(1)) for match in map(CLOSED.fullmatch, closing) if match]
    if codes[-1:] == [124]:
        return "exit 124, which the step's script gives only after its build budget ran out"
    if (not codes and seconds is not None and budget is not None and seconds >= budget - 1
            and any(match and match.group(1) == BUILD for match in map(TIMED_OUT.fullmatch, closing))):
        return f"GitHub's timeout for the step, at the end of its {budget} s budget"
    return None


def at(stamp):
    return datetime.fromisoformat(stamp.replace("Z", "+00:00"))


def seconds_of(step):
    try:
        return round((at(step["completed_at"]) - at(step["started_at"])).total_seconds())
    except (KeyError, TypeError, ValueError, AttributeError):
        return None


def route(event, workflow):
    if workflow == "Full CI":
        then = ("Build this head on the build service, which fills the remote cache, or split the pull request. "
                "Then start a new Full CI run for it.")
    elif event == "pull_request":
        then = ("Build this head on the build service, which fills the remote cache, or split the pull request. "
                "Then push, or close and reopen the pull request, for a new run.")
    else:
        then = "Build this commit on the build service, which fills the remote cache. The next push starts a new run."
    return f"A re-run with nothing changed has the same budget, so this attempt does not build. Instead: {then} (CONTRIBUTING.md)"


def decide(jobs, attempt, runner, read_log, judge=ending, event="pull_request", workflow="CI"):
    """Whether this attempt of the job on `runner` must not build, from all of the run's jobs."""
    own = [job for job in jobs if job.get("run_attempt") == attempt and job.get("runner_name") == runner
           and job.get("status") == "in_progress"]
    if len(own) != 1:
        return unknown(f"{len(own)} jobs of attempt {attempt} run on runner {runner!r}, not 1")
    name = own[0].get("name")
    earlier = sorted((job for job in jobs if job.get("name") == name and isinstance(job.get("run_attempt"), int)
                      and job["run_attempt"] < attempt), key=lambda job: job["run_attempt"], reverse=True)
    for job in earlier:
        step = next((step for step in job.get("steps") or [] if step.get("name") == BUILD), None)
        if step is None or step.get("conclusion") not in ("success", "failure"):
            continue
        before = f'Attempt {job["run_attempt"]} of {name}'
        if step["conclusion"] == "success":
            return Verdict(False, f'{before} passed "{BUILD}". This re-run builds as usual.')
        seconds = seconds_of(step)
        took = "" if seconds is None else f" at {seconds} s"
        try:
            ended = judge(read_log(job["id"], step["number"]), seconds)
        except Exception as error:  # noqa: BLE001 - a failed read must not block a re-run
            return unknown(f'the log of "{BUILD}" in {before} could not be judged ({error})')
        if ended.expired:
            return Verdict(True, f'::error title=Expired build not repeated::{before} stopped at its build budget: '
                                 f'"{BUILD}" ended{took} with {ended.why} ({job.get("html_url")}). {route(event, workflow)}')
        if ended.why:
            return Verdict(False, f'{before} ran out of time in "{BUILD}"{took}, but {ended.why}, so the time may '
                                  'have gone to that failure. This re-run builds as usual.')
        return Verdict(False, f'{before} failed in "{BUILD}"{took}, and its log does not show that its build budget '
                              'ended it. This re-run builds as usual.')
    return Verdict(False, f'No earlier attempt of {name} ran "{BUILD}". This re-run builds as usual.')


def unknown(what):
    return Verdict(False, f"::warning::UNKNOWN: {what}. This step cannot tell whether the last build "
                          "ran out of time, so this re-run builds as usual.")


def request(url, token):
    sent = urllib.request.Request(url, headers={"Accept": "application/vnd.github+json",
                                                "X-GitHub-Api-Version": "2022-11-28"})
    # A log route redirects to storage, which must not receive the token.
    sent.add_unredirected_header("Authorization", f"Bearer {token}")
    return sent


def reader(env, opener=urllib.request.urlopen):
    api, token = env.get("GITHUB_API_URL") or "https://api.github.com", env.get("GH_TOKEN", "")

    def get(path):
        url = api + path if path.startswith("/") else path
        if not url.startswith(api + "/"):
            raise ValueError(f"{url} is not on {api}")
        with opener(request(url, token), timeout=30) as answer:
            return answer.read(), answer.headers.get("Link", "")
    return get


def run_jobs(get, repository, run):
    jobs, path = [], f"/repos/{repository}/actions/runs/{run}/jobs?filter=all&per_page=100"
    while path:
        body, link = get(path)
        jobs += json.loads(body)["jobs"]
        path = next((part.split(";")[0].strip(" <>") for part in link.split(",") if 'rel="next"' in part), "")
    return jobs


def main(env, get, deadline=DEADLINE):
    attempt = env.get("GITHUB_RUN_ATTEMPT") or "1"
    if attempt == "1":
        print("This is the run's first attempt, so no earlier build can have run out of time.")
        return 0

    def late(*_):
        raise TimeoutError(f"GitHub did not answer within {deadline} s")
    previous = signal.signal(signal.SIGALRM, late)
    signal.alarm(deadline)
    try:
        repository, run = env["GITHUB_REPOSITORY"], env["GITHUB_RUN_ID"]
        try:
            jobs = run_jobs(get, repository, run)
        except Exception as error:  # noqa: BLE001 - a failed read must not block a re-run
            verdict = unknown(f"the jobs of run {run} could not be read ({error})")
        else:
            verdict = decide(jobs, int(attempt), env.get("RUNNER_NAME", ""),
                             lambda job, step: get(f"/repos/{repository}/actions/jobs/{job}/steps/{step}/logs")[0]
                             .decode(errors="replace"), event=env.get("GITHUB_EVENT_NAME", ""),
                             workflow=env.get("GITHUB_WORKFLOW", ""))
    except Exception as error:  # noqa: BLE001 - a fault here must not block a re-run
        verdict = unknown(f"this step failed ({error!r})")
    finally:
        signal.alarm(0)
        signal.signal(signal.SIGALRM, previous)
    print(verdict.message)
    return 1 if verdict.stop else 0


if __name__ == "__main__":
    sys.exit(main(os.environ, reader(os.environ)))

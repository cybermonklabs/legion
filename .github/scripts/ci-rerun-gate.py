#!/usr/bin/env python3
"""Stop a re-run of a CI job from building again after its build ran out of time.

.github/actions/rerun-gate runs this before a job's setup. On a run's first attempt it does nothing.
On a re-run it finds this job's newest earlier attempt whose "Build and test" step started. When that
step failed, it reads the step's own log, and when the step ended at its time budget, this attempt
stops before it builds. A step that passed, or that a cancel left cancelled or unfinished, lets this
attempt build. A step that was skipped, or never started, built nothing, so it is passed over.

While STOPS below is False, this only reports: an expiry gets a warning that names it, and the re-run
builds. Review after review of this gate found log lines that it misread, so the verdicts on a day of
real re-runs, beside the results of those re-runs, decide which lines count before it stops a re-run.

The step ran out of time when the runner's exit line, the last line of the log, says that it exited
124. ci_bazel_exit in ci-build-and-test.sh ends the step with 124 after the budget ended a Bazel
command or left one no time, and with the status of the failure otherwise, so no text that a test or
Bazel prints can make a step look expired. A script from before ci_bazel_exit gave 124 only when the
budget ended its first failed command, so its other expiries still re-run. The step also ran out of
time when GitHub stopped "Build and test" at its own timeout, with no exit code as the last line,
after the whole budget that ci_bazel_prepare in the step's script sets and GitHub shows at the
step's start. An exit line before GitHub's timeout is an action's output. The duration alone is not
evidence: a build can fail on a test a few seconds before its budget.

A re-run also builds when Bazel's last test summary says that every test passed: the budget then ended
the build after the tests, and a re-run takes their results from the cache. A test that prints such
a summary can only make a re-run build.

A re-run still builds when the time may have gone to a failure outside the build: ci_bazel_exit keeps
the status of a command that ended with one of Bazel's codes for such a failure, GitHub says that the
runner was shutting down, or, before the budget ran out, a line reports a remote service failure, a
failed download other than a missing mirror file or a 404, Bazel's server dying, a full disk or the
disk-floor watcher's stop. In a step that exited 124, the last line about the budget is timeout's,
which ci-build-and-test.sh prints after Bazel has exited, or its own budget line; what follows it,
such as the failed-target recorder's errors, is not Bazel's, and no line that a test prints can come
after it. GitHub's timeout comes with no such line, and the last one may be a test's, so then every
line counts. Lines count wherever they are, also in a failed test's output, since GitHub can put
Bazel's stderr among its stdout lines. So a test's text, or the recorder's errors after GitHub's
timeout, can make a re-run build, but they cannot make a step that did not run out of time look
expired. A lost runner leaves no closing line, so its re-run builds as UNKNOWN. A runner that is only
slow leaves no mark, so its re-run is stopped like a slow build's. When this cannot read what it
needs, it says UNKNOWN and the re-run builds.
"""

import json
import os
import re
import sys
import threading
import urllib.request
from datetime import datetime
from typing import NamedTuple

BUILD = "Build and test"
DEADLINE = 120  # seconds for every read together
# Whether an expiry fails this step, so that the re-run does not build. While it is False, the step only reports.
STOPS = False
STOPPED = "::error title=Expired build not repeated::"
# GitHub splits an annotation's properties at each comma, so a title has none.
REPORTED = "::warning title=Expired build not stopped (report only)::"
STAMP = re.compile(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z")
CLOSED = re.compile(r"##\[error\]Process completed with exit code (\d+)\.")
# The text that the runner writes in place of a mask's match. A test's output can register a mask: the runner reads
# workflow commands in Bazel's stdout, where a failed test's output is. A mask that matches any part of the runner's
# closing lines, such as "24" in "124" or "Build" in the step's name, leaves the exit unknown, so the re-run builds.
MASK = "***"
TIMED_OUT = re.compile(r"##\[error\]The action '(.*)' has timed out after \d+ minutes\.")
CANCELED = "##[error]The operation was canceled."
HEADER_END = "##[endgroup]"
# The step's call that starts the budget, as the runner echoes the script's lines before the header ends (in cyan). A
# comment or other text that names the call is not the call.
PREPARE = re.compile(r"(?:\x1b\[36;1m)?\s*(?:\w+=\S*\s+)*ci_bazel_prepare (\d+)\s*(?:\x1b\[0m)?")
# Lines that report a failure outside the build: of the remote services (whose token can also run out), of a download
# (Bazel warns on each URL that a download failed on, and its forms are many), of Bazel's own server, or of the
# runner's disk, in Bazel's words or the lowercase ones of Go and the kernel. Bazel 8.9.0 prints its retry after a remote
# cache error with no prefix (BlazeCommandDispatcher.java). This step's own lines count when they report a failure
# outside Bazel's build: the selection that did not complete, so every target was tested, and the build service's
# publish. The recorder's do not: it runs after the tests ended, so its failure took none of their time. Two download
# warnings do not count, in the exact words that every real expiry log holds
# them: a mirror file that is not there and a URL that returns 404. Other words count, such as a mirror file that the
# runner had no free file descriptor to open, which Bazel reports with the same Java class.
MIRROR_MISS = r"file:\S+ failed: class java\.io\.FileNotFoundException \S+ \(No such file or directory\)$"
URL_MISS = r"\S+ failed: class java\.io\.FileNotFoundException GET returned 404 Not Found$"
DOWNLOAD_MISS = f"{MIRROR_MISS}|{URL_MISS}"
INFRA_LINE = re.compile(r"^(?:WARNING|ERROR): .*(?:Remote Cache:|remote execution capabilities|Remote Execution"
                        r"|remote cache error|Failed downloading server logs from the remote cache|do not exist remotely"
                        r"|(?<!\S)(?:UNAVAILABLE|DEADLINE_EXCEEDED|RESOURCE_EXHAUSTED|UNAUTHENTICATED|PERMISSION_DENIED)"
                        r":(?:\s|$))"
                        rf"|^WARNING: Download from (?!{DOWNLOAD_MISS})\S+ failed: "
                        r"|^Found transient remote cache error, retrying the build"
                        r"|^##\[(?:error|warning)\](?:No complete selection of affected targets|build-service\.sh )"
                        r"|^Server terminated abruptly|(?i:no space left on device)")
# Lines that say that the runner's disk was low. ci-disk-floor.py prints its own from its own thread, so GitHub can log
# them after the budget line, and they count wherever they are. The runner's own warning (actions/runner
# JobExtension.cs) goes to the log of "Set up job", not this step's, so it counts only if a later runner moves it here.
LOW_DISK = re.compile(r"##\[error\]Bazel \S+ was stopped because \S+ had .* under the floor of "
                      r"|ci-disk-floor: Bazel \S+ still ran "
                      r"|##\[warning\]You are running out of disk space\b")
# The lines that ci-build-and-test.sh prints after the budget ended a Bazel command: timeout's, then its own, except
# after tests that the budget stopped.
BUDGET_ENDED = re.compile(r"timeout: sending signal \w+ to command .bash.|##\[error\]Bazel build budget expired .*")
# GitHub's lines when the runner or its machine is shutting down (actions/runner JobRunner.cs). The runner writes them
# to the job's own log, and the step that it stops ends cancelled, which lets the re-run build before any line is read.
SHUTDOWN = re.compile(r"##\[error\](?:The runner has received a shutdown signal\b"
                      r"|Operating system is shutting down for computer ).*")
# Bazel's summary after `bazel test`. "B tests pass." alone, of all B, means that no test failed, timed out or was
# skipped, so the command that the budget ended came after the tests.
TEST_SUMMARY = re.compile(r"Executed [\d,]+ out of [\d,]+ tests?: .*")
ALL_PASSED = re.compile(r"Executed [\d,]+ out of ([\d,]+) tests?: \1 tests? pass(?:es)?\.")
COLOR = re.compile(r"\x1b\[[0-9;]*[A-Za-z]")


class Verdict(NamedTuple):
    stop: bool
    message: str


class Ending(NamedTuple):
    expired: bool  # the budget ended the step, and nothing shows an infrastructure failure
    why: str = ""  # how the budget ended it, or why a re-run builds after it


class Unreadable(Exception):
    """The log does not show how the step ended."""


def numbered(log):
    """The log's lines without timestamps, colours or blank lines, each with its number in the log. The runner writes a
    line of the log for each line that it reads with .NET's StreamReader.ReadLine, which ends a line only at a line feed
    or a carriage return, and joins them with "\\n". Python's splitlines() also ends a line at U+2028 or a form feed,
    which would number the lines after it wrongly."""
    lines = []
    for number, line in enumerate(log.lstrip("\ufeff").split("\n"), 1):
        stamp, _, text = line.partition(" ")
        text = COLOR.sub("", text if STAMP.fullmatch(stamp) else line)
        if text.strip():
            lines.append((number, text.rstrip()))
    return lines


def texts(log):
    """The log's lines without GitHub's timestamps, and without blank lines."""
    return [text for _, text in numbered(log)]


def ending(log, seconds=None):
    """Whether the budget ended the step whose own log this is, from its log and how long it ran. The reason holds no
    text of the log, which a pull request's tests can write: the runner reads "##[" anywhere in a printed line as a
    command, so a quoted line could fail this step. A line is named by its number."""
    entries = numbered(log)
    lines = [text for _, text in entries]
    closing = []
    while lines and (CLOSED.fullmatch(lines[-1]) or TIMED_OUT.fullmatch(lines[-1]) or lines[-1] == CANCELED):
        closing.insert(0, lines.pop())
    if any(MASK in line for line in closing) or (not closing and lines and MASK in lines[-1]):
        raise Unreadable("the runner masked part of the step's closing line")
    if not closing:
        raise Unreadable("its log has no closing line from the runner")
    header = lines.index(HEADER_END) + 1 if HEADER_END in lines else 0
    budget = next((int(match.group(1)) for match in map(PREPARE.fullmatch, lines[:header]) if match), None)
    how = expiry(closing, seconds, budget)
    if not how:
        return Ending(False)
    output = lines[header:]
    if any(SHUTDOWN.fullmatch(line) for line in output):
        return Ending(False, "the runner was shutting down, so the time may have gone to that failure")
    kept = counted(output, closing)
    failure = next((index for index, line in enumerate(kept) if INFRA_LINE.search(line)), None)
    if failure is None:
        failure = next((index for index, line in enumerate(output) if LOW_DISK.match(line)), None)
    if failure is not None:
        return Ending(False, f"line {entries[header + failure][0]} of its log shows a failure outside the build, so "
                             "the time may have gone to that failure")
    if every_test_passed(output):
        return Ending(False, "every test had passed before the budget ended the build after them, and a re-run takes "
                             "their results from the cache")
    return Ending(True, how)


def every_test_passed(lines):
    """Whether Bazel's last test summary says that every test passed. Of 1,315 re-runs of ci after an expiry from 27 to
    29 December, 91 followed an attempt whose tests had all passed: 90 of them passed, 1 was cancelled, and none ran out
    of time again. Bazel prints the summary on stdout and this step its budget line on stderr, and GitHub can log the
    summary after the budget line, so every line is read."""
    summaries = [line for line in lines if TEST_SUMMARY.fullmatch(line)]
    return bool(summaries) and bool(ALL_PASSED.fullmatch(summaries[-1]))


def exit_code(closing):
    """The step's exit code, from the runner's exit line, which is the last line of the log. An exit line before
    GitHub's timeout or cancel lines is an action's output that the runner printed, not the step's exit."""
    match = CLOSED.fullmatch(closing[-1])
    return int(match.group(1)) if match else None


def counted(output, closing):
    """The lines in which a failure line counts. After exit 124, ci-build-and-test.sh printed its last budget line
    once Bazel had exited, so only the lines before it are Bazel's. After GitHub's timeout, that last line may be a
    test's, so every line counts."""
    ends = [index for index, line in enumerate(output) if BUDGET_ENDED.fullmatch(line)]
    if ends and exit_code(closing) is not None:
        return output[:ends[-1]]
    return output


def expiry(closing, seconds, budget):
    """How the budget ended the step, or None, from the runner's closing lines and how long the step ran."""
    code = exit_code(closing)
    if code == 124:
        return "exit 124, which the step's script gives only after its build budget ran out"
    if (code is None and seconds is not None and budget is not None and seconds >= budget - 1
            and any(match and match.group(1) == BUILD for match in map(TIMED_OUT.fullmatch, closing))):
        return f"GitHub's timeout for the step, at the end of its {budget} s budget"
    return None


def built(step):
    """Whether an attempt's "Build and test" step started. The gate's own stop and an earlier step's failure leave it
    skipped, and a cancel before it leaves it pending with no start; such an attempt built nothing."""
    return (step is not None and step.get("conclusion") != "skipped"
            and bool(step.get("conclusion") or step.get("started_at")))


def at(stamp):
    return datetime.fromisoformat(stamp.replace("Z", "+00:00"))


def seconds_of(step):
    try:
        return round((at(step["completed_at"]) - at(step["started_at"])).total_seconds())
    except (KeyError, TypeError, ValueError, AttributeError):
        return None


def route(event, workflow, stops):
    if workflow == "Full CI":
        then = ("Build this head on the build service, which fills the remote cache, or split the pull request. "
                "Then start a new Full CI run for it.")
    elif event == "pull_request":
        then = ("Build this head on the build service, which fills the remote cache, or split the pull request. "
                "Then push, or close and reopen the pull request, for a new run.")
    else:
        then = "Build this commit on the build service, which fills the remote cache. The next push starts a new run."
    if not stops:
        return ("A re-run with nothing changed has the same budget, so it can run out of time again. This check only "
                f"reports for now, so this attempt builds. Instead: {then} (CONTRIBUTING.md)")
    return f"A re-run with nothing changed has the same budget, so this attempt does not build. Instead: {then} (CONTRIBUTING.md)"


def decide(jobs, attempt, runner, read_log, judge=ending, event="pull_request", workflow="CI", stops=False):
    """Whether the last build of this attempt's job on `runner` ran out of time, from all of the run's jobs. With `stops`,
    an expiry stops this attempt; without it, the verdict only reports one."""
    own = [job for job in jobs if job.get("run_attempt") == attempt and job.get("runner_name") == runner
           and job.get("status") == "in_progress"]
    if len(own) != 1:
        return unknown(f"{len(own)} jobs of attempt {attempt} run on runner {runner!r}, not 1")
    name = own[0].get("name")
    earlier = sorted((job for job in jobs if job.get("name") == name and isinstance(job.get("run_attempt"), int)
                      and job["run_attempt"] < attempt), key=lambda job: job["run_attempt"], reverse=True)
    for job in earlier:
        step = next((step for step in job.get("steps") or [] if step.get("name") == BUILD), None)
        if not built(step):
            continue
        # The job's name comes from the workflow file, which a pull request can change, and the runner reads "##[" in a
        # printed line as a command, so no verdict prints it.
        before = f'Attempt {job["run_attempt"]} of this job'
        if step.get("conclusion") == "success":
            return Verdict(False, f'{before} passed "{BUILD}". This re-run builds as usual.')
        # GitHub's own step timeout gives failure. A cancel or a runner shutdown during the build gives cancelled, or
        # leaves the step in progress with no conclusion, so that build did not run out of time.
        if step.get("conclusion") != "failure":
            state = step.get("conclusion") or step.get("status") or "no conclusion"
            return Verdict(False, f'{before} did not finish "{BUILD}" ({state}). This re-run builds as usual.')
        seconds = seconds_of(step)
        took = "" if seconds is None else f" at {seconds} s"
        try:
            log = read_log(job["id"], step["number"])
        except Exception as error:  # noqa: BLE001 - a failed read must not block a re-run; its text can hold the job's
            # settings, such as a proxy, so only its class is printed.
            return unknown(f'the log of "{BUILD}" in {before} could not be read ({type(error).__name__})')
        try:
            ended = judge(log, seconds)
        except Unreadable as error:
            return unknown(f'the log of "{BUILD}" in {before} could not be judged: {error}')
        except Exception as error:  # noqa: BLE001 - a fault here must not block a re-run; its text could hold the log's
            return unknown(f'the log of "{BUILD}" in {before} could not be judged ({type(error).__name__})')
        if ended.expired:
            return Verdict(True, f'{STOPPED if stops else REPORTED}{before} stopped at its build budget: "{BUILD}" '
                                 f'ended{took} with {ended.why} ({job.get("html_url")}). {route(event, workflow, stops)}')
        if ended.why:
            return Verdict(False, f'{before} ran out of time in "{BUILD}"{took}, but {ended.why} (log: '
                                  f'{job.get("html_url")}#step:{step["number"]}). This re-run builds as usual.')
        return Verdict(False, f'{before} failed in "{BUILD}"{took}, and its log does not show that its build budget '
                              'ended it. This re-run builds as usual.')
    return Verdict(False, f'No earlier attempt of this job ran "{BUILD}". This re-run builds as usual.')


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


def judged(env, get, attempt):
    repository, run = env["GITHUB_REPOSITORY"], env["GITHUB_RUN_ID"]
    try:
        jobs = run_jobs(get, repository, run)
    except Exception as error:  # noqa: BLE001 - a failed read must not block a re-run; only its class is printed
        return unknown(f"the jobs of run {run} could not be read ({type(error).__name__})")
    return decide(jobs, attempt, env.get("RUNNER_NAME", ""),
                  lambda job, step: get(f"/repos/{repository}/actions/jobs/{job}/steps/{step}/logs")[0]
                  .decode(errors="replace"), event=env.get("GITHUB_EVENT_NAME", ""),
                  workflow=env.get("GITHUB_WORKFLOW", ""), stops=STOPS)


def main(env, get, deadline=DEADLINE):
    attempt = env.get("GITHUB_RUN_ATTEMPT") or "1"
    if attempt == "1":
        print("This is the run's first attempt, so no earlier build can have run out of time.")
        return 0
    found = []

    def judge_run():
        try:
            found.append(judged(env, get, int(attempt)))
        except Exception as error:  # noqa: BLE001 - a fault here must not block a re-run; only its class is printed
            found.append(unknown(f"this step failed ({type(error).__name__})"))
    # The reads run in a thread that this one waits for until the deadline. Review round 20 found that a signal at the
    # deadline could arrive after the last handler and fail the step; no signal or exception reaches this thread now.
    worker = threading.Thread(target=judge_run, daemon=True)
    worker.start()
    worker.join(deadline)
    verdict = found[0] if found else unknown(f"GitHub did not answer within {deadline} s")
    print(verdict.message)
    return 1 if verdict.stop and STOPS else 0


if __name__ == "__main__":
    sys.exit(main(os.environ, reader(os.environ)))

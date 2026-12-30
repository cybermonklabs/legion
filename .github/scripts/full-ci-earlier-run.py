import json
import os
import re
import signal
import sys
import time
import urllib.parse
import urllib.request

WORKFLOW = "ci-full.yaml"
LABEL = "full-ci"
FINDER = "Find an earlier Full CI run"
CALLER = "Larger package tests"
TESTS = re.compile(re.escape(CALLER) + r" \(part ([1-9][0-9]*) of ([1-9][0-9]*)\) / ci")
TESTED_WORKFLOW = ".github/workflows/ci.yaml"
VERDICTS = {"success", "failure", "timed_out"}
DECIDED = {"success", "failure"}
PAGE = 100
BUDGET = 120


def client(env, budget=BUDGET, clock=time.monotonic):
    api = env.get("GITHUB_API_URL", "https://api.github.com")
    headers = {
        "Accept": "application/vnd.github+json",
        "Authorization": f"Bearer {env['GH_TOKEN']}",
        "X-GitHub-Api-Version": "2022-11-28",
    }
    deadline = clock() + budget

    def expire(signum=None, frame=None):
        raise TimeoutError(f"GitHub did not answer within {budget} s")

    def call(method, path):
        left = deadline - clock()
        if left <= 0:
            expire()
        request = urllib.request.Request(api + path, method=method, headers=headers)
        previous = signal.signal(signal.SIGALRM, expire)
        signal.setitimer(signal.ITIMER_REAL, left)
        try:
            with urllib.request.urlopen(request, timeout=min(30, left)) as response:
                body = response.read()
        finally:
            signal.setitimer(signal.ITIMER_REAL, 0)
            signal.signal(signal.SIGALRM, previous)
        return json.loads(body) if body else None

    return call


def listed(call, path, key):
    items = []
    page = 1
    while True:
        body = call("GET", f"{path}{'&' if '?' in path else '?'}per_page={PAGE}&page={page}")
        items += body[key]
        if len(body[key]) < PAGE or len(items) >= body["total_count"]:
            return items
        page += 1


def part(job):
    match = TESTS.fullmatch(job["name"])
    return (int(match[1]), int(match[2])) if match else None


def covers(run, jobs):
    tests = [(part(job), job) for job in jobs if part(job)]
    totals = {total for (_, total), _ in tests}
    every = set(range(1, totals.pop() + 1)) if len(totals) == 1 else set()
    decided = {number for (number, _), job in tests if job["conclusion"] in VERDICTS}
    if every and every <= decided:
        return True
    if run["status"] == "completed":
        return False
    current = {job["name"]: job for job in jobs if job["run_attempt"] == run["run_attempt"]}
    if any(name.startswith(CALLER) and " / " not in name for name in current):
        return False
    live = [(part(job)[0], job) for job in current.values() if part(job)]
    if any(job["status"] == "completed" and number not in decided for number, job in live):
        return False
    if any(job["status"] != "completed" for _, job in live):
        return True
    finder = current.get(FINDER)
    if finder and (finder["status"] != "completed" or finder["conclusion"] in DECIDED):
        return True
    return any(job["status"] != "completed" for job in current.values())


def tested(run, repository):
    for workflow in run.get("referenced_workflows") or []:
        if workflow.get("path", "").split("@")[0] == f"{repository}/{TESTED_WORKFLOW}":
            return workflow.get("sha")
    return None


def earlier_run(call, repository, head, merge, own):
    query = urllib.parse.urlencode({"head_sha": head, "event": "pull_request"})
    runs = listed(call, f"/repos/{repository}/actions/workflows/{WORKFLOW}/runs?{query}", "workflow_runs")
    for run in sorted(runs, key=lambda run: run["id"], reverse=True):
        if run["id"] >= own or run["head_sha"] != head or tested(run, repository) != merge:
            continue
        if covers(run, listed(call, f"/repos/{repository}/actions/runs/{run['id']}/jobs?filter=all", "jobs")):
            return run
    return None


def remove_label(call, repository, number):
    try:
        call("DELETE", f"/repos/{repository}/issues/{number}/labels/{LABEL}")
    except Exception as error:
        if getattr(error, "code", None) != 404:
            print(f"::warning::Could not remove the {LABEL} label, so remove it before you add it again: {error}")


def main(env=os.environ, call=None):
    call = call or client(env)
    repository = env["GITHUB_REPOSITORY"]
    remove_label(call, repository, env["PR_NUMBER"])
    try:
        found = earlier_run(call, repository, env["HEAD_SHA"], env["GITHUB_SHA"], int(env["GITHUB_RUN_ID"]))
    except Exception as error:
        print(f"::warning::Could not read the earlier Full CI runs of this head, so this run tests it: {error}")
        found = None
    if found:
        print(f"::notice::An earlier Full CI run of the same merge commit of this head and base, {found['html_url']}, "
              "is testing it or has a result, so this run starts no tests. "
              f"To test a later head, push it and add the {LABEL} label.")
    else:
        print("No earlier Full CI run of this merge commit is running or has a verdict, so this run tests it.")
    with open(env["GITHUB_OUTPUT"], "a", encoding="utf-8") as output:
        output.write(f"run={'false' if found else 'true'}\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())

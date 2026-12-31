"""The daemon rollback check of a pull request (.github/workflows/daemon-rollback.yaml).

plan BASE MERGE   says which of the workflow's checks the merge needs, as migrations= and
                  templates= lines in GITHUB_OUTPUT (else on standard output).
fixture MERGE     commits one migration after the merge, which changes nothing a test reads, and
                  checks that commit out: the successor of the template replay.
wait              in ci.yaml's ci job: when the tested merge needs a check, waits for the Daemon
                  rollback run of the pull request's head and passes only when each job the
                  merge needs passed.
"""

import datetime
import json
import os
import re
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

MIGRATIONS = "packages/daemon/internal/store/migrations/"
# The check itself: a change to it runs every job, so the pull request shows what the change does.
CHECK = (
    "packages/daemon/cmd/migration-rollback-check/",
    ".github/scripts/ci-daemon-rollback.py",
    ".github/scripts/release-check-daemon-rollback.sh",
    ".github/scripts/release-plan.sh",
    ".github/scripts/release-rollback-target.sh",
    ".github/workflows/daemon-rollback.yaml",
)
# The replay injects the candidate migrations into every testdb.Template that the previous
# release's store and record tests make, and counts what each applies. A change to that setup,
# or to a test file that makes a template, can break the next release's replay with no migration
# of its own (#18075's head e5661271: a second template, stopped at an old version, applied 33 of 1).
TESTPG = "packages/daemon/internal/testpg/"
TEMPLATE_USE = re.compile(rb"\btestdb\.Template\b")
DAEMON = "packages/daemon/"

WORKFLOW = "daemon-rollback.yaml"
PLAN_JOB = "plan"
STATIC_JOB = "static check"
REPLAY_JOB = "replay from the published release"
TEMPLATE_JOB = "replay of this merge's tests"

FIXTURE_SLUG = "rollback_check_fixture"
FIXTURE_SQL = """-- The daemon rollback check's fixture (.github/scripts/ci-daemon-rollback.py): the one migration
-- of the template replay, which only daemon-rollback.yaml commits. It changes nothing a test reads.
--
-- begin;
-- comment on table schema_version is null;
-- delete from schema_version where version = {version};
-- commit;
comment on table schema_version is 'the daemon rollback check''s fixture';
"""
IDENTITY = {"GIT_AUTHOR_NAME": "CI", "GIT_AUTHOR_EMAIL": "ci@invalid",
            "GIT_COMMITTER_NAME": "CI", "GIT_COMMITTER_EMAIL": "ci@invalid"}
TIMESTAMP = "%Y%m%d%H%M%S"

# One read a minute: GITHUB_TOKEN's hourly budget is the repository's, shared by every job.
POLL_SECONDS = 60
START_SECONDS = 600


def git(*args, env=None, data=None):
    result = subprocess.run(["git", *args], check=True, stdout=subprocess.PIPE, input=data,
                            env=None if env is None else os.environ | env)
    return result.stdout


def changed_paths(base, merge):
    out = git("diff", "--name-only", "--no-renames", "-z", base, merge)
    return [path for path in out.decode().split("\0") if path]


def blob(commit, path):
    result = subprocess.run(["git", "cat-file", "blob", f"{commit}:{path}"], stdout=subprocess.PIPE,
                            stderr=subprocess.DEVNULL)
    return result.stdout if result.returncode == 0 else b""


def plan(base, merge, read=blob):
    """Return (migrations, templates, reasons): which checks the merge needs, and why."""
    paths = changed_paths(base, merge)
    reasons = []
    check = [path for path in paths if path.startswith(CHECK)]
    migrations = [path for path in paths if path.startswith(MIGRATIONS)]
    templates = [path for path in paths if path.startswith(TESTPG)]
    for path in paths:
        if path.startswith(DAEMON) and path.endswith(".go") and not path.startswith(TESTPG):
            if any(TEMPLATE_USE.search(read(commit, path)) for commit in (merge, base)):
                templates.append(path)
    if check:
        reasons.append("the rollback check changes: " + ", ".join(check))
    if migrations:
        reasons.append("daemon migrations change: " + ", ".join(migrations))
    if templates:
        reasons.append("test-database template setup changes: " + ", ".join(templates))
    return bool(check or migrations), bool(check or templates), reasons


def output(lines):
    target = os.environ.get("GITHUB_OUTPUT")
    if target:
        with open(target, "a") as file:
            file.write("".join(f"{line}\n" for line in lines))
    else:
        print("\n".join(lines))


def run_plan(base, merge):
    migrations, templates, reasons = plan(base, merge)
    for reason in reasons or ["no daemon migration, test-database template setup or rollback check changes"]:
        print(f"{merge} against {base}: {reason}")
    output([f"migrations={str(migrations).lower()}", f"templates={str(templates).lower()}"])


def fixture_version(names):
    stamps = [int(name.split("_", 1)[0]) for name in names
              if name.endswith(".up.sql") and len(name.split("_", 1)[0]) == 14 and name[:14].isdigit()]
    if not stamps:
        sys.exit("The merge holds no timestamped daemon migration to follow.")
    newest = datetime.datetime.strptime(str(max(stamps)), TIMESTAMP)
    return int((newest + datetime.timedelta(seconds=1)).strftime(TIMESTAMP))


def run_fixture(merge):
    names = git("ls-tree", "--name-only", "-z", f"{merge}:{MIGRATIONS.rstrip('/')}").decode().split("\0")
    version = fixture_version(names)
    path = f"{MIGRATIONS}{version}_{FIXTURE_SLUG}.up.sql"
    sha = git("hash-object", "-w", "--stdin", data=FIXTURE_SQL.format(version=version).encode()).decode().strip()
    with tempfile.TemporaryDirectory() as scratch:
        index = {"GIT_INDEX_FILE": os.path.join(scratch, "index")}
        git("read-tree", merge, env=index)
        git("update-index", "--add", "--cacheinfo", f"100644,{sha},{path}", env=index)
        tree = git("write-tree", env=index).decode().strip()
    date = git("show", "-s", "--format=%ct", merge).decode().strip()
    stamp = {"GIT_AUTHOR_DATE": f"@{date} +0000", "GIT_COMMITTER_DATE": f"@{date} +0000"}
    commit = git("commit-tree", "--no-gpg-sign", tree, "-p", merge, "-m", f"The daemon rollback check's fixture migration {version}",
                 env=IDENTITY | stamp).decode().strip()
    git("checkout", "--quiet", "--detach", commit)
    print(f"Fixture migration {path} at {commit}, after {merge}")
    output([f"commit={commit}"])


def client(env):
    api = env.get("GITHUB_API_URL", "https://api.github.com")
    headers = {
        "Accept": "application/vnd.github+json",
        "Authorization": f"Bearer {env['GH_TOKEN']}",
        "X-GitHub-Api-Version": "2022-11-28",
    }

    def call(path):
        request = urllib.request.Request(api + path, headers=headers)
        with urllib.request.urlopen(request, timeout=30) as response:
            return json.loads(response.read())

    return call


def pull_request_runs(call, repository, head, number):
    runs = call(f"/repos/{repository}/actions/workflows/{WORKFLOW}/runs"
                f"?event=pull_request&head_sha={head}&per_page=100")["workflow_runs"]
    # A fork's run lists no pull request; one of this repository's lists its own.
    return [run for run in runs if not run.get("pull_requests")
            or any(pr.get("number") == number for pr in run["pull_requests"])]


def needed_jobs(migrations, templates):
    jobs = [PLAN_JOB]
    if migrations:
        jobs += [STATIC_JOB, REPLAY_JOB]
    if templates:
        jobs.append(TEMPLATE_JOB)
    return jobs


def judge(run, jobs, needed):
    """Return the problems of a completed Daemon rollback run, or [] when the merge passes."""
    url = run.get("html_url", f"run {run['id']}")
    concluded = {job["name"]: job.get("conclusion") for job in jobs}
    problems = []
    for name in needed:
        if name not in concluded:
            problems.append(f"{url} has no job {name!r}, which this merge needs")
        elif concluded[name] != "success":
            problems.append(f"{url}: job {name!r}, which this merge needs, concluded {concluded[name]}")
    if not problems and run.get("conclusion") != "success":
        problems.append(f"{url} concluded {run.get('conclusion')}")
    return problems


def run_wait(env=os.environ, call=None, sleep=time.sleep, clock=time.monotonic):
    migrations, templates, reasons = plan(env["LEGION_BASE_SHA"], env["TESTED_SHA"])
    if not reasons:
        print("The daemon rollback check does not apply: the merge changes no daemon migration, "
              "test-database template setup or rollback check.")
        return 0
    for reason in reasons:
        print(f"The daemon rollback check applies: {reason}")
    needed = needed_jobs(migrations, templates)
    call = call or client(env)
    repository, head, number = env["GITHUB_REPOSITORY"], env["PR_HEAD"], int(env["PR_NUMBER"])
    started = clock()
    run = None
    while True:
        try:
            runs = pull_request_runs(call, repository, head, number)
        except (urllib.error.URLError, TimeoutError, OSError) as error:
            print(f"::warning::Could not read the Daemon rollback runs, retrying: {error}")
            runs = None
        if runs:
            run = max(runs, key=lambda item: (item["run_number"], item.get("run_attempt", 1)))
            if run["status"] == "completed":
                break
            print(f"Waiting for {run['html_url']} ({run['status']}), which must pass: {', '.join(needed)}")
        elif runs is not None and clock() - started > START_SECONDS:
            print(f"::error::No Daemon rollback run of head {head} started within {START_SECONDS} s. "
                  "Re-run all jobs of the Daemon rollback workflow, then of this one.")
            return 1
        sleep(POLL_SECONDS)
    jobs = call(f"/repos/{repository}/actions/runs/{run['id']}/attempts/{run.get('run_attempt', 1)}/jobs?per_page=100")["jobs"]
    problems = judge(run, jobs, needed)
    for problem in problems:
        print(f"::error::{problem}")
    if problems:
        print("Fix the refusal, or re-run the failed jobs of that run and then this job.")
        return 1
    print(f"{run['html_url']} passed: {', '.join(needed)}")
    return 0


def main(argv):
    match argv:
        case ["plan", base, merge]:
            run_plan(base, merge)
        case ["fixture", merge]:
            run_fixture(merge)
        case ["wait"]:
            return run_wait()
        case _:
            sys.exit(__doc__)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

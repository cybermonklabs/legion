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
import http.client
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
TEMPLATE_USE = re.compile(rb"\b(?:testdb\s*\.\s*Template|testpg\s*\.\s*Main)\b")
# Space or a comment between the tokens of one import line; Go allows a comment there, without a newline.
_IMPORT_GAP = rb"(?:[ \t]|/\*(?:[^*\n]|\*(?!/))*\*/)"
ALIASED_TEMPLATE_IMPORT = re.compile(
    rb"(?m)^" + _IMPORT_GAP + rb"*(?:import" + _IMPORT_GAP + rb"+)?([.\w]+)" + _IMPORT_GAP
    + rb'+["`]github\.com/sjawhar/legion/daemon/internal/testpg(/testdb)?["`]'
)
# The code that applies migrations to a test template: the template's own migration
# (Store.Migrate) and the replay's --apply-migrations (pg.Open, Pool.Migrate). The checker and
# testpg are matched above. A helper reached from these files through another file is not. The plan
# job refuses a merge in which a file here does not define its runner (list_faults), so a change that
# moves a definition out of its file fails until this list follows it.
MIGRATION_RUNNER = {
    "packages/daemon/internal/store/store.go": ("Store.Migrate", rb"\bfunc\s*\(\s*(?:\w+\s+)?\*?\s*Store\s*\)\s*Migrate\s*\("),
    "packages/daemon/internal/platform/pg/migrate.go": ("Pool.Migrate", rb"\bfunc\s*\(\s*(?:\w+\s+)?\*?\s*Pool\s*\)\s*Migrate\s*\("),
    "packages/daemon/internal/platform/pg/open.go": ("pg.Open", rb"\bfunc\s+Open\s*\("),
}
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
# A migration whose version is a TIMESTAMP, such as 20261230195906_claims_boot_relaunch_owed.up.sql.
STAMPED_MIGRATION = re.compile(r"([0-9]{14})_.*\.up\.sql")

# One read a minute: GITHUB_TOKEN's hourly budget is the repository's, shared by every job.
POLL_SECONDS = 60
START_SECONDS = 600
WAIT_SECONDS = 79 * 60


def git(*args, env=None, data=None):
    result = subprocess.run(["git", *args], check=True, stdout=subprocess.PIPE, input=data,
                            env=None if env is None else os.environ | env)
    return result.stdout


def changed_paths(base, merge):
    out = git("diff", "--name-only", "--no-renames", "-z", base, merge)
    return [path for path in os.fsdecode(out).split("\0") if path]


def blobs(commit, paths, fetch=False):
    """Return {path: bytes} for each of paths that commit holds under DAEMON; a path it lacks is left out.

    It reads only what the clone holds unless fetch is set; then a blob:none clone fetches each file it
    lacks, one request each. A file that cannot be read raises: it must not read as a file that makes
    no template."""
    if not paths:
        return {}
    wanted, oids = set(paths), {}
    for entry in git("ls-tree", "-r", "-z", "--full-tree", commit, "--", DAEMON).split(b"\0"):
        if entry:
            meta, name = entry.split(b"\t", 1)
            path = os.fsdecode(name)
            if path in wanted:
                _, kind, oid = meta.split()
                if kind != b"blob":
                    raise subprocess.CalledProcessError(128, ["git", "ls-tree", commit, "--", path], output=entry)
                oids[path] = oid
    if not oids:
        return {}
    request = b"".join(oid + b"\n" for oid in oids.values())
    lazy = None if fetch else {"GIT_NO_LAZY_FETCH": "1"}
    out, read = git("cat-file", "--batch", env=lazy, data=request), {}
    position = 0
    for path in oids:
        end = out.index(b"\n", position)
        header = out[position:end].split()
        if header[-1] == b"missing":
            raise subprocess.CalledProcessError(128, ["git", "cat-file", "--batch"], output=out[position:end])
        size = int(header[2])
        read[path] = out[end + 1:end + 1 + size]
        position = end + 1 + size + 1
    return read


def uses_template(source):
    if TEMPLATE_USE.search(source):
        return True
    for alias, testdb in ALIASED_TEMPLATE_IMPORT.findall(source):
        member = b"Template" if testdb else b"Main"
        qualifier = b"" if alias == b"." else re.escape(alias) + rb"\s*\.\s*"
        if re.search(rb"\b" + qualifier + member + rb"\b", source):
            return True
    return False


def plan(base, merge):
    """Return (migrations, templates, reasons): which checks the merge needs, and why.

    A file in MIGRATION_RUNNER that the merge changes and that no longer defines its runner needs the
    template replay. The plan job refuses such a merge (list_faults), from the merge's copy of the list;
    ci's wait runs the base's copy, whose list a pull request cannot change, and takes that result."""
    paths = changed_paths(base, merge)
    reasons = []
    check = [path for path in paths if path.startswith(CHECK)]
    migrations = [path for path in paths if path.startswith(MIGRATIONS)]
    templates = [path for path in paths if path.startswith(TESTPG) or path in MIGRATION_RUNNER]
    sources = [path for path in paths
               if path.startswith(DAEMON) and path.endswith(".go") and not path.startswith(TESTPG)]
    if sources:
        # A blob:none clone, as the plan job's, fetches each file it reads by itself, about a second each
        # from GitHub. A diff that counts lines fetches the files of both commits in one request first.
        git("--literal-pathspecs", "diff", "--numstat", "--no-renames", "--no-textconv", base, merge, "--", *sources)
    at_merge, at_base = blobs(merge, sources), blobs(base, sources)
    moved = [path for path in templates
             if path in MIGRATION_RUNNER and not re.search(MIGRATION_RUNNER[path][1], at_merge.get(path, b""))]
    for path in sources:
        if uses_template(at_merge.get(path, b"")) or uses_template(at_base.get(path, b"")):
            templates.append(path)
    if check:
        reasons.append("the rollback check changes: " + ", ".join(check))
    if migrations:
        reasons.append("daemon migrations change: " + ", ".join(migrations))
    if templates:
        reasons.append("test-database template setup changes: " + ", ".join(templates))
    for path in moved:
        reasons.append(f"{path} no longer defines {MIGRATION_RUNNER[path][0]} in the base's list of the files "
                       f"that migrate a test template; the {PLAN_JOB!r} job checks the merge's list")
    return bool(check or migrations), bool(check or templates), reasons


def list_faults(merge):
    """Return why the merge does not hold what MIGRATIONS, TESTPG, CHECK and MIGRATION_RUNNER name, or [].

    plan selects a check by these paths. A path that the merge lacks, or a runner file that does not
    define its runner, selects nothing for a later change at the place the path or runner moved to.
    The plan job, which runs the merge's copy of this script, refuses such a merge. ci's wait runs the
    base's copy, and a merge that changes a path these lists name needs the plan job there."""
    named = [("MIGRATIONS", MIGRATIONS), ("TESTPG", TESTPG), *(("CHECK", path) for path in CHECK),
             *(("MIGRATION_RUNNER", path) for path in MIGRATION_RUNNER)]
    kinds = {}
    out = git("--literal-pathspecs", "ls-tree", "-z", "--full-tree", merge, "--",
              *(path.rstrip("/") for _, path in named))
    for entry in out.split(b"\0"):
        if entry:
            meta, name = entry.split(b"\t", 1)
            kinds[os.fsdecode(name)] = meta.split()[1]
    faults = []
    for name, path in named:
        directory = path.endswith("/")
        if kinds.get(path.rstrip("/")) != (b"tree" if directory else b"blob"):
            remedy = (f"name the file that defines {MIGRATION_RUNNER[path][0]}" if name == "MIGRATION_RUNNER"
                      else "name where it moved")
            faults.append(f"{name} in .github/scripts/ci-daemon-rollback.py names {path}, but the merge has no "
                          f"{'directory' if directory else 'file'} there: {remedy}.")
    runners = [path for path in MIGRATION_RUNNER if kinds.get(path) == b"blob"]
    held = blobs(merge, runners, fetch=True)
    for path in runners:
        if not re.search(MIGRATION_RUNNER[path][1], held.get(path, b"")):
            faults.append(f"{path} no longer defines {MIGRATION_RUNNER[path][0]}: name the file that does in "
                          "MIGRATION_RUNNER in .github/scripts/ci-daemon-rollback.py.")
    return faults


def output(lines):
    target = os.environ.get("GITHUB_OUTPUT")
    if target:
        with open(target, "a") as file:
            file.write("".join(f"{line}\n" for line in lines))
    else:
        print("\n".join(lines))


def run_plan(base, merge):
    migrations, templates, reasons = plan(base, merge)
    faults = list_faults(merge)
    if faults:
        sys.exit("\n".join(faults))
    for reason in reasons or ["no daemon migration, test-database template setup or rollback check changes"]:
        print(f"{merge} against {base}: {reason}")
    output([f"migrations={str(migrations).lower()}", f"templates={str(templates).lower()}"])


def fixture_version(names):
    stamps = [int(stamped[1]) for name in names if (stamped := STAMPED_MIGRATION.fullmatch(name))]
    if not stamps:
        sys.exit("The merge holds no timestamped daemon migration to follow.")
    newest = datetime.datetime.strptime(str(max(stamps)), TIMESTAMP)
    return int((newest + datetime.timedelta(seconds=1)).strftime(TIMESTAMP))


def run_fixture(merge):
    out = git("ls-tree", "--name-only", "-z", f"{merge}:{MIGRATIONS.rstrip('/')}")
    names = os.fsdecode(out).split("\0")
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
    message = f"The daemon rollback check's fixture migration {version}"
    commit = git("commit-tree", "--no-gpg-sign", tree, "-p", merge, "-m", message, env=IDENTITY | stamp).decode().strip()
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


def api_items(call, path, key):
    items = []
    separator = "&" if "?" in path else "?"
    for page in range(1, 11):
        batch = call(f"{path}{separator}per_page=100&page={page}")[key]
        if not isinstance(batch, list):
            raise ValueError(f"{key} is not a list")
        items.extend(batch)
        if len(batch) < 100:
            return items
    return items


def run_title(number, head):
    """The title daemon-rollback.yaml's run-name gives a ready pull request's run."""
    return f"Daemon rollback for #{number} at {head}"


def pull_request_runs(call, repository, head, number):
    path = f"/repos/{repository}/actions/workflows/{WORKFLOW}/runs?event=pull_request&head_sha={head}"
    title = run_title(number, head)
    return [run for run in api_items(call, path, "workflow_runs") if run.get("display_title") == title]


def retry_delay(error):
    if not isinstance(error, urllib.error.HTTPError):
        return POLL_SECONDS
    headers = error.headers or {}
    retry_after = headers.get("Retry-After", "")
    rate_limited = headers.get("X-RateLimit-Remaining") == "0"
    if error.code == 403 and not (retry_after or rate_limited):
        try:
            body = error.read(1024) if error.fp is not None else b""
        except (OSError, http.client.HTTPException):
            return POLL_SECONDS
        return POLL_SECONDS if b"secondary rate limit" in body.lower() else None
    if error.code not in (403, 404, 408, 429) and not 500 <= error.code < 600:
        return None
    reset = headers.get("X-RateLimit-Reset", "")
    if rate_limited and reset.isdecimal():
        return max(POLL_SECONDS, int(reset) + 1 - time.time())
    return max(POLL_SECONDS, int(retry_after)) if retry_after.isdecimal() else POLL_SECONDS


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
    latest = {}
    attempt = run.get("run_attempt", 1)
    for job in jobs:
        name = job["name"]
        job_attempt = job.get("run_attempt", 1)
        if job_attempt <= attempt and (name not in latest or job_attempt > latest[name].get("run_attempt", 1)):
            latest[name] = job
    problems = []
    for name in needed:
        if name not in latest:
            problems.append(f"{url} has no job {name!r}, which this merge needs")
        elif (conclusion := latest[name].get("conclusion")) != "success":
            problems.append(f"{url}: job {name!r}, which this merge needs, concluded {conclusion}")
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
    deadline = started + START_SECONDS
    backoff = POLL_SECONDS
    while clock() < deadline:
        delay = POLL_SECONDS
        try:
            runs = pull_request_runs(call, repository, head, number)
            if runs:
                run = max(runs, key=lambda item: (item["run_number"], item.get("run_attempt", 1)))
                deadline = started + WAIT_SECONDS
                if run["status"] == "completed":
                    jobs = api_items(call, f"/repos/{repository}/actions/runs/{run['id']}/jobs?filter=all", "jobs")
                    # A re-run can start between the reads, before its jobs show: judge only an attempt
                    # that is still the run's newest and completed after its jobs were read.
                    current = call(f"/repos/{repository}/actions/runs/{run['id']}")
                    attempt = run.get("run_attempt", 1)
                    if (current["status"] != "completed" or current.get("run_attempt", 1) != attempt
                            or any(job.get("run_attempt", 1) > attempt for job in jobs)):
                        print(f"Waiting for {run['html_url']}: an attempt after attempt {attempt} started")
                    else:
                        problems = judge(run, jobs, needed)
                        for problem in problems:
                            print(f"::error::{problem}")
                        if problems:
                            print("Fix the refusal and push: a push plans the merge again. A job that failed for a "
                                  "cause outside the merge can be re-run, then this job; a skipped job runs only "
                                  "after a push.")
                            return 1
                        print(f"{run['html_url']} passed: {', '.join(needed)}")
                        return 0
                else:
                    print(f"Waiting for {run['html_url']} ({run['status']}), which must pass: {', '.join(needed)}")
        except (OSError, http.client.HTTPException, UnicodeError, json.JSONDecodeError) as error:
            delay = retry_delay(error)
            if delay is None:
                print(f"::error::Could not read the Daemon rollback result: {error}")
                return 1
            print(f"::warning::Could not read the Daemon rollback result, retrying: {error}")
            delay = max(delay, backoff)
            backoff = min(backoff * 2, START_SECONDS)
        except (KeyError, TypeError, ValueError) as error:
            print(f"::error::GitHub returned an invalid Daemon rollback response: {error}")
            return 1
        else:
            backoff = POLL_SECONDS
        sleep(min(delay, max(0, deadline - clock())))
    if run is None:
        print(f"::error::Could not find a Daemon rollback run for pull request #{number} at head {head} "
              f"within {START_SECONDS} s. Check the pull request's Actions runs.")
    else:
        print(f"::error::Timed out reading the Daemon rollback result at {run['html_url']}.")
    return 1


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

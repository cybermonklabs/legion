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
import posixpath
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
# The declaration of each kind of list entry, as a pattern of the name's qualifier and member at the
# start of a line, so a declaration inside a function or a group does not count: a func or a type of
# the package the qualifier names, or a method of the type it names. defines blanks comments and
# literals first.
DECLARATION = {
    "func": rb"(?m)^func\s+{member}\s*\(",
    "type": rb"(?m)^type\s+{member}\b",
    "method": rb"(?m)^func\s*\(\s*(?:\w+\s+)?\*?\s*{qualifier}\s*\)\s*{member}\s*\(",
}


def definition(name, kind, package=None):
    """(name, package, pattern) of a list entry, each stated once: a method's entry gives its package,
    and any other entry's package is its name's qualifier."""
    qualifier, member = name.split(".")
    if (kind == "method") != (package is not None):
        raise ValueError(f"{name}: a method's entry, and only a method's, names its package")
    pattern = DECLARATION[kind].replace(b"{qualifier}", re.escape(qualifier.encode()))
    return name, package or qualifier, pattern.replace(b"{member}", re.escape(member.encode()))


# The code that applies migrations to a test template: the template's own migration
# (Store.Migrate) and the replay's --apply-migrations (pg.Open, Pool.Migrate). The checker and
# testpg are matched above. A helper reached from these files through another file is not. Each
# entry is the name, the kind of its declaration and, for a method, its package (definition). The
# plan job refuses a merge in which a file here is not of that package or does not declare the name
# outside comments and literals (list_faults), so a change that moves or renames a definition fails
# until this list follows it.
MIGRATION_RUNNER = {
    "packages/daemon/internal/store/store.go": ("Store.Migrate", "method", "store"),
    "packages/daemon/internal/platform/pg/migrate.go": ("Pool.Migrate", "method", "pg"),
    "packages/daemon/internal/platform/pg/open.go": ("pg.Open", "func"),
}
# The names by which plan selects a test file that makes a template, each the package's own name and a
# member, with the kind of its declaration. Each file's package and pattern, TEMPLATE_USE and
# ALIASED_TEMPLATE_IMPORT are made from them. The plan job refuses a merge in which a file here is outside
# TESTPG, is not of the name's package or does not declare the name: a change to them elsewhere, or under
# another name, would select nothing.
TEMPLATE_API = {
    "packages/daemon/internal/testpg/template.go": ("testpg.Main", "func"),
    "packages/daemon/internal/testpg/testdb/template.go": ("testdb.Template", "type"),
}
RUNNER_DEFINITION = {path: definition(*entry) for path, entry in MIGRATION_RUNNER.items()}
TEMPLATE_DEFINITION = {path: definition(*entry) for path, entry in TEMPLATE_API.items()}
# A Go comment, or a string or rune literal, in which a comment mark is text. defines blanks each, so
# neither holds a definition.
GO_COMMENT_OR_LITERAL = re.compile(
    rb"//[^\n]*|/\*.*?\*/|\"(?:\\.|[^\"\\\n])*\"|'(?:\\.|[^'\\\n])*'|`[^`]*`", re.DOTALL)
REGULAR_FILE = (b"100644", b"100755")
DAEMON = "packages/daemon/"
# The Go module that DAEMON holds. The plan job refuses a merge whose GO_MOD names another (list_faults).
MODULE = "github.com/sjawhar/legion/daemon"
GO_MOD = DAEMON + "go.mod"
# {import path: [member, ...]} of TEMPLATE_API's names: each file's directory, which is inside TESTPG,
# under MODULE.
TEMPLATE_IMPORTS = {}
for _path, (_name, _) in TEMPLATE_API.items():
    TEMPLATE_IMPORTS.setdefault(f"{MODULE}/{posixpath.dirname(_path)[len(DAEMON):]}", []).append(_name.split(".")[1])
TEMPLATE_USE = re.compile(rb"\b(?:" + b"|".join(
    re.escape(qualifier.encode()) + rb"\s*\.\s*" + re.escape(member.encode())
    for qualifier, member in (name.split(".") for name, _ in TEMPLATE_API.values())) + rb")\b")
# Space or a comment between the tokens of one import line; Go allows a comment there, without a newline.
_IMPORT_GAP = rb"(?:[ \t]|/\*(?:[^*\n]|\*(?!/))*\*/)"
ALIASED_TEMPLATE_IMPORT = re.compile(
    rb"(?m)^" + _IMPORT_GAP + rb"*(?:import" + _IMPORT_GAP + rb"+)?([.\w]+)" + _IMPORT_GAP
    + rb'+["`](' + b"|".join(re.escape(path.encode()) for path in TEMPLATE_IMPORTS) + rb')["`]'
)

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


def blobs(commit, paths):
    """Return {path: bytes} for each of paths that commit holds under DAEMON; a path it lacks is left out.

    It reads only what the clone holds, so a file that cannot be read raises: it must not read as a
    file that makes no template."""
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
    out, read = git("cat-file", "--batch", env={"GIT_NO_LAZY_FETCH": "1"}, data=request), {}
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
    for alias, imported in ALIASED_TEMPLATE_IMPORT.findall(source):
        qualifier = b"" if alias == b"." else re.escape(alias) + rb"\s*\.\s*"
        for member in TEMPLATE_IMPORTS[imported.decode()]:
            if re.search(rb"\b" + qualifier + re.escape(member.encode()) + rb"\b", source):
                return True
    return False


def defines(entry, source):
    """Whether Go source, outside its comments and literals, is of entry's package and holds entry's definition."""
    _, package, pattern = entry

    def blank(token):
        text = token[0]
        if text.startswith(b"/"):
            return b"\n" if b"\n" in text else b" "
        return text[:1] * 2

    code = GO_COMMENT_OR_LITERAL.sub(blank, source)
    return bool(re.search(rb"(?m)^\s*package\s+" + package.encode() + rb"\b", code) and re.search(pattern, code))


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
             if path in MIGRATION_RUNNER and not defines(RUNNER_DEFINITION[path], at_merge.get(path, b""))]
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
    """Return why the merge does not hold what MIGRATIONS, TESTPG, CHECK, MIGRATION_RUNNER and TEMPLATE_API
    name, or whose GO_MOD does not name MODULE, or [].

    plan selects a check by these paths and names. A path that the merge lacks or holds as another
    kind, or a file that does not define its name, selects nothing for a later change at the place the
    path or name moved to. MIGRATIONS and TESTPG are directories; a CHECK entry is a directory when it
    ends in a slash and a file otherwise; a MIGRATION_RUNNER or TEMPLATE_API entry is a file. A file is a
    regular file, not a symbolic link or a submodule. A TEMPLATE_API file is inside TESTPG, which selects
    a change to it, and its import path is under MODULE. The plan job, which runs the merge's copy of this
    script, refuses such a merge. ci's wait runs the base's copy, and a merge that changes a path these
    lists name needs the plan job there."""
    definitions = {"MIGRATION_RUNNER": RUNNER_DEFINITION, "TEMPLATE_API": TEMPLATE_DEFINITION}
    named = [("MIGRATIONS", MIGRATIONS, "directory"), ("TESTPG", TESTPG, "directory")]
    named += [("CHECK", path, "directory" if path.endswith("/") else "file") for path in CHECK]
    named += [(name, path, "file") for name, listed in definitions.items() for path in listed]
    found = {}
    # -t: a listed directory that holds another listed path is shown, not only gone through.
    out = git("--literal-pathspecs", "ls-tree", "-t", "-z", "--full-tree", merge, "--",
              *(path.rstrip("/") for _, path, _ in named))
    for entry in out.split(b"\0"):
        if entry:
            meta, name = entry.split(b"\t", 1)
            mode, kind, _ = meta.split()
            found[os.fsdecode(name)] = (
                "directory" if kind == b"tree" else "file" if mode in REGULAR_FILE
                else "symbolic link" if mode == b"120000" else "submodule" if mode == b"160000"
                else f"{kind.decode()} {mode.decode()}")
    faults, files = [], []
    for path in TEMPLATE_API:
        if not path.startswith(TESTPG):
            faults.append(f"TEMPLATE_API in .github/scripts/ci-daemon-rollback.py names {path}, which is outside "
                          f"TESTPG ({TESTPG}), so a change to it selects no check: keep the file in TESTPG, or "
                          "change TESTPG to hold it.")
    for name, path, want in named:
        there = found.get(path.rstrip("/"))
        if there == want:
            if name in definitions:
                files.append((name, path))
            continue
        remedy = (f"name the file that defines {definitions[name][path][0]}" if name in definitions
                  else "name where it moved")
        held = f" ({'an' if there[0] in 'aeiou' else 'a'} {there} is there)" if there else ""
        faults.append(f"{name} in .github/scripts/ci-daemon-rollback.py names {path}, but the merge has no {want} "
                      f"there{held}: {remedy}.")
    read = [path for _, path in files] + [GO_MOD]
    # A blob:none clone, as the plan job's, holds none of these files, and fetches each file it reads by
    # itself. A diff from the empty tree that counts lines fetches them all in one request first.
    empty = git("hash-object", "-t", "tree", "--stdin", data=b"").decode().strip()
    git("--literal-pathspecs", "diff", "--numstat", "--no-renames", "--no-textconv", empty, merge, "--", *read)
    contents = blobs(merge, read)
    for name, path in files:
        entry = definitions[name][path]
        if not defines(entry, contents.get(path, b"")):
            faults.append(f"{path} no longer defines {entry[0]}: name the file that does in {name} in "
                          ".github/scripts/ci-daemon-rollback.py.")
    if not re.search(rb"(?m)^module\s+" + re.escape(MODULE.encode()) + rb"\s*$", contents.get(GO_MOD, b"")):
        faults.append(f"{GO_MOD} does not name the module {MODULE}, which TEMPLATE_API's import paths are under: "
                      "set MODULE in .github/scripts/ci-daemon-rollback.py to the module it names.")
    return faults


def output(lines):
    target = os.environ.get("GITHUB_OUTPUT")
    if target:
        with open(target, "a") as file:
            file.write("".join(f"{line}\n" for line in lines))
    else:
        print("\n".join(lines))


def run_plan(base, merge):
    # The lists first: plan reads the files they name, and a listed file of another kind cannot be read.
    faults = list_faults(merge)
    if faults:
        sys.exit("\n".join(faults))
    migrations, templates, reasons = plan(base, merge)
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

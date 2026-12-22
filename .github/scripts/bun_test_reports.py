#!/usr/bin/env python3
"""Which bun tests a CI run's jobs ran, from the records they uploaded.

A run's bun tests leave one of two records, and this reads both back. Every bun test step of
ci.yaml's run leaves the record .github/scripts/bun_test_record.py describes, and each job uploads
its records as the artifact `bun-test-reports-<the job's check run id>` in its step "Keep the bun
test reports". A Bazel bun_test target (bazel/bun/defs.bzl) has bun write its JUnit report as
Bazel's test.xml. Each leg of ci.yaml's test jobs uploads the artifact `bazel-bep-<job>-<leg>`
(.github/scripts/ci-leg.sh, .github/scripts/leg-evidence.sh), with a directory for each Bazel run:
ordinary/ for its ordinary run and, on a run that owes the daily pair, fresh/ for its run from
nothing, each holding the run's Build Event Protocol file bep.json and each target's testlogs
directory. Earlier runs uploaded each leg as `bazel-bep-<job>-<unit>-<leg>`, with bep.json,
targets.txt and testlogs/ at its root.

  bun_test_reports.py <run id> [--store DIR] [--root DIR] [--require-file PATH]...
  bun_test_reports.py --store DIR --offline [--root DIR] [--require-file PATH]...

It needs Python 3.12 or later, for shutil.rmtree's onexc.

It prints one JSON object per line, one per test:

  {"job_id", "job", "attempt", "report", "file", "name", "status", "seconds", "line"}

`attempt` is the run attempt that ran the job: a later attempt lists each job it did not re-run
again, under a new id and with no artifact, and that copy is read as the job it copies. `file` is
the test's file from the repository's root (the directory bun ran in before the file bun names);
`name` is the test's describe blocks and its own name joined by " > ", as bun's console prints it;
`status` is pass, fail, skip, todo or unselected; `seconds` is bun's own time for the test. bun
writes a test that a run's `-t` pattern does not select as skipped, as it writes a test.skip, so a
skipped test whose name (its describe blocks and its own, joined by spaces, as bun matches them)
the run's pattern does not find is `unselected`: it did not run here, and it was not skipped in
its code.

A wrapper's record is read job by job: `report` is the report's path in the artifact, and the
directory bun ran in is the report's directory.

A Bazel leg is read run by run. Its artifact's root is a run where it holds a bep.json or a
targets.txt there, as the older layout does, or holds no run directory and is no empty part's
leg; each of ordinary/ and fresh/ that it holds is a run too, and fresh/ with no ordinary/ beside
it is unknown, since a leg's ordinary run holds the tests the leg took. An artifact that holds
empty-part and nothing else is the leg of a validated empty part, which ran no test
(.github/scripts/ci-leg.sh validate writes the file, and the selection gave the leg no target): it
gives no line. Any other entry beside empty-part, a directory included, makes the leg's root a
run as above. A run is read from its bep.json (<run>/bep.json in a run directory, never the copy
of it under go-test-events/) and from its targets file, the labels it
requests: targets.txt at the root, and <run>/go-test-events/bazel/<the artifact's name after
bazel-bep->/targets.txt in a run directory. Each testResult event of a bun_test target names the
target's test.xml among its testActionOutput, and the run keeps that file at testlogs/<its path
after the first `/testlogs/`> beside its bep.json; bun_test_record.read_report reads it. A
bun_test target is one named bun_test or bun_test_<lane>, the names defs.bzl gives that macro's
targets. One whose configured tags hold BUN_RUNNER, or that is configured as one of SERVICE_KINDS,
is one whatever any file declares. Any other is left out, as the reader leaves out any other
target, where its package's BUILD.bazel under
--root, or a .bzl file of the main repository that BUILD file loads (not the files that one
loads), gives its name as a literal string to a call of another function, where none of them
gives it to a bun_test call and none gives a bun_test call a name that is no literal string
(.github/scripts/BUILD.bazel calls ci_run_targets() of families/ci_run.bzl, which gives
bun_test_reports_test to a harness_test). A loaded file the reader cannot look up, read or parse
gives no name, so a target only it declares stays unknown, on a line that names the file.
The names decide because the BEP's kind of a bun_test target without services, of a harness and of
a job's steps target is `sh_test rule`, and the runner's --junit, which marks a bun_test, is an
argument no build event holds. The directory bun ran in is the `directory` of the target's bun_test call in
its package's BUILD.bazel under --root (this checkout by default), else the package, as defs.bzl
passes it to the runner: read a run from a checkout whose BUILD files hold the run's bun_test
calls. `report` names the artifact and the target
(`bazel-bep-contracts-contracts-1 //packages/contracts:bun_test`), with the run's
directory for a run directory (`bazel-bep-test-x86_64-3/ordinary //packages/pi-legion:bun_test`),
then its run, shard and attempt where Bazel ran the target more than once. The artifact names no
check run. A run directory's job is the one job its artifact's name names: bazel-bep-<job>-<leg> is
the artifact of the matrix job named `<job> (<leg>)` (bazel-bep-test-x86_64-3 names
test-x86_64 (3)), and that job's start and end must hold the start of the run's Bazel command. For
a run at the root, whose artifact's name ends with a unit and a leg, the job it names is the
longest caller (a called workflow's job is named `<caller> / <job>`) of a job of the run that its
name begins with (bazel-bep-test-fixtures-test-fixtures-1 names test-fixtures, not test), and its
job is the job of that caller whose start and end hold the start of the run's Bazel command. Where
more than one job does (a called workflow's jobs or a matrix's legs that ran at once), the job list
cannot say which ran the leg, which the artifact's name already names, so its tests are printed
with a null job_id, `job` the caller those jobs share and `attempt` the one they share (else null),
and the record is not unknown for it; a run directory, whose artifact names one matrix job, is
unknown where more than one job matches it. A later
attempt that re-runs a leg replaces its artifact (the leg uploads with overwrite), so a leg's
tests are read from the last attempt that ran it.
A result Bazel reused rather than ran (its testResult event's `cachedLocally`, or its
`executionInfo.cachedRemotely`) describes an earlier run, not a test the job ran: each row read
from it ends with `"execution": "reused-local"` or `"reused-remote"`, as a leg's
test-results.jsonl names it (.github/scripts/leg-evidence.sh). The rows of a result Bazel ran, and
of a wrapper's record, have no `execution`.

--require-file PATH (repeatable) names a test file, from the repository's root, whose tests the
caller needs: a run whose records hold no entry of it is UNKNOWN, since printing no test of a file
shows nothing about it. A row of a reused Bazel result is no such entry.

Where a record is not whole it prints an `unknown` line instead of keeping quiet, and exits 1.
These are every such line:

  {"job_id", "job", "attempt", "report", "unknown"}, for one run of a job, `report` naming it:
    - one line for each clause of bun_test_record.py's rule the run breaks (`clause N: …`), but
      clause 4, which gives one for each failed entry, beside the tests its report holds;
    - for a Bazel bun_test target: its result names no test.xml, or one the artifact does not
      hold, or one at a URI that holds a percent escape or a `..` segment, or its test.xml breaks
      clause 2 (`clause 2: …`); one line for each failed entry of clause 4; Bazel's status for it
      is neither PASSED nor FLAKY and its report shows no failure that explains it; a `bazel test`
      holds no result for it, though its run's targets file or bep.json names it, or none in a
      configuration its bep.json names it in; its label's package is neither the root nor a
      canonical relative POSIX package, which the reader checks before it looks for any BUILD
      file; or its BUILD file under --root does not say which directory bun ran it in.
  {"job_id", "job", "attempt", "report": null, "unknown"}, for a job's whole record:
    - the job ended cancelled or timed out (beside the runs it has): its steps after the cancel
      did not run;
    - its artifact is missing or expired and has no usable cached files, or, with --offline, the
      store holds none for it;
    - the artifact could not be downloaded or unpacked (its .partial directory, or its old copy
      moved there, cannot be removed, each named with what remains of it; what the store holds at
      its name cannot be moved there; the temporary file for gh's errors cannot be made), the run
      lists no size for it, or its compressed download or the files this reader extracts exceed
      ARTIFACT_LIMIT (a run's own tests can write into it);
    - a live read whose store cannot keep its inventory does not download it;
    - its artifact is not unpacked because it holds more than MEMBER_LIMIT zip members;
    - its known artifact has not been unpacked (a stopped read left it pending, or a read that
      could not look up its name recorded it so), or its cached directory is missing from the
      offline store, or cannot be looked up there (a name longer than the filesystem allows, from
      the store's jobs.json or artifacts.json, or a link whose target it may not reach);
    - a directory of its artifact cannot be listed (a directory of mode 000): one line for each,
      naming it from the artifact's root with the error, since the runs under it are unknown;
    - its artifact holds no run, and no directory it cannot list.
  {"run", "unknown"}, `run` null with --offline:
    - the run's job list or artifact list could not be read, or gh could not start;
    - the store is no directory this reader can make or use;
    - with --offline, the store holds no jobs.json, or one this reader cannot read or did not write;
    - with or without --offline, the store holds an artifacts.json that is malformed, unreadable,
      or not an artifact id/refusal map this reader accepts;
    - an artifact of the run (or a directory of the store) is named for no job that has a step
      named "Keep the bun test reports";
    - the store cannot be listed (a directory of mode 0111), or an artifact directory in it cannot
      be looked up: an artifact it keeps that its artifacts.json does not name is unknown;
    - a live read's store cannot keep its inventory, or its job list (a store or a jobs.json it may
      not write);
    - a bazel-bep-* artifact is missing or expired with no usable cached files, cannot be downloaded
      or unpacked, exceeds a bound above, has not been unpacked, or is known but missing from the
      offline store or cannot be looked up there; holds no bep.json this reader can look up at its
      root (a directory it may not search); cannot be listed where it may be the leg of a
      validated empty part; holds fresh/ and no ordinary/; or, for a run it holds (its root,
      ordinary/ or fresh/, each line naming the run's files from the artifact's root): holds no
      bep.json, but for a run that took no target (its targets file is empty) or the leg of a
      validated empty part (above), or one that does not parse (an event id, or an id an event
      announces, of more than one key among it) or has no started event; holds no run directory,
      or no bep.json in one, that this reader can look up (a link whose target it may not reach, a
      directory it may not search); holds a targets file that cannot be read; or holds a bep.json
      with no buildFinished event (Bazel was stopped before its build ended) and no targets file it
      can read, which would name the targets Bazel had not reached;
    - a bazel-bep-* artifact's tests match no job of the run, a run directory's tests match more
      than one, or the run's job list holds no job's start to match them by (a store an older
      reader kept): they are printed with a null job_id, job and attempt, and a run directory's
      line names its bep.json;
    - a required file has no entry in any record (a row of a reused Bazel result is none);
    - the store holds no bun-test-reports-* or bazel-bep-* artifact, and its artifacts.json names
      none: a read of no artifact says nothing of which bun tests the run ran.

A job with no step of that name runs no bun test under the wrapper (rule 10 of
check-workflow-files.sh holds every job that does to one), and is not listed; a Bazel leg it ran
is read from its bazel-bep-* artifact. A leg whose job uploaded no artifact (the job was cancelled
first, or its step never started) leaves nothing to read: name the files a caller needs with
--require-file.

--store DIR keeps each artifact it downloads under DIR/<artifact name>/, with the run's job list
(each job's start and end among it) as DIR/jobs.json. DIR/artifacts.json keeps known artifact ids
and any download/unpack refusal, so missing evidence stays UNKNOWN offline, even beside other
reports of a required file. The inventory is published atomically on the store's filesystem.
A live read publishes that inventory before its job list, so an interrupted first snapshot cannot
hide known pending artifacts offline.
Successful cached files remain usable after remote expiry or omission, including legacy stores
with no inventory or no known id, except a copy the first read to record it could not reach: that
read records it as pending, and a later read refuses it once its artifact expires. A known
changed artifact id replaces its cached files: the old copy is first moved to the artifact's
.partial directory, which holds whatever a stopped or failed replacement left and which the
artifact's next download removes or names; an unsuccessful replacement cannot reuse the old files.
A refusal or absent cached files remains UNKNOWN. Malformed or unreadable inventories are refused
in both live and offline reads.

A read that fails to see or record the store changes nothing it cannot account for. Where the
store cannot be listed, each artifact name the inventory or the run names is looked up on its
own. The read decides nothing from a lookup that failed: a known name whose lookup fails, in a
store it can list or not, is refused, and keeps the record the store had while the run lists no
other id for it, else gets a pending record, or an expired one where the run lists it expired.
Once the inventory cannot be published, the read writes nothing more to the store.

--offline reads DIR alone. Its tests are in bun_test_reports.test.sh.

Each compressed artifact is bounded to 64 MiB and 10,000 zip members. A wrapper artifact's entire
unpacked size is bounded to 64 MiB. For a Bazel artifact that bound covers only each run's bep.json
and targets file, the empty-part of an archive that holds that member alone, the reports of the
results of targets named as defs.bzl names a bun_test target, and their .t pattern sidecars if
present: unrelated logs and outputs, and the copy of a run's build events under go-test-events/,
are not unpacked. The name alone chooses those reports, not a BUILD file under --root, so a store
reads the same under any root. An empty-part beside any other member, a directory included, is not
unpacked, so a store never reads as the leg of an empty part that its archive was not.
"""
import argparse
import ast
import functools
import io
import json
import math
import os
import posixpath
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import zipfile
from datetime import datetime, timezone
from pathlib import Path, PurePosixPath

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
from bun_test_record import (  # noqa: E402
    NO_FILE, PATTERN, PREFIX, UPLOAD_STEP, beside, held, read_report, read_run, runs)

# A job that ended so: its steps after the cancel did not run.
CUT_SHORT = ("cancelled", "timed_out")
# A job's own tests can write into its artifact. Bound each compressed download and the total
# files extracted for this reader; a Bazel leg's unrelated logs and outputs are not extracted.
ARTIFACT_LIMIT = 64 * 1024 * 1024
# All zip entries count, including the unrelated files a Bazel reader does not extract.
MEMBER_LIMIT = 10_000
PARTIAL = ".partial"
MISSING = "is missing (the run lists no such artifact)"
EXPIRED = "is expired"
PENDING = "has not been unpacked"
# The name of a Bazel leg's artifact begins so; the Build Event Protocol file of each Bazel run it
# holds, and the run's list of targets, empty for a run that took none (which then runs nothing and
# writes no BEP).
BAZEL_PREFIX = "bazel-bep-"
BEP = "bep.json"
TARGETS = "targets.txt"
# The directories of a current leg's Bazel runs (.github/scripts/ci-leg.sh): ordinary/ for its
# ordinary run, and fresh/ for its run from nothing on a run that owes the daily pair. The older
# layout holds its one run at the artifact's root.
BAZEL_RUNS = ("ordinary", "fresh")
# The file .github/scripts/ci-leg.sh validate writes at a leg's root, the selection manifest's
# SHA-256, where the selection gave the leg no target: the leg then runs no test, so its artifact
# holds this file alone and no Bazel run.
EMPTY_PART = "empty-part"
# What follows the caller of a leg's job in the name of its artifact of the older layout, after
# BAZEL_PREFIX: `-<unit>-<leg>`.
ROOT_LEG = r"-.+-[0-9]+"
# The name of a matrix job, `<job> (<leg>)`: .github/scripts/ci-leg.sh uploads a current leg's
# artifact as bazel-bep-<job>-<leg>, so that name names its job exactly.
MATRIX_JOB = re.compile(r"(.+) \((.+)\)")
# A label of the main repository, and the names bazel/bun/defs.bzl gives a bun_test target.
LABEL = re.compile(r"@{0,2}//([^:]*):(.+)")
BUN_TARGET = re.compile(r"bun_test(_.+)?")
# The tag bazel/bun/defs.bzl gives every Bun test target but the public one of a bun_test with
# services (it moves the tag to that test's inner target): a target that carries it is a bun_test.
BUN_RUNNER = "bun-runner"
# The kinds of that public test (bazel/sh/defs.bzl's service_runner_test, a rules_itest
# service_test that a deadline wraps in a timed_service_test): a target of one is a bun_test.
SERVICE_KINDS = ("service_test rule", "timed_service_test rule")
# The build events whose ids name a target in a configuration.
CONFIGURED = ("targetCompleted", "testSummary", "testResult")
# The statuses of a Bazel test result that need no failure in its report to explain them.
PASSING = ("PASSED", "FLAKY")
# The checkout whose BUILD files say which directory bun ran a bun_test target in.
ROOT = Path(__file__).resolve().parents[2]
# A keyword of a bun_test call whose value is no literal string or None.
UNREAD = object()


def gh(repo: str, path: str, paginate: bool = False):
    """The answer to one REST read, parsed; with `paginate`, every page of the answer, in order, as
    one list (`gh api --paginate --slurp`)."""
    args = ["gh", "api", *(["--paginate", "--slurp"] if paginate else []), f"repos/{repo}/{path}"]
    return json.loads(subprocess.run(args, check=True, capture_output=True, text=True).stdout)


def stamp(text) -> float:
    """An RFC 3339 time, as GitHub's REST answers and Bazel's JSON build events write one, in epoch
    seconds."""
    if not isinstance(text, str):
        raise ValueError(f"{text!r} is not a time")
    time = datetime.fromisoformat(text.replace("Z", "+00:00"))
    return (time if time.tzinfo else time.replace(tzinfo=timezone.utc)).timestamp()


def run_jobs(repo: str, run: str) -> list:
    """Every job of every attempt of the run, with the attempt that ran it, its start and end, and
    its steps' names and conclusions, one attempt at a time and 30 jobs a page: GitHub can answer a
    page of 100 jobs of a large run with HTTP 502 after about 11 s, a page of 50 can take nearly as
    long, and a page of 30 answers well within it (dispatch-browser-run-reads.sh's head)."""
    attempts = gh(repo, f"actions/runs/{run}")["run_attempt"]
    jobs = {}
    for attempt in range(1, attempts + 1):
        for page in gh(repo, f"actions/runs/{run}/attempts/{attempt}/jobs?per_page=30", paginate=True):
            for j in page["jobs"]:
                # A later attempt lists the jobs it did not re-run again, under new ids but with
                # their first run's start and end; the artifact is the first id's, so the copy is
                # folded into it.
                jobs.setdefault((j["name"], j["started_at"], j["completed_at"]), {**j, "attempt": attempt})
    return [{"id": j["id"], "name": j["name"], "conclusion": j["conclusion"], "attempt": j["attempt"],
             "steps": [{"name": s["name"], "conclusion": s["conclusion"]} for s in j["steps"]],
             "started_at": j["started_at"], "completed_at": j["completed_at"]}
            for j in jobs.values()]


def load_jobs(path: Path) -> list:
    """The job list --store kept, held to the shape run_jobs writes: a store of another reader, or
    of this one before it kept the attempt, is refused rather than read with a value it lacks. A
    job's start and end may be absent (a store kept before the reader read Bazel legs): no Bazel leg
    is then matched to it."""
    jobs = json.loads(path.read_text())
    if not isinstance(jobs, list):
        raise ValueError("it is not a list")
    for job in jobs:
        if not (isinstance(job.get("id"), int) and isinstance(job.get("name"), str)
                and isinstance(job.get("attempt"), int) and "conclusion" in job
                and all(isinstance(s.get("name"), str) and "conclusion" in s for s in job["steps"])):
            raise ValueError(f"the job {json.dumps(job)[:200]} lacks its id, name, conclusion, attempt or steps")
        for time in (job.get("started_at"), job.get("completed_at")):
            if time is not None:
                stamp(time)
    return jobs


def load_inventory(path: Path) -> dict:
    """The artifact inventory --store kept, each artifact's name mapped to its id and refusal, held
    to the shape main writes; {} where the store holds none (a new store, or one an older reader
    kept)."""
    try:
        inventory = json.loads(path.read_text())
    except FileNotFoundError:
        return {}
    if not isinstance(inventory, dict) or any(
            not isinstance(record, dict)
            or "id" not in record or not (record["id"] is None or isinstance(record["id"], int))
            or "refusal" not in record
            or not (record["refusal"] is None or isinstance(record["refusal"], str))
            for record in inventory.values()):
        raise ValueError("it is not an artifact id/refusal map")
    return inventory


def same_artifact(old: dict, artifact) -> bool:
    """Whether `old`, a record the store kept, can be of the artifact the run lists as `artifact`:
    the run lists none of that name, the record holds no id, or the two ids are equal."""
    return artifact is None or old["id"] is None or old["id"] == artifact["id"]


def inventory_record(old, artifact, kept: bool) -> dict:
    """A live read's inventory record of one artifact, from `old`, the record the store kept (None
    for none), `artifact`, the run's listing of it (None where the run lists none), and `kept`,
    whether the store holds its directory: the listed id, else the old one; and no refusal where
    those cached files are usable (the old record holds no refusal and no id the listing changes),
    else why the artifact has no usable files: MISSING, EXPIRED, or PENDING, a download to come."""
    cached = kept and (old is None or (old["refusal"] is None and same_artifact(old, artifact)))
    if artifact:
        ident = artifact["id"]
    elif old:
        ident = old["id"]
    else:
        ident = None
    if cached:
        refusal = None
    elif artifact is None:
        refusal = MISSING
    elif artifact["expired"]:
        refusal = EXPIRED
    else:
        refusal = PENDING
    return {"id": ident, "refusal": refusal}


def stored_artifacts(store: Path, known):
    """The names of the store's artifact directories: each named for a wrapper or Bazel artifact,
    and none the .partial directory of a download cut short; and, as (path, OSError), the store if
    its listing failed and each such directory whose lookup did, read with the error sort runs()
    reads its walk with. Where the listing fails, each name of `known` is looked up on its own: a
    name the reader could not see is never absent."""
    try:
        entries = list(store.iterdir())
        refused = []
    except OSError as error:
        if error.errno in NO_FILE:
            return set(), []
        entries, refused = [store / name for name in known], [(store, error)]
    names = set()
    for path in entries:
        if path.name.endswith(PARTIAL) or not path.name.startswith((PREFIX, BAZEL_PREFIX)):
            continue
        found, error = held(path, stat.S_ISDIR)
        if error is not None:
            refused.append((path, error))
        elif found:
            names.add(path.name)
    return names, refused


def run_artifacts(repo: str, run: str) -> dict:
    return {a["name"]: a for page in gh(repo, f"actions/runs/{run}/artifacts?per_page=100", paginate=True)
            for a in page["artifacts"] if a["name"].startswith((PREFIX, BAZEL_PREFIX))}


def remains(path: Path) -> str:
    """What is left at `path`: nothing, the entry itself, or the entries of a directory from it, at
    most ten and how many more."""
    if not os.path.lexists(path):
        return "nothing remains of it"
    left = []
    if os.path.isdir(path) and not os.path.islink(path):
        for here, dirs, files in os.walk(path, onerror=lambda error: left.append(
                f"{os.path.relpath(error.filename, path)} (unlisted)")):
            left += [os.path.relpath(os.path.join(here, name), path) for name in dirs + files]
    left = left or [path.name]
    return "what remains of it: " + ", ".join(left[:10]) + (f" and {len(left) - 10} more" if len(left) > 10 else "")


def remove(path: Path):
    """Removes `path`: a directory and all it holds, or the entry itself where it is a file or a
    symbolic link, never what a link names. An entry that vanishes on the way is gone already, as
    rmtree takes it from Python 3.13 on. None once nothing is left there; else the error that stopped
    it, which names its cause and its entry, and what remains, so no old file stays unnamed."""
    def gone(function, entry, error):
        if not isinstance(error, FileNotFoundError):
            raise error

    try:
        if os.path.islink(path) or not os.path.isdir(path):
            os.unlink(path)
        else:
            shutil.rmtree(path, onexc=gone)
    except FileNotFoundError:
        return None
    except OSError as error:
        return f"{error}; {remains(path)}"
    return None


def replace(repo: str, artifact: dict, where: Path):
    """Downloads `artifact` to `where`, the reason it could not instead. Its .partial directory,
    which holds whatever a stopped or failed replacement left, is cleared first; what the store
    holds at `where` is then moved there and removed. A stopped or failed replacement leaves the
    old copy whole at its name or nothing there, and what is left in the .partial directory the
    artifact's next download removes or names."""
    partial = where.with_name(where.name + PARTIAL)
    error = remove(partial)
    if error is not None:
        return f"could not be unpacked: its .partial directory {partial} cannot be removed: {error}"
    if os.path.lexists(where):
        try:
            where.rename(partial)
        except OSError as error:
            return f"could not be unpacked: what the store holds at {where} cannot be moved to {partial}: {error}"
        error = remove(partial)
        if error is not None:
            return f"could not be unpacked: its old copy, moved to {partial}, cannot be removed: {error}"
    return download(repo, artifact, where)


def download(repo: str, artifact: dict, into: Path):
    """Unpacks the files this reader needs, or gives the reason it could not. The compressed
    download and the sum of extracted file sizes are each bounded to ARTIFACT_LIMIT. A Bazel leg
    needs only the bep.json and targets file of the run at its root and of each run directory
    (run_members), its EMPTY_PART where the archive holds that member alone, and the reports and
    pattern sidecars of the results of the targets bun_target names in each bep.json, kept beside
    it: the label alone chooses them, never a BUILD file under --root, so the store reads the same
    under any root. An EMPTY_PART beside any other member, a directory included, stays packed: the
    archive's other entries are not all unpacked, so the store would read as an empty part's leg
    that the archive is not.
    Wrapper artifacts keep the whole archive's bound. Every zip is held to MEMBER_LIMIT before any
    extraction. It unpacks into the artifact's .partial directory, which it makes anew: one already
    there, made after replace() cleared it, is refused, never unpacked over."""
    bound = f"the bound of {ARTIFACT_LIMIT:,} bytes"
    listed = artifact.get("size_in_bytes")
    if not isinstance(listed, int):
        return f"is not downloaded: the run lists no size for it ({listed!r}), so it cannot be held to {bound}"
    if listed > ARTIFACT_LIMIT:
        return f"is not downloaded: the run lists it at {listed:,} bytes, above {bound}"
    try:
        errors = tempfile.TemporaryFile()
    except OSError as error:
        return f"could not be downloaded: the temporary file for gh's errors cannot be made: {error}"
    try:
        with errors, subprocess.Popen(
                ["gh", "api", f"repos/{repo}/actions/artifacts/{artifact['id']}/zip"],
                stdout=subprocess.PIPE, stderr=errors) as process:
            data = process.stdout.read(ARTIFACT_LIMIT + 1)
            if len(data) > ARTIFACT_LIMIT:
                process.kill()
                return f"is not unpacked: its download holds more than {bound}"
            status = process.wait()
            if status:
                errors.seek(0)
                error = subprocess.CalledProcessError(status, process.args)
                return f"could not be downloaded: {errors.read().decode(errors='replace').strip() or error}"
    except OSError as error:
        return f"could not be downloaded: gh could not start: {error}"
    partial = into.with_name(into.name + PARTIAL)
    try:
        with zipfile.ZipFile(io.BytesIO(data)) as zipped:
            members = zipped.infolist()
            if len(members) > MEMBER_LIMIT:
                return f"is not unpacked: it holds {len(members):,} members, above the bound of {MEMBER_LIMIT:,}"
            bazel = into.name.startswith(BAZEL_PREFIX)
            if bazel:
                parts = [run_members(into.name, bazel_run) for bazel_run in (None, *BAZEL_RUNS)]
                metadata = {member for part in parts for member in part}
                if [member.filename for member in members] == [EMPTY_PART]:
                    metadata.add(EMPTY_PART)
                needed = [member for member in members if member.filename in metadata]
            else:
                needed = members
            unpacked = sum(member.file_size for member in needed)
            if unpacked > ARTIFACT_LIMIT:
                return f"is not unpacked: its members unpack to {unpacked:,} bytes, above {bound}"
            partial.mkdir()
            zipped.extractall(partial, needed)
            if bazel:
                reports = set()
                for bep, _ in parts:
                    found, error = held(partial / bep)
                    if error is not None:
                        return f"could not be unpacked: {error}"
                    if not found:
                        continue
                    leg, why = read_bep(partial, bep, bun_target)
                    if not why:
                        reports.update(selected.relative_to(partial).as_posix()
                                       for _, _, _, outputs, _, _ in leg["results"]
                                       if (path := kept((partial / bep).parent, outputs.get("test.xml"))) is not None
                                       for selected in (path, beside(path, PATTERN)))
                needed = [member for member in members if member.filename in reports]
                unpacked += sum(member.file_size for member in needed)
                if unpacked > ARTIFACT_LIMIT:
                    return f"is not unpacked: its members unpack to {unpacked:,} bytes, above {bound}"
                zipped.extractall(partial, needed)
        partial.rename(into)
    except (zipfile.BadZipFile, OSError) as error:
        return f"could not be unpacked: {error}"
    return None


def bun_target(label):
    """(package, name) of a label of the main repository named as defs.bzl names a bun_test target,
    else None."""
    found = LABEL.fullmatch(label)
    return (found[1], found[2]) if found and BUN_TARGET.fullmatch(found[2]) else None


def harness(root: Path, label, tags, kind) -> bool:
    """Whether the bun_test-named `label`, configured with `tags` as `kind`, is a harness the reader
    leaves out: never a target tagged BUN_RUNNER, which bazel/bun/defs.bzl gives every Bun test
    target but the public one of a bun_test with services, nor one of SERVICE_KINDS, that public
    one's kinds; else a target other_target says another function's call declares."""
    return BUN_RUNNER not in tags and kind not in SERVICE_KINDS and other_target(root, *bun_target(label))


def execution(result: dict) -> str:
    """How Bazel came by a testResult event's result: reused-local (cachedLocally), reused-remote
    (executionInfo.cachedRemotely) or executed, as .github/scripts/leg-evidence.sh names it in a
    leg's test-results.jsonl."""
    if result.get("cachedLocally") is True:
        return "reused-local"
    if result.get("executionInfo", {}).get("cachedRemotely") is True:
        return "reused-remote"
    return "executed"


def read_bep(where: Path, member: str, bun):
    """What a run's bep.json, the artifact's `member` unpacked under `where`, one build event a line,
    says of the targets whose labels `bun` takes: the command, the start of the Bazel command in
    epoch seconds (None where its started event gives none), whether a buildFinished event ended it,
    the labels its patterns expanded to or Bazel configured, each label's configured tags, the
    configurations each label is announced or completed in (the id of each targetCompleted,
    testSummary or testResult event, or of one an event announces), and each testResult event as
    (label, (run, shard, attempt), status, {output name: URI}, execution(), configuration). The
    reason it cannot be read instead, which names `member`: among them an id, or an announced id,
    that holds more than one key, which a build event never writes."""
    try:
        # One event a line, so split at "\n" alone: str.splitlines also splits at U+0085, U+2028 and
        # U+2029, which a JSON string (a progress event's stderr) may hold raw.
        lines = (where / member).read_text().split("\n")
    except (OSError, UnicodeDecodeError) as error:
        return None, f"holds a {member} that cannot be read: {error}"
    leg = {"command": None, "start": None, "finished": False, "bun": set(), "tags": {}, "configured": {},
           "kinds": {}, "results": []}

    def single(ident, what: str):
        if not isinstance(ident, dict):
            raise TypeError(f"{what} is no object")
        if len(ident) != 1:
            raise ValueError(f"{what} holds {len(ident)} keys, where a build event's id holds one")
        kind, value = next(iter(ident.items()))
        if kind in CONFIGURED and bun(value["label"]):
            leg["configured"].setdefault(value["label"], set()).add(configuration(value))
        return kind, value

    for number, line in enumerate(lines, 1):
        if not line.strip():
            continue
        try:
            event = json.loads(line)
            kind, ident = single(event["id"], "its id")
            children = [single(child, "an id it announces") for child in event.get("children", [])]
            if kind == "started":
                started = event["started"]
                leg["command"] = started.get("command")
                if "startTimeMillis" in started:
                    # OverflowError where no float holds the seconds: an integer of hundreds of
                    # digits, or JSON's Infinity.
                    leg["start"] = int(started["startTimeMillis"]) / 1000
                elif "startTime" in started:
                    leg["start"] = stamp(started["startTime"])
            elif kind == "buildFinished":
                leg["finished"] = True
            elif kind == "pattern":
                leg["bun"].update(child["label"] for child_kind, child in children
                                  if child_kind == "targetConfigured" and bun(child["label"]))
            elif kind == "targetConfigured":
                if bun(ident["label"]):
                    leg["bun"].add(ident["label"])
                    leg["tags"][ident["label"]] = set(event.get("configured", {}).get("tag", []))
                    leg["kinds"][ident["label"]] = event.get("configured", {}).get("targetKind")
            elif kind == "testResult" and bun(ident["label"]):
                result = event.get("testResult", {})
                outputs = {output["name"]: output.get("uri") for output in result.get("testActionOutput", [])}
                label = ident["label"]
                leg["bun"].add(label)
                leg["results"].append((label, tuple(ident.get(k, 1) for k in ("run", "shard", "attempt")),
                                       result.get("status", "NO_STATUS"), outputs, execution(result),
                                       configuration(ident)))
        except (ValueError, OverflowError, RecursionError, KeyError, TypeError, AttributeError) as error:
            return None, f"holds a {member} that does not parse at line {number}: {type(error).__name__}: {error}"
    return leg, None


def configuration(ident: dict):
    """The configuration id a build event's id names, or None for one that names none."""
    return ident.get("configuration", {}).get("id")


def run_members(name: str, bazel_run):
    """The paths, from the root of the artifact `name`, of a Bazel run's bep.json and of its targets
    file: bep.json and targets.txt for the older layout's run at the root (bazel_run None); for a run
    directory, its bep.json and the targets.txt that .github/scripts/leg-evidence.sh writes into the
    run's Go ledger before Bazel starts. The copy of the build events that leg-evidence.sh keeps
    beside that targets.txt is no run of its own, and is never read."""
    if bazel_run is None:
        return BEP, TARGETS
    return f"{bazel_run}/{BEP}", f"{bazel_run}/go-test-events/bazel/{name.removeprefix(BAZEL_PREFIX)}/{TARGETS}"


def leg_targets(path: Path):
    """The labels of a run's targets file (run_members), the labels the run requests (an empty one
    for a run that took no target, which then runs nothing), or None where the artifact holds none
    it can read; and the error a read of one it holds raised (a NO_FILE error is none)."""
    try:
        return path.read_text().split(), None
    except OSError as error:
        return None, (None if error.errno in NO_FILE else error)
    except UnicodeDecodeError as error:
        return None, error


def kept(where: Path, uri):
    """The copy in the artifact of a file Bazel wrote under testlogs/: a leg keeps each target's
    testlogs directory at testlogs/<its path after the first /testlogs/ of its file:// URI> under
    `where`, the directory of its run's bep.json (.github/scripts/leg-evidence.sh; the older layout
    at the artifact's root). None for a URI of no such path, and for one that is no file:/// URI or
    holds a percent escape, a `..` segment, a ? or a # anywhere: a reader that decodes, folds or
    cuts them, or takes what follows file:// as a host, names another file, so neither this reader
    nor the proof reader's profile reads such a URI."""
    if not isinstance(uri, str) or not uri.startswith("file:///") or any(c in uri for c in "%?#") \
            or ".." in PurePosixPath(uri.removeprefix("file://")).parts:
        return None
    _, found, rest = uri.partition("/testlogs/")
    parts = PurePosixPath(rest).parts
    if not found or not parts or rest.startswith("/"):
        return None
    return where.joinpath("testlogs", *parts)


def literal(node):
    return node.value if isinstance(node, ast.Constant) and (node.value is None or isinstance(node.value, str)) \
        else UNREAD


def file_calls(tree):
    """(name, directory) of each bun_test call of a parsed BUILD or .bzl file, each a literal
    string, None for a directory the call does not give, or UNREAD, and the literal names the file
    gives its calls of other functions (a harness_test's). A bun_test call is a call of bun_test, or
    of a name a load call of the file binds to bun_test (load(":defs.bzl", alias = "bun_test"))."""
    bun = {"bun_test"} | {keyword.arg for node in ast.walk(tree)
                          if isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id == "load"
                          for keyword in node.keywords if keyword.arg and literal(keyword.value) == "bun_test"}
    calls, others = [], set()
    for node in ast.walk(tree):
        if not isinstance(node, ast.Call):
            continue
        keywords = {keyword.arg: keyword.value for keyword in node.keywords if keyword.arg}
        name = literal(keywords["name"]) if "name" in keywords else UNREAD
        if isinstance(node.func, ast.Name) and node.func.id in bun:
            calls.append((name, literal(keywords["directory"]) if "directory" in keywords else None))
        elif isinstance(name, str):
            others.add(name)
    return calls, others


def loaded(root: Path, package: str, tree):
    """The path under `root` of each file the parsed BUILD file of `package` loads from the main
    repository: the first argument of a load call, a literal label `:<file>` of the package or
    `//<directory>:<file>` (also after `@` or `@@`). A label of another repository or of another
    form, or one whose path leaves the root, gives none."""
    for node in ast.walk(tree):
        if not (isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id == "load"
                and node.args):
            continue
        label = literal(node.args[0])
        if not isinstance(label, str):
            continue
        if label.startswith(":"):
            file = posixpath.join(package, label[1:])
        elif found := LABEL.fullmatch(label):
            file = posixpath.join(found[1], found[2])
        else:
            continue
        file = posixpath.normpath(file)
        if not (file.startswith("/") or file.split("/")[0] == ".."):
            yield root / file


def loaded_names(path: Path):
    """The literal names the .bzl file at `path` gives its calls of other functions than bun_test,
    those it gives its bun_test calls, and whether any of its bun_test calls gives a name that is no
    literal; or, where the file cannot be looked up, read or parsed, no names and the reason, which
    the unknown line of a target only that file declares names."""
    found, error = held(path)
    if error is not None:
        return set(), set(), False, f"{path} cannot be looked up: {error}"
    if not found:
        return set(), set(), False, f"{path} is no file"
    try:
        calls, others = file_calls(ast.parse(path.read_text(), str(path)))
    except OSError as error:
        return set(), set(), False, f"{path} cannot be read: {error}"
    except (UnicodeDecodeError, SyntaxError, ValueError, RecursionError) as error:
        return set(), set(), False, f"{path} does not parse: {error}"
    return others, {name for name, _ in calls if isinstance(name, str)}, \
        any(name is UNREAD for name, _ in calls), None


@functools.cache
def bun_calls(root: Path, package: str):
    """(name, directory) of each bun_test call of the package's BUILD file under `root` (file_calls);
    the literal names that file, and each .bzl file it loads from the main repository (loaded, but
    not the files those load), give their calls of other functions (a harness_test's), and those
    they give their bun_test calls; whether any bun_test call of those files gives a name that is
    no literal; the reason each loaded file that cannot be read gives no name (loaded_names); or
    the reason the package is invalid (neither the root nor a canonical relative POSIX package,
    which it checks before it looks for a BUILD file) or its BUILD file cannot be read."""
    if package and ("\\" in package or "\0" in package
                    or any(part in ("", ".", "..") for part in package.split("/"))):
        return None, None, None, None, None, f"the package {package!r} is not a canonical relative POSIX package"
    build = None
    for file in ("BUILD.bazel", "BUILD"):
        found, error = held(root / package / file)
        if error is not None:
            return None, None, None, None, None, (f"the BUILD file of the package {package or '(the root)'} cannot "
                                                  f"be looked up: {error}")
        if found:
            build = root / package / file
            break
    if build is None:
        return None, None, None, None, None, f"{root} holds no BUILD file of the package {package or '(the root)'}"
    try:
        tree = ast.parse(build.read_text(), str(build))
    except OSError as error:
        return None, None, None, None, None, f"{build} cannot be read: {error}"
    except (UnicodeDecodeError, SyntaxError, ValueError, RecursionError) as error:
        return None, None, None, None, None, f"{build} does not parse: {error}"
    calls, others = file_calls(tree)
    named = {called for called, _ in calls if isinstance(called, str)}
    opaque = any(called is UNREAD for called, _ in calls)
    unread = []
    for path in loaded(root, package, tree):
        other, bun, unnamed, why = loaded_names(path)
        others |= other
        named |= bun
        opaque |= unnamed
        if why:
            unread.append(why)
    return calls, others, named, opaque, unread, None


def other_target(root: Path, package: str, name: str) -> bool:
    """Whether the package's BUILD file under `root`, or a .bzl file it loads (bun_calls), gives
    `name`, a literal string, to a call of a function other than bun_test, and none of them gives
    it to a bun_test call: such a target is named as defs.bzl names a bun_test's and is none
    (//.github/scripts:bun_test_reports_test is a harness_test, which families/ci_run.bzl declares
    for that BUILD file). A package where any bun_test call of those files gives a name that is no
    literal declares no such target, since that call (a list comprehension's, or a macro's that
    passes its own name on) can name any target. An invalid package, a BUILD file that cannot be
    read, or files that give the name to no call say no, so bun_directory names the target unknown
    rather than leave a bun_test out."""
    _, others, named, opaque, _, why = bun_calls(root, package)
    return why is None and not opaque and name in others and name not in named


def bun_directory(root: Path, package: str, name: str):
    """The directory, from the repository's root ("" for the root), bun ran the bun_test target
    //package:name in: the `directory` its call in the package's BUILD file gives (a .bzl file that
    file loads gives none), else the package, as bazel/bun/defs.bzl passes it to
    bazel/bun/runner.sh. A call whose name is no literal (a list comprehension's) is the target's
    only when no such call of the file gives a directory. The reason it cannot be read instead."""
    calls, _, _, _, unread, why = bun_calls(root, package)
    if why:
        return None, f"the directory bun ran it in is unknown: {why}"
    given = [directory for called, directory in calls if called == name]
    if not given and any(called is UNREAD for called, _ in calls) \
            and all(directory is None for called, directory in calls if called is UNREAD):
        given = [None]
    if not given:
        lost = "".join(f"; {reason}, so a target only it declares is unread" for reason in unread)
        return None, (f"the directory bun ran it in is unknown: the BUILD file of {package or '(the root)'} under "
                      f"{root} has no bun_test call named {name!r} whose directory it can read{lost}")
    directory = package if given[0] is None else given[0]
    if directory is UNREAD:
        return None, "the directory bun ran it in is unknown: its bun_test call gives one that is no literal string"
    directory = posixpath.normpath(directory) if directory else "."
    if directory.startswith("/") or directory.split("/")[0] == "..":
        return None, f"the directory bun ran it in, {directory!r}, is not under the repository's root"
    return ("" if directory == "." else directory), None


def caller(job: dict) -> str:
    """The job of the workflow that a job of the run belongs to, by its name: a called workflow's
    job is named `<caller> / <job>`, and a matrix adds ` (...)`."""
    return job["name"].split(" / ", 1)[0].split(" (", 1)[0]


def job_head(job: dict) -> dict:
    """The job_id, job and attempt that open each line of the job of the run."""
    return {"job_id": job["id"], "job": job["name"], "attempt": job["attempt"]}


def start_date(start):
    """The start of a leg's Bazel command, given in epoch seconds, as a UTC datetime; None where
    its bep.json gives none, or one outside the years 1 to 9999, which no datetime holds."""
    if start is None:
        return None
    try:
        return datetime.fromtimestamp(start, timezone.utc)
    except (ValueError, OverflowError, OSError):
        return None


def leg_jobs(name: str, start, jobs: list, current: bool) -> list:
    """The jobs of the run that can have run a Bazel run of the leg the artifact `name` names, and
    whose start and end, which GitHub gives in whole seconds, hold `start`, the start of the run's
    Bazel command. For a run directory of a current leg (`current`), the job is the matrix job whose
    name, `<job> (<leg>)`, gives the artifact's name, bazel-bep-<job>-<leg>. For the older layout's
    run at the artifact's root, `bazel-bep-<job>-<unit>-<leg>`, it is each job whose caller (caller())
    is the job the artifact names, followed in its name by ROOT_LEG, the longest caller that fits
    where more than one does (test and test-fixtures both fit
    bazel-bep-test-fixtures-test-fixtures-1, which names test-fixtures). A start outside the years 1
    to 9999 (start_date gives no date for it) matches no job, though a job of a run in progress,
    which has no end yet, would hold it."""
    if start_date(start) is None:
        return []
    leg = name.removeprefix(BAZEL_PREFIX)
    ran = [job for job in jobs if job["conclusion"] != "skipped" and job.get("started_at") is not None]
    if current:
        fits = [job for job in ran
                if (matrix := MATRIX_JOB.fullmatch(job["name"])) and f"{matrix[1]}-{matrix[2]}" == leg]
    else:
        fits = [job for job in ran if re.fullmatch(re.escape(caller(job)) + ROOT_LEG, leg)]
        # Of two callers that fit, one begins the other, and the artifact names the longer.
        longest = max((len(caller(job)) for job in fits), default=0)
        fits = [job for job in fits if len(caller(job)) == longest]
    found = []
    for job in fits:
        begun, ended = job["started_at"], job.get("completed_at")
        if stamp(begun) - 1 <= start <= (math.inf if ended is None else stamp(ended) + 1):
            found.append(job)
    return found


def empty_part_alone(where: Path):
    """Whether the artifact's directory `where` holds EMPTY_PART, a file, and nothing beside it: the
    leg of a validated empty part, which ran no test; and the error its listing raised, where it
    cannot be listed."""
    try:
        names = [entry.name for entry in os.scandir(where)]
    except OSError as error:
        return False, error
    return names == [EMPTY_PART] and held(where / EMPTY_PART)[0], None


def leg_lines(run, name: str, where: Path, jobs: list, root: Path):
    """Each line of the bazel-bep artifact `name`, unpacked at `where`: for each Bazel run it holds, a
    row for each test of its bun_test targets, and each unknown line. The artifact's root is such a
    run where it holds a bep.json or targets.txt, as the older layout does, or holds no run
    directory and is no empty part's leg (empty_part_alone): such a leg ran no Bazel run, and gives
    no line. Each of BAZEL_RUNS is a run where the artifact holds that directory; a fresh/ run with
    no ordinary/ beside it is unknown, since a leg's ordinary run holds the tests the leg took. Each
    line of a run directory names the run's own files from the artifact's root, and its report
    `<artifact>/<run> <label>`."""
    def leg_unknown(why: str) -> dict:
        return {"run": run, "unknown": f"the artifact {name} {why}"}

    def unsearchable(member: str, error: OSError) -> dict:
        return leg_unknown(f"holds no {member} this reader can look up ({error}), so the bun_test targets its leg "
                           "ran are unknown")

    def bun_named(label) -> bool:
        return bun_target(label) is not None

    def run_lines(bazel_run, found: bool, listed, unread):
        # The run at the artifact's root (bazel_run None) or in its directory bazel_run, whose bep.json
        # the artifact holds or not (`found`), and whose targets file leg_targets read.
        bep, targets = run_members(name, bazel_run)
        prefix = name if bazel_run is None else f"{name}/{bazel_run}"
        if unread is not None:
            yield leg_unknown(f"holds a {targets} that cannot be read ({unread}), so a bun_test target only it names "
                              "is unknown")
        if not found:
            if listed != []:
                took_none = f"a leg that took no target uploads an empty {TARGETS} alone" if bazel_run is None \
                    else f"a run that took no target has an empty {targets}"
                yield leg_unknown(f"holds no {bep}, so the bun_test targets its leg ran are unknown ({took_none})")
            return
        leg, why = read_bep(where, bep, bun_named)
        if why:
            yield leg_unknown(f"{why}, so the bun_test targets its leg ran are unknown")
            return
        if leg["command"] is None:
            yield leg_unknown(f"holds a {bep} with no started event, which Bazel writes first, so the bun_test "
                              "targets its leg ran are unknown")
            return
        if not leg["finished"] and listed is None:
            yield leg_unknown(f"holds a {bep} with no buildFinished event and no {targets} it can read: Bazel was "
                              "stopped before its build ended, so a bun_test target it had not reached is unknown")
        # A bun_test target the run took is in its targets file, or in its build events.
        took = leg["bun"] | {label for label in listed or () if bun_named(label)}
        left_out = {label for label in took
                    if harness(root, label, leg["tags"].get(label, ()), leg["kinds"].get(label))}
        expected = took - left_out
        results = [result for result in leg["results"] if result[0] not in left_out]
        tested = leg["command"] == "test"
        if not results and not (tested and expected):
            return
        matched = leg_jobs(name, leg["start"], jobs, bazel_run is not None)
        if len(matched) == 1:
            head = job_head(matched[0])
        elif matched and bazel_run is None:
            # More than one job of the caller the artifact names ran then (a called workflow's jobs
            # or a matrix's legs): the job list does not say which ran the leg, which the artifact's
            # name already names, and the record is whole, so its tests are printed with no check
            # run and the caller they share.
            attempts = {job["attempt"] for job in matched}
            head = {"job_id": None, "job": caller(matched[0]),
                    "attempt": attempts.pop() if len(attempts) == 1 else None}
        elif matched:
            head = {"job_id": None, "job": None, "attempt": None}
            yield leg_unknown(f"holds a bun_test target in {bep}, and {len(matched)} jobs of the run named as it "
                              "names its job ran when its Bazel command started, so the job that ran its leg is "
                              "unknown and its tests are printed with no job")
        else:
            head = {"job_id": None, "job": None, "attempt": None}
            # The artifact can hold two runs, so a run directory's line names its bep.json.
            held_in = "" if bazel_run is None else f" in {bep}"
            if not any(job.get("started_at") is not None for job in jobs):
                # load_jobs accepts a job list with no job's start and end (a store an older reader
                # kept), which says nothing of when a job ran.
                yield leg_unknown(f"holds a bun_test target{held_in}, and the run's job list holds no job's start, "
                                  "so the job that ran its leg is unknown and its tests are printed with no job")
            else:
                date = start_date(leg["start"])
                if date is not None:
                    when = date.isoformat(timespec="milliseconds")
                elif leg["start"] is None:
                    when = f"its {bep} gives no start"
                else:
                    when = f"{leg['start']} s from the epoch, outside the years 1 to 9999"
                named = "whose name begins with the job it names" if bazel_run is None \
                    else "that it names (bazel-bep-<job>-<leg> names the job <job> (<leg>))"
                yield leg_unknown(f"holds a bun_test target{held_in}, and no job of the run {named} ran when its "
                                  f"Bazel command started ({when}), so its tests are printed with no job")
        base = (where / bep).parent
        resulted = {}
        for label, (ran, shard, attempt), status, outputs, provenance, config in results:
            resulted.setdefault(label, set()).add(config)
            report = f"{prefix} {label}" + ("" if (ran, shard, attempt) == (1, 1, 1) else
                                            f" (run {ran}, shard {shard}, attempt {attempt})")
            of = {**head, "report": report}
            package, target = bun_target(label)
            directory, why = bun_directory(root, package, target)
            if why:
                yield {**of, "unknown": why}
                continue
            if "test.xml" not in outputs:
                yield {**of, "unknown": "clause 2: it has no report: its Bazel result names no test.xml"}
                continue
            path = kept(base, outputs["test.xml"])
            if path is None:
                yield {**of, "unknown": f"clause 2: it has no report: its Bazel result names its test.xml at "
                                        f"{outputs['test.xml']!r}, no testlogs path the artifact keeps"}
                continue
            found, error = held(path)
            if error is not None:
                yield {**of, "unknown": f"clause 2: it has no report: the artifact's "
                                        f"{path.relative_to(where).as_posix()}, its test.xml, cannot be looked up: "
                                        f"{error}"}
                continue
            if not found:
                yield {**of, "unknown": f"clause 2: it has no report: the artifact holds no "
                                        f"{path.relative_to(where).as_posix()}, its test.xml"}
                continue
            rows, failed, why = read_report(path, directory)
            if why:
                yield {**of, "unknown": f"clause 2: {why}"}
                continue
            # A reused result's report is of an earlier run, no test this job ran, and its rows say so.
            reused = {} if provenance == "executed" else {"execution": provenance}
            for row in rows:
                yield {**of, **row, **reused}
            for failure in failed:
                yield {**of, "unknown": f"clause 4: {failure}"}
            if status not in PASSING and not failed and not any(row["status"] == "fail" for row in rows):
                yield {**of, "unknown": f"Bazel's status for it is {status}, and its report shows no failure that "
                                        "explains it (a file that did not load, an error outside any test, a timeout)"}
        if tested:
            for label in sorted(expected - resulted.keys()):
                yield {**head, "report": f"{prefix} {label}", "unknown": f"the {bep} of its bazel test holds no result "
                                                                         "for it: Bazel did not run it (it did not "
                                                                         "build, or the run was cut short)"}
            for label in sorted(resulted):
                for config in sorted(leg["configured"].get(label, set()) - resulted[label], key=str):
                    yield {**head, "report": f"{prefix} {label}",
                           "unknown": f"the {bep} of its bazel test names it in the configuration {config} and holds "
                                      "no result for it there, so its tests in that configuration are unknown"}

    found, error = held(where / BEP)
    if error is not None:
        # This lookup fails where the artifact's directory may not be searched, which hides its run
        # directories too.
        yield unsearchable(BEP, error)
        return
    listed, unread = leg_targets(where / TARGETS)
    runs = [(bazel_run, *held(where / bazel_run, stat.S_ISDIR)) for bazel_run in BAZEL_RUNS]
    at_root = found or listed is not None or unread is not None
    no_run = not any(is_run or refused is not None for _, is_run, refused in runs)
    if not at_root and no_run:
        alone, error = empty_part_alone(where)
        if error is not None:
            yield leg_unknown(f"cannot be listed ({error}), so whether it is the leg of an empty part, which ran no "
                              "test, is unknown")
            return
        if alone:
            return
    if at_root or no_run:
        yield from run_lines(None, found, listed, unread)
    if dict((bazel_run, is_run) for bazel_run, is_run, _ in runs) == {"ordinary": False, "fresh": True} \
            and runs[0][2] is None:
        yield leg_unknown("holds fresh/ and no ordinary/: a leg's ordinary run holds the tests it took, and its "
                          "fresh run repeats them, so the tests of its ordinary run are unknown")
    for bazel_run, is_run, error in runs:
        if error is not None:
            yield unsearchable(f"{bazel_run}/", error)
        elif is_run:
            bep, targets = run_members(name, bazel_run)
            found, error = held(where / bep)
            if error is not None:
                yield unsearchable(bep, error)
                continue
            yield from run_lines(bazel_run, found, *leg_targets(where / targets))


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("run", nargs="?")
    parser.add_argument("--repo", default=os.environ.get("GH_REPO", "cybermonklabs/legion"))
    parser.add_argument("--store")
    parser.add_argument("--offline", action="store_true")
    parser.add_argument("--root", type=Path, default=ROOT,
                        help="the checkout whose BUILD files hold the run's bun_test calls (default: this one)")
    parser.add_argument("--require-file", action="append", default=[], metavar="PATH",
                        help="a test file, from the repository's root, whose entries the run's records must hold")
    args = parser.parse_args()
    if args.offline and not args.store or not args.offline and not args.run:
        parser.error("give a run id, or --store DIR with --offline")

    def run_unknown(why: str) -> int:
        # Without the job list no job's record can be judged, so the whole run is UNKNOWN.
        print(json.dumps({"run": args.run, "unknown": why}))
        print("bun_test_reports: the run is UNKNOWN", file=sys.stderr)
        return 1

    unknown = 0

    def run_unknown_line(why: str) -> None:
        # An unknown line of the run's own, beside the job_unknown lines of its jobs.
        nonlocal unknown
        print(json.dumps({"run": args.run, "unknown": why}))
        unknown += 1

    try:
        tmp = None if args.store else tempfile.TemporaryDirectory()
        store = Path(args.store or tmp.name)
        store.mkdir(parents=True, exist_ok=True)
    except OSError as error:
        return run_unknown(f"the store {args.store} is no directory this reader can use: {error}" if args.store
                           else f"this reader cannot make a store in a temporary directory: {error}")

    inventory_path = store / "artifacts.json"
    try:
        inventory = load_inventory(inventory_path)
    except (OSError, ValueError, RecursionError) as error:
        return run_unknown(f"the store {store} holds no artifact inventory this reader can read: artifacts.json: "
                           f"{error}")

    # Why the store cannot keep this read's inventory, once a publish of it failed: from then on the
    # read writes nothing more to the store, and replaces no artifact the inventory could not record.
    unkept = None

    def save_inventory():
        # Stage on the store's filesystem: interruption must leave the previous inventory whole.
        nonlocal unkept
        if unkept is not None:
            return
        try:
            with tempfile.TemporaryDirectory(dir=store) as staging:
                pending = Path(staging) / inventory_path.name
                pending.write_text(json.dumps(inventory))
                pending.replace(inventory_path)
        except OSError as error:
            unkept = error
            run_unknown_line(f"the store {store} cannot keep this read's inventory ({error}), so an offline read of "
                             "the store does not hold this read")

    refused = set()
    # Each name of an artifact the store or the run names whose own lookup failed, and its error.
    unseen = {}

    def stored(known) -> set:
        # The store's artifact directories; where the store cannot be listed, each name of `known` is
        # looked up on its own. A known name whose lookup fails is unseen, and this read refuses it.
        # Any other listing or lookup that fails is named once: an artifact there that artifacts.json
        # does not name would be passed over.
        names, failed = stored_artifacts(store, known)
        for path, error in failed:
            if path != store and path.name in known:
                unseen[path.name] = error
            elif path not in refused:
                refused.add(path)
                what = f"the store {store} cannot be listed" if path == store else \
                    f"the store's {path.name} cannot be looked up"
                run_unknown_line(f"{what} ({error}), so an artifact it keeps that its artifacts.json does not name is "
                                 "unknown")
        return names

    if args.offline:
        try:
            jobs = load_jobs(store / "jobs.json")
        except (OSError, ValueError, KeyError, TypeError, AttributeError) as error:
            return run_unknown(f"the store {store} holds no job list this reader wrote: jobs.json: {error}")
        artifacts = None
    else:
        try:
            jobs = run_jobs(args.repo, args.run)
            artifacts = run_artifacts(args.repo, args.run)
        except subprocess.CalledProcessError as error:
            return run_unknown("the run's jobs or artifacts could not be read: "
                               f"{(error.stderr or '').strip() or error}")
        except OSError as error:
            return run_unknown(f"the run's jobs or artifacts could not be read: gh could not start: {error}")
        except (ValueError, KeyError, TypeError) as error:
            return run_unknown(f"the run's jobs or artifacts could not be read: {type(error).__name__}: {error}")
        previous = inventory
        directories = stored(previous.keys() | artifacts.keys())
        inventory = {name: inventory_record(previous.get(name), artifacts.get(name), name in directories)
                     for name in previous.keys() | artifacts.keys() | directories}
        # The read decides nothing from a lookup that failed: a name it could not look up keeps the
        # record the store had while the run lists no other id for it; else its record is the one
        # above, which refuses it as an artifact the store does not hold.
        for name in unseen.keys() & previous.keys():
            if same_artifact(previous[name], artifacts.get(name)):
                inventory[name] = previous[name]
        # Publish the inventory before the job list and downloads, and no job list without it: an
        # empty job list must not hide known pending legs offline. A pending replacement must not
        # make old files evidence of success.
        save_inventory()
        if unkept is None:
            try:
                (store / "jobs.json").write_text(json.dumps(jobs))
            except OSError as error:
                run_unknown_line(f"the store {store} cannot keep this read's job list ({error}), so an offline read of "
                                 "the store does not hold this read's jobs")

    def unpack(name: str, where: Path):
        if name in unseen:
            return f"cannot be looked up in the store {store}: {unseen[name]}"
        record = inventory.get(name)
        if not args.offline and (record is None or record["refusal"] == PENDING):
            if record is None:
                record = inventory[name] = {"id": None, "refusal": MISSING}
            elif unkept is not None:
                return (f"is not downloaded: the store {store} cannot keep this read's inventory ({unkept}), so what "
                        "it holds for the artifact stays as it is")
            else:
                record["refusal"] = replace(args.repo, artifacts[name], where)
            save_inventory()
        if record and record["refusal"]:
            return record["refusal"]
        found, error = held(where, stat.S_ISDIR)
        if error is not None:
            return f"cannot be looked up in the store {store}: {error}"
        return None if found else f"is missing from the store {store}"

    # The file of each test the run ran, for --require-file: a row of a reused result is none.
    entries = set()
    read = set()
    for job in jobs:
        upload = [s for s in job["steps"] if s["name"] == UPLOAD_STEP]
        if not upload:
            continue
        head = job_head(job)

        def job_unknown(why: str, report=None) -> None:
            nonlocal unknown
            print(json.dumps({**head, "report": report, "unknown": why}))
            unknown += 1

        if job["conclusion"] in CUT_SHORT:
            job_unknown(f"the job ended {job['conclusion']}: its bun test steps after the cancel did not run, and a "
                        "run the cancel cut short is unknown on its own line")
        name = f"{PREFIX}{job['id']}"
        read.add(name)
        where = store / name
        if args.offline and name not in inventory:
            found, error = held(where, stat.S_ISDIR)
            if error is not None:
                job_unknown(f"the artifact {name} cannot be looked up in the store {store}: {error}")
                continue
            if not found:
                job_unknown(f"the store {store} holds no {name}; its upload step concluded {upload[0]['conclusion']}")
                continue
        why = unpack(name, where)
        if why:
            upload_note = f"; its upload step concluded {upload[0]['conclusion']}" \
                if why in (EXPIRED, MISSING) else ""
            job_unknown(f"the artifact {name} {why}{upload_note}")
            continue
        found, unlisted = runs(where)
        # A directory the walk could not list may hold runs, so it is named, and is no empty artifact.
        for directory, error in unlisted:
            job_unknown(f"the artifact {name} holds a directory this reader cannot list "
                        f"({directory.relative_to(where).as_posix()}: {error}), so the runs under it are unknown")
        if not found and not unlisted:
            job_unknown(f"the artifact {name} holds no run: no report and no run marker")
            continue
        for path in found:
            report = path.relative_to(where).as_posix()
            rows, reasons = read_run(path, report)
            for row in rows:
                print(json.dumps({**head, "report": report, **row}))
                entries.add(posixpath.normpath(row["file"]))
            for reason in reasons:
                job_unknown(reason, report)
    # The artifacts the run lists, and those the store keeps.
    known = inventory.keys() | unseen.keys()
    available = stored(known) | known
    # A job's artifact is found by the job's upload step, so an artifact of a job whose step has
    # another name, or of no job the run lists, would be passed over; it is named instead.
    named = {n for n in available if n.startswith(PREFIX)}
    for name in sorted(named - read):
        run_unknown_line(f"the artifact {name} is named for no job of the run with a step named {UPLOAD_STEP!r}, "
                         "so its reports are not read")
    legs = {n for n in available if n.startswith(BAZEL_PREFIX)}
    # An empty read is no evidence that the run ran no bun test, so it is unknown, never a pass. A
    # leg of a validated empty part is an artifact read, and gives no line.
    if not named and not legs:
        run_unknown_line(f"the store {store} and its artifacts.json hold no {PREFIX}<job id> or "
                         f"{BAZEL_PREFIX}<job>-<leg> artifact, so which bun tests the run ran is unknown")
    for name in sorted(legs):
        where = store / name
        why = unpack(name, where)
        if why:
            run_unknown_line(f"the artifact {name} {why}, so the bun_test targets its leg ran are unknown")
            continue
        for line in leg_lines(args.run, name, where, jobs, args.root):
            print(json.dumps(line))
            if "unknown" in line:
                unknown += 1
            elif "execution" not in line:
                entries.add(posixpath.normpath(line["file"]))
    for path in dict.fromkeys(args.require_file):
        if posixpath.normpath(path) not in entries:
            run_unknown_line(f"no record of the run holds an entry of the required file {path}, so whether its tests "
                             "ran is unknown")
    if unknown:
        print(f"bun_test_reports: {unknown} record(s) UNKNOWN", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())

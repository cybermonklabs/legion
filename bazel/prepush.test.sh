#!/usr/bin/env bash
# The harness of bazel/prepush.sh: the real consumer, the real selection and the real native
# verdict reader over committed, isolated Git fixtures. Each fixture commits this checkout's
# bazel/bazel-select.sh, bazel_patterns.py and event-outputs.jq and the ci-ok and router scripts
# they read, so the selection is the head's own; a router of its own (.github/workflows), whose
# changes job runs event-fields, plan, affected and answer as ci.yaml's does; and stand-ins for
# what needs a network or a real graph: Bazel, its bootstrap and bazel/affected.sh. The stand-in
# Bazel answers the selection's queries over three test targets and the consumer's query of their
# tags (streamed_jsonproto: //checks:quality carries quality; //later:quality carries quality but
# in the untagged case, and requires-docker too in the docker cases), builds the reader by linking
# the real one, which Bazel supplies as data, and runs `test` by writing native BEP for the outcome
# the fixture's case file names, refusing a test run without the quality configuration or of a
# target that is no quality check or needs Docker. The interruption cases signal only the
# consumer's Python process, their parent, then wait for its cleanup to end the producer.
# interrupted-fail first waits for the native follower to record the failed check (inotify).
# Both the marker wait and the cleanup wait are bounded.
#
# The router: lint, a job no output gates (always_run), runs //checks:quality with a bazel-test step
# whose env: and flags differ at each level; text-checks, selected by its output, runs
# //later:quality; slow, a lane a pull request without its label holds back, holds //slow:suite.
# In the plain-step case lint runs a step with no mark and a step its env: marks a quality check
# (CHECK_CLASS: quality), and text-checks and slow each run a marked step.
# In the no-host-go case text-checks also sets Bazel up with export-go-env: 'true'; lint's
# setup-bazel exports nothing.
# bazel-diff (the stand-in affected.sh) reaches //later:quality and //slow:suite. The default
# branch's tip (tag tip) has moved on from H's merge base (tag base).
#
# Each case, and the fault planted in a copy of prepush.sh that fails it:
#   clean H passes despite a dirty caller (working tree, index, uncommitted bazel-select.sh,
#     .bazelversion, bootstrap and ci.yaml, all eight Git context variables) | read the caller's
#     working tree in place of the worktree
#   no Bazel call's PATH holds the run's bounded directory | keep the bounded directory on Bazel's
#     PATH
#   a failing check is FAIL naming its target, and its native record reaches the marker | do not
#     join a group's records into PREPUSH_FAILURE_MARKER
#   the worktree is exactly H and B is the merge base of H and the ref | take the ref's tip for B
#   a no-base run exports CI_COMPARISON_KIND=none and records the fact, for no ref, a ref that names
#     no commit and a ref with no common history | export no CI_COMPARISON_KIND
#   a failed preparation (the bootstrap, bazel-diff, the reader's build) is incomplete, not FAIL,
#     and runs no check | read the bootstrap's failure as FAIL
#   a setup that cannot name the cache (no HOME and no passwd entry for the uid) or make it (a file
#     in its place) is incomplete, not FAIL, and runs no Bazel command | name the cache before the
#     consumer's try
#   Bazel's exit 1 with no failed check in complete passing build events is incomplete | read it as
#     FAIL
#   a FAIL with another group incomplete stays FAIL | let incomplete outrank FAIL
#   a failure the native follower recorded in the running group stays FAIL, its record joined into
#     the marker, when a signal reaches only the consumer's Python process before that group's
#     verdict, and neither the run nor that group reads as PASS | join no group's records after an
#     interruption
#   a completed group's FAIL stays FAIL, with its line, when a later group is interrupted the same
#     way | issue no verdict after an interruption
#   a marked check step of a job CI runs on this answer (lint, always run, and text-checks, which
#     its output selects) makes the verdict incomplete, with its line; a step without the mark and
#     a marked step of a job CI does not run print nothing | print every plain step of an
#     always-run job alone
#   each test command runs the tests tagged quality, with the quality configuration | run a test
#     command without --quality
#   a selected test with no quality tag is named as CI/builds work, does not run, and changes no
#     verdict | run it
#   a query of the tags that fails is incomplete, and no test runs | read a failed query as no
#     untagged test
#   a selected quality check tagged requires-docker is not run here, with its line, and makes the
#     verdict incomplete, never FAIL; its pair, which holds no other target, runs no Bazel command
#     | run it, or read its pair as passed
#   a FAIL of another check beside it stays FAIL | let the Docker check's incomplete outrank FAIL
#   an untagged pair's unresolved invocation or admission changes no verdict | require its facts
#     before reading its targets' tags
#   a quality pair's unresolved step output stays incomplete and names the expression | guess it
#   a pair whose setup-bazel exports the host go's environment is incomplete where no go is on
#     PATH, and the independent pair beside it still runs and passes | let a missing go end the
#     reading of every pair
#   runner.temp resolves in a quality pair's env to <cache>/runner-temp, the same path across runs,
#     emptied at the start and locked for the whole run, never exported as RUNNER_TEMP; the
#     caller's RUNNER_TEMP stays untouched | use a per-run path, keep old files, or omit the lock
#   a CI-restored GOCACHE strictly under runner.temp survives between runs at its unchanged path,
#     but other restored paths do not; outside paths and restores after the step do not qualify |
#     keep all restored paths, rewrite GOCACHE or ignore the restore's position
#   a run waits for another run's runner-temp lock before any Bazel call, then completes when the
#     holder releases it; missing messages and failed helpers fail within 20 seconds | take the
#     lock without waiting, run Bazel first, or wait silently without the message
#   each group's evidence is readable before the next group runs | copy evidence only at the end
#   the caller's GITHUB_EVENT_NAME, GITHUB_ACTIONS, CI, RUNNER_TEMP and GITHUB_OUTPUT change nothing |
#     keep the caller's GITHUB_*, RUNNER_* and CI
#   the worktree, its registration and the scratch directory are removed at the end | keep the
#     scratch directory
#   graph pairs (lint/graph in the graph cases, whose checkers are fixture scripts that query
#     through bazel_patterns.py's record backend) group apart from each other and from an ordinary
#     pair of equal inputs and environment, while ordinary pairs still merge | key graph pairs by
#     inputs and environment alone
#   a graph group runs the real graph-records.sh with --timeout <bound>, its checker, its own
#     directory, H and the unchanged native argv, and its preparation queries reach the bounded
#     launcher through BAZEL and PATH with the native startup flags | run the native argv directly
#   a failed preparation is incomplete and starts no native test | read the helper's 4 as FAIL
#   a confirmed native FAIL with successful preparation and final gate prints no INCOMPLETE |
#     treat the native exit alone as a graph gap
#   a confirmed native FAIL stays FAIL when the final gate is incomplete | let the gate's gap
#     outrank the native failure
#   a bound that ends preparation is incomplete, naming the bound and each unfinished part |
#     read a timeout as PASS or FAIL
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../.github/scripts/test-lib.sh"
work=$(mktemp -d)
trap 'timeout -k 1 3 rm -rf -- "$work"' EXIT
# The physical path, as a process's working directory reads it.
work=$(cd "$work" && pwd -P)
mkdir -p "$work/home" "$work/tmp" "$work/bin"
consumer=$script_dir/prepush.sh

# Bazel supplies the real reader as data. A direct bash run builds that one program once, unless
# its caller supplies an already-built binary.
native_reader=${PREPUSH_TEST_BAZEL_CACHE:-$script_dir/../tools/bazelci/cmd/bazel-cache/bazel-cache_/bazel-cache}
if [ ! -x "$native_reader" ]; then
  [ -z "${PREPUSH_TEST_BAZEL_CACHE:-}" ] || { echo "no executable native reader: $native_reader" >&2; exit 1; }
  native_reader=$work/bazel-cache
  go -C "$script_dir/../tools" build -o "$native_reader" ./bazelci/cmd/bazel-cache
fi
native_reader=$(cd "$(dirname "$native_reader")" && printf '%s/%s\n' "$PWD" "$(basename "$native_reader")")
real_git=$(command -v git)
# Every fixture command has a directory and no inherited pod Git, auth or session state.
fixture_env=(env -i "PATH=$PATH" "HOME=$work/home" "TMPDIR=$work/tmp" GIT_CONFIG_NOSYSTEM=1
  GIT_CONFIG_GLOBAL=/dev/null GIT_ALLOW_PROTOCOL=file GIT_TERMINAL_PROMPT=0
  GIT_AUTHOR_NAME=Fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
  GIT_COMMITTER_NAME=Fixture GIT_COMMITTER_EMAIL=fixture@example.invalid)
git_at() { "${fixture_env[@]}" timeout -k 1 3 git -C "$1" "${@:2}"; }

# The consumer's git: it logs the Git context and runtime settings each call saw, never the
# environment or credentials, and runs the real git.
cat > "$work/bin/git" <<'SH'
#!/usr/bin/env bash
if [ -n "${PROBE_GIT_LOG:-}" ]; then
  python3 - <<'PY'
import json
import os
keys = ('GIT_DIR', 'GIT_WORK_TREE', 'GIT_INDEX_FILE', 'GIT_OBJECT_DIRECTORY',
        'GIT_ALTERNATE_OBJECT_DIRECTORIES', 'GIT_COMMON_DIR', 'GIT_PREFIX', 'GIT_CONFIG_PARAMETERS',
        'GIT_CONFIG_COUNT', 'GIT_CONFIG_KEY_0', 'GIT_CONFIG_VALUE_0', 'GIT_TERMINAL_PROMPT')
with open(os.environ['PROBE_GIT_LOG'], 'a') as output:
    output.write(json.dumps({key: os.environ.get(key) for key in keys}) + '\n')
PY
fi
SH
printf 'exec %q "$@"\n' "$real_git" >> "$work/bin/git"
chmod +x "$work/bin/git"

# The stand-in Bazel, which each fixture commits and its bootstrap installs as H's Bazel. Every call
# must come through the consumer's wrapper (batch, one output base, no system or home rc) and is
# logged with its argv, directory, the worktree's commit and source, its query and the variables
# the cases read. It reads its outcome from the committed case file of the worktree it runs in.
cat > "$work/bazel" <<'PY'
#!/usr/bin/env python3
import ctypes
import fcntl
import json
import os
from pathlib import Path
import re
import select
import shlex
import signal
import subprocess
import sys
import time
import uuid

args = sys.argv[1:]
index = next((i for i, word in enumerate(args) if word in {"query", "build", "info", "test"}), None)
if index is None:
    sys.exit(f"stand-in bazel: no command it answers in {args}")
startup, command, flags = args[:index], args[index], args[index + 1:]
mode = Path("case").read_text().strip()
TESTS = {"//checks:quality", "//later:quality", "//slow:suite"}
LABELS = TESTS | {"//tools/bazelci/cmd/bazel-cache:bazel-cache"}
# Each test's tags: //later:quality carries none in the untagged case, and requires-docker beside
# quality in the docker cases.
TAGS = {"//checks:quality": ["quality"], "//later:quality": ["quality"], "//slow:suite": []}
if mode == "untagged":
    TAGS["//later:quality"] = []
if mode in ("docker", "docker-fail"):
    TAGS["//later:quality"] = ["quality", "requires-docker"]
if mode in ("untagged-output", "untagged-admission"):
    TAGS["//checks:quality"] = TAGS["//later:quality"] = []
if mode.startswith("graph-"):
    TAGS["//later:quality"] = []
# The tests a quality run may request: quality checks that need no Docker.
RUNNABLE = {label for label, tags in TAGS.items() if "quality" in tags and "requires-docker" not in tags}
WATCHED = ("PATH", "TMPDIR", "BASE", "HEAD", "NO_BASE_REASON", "CI_COMPARISON_KIND", "LEGION_TEST_RUNTIME_ID",
           "PRECEDENCE", "FORWARDED", "READS_BASE", "GITHUB_EVENT_NAME", "GITHUB_ACTIONS", "CI",
           "GITHUB_OUTPUT", "RUNNER_TEMP", "GOCACHE", "GRAPH_AUDIT_RECORDS", "GRAPH_AUDIT_HEAD", "BAZEL")


def flag(name):
    return next((word.split("=", 1)[1] for word in flags if word.startswith(name + "=")), None)


def await_record(marker, seconds):
    """The labels of the whole records in marker, the native follower's failure marker, once it
    holds one: an inotify watch on its directory wakes this wait at each write there, for at most
    seconds. None when no record came."""
    libc = ctypes.CDLL(None, use_errno=True)
    watch = libc.inotify_init1(os.O_NONBLOCK | os.O_CLOEXEC)
    if watch < 0:
        raise OSError(ctypes.get_errno(), "inotify_init1")
    try:
        # IN_MODIFY, IN_CLOSE_WRITE, IN_MOVED_TO and IN_CREATE: the follower creates its marker and
        # appends each record to it. The watch exists before the first look, so no write is missed.
        if libc.inotify_add_watch(watch, os.fsencode(marker.parent), 0x2 | 0x8 | 0x80 | 0x100) < 0:
            raise OSError(ctypes.get_errno(), "inotify_add_watch")
        deadline = time.monotonic() + seconds
        while True:
            whole = marker.read_bytes().split(b"\n")[:-1] if marker.is_file() else []
            if whole:
                return [json.loads(line)["label"] for line in whole]
            left = deadline - time.monotonic()
            if left <= 0 or not select.select([watch], [], [], left)[0]:
                return None
            os.read(watch, 65536)
    finally:
        os.close(watch)


def interrupt(marker=None):
    """A cancellation that reaches only the consumer's Python process, this process's parent: once
    the native follower has recorded a failed check in marker, where one is given, signal that
    process alone, then wait for its cleanup to end this one. Each wait is bounded, and
    PROBE_INTERRUPT records what each saw."""
    report = Path(os.environ["PROBE_INTERRUPT"])
    if marker is not None:
        labels = await_record(marker, 10)
        if labels is None:
            report.write_text("no native failure record within 10 seconds\n")
            sys.exit(1)
        report.write_text(f"recorded {' '.join(labels)}\n")
    # The cleanup's SIGTERM stays pending from here until sigtimedwait takes it.
    signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGTERM})
    os.kill(os.getppid(), signal.SIGTERM)
    ended = signal.sigtimedwait({signal.SIGTERM}, 10)
    with report.open("a") as output:
        output.write("ended by the cleanup\n" if ended else "no cleanup within 10 seconds\n")
    sys.exit(0 if ended else 1)


targets = flag("--target_pattern_file") if command == "test" else None
query = Path(flag("--query_file")).read_text() if command == "query" else None
probe = {}
if command == "test" and os.environ.get("PROBE_RUNNER_TEMP"):
    runner_temp = Path(os.environ["PROBE_RUNNER_TEMP"])
    probe["runner_temp_planted"] = (runner_temp / "planted").exists()
    probe["runner_temp_receipt"] = (runner_temp / "ci-unit-openapi/receipt").exists()
    with Path(str(runner_temp) + ".lock").open("a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            probe["runner_temp_locked"] = False
        except BlockingIOError:
            probe["runner_temp_locked"] = True
if command == "test" and os.environ.get("PROBE_GO_CACHE") and os.environ.get("GOCACHE"):
    gocache = Path(os.environ["GOCACHE"])
    sentinel = gocache / "sentinel"
    probe["go_cache_link"] = gocache.is_symlink()
    probe["go_cache_sentinel"] = sentinel.read_text() if sentinel.is_file() else None
    if os.environ.get("PROBE_WRITE_GO_CACHE"):
        gocache.mkdir(parents=True, exist_ok=True)
        sentinel.write_text("written by the first run\n")
with open(os.environ["PROBE_LOG"], "a") as log:
    log.write(json.dumps({"command": command, "argv": args, "cwd": os.getcwd(),
                          "requested": Path(targets).read_text().split() if targets else None, "query": query,
                          "source": Path("source.txt").read_text().strip(),
                          "head": subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip(),
                          "env": {name: os.environ.get(name) for name in WATCHED}, **probe}) + "\n")
assert startup.count("--batch") == 1 and sum(word.startswith("--output_base=") for word in startup) == 1
assert "--nosystem_rc" in startup and "--nohome_rc" in startup and any(word.startswith("--bazelrc=") for word in startup)

if command == "query":
    tags_query = flag("--output") == "streamed_jsonproto"
    if mode == "failed-query" and tags_query:
        sys.exit("ERROR: fixture: the query of the tags fails")
    tokens = re.findall(r'"[^"]*"|\(|\)|\+|-|tests|[^\s()+]+', query)
    position = 0

    def atom():
        global position
        token = tokens[position]
        position += 1
        if token == "tests":
            return atom() & TESTS
        if token == "(":
            result = expression()
            assert tokens[position] == ")"
            position += 1
            return result
        pattern = token.strip('"')
        if pattern == "//...":
            return set(LABELS)
        if pattern.endswith("/..."):
            prefix = pattern[:-4]
            return {label for label in LABELS if label.startswith(prefix + ":") or label.startswith(prefix + "/")}
        return {pattern} & LABELS

    def expression():
        global position
        result = atom()
        while position < len(tokens) and tokens[position] in ("+", "-"):
            operator = tokens[position]
            position += 1
            other = atom()
            result = result | other if operator == "+" else result - other
        return result

    answer = sorted(expression())
    if tags_query:
        for label in answer:
            tags = {"name": "tags", "type": "STRING_LIST"}
            if TAGS[label]:
                tags["stringListValue"] = TAGS[label]
            print(json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": "sh_test", "attribute": [tags]}}))
    else:
        print("\n".join(answer))
    sys.exit(0)
if command == "info":
    assert flags[-1] == "bazel-bin"
    print(os.environ["PROBE_BIN"])
    sys.exit(0)
if command == "build":
    assert flags[-1] == "//tools/bazelci/cmd/bazel-cache", flags
    if mode == "failed-reader":
        sys.exit("ERROR: fixture: the native reader does not build")
    reader = Path(os.environ["PROBE_BIN"]) / "tools/bazelci/cmd/bazel-cache/bazel-cache_/bazel-cache"
    reader.parent.mkdir(parents=True, exist_ok=True)
    reader.write_text("#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shlex.quote(os.environ["PROBE_READER_LOG"]) +
                      "\nexec " + shlex.quote(os.environ["PROBE_NATIVE"]) + ' "$@"\n')
    reader.chmod(0o755)
    sys.exit(0)
assert command == "test"
assert "--config=ci" in flags and "--keep_going" in flags and "--nozip_undeclared_test_outputs" in flags
requested = Path(flag("--target_pattern_file")).read_text().split()
assert "//slow:suite" not in requested, "the consumer ran the lane a pull request without its label holds back"
assert "--config=quality" in flags, "the consumer ran a test command without the quality configuration"
assert set(requested) <= RUNNABLE, f"the consumer requested a test that is no quality check or needs Docker: {sorted(set(requested) - RUNNABLE)}"
first, later = "//checks:quality" in requested, "//later:quality" in requested
if mode.startswith("graph-") and os.environ.get("GRAPH_AUDIT_RECORDS"):
    records = Path(os.environ["GRAPH_AUDIT_RECORDS"])
    assert records.parent == Path(targets).parent / "graph"
    assert any(records.glob("*/*/request")), "native test started without published records"
    assert os.environ["GRAPH_AUDIT_HEAD"] == os.environ["HEAD"]
    if mode == "graph-gate-fail":
        Path("source.txt").write_text("native tracked edit\n")
if mode == "incremental-evidence" and later:
    evidence = Path(os.environ["PROBE_EVIDENCE"])
    group = evidence / "groups/1"
    expected = ("bep.json", "profile.json.gz", "execution-log.binpb.zst", "verdict.json", "argv", "requested.txt")
    assert all((group / name).is_file() and (group / name).stat().st_size for name in expected), "group 1 evidence absent before group 2"
    assert not (evidence / "groups/.1.tmp").exists(), "partial evidence exposed"
    assert (evidence / "head").read_text().strip() == os.environ["HEAD"]
    assert (evidence / "select/effective.json").is_file()
    assert (evidence / "affected/reached.txt").is_file()
    for name in expected:
        assert (group / name).read_bytes() == (Path(targets).parent.parent / "1" / name).read_bytes()
    Path(os.environ["PROBE_INCREMENTAL"]).write_text("group 1 complete before group 2\n")
if mode == "interrupted-evidence" and later:
    Path(flag("--profile")).write_text("interrupted fixture evidence\n")
    os.kill(os.getppid(), signal.SIGTERM)
    signal.pause()
if mode == "fail-then-incomplete" and later:
    sys.exit(1)
if mode == "fail-then-interrupted" and later:
    interrupt()
for name in ("--profile", "--execution_log_compact_file"):
    Path(flag(name)).write_text("native fixture evidence\n")
# The target that fails, where one does: //checks:quality, the first group's, or //later:quality
# where the interruption follows its failure.
failing = ("//checks:quality" if mode in ("failed-check", "fail-then-incomplete", "docker-fail",
                                       "fail-then-interrupted", "graph-native-fail", "graph-gate-fail")
           else "//later:quality" if mode == "interrupted-fail" else None)
failed = failing in requested
bep = Path(flag("--build_event_json_file"))
log = bep.parent / "test.log"
log.write_text("fixture test log\n")
with bep.open("a") as output:
    def event(data):
        output.write(json.dumps(data) + "\n")
        output.flush()

    event({"id": {"started": {}}, "started": {"uuid": str(uuid.uuid4()), "command": "test"}})
    for label in requested:
        target = {"label": label, "configuration": {"id": "native-config"}}
        result = dict(target, run=1, shard=1, attempt=1)
        verdict = "FAILED" if label == failing else "PASSED"
        event({"id": {"targetConfigured": {"label": label}}, "children": [{"targetCompleted": target}],
               "configured": {"targetKind": "fixture_check_test rule", "testSize": "MEDIUM"}})
        event({"id": {"targetCompleted": target}, "children": [{"testResult": result}, {"testSummary": target}],
               "completed": {"success": True}})
        event({"id": {"testResult": result}, "testResult": {"status": verdict,
               "executionInfo": {"exitCode": 1 if verdict == "FAILED" else 0},
               "testActionOutput": [{"name": "test.log", "uri": log.as_uri()}]}})
        if mode == "interrupted-fail" and verdict == "FAILED":
            interrupt(bep.parent / "native-failures")
        event({"id": {"testSummary": target}, "testSummary": {"overallStatus": verdict, "totalRunCount": 1,
               "runCount": 1, "attemptCount": 1, "shardCount": 1}})
    event({"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": 3 if failed else 0,
           "name": "TESTS_FAILED" if failed else "SUCCESS"}}, "lastMessage": True})
sys.exit(3 if failed else 1 if mode == "exit-one-no-failure" and first else 0)
PY
chmod +x "$work/bazel"

lint_steps='      - uses: ./.github/actions/setup-bazel
        with:
          job: lint
      - uses: ./.github/actions/bazel-test
        env:
          PRECEDENCE: step
          FORWARDED: step-value
        with:
          job: lint
          unit: lint
          workflow: ${{ job.workflow_file_path }}
          changes: ${{ inputs.ci-ok-changes }}
          startup-flags: --host_jvm_args=-Xmx1g
          flags: --config=workflow-quality --test_env=FORWARDED --test_arg=\literal'
# marked_step <name> <word>: a step CI runs outside Bazel whose env: marks it a quality check.
marked_step() { printf '      - name: %s\n        env:\n          CHECK_CLASS: quality\n        run: echo %s\n' "$1" "$2"; }
# The plain-step case's own steps of lint: one that only prepares, with no mark, and a marked check.
plain_steps="      - name: Install the fixture tree's tools
        run: echo install
$(marked_step 'Check the fixture tree with its own linter' lint)"

# called <root> <job> <unit> <targets> [env line]: .github/workflows/ci-job-<job>.yaml, a workflow
# ci.yaml's job of that name calls with ci-ok-changes, whose one sub-job writes the unit and runs
# the steps on stdin.
called() {
  {
    printf 'on:\n  workflow_call:\n    inputs:\n      ci-ok-changes:\n        type: string\n'
    [ "$2" != lint ] || printf 'env:\n  PRECEDENCE: workflow\n  FORWARDED: workflow-value\n'
    printf 'jobs:\n  %s:\n    runs-on: ubuntu-24.04\n    env:\n      BAZEL_UNIT: %s/%s\n      BAZEL_TARGETS: %s\n' "$2" "$2" "$3" "$4"
    [ -z "${5:-}" ] || printf '      %s\n' "$5"
    printf '    steps:\n'
    cat
  } > "$1/.github/workflows/ci-job-$2.yaml"
}

# repo <name> [case]: an isolated repository: base (the fixture), tip (the default branch, one
# commit past base) and H (one commit past base, its source changed), checked out at H. All pins,
# CI definitions and stand-ins belong to the commits; only the selection's scripts come from this
# checkout.
repo() {
  local name=$1 mode=${2:-$1}
  root="$work/$name"
  mkdir -p "$root/bazel" "$root/.github/scripts" "$root/.github/actions/setup-bazel" "$root/.github/workflows"
  cp "$script_dir/bazel-select.sh" "$script_dir/bazel_patterns.py" "$script_dir/event-outputs.jq" "$root/bazel/"
  cp "$script_dir/graph-records.sh" "$script_dir/graph_records.bzl" "$root/bazel/"
  cp "$script_dir/../.github/scripts/ci-ok-classes.jq" "$script_dir/../.github/scripts/ci_ok_classes.py" \
    "$script_dir/../.github/scripts/ci_router_outputs.py" "$script_dir/../.github/scripts/fetch-depth-if-shallow.sh" \
    "$root/.github/scripts/"
  cp "$work/bazel" "$root/stand-in-bazel"
  printf '%s\n' "$mode" > "$root/case"
  printf 'module(name = "fixture")\n' > "$root/MODULE.bazel"
  printf 'base-source\n' > "$root/source.txt"
  printf 'fixture-bazel-pin\n' > "$root/.bazelversion"
  printf '# fixture tool pins\n' > "$root/.github/ci-tools.yaml"
  printf '# fixture image pins\n' > "$root/.github/ci-images.yaml"
  cat > "$root/.github/actions/setup-bazel/bootstrap.sh" <<'SH'
setup_bazel_install() {
  [ "$#" -eq 5 ] || return 2
  [ "$(cat "$1/case")" != failed-setup ] || return 7
  [ "$(cat "$1/.bazelversion")" = fixture-bazel-pin ] || return 8
  mkdir -p "$2" "$3"
  cp "$1/stand-in-bazel" "$2/bazel"
  chmod +x "$2/bazel"
  if [ "$4" = true ]; then
    printf '#!/bin/sh\nexit 0\n' > "$2/bazel-diff"
    chmod +x "$2/bazel-diff"
  fi
  export PATH="$2:$PATH" BAZELISK_HOME="$3" BAZELISK_VERIFY_SHA256=fixture-digest
  printf 'with bazel-diff %s, reuse verified cache %s\n' "$4" "$5" >> "$PROBE_SETUP"
}
SH
  cat > "$root/bazel/affected.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s %s %s\n' "$1" "$2" "${BAZEL_DIFF:+bazel-diff}" >> "$PROBE_AFFECTED"
[ "$(cat case)" != failed-affected ] || exit 8
mkdir -p "$BAZEL_AFFECTED_DIR"
printf '//later:quality\n//slow:suite\n' > "$BAZEL_AFFECTED_DIR/bazel-diff.txt"
cat "$BAZEL_AFFECTED_DIR/bazel-diff.txt"
SH
  cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: [pull_request, merge_group]
jobs:
  changes:
    runs-on: ubuntu-24.04
    outputs:
      text_checks: ${{ steps.select.outputs.text_checks }}
      slow: ${{ (!steps.event.outputs.pull_request || contains(fromJSON(steps.event.outputs.labels), 'lane:slow')) && steps.select.outputs.slow || 'false' }}
      bazel_units: ${{ steps.select.outputs.bazel_units }}
      selector_failed: ${{ steps.select.outputs.selector_failed }}
      pull_request: ${{ steps.event.outputs.pull_request }}
    steps:
      - id: event
        run: mkdir -p "$RUNNER_TEMP/event-fields" && bazel/bazel-select.sh event-fields > "$RUNNER_TEMP/event-fields/event-fields.json"
      - id: plan
        run: bazel/bazel-select.sh plan
      - id: setup
        uses: ./.github/actions/setup-bazel
      - id: affected
        run: bazel/affected.sh "$BASE" "$HEAD" > "$BAZEL_AFFECTED_DIR/reached.txt"
      - id: select
        run: bazel/bazel-select.sh answer
  lint:
    needs: changes
    if: ${{ !cancelled() && !github.event.pull_request.draft }}
    uses: ./.github/workflows/ci-job-lint.yaml
    with:
      ci-ok-changes: ${{ toJSON(needs.changes) }}
  text-checks:
    needs: changes
    if: needs.changes.outputs.text_checks == 'true'
    uses: ./.github/workflows/ci-job-text-checks.yaml
    with:
      ci-ok-changes: ${{ toJSON(needs.changes) }}
  slow:
    needs: changes
    if: needs.changes.outputs.slow == 'true'
    uses: ./.github/workflows/ci-job-slow.yaml
    with:
      ci-ok-changes: ${{ toJSON(needs.changes) }}
YAML
  local text_steps='' text_after='' slow_steps='' text_gate='' text_env='' text_flags='--config=later'
  case "$mode" in
    untagged-output | quality-output)
      text_flags+=' --test_filter=${{ steps.other.outputs.filter }}'
      ;;
    untagged-admission)
      text_gate="        if: \${{ steps.file-store.outcome == 'success' }}"
      ;;
    runner-temp | runner-temp-restored | runner-temp-late-restore)
      text_env='        env:
          GOCACHE: ${{ runner.temp }}/go-build-darwin'
      ;;
    runner-temp-outside)
      text_env="        env:
          GOCACHE: $root/cache/runner-temp-outside"
      text_steps="      - uses: actions/cache/restore@0123456789abcdef
        with:
          path: $root/cache/runner-temp-outside"
      ;;
    no-host-go)
      text_steps="      - uses: ./.github/actions/setup-bazel
        with:
          job: text-checks
          export-go-env: 'true'"
      ;;
  esac
  if [ "$mode" = runner-temp-restored ] || [ "$mode" = runner-temp-late-restore ]; then
    local restore='      - uses: actions/cache/restore@0123456789abcdef
        with:
          path: |
            ${{ runner.temp }}/go-build-darwin
            ${{ runner.temp }}/ci-unit-openapi'
    if [ "$mode" = runner-temp-restored ]; then
      text_steps=$restore
    else
      text_after=$restore
    fi
  fi
  if [ "$mode" = plain-step ]; then
    printf '%s\n%s\n' "$plain_steps" "$lint_steps" | called "$root" lint lint //checks/... 'PRECEDENCE: job'
    text_steps=$(marked_step 'Check the fixture text with its own rule' text)
    slow_steps=$(marked_step 'Check the slow suite with its own rule' slow)
  else
    printf '%s\n' "$lint_steps" | called "$root" lint lint //checks/... 'PRECEDENCE: job'
  fi
  {
    [ -z "$text_steps" ] || printf '%s\n' "$text_steps"
    printf '      - uses: ./.github/actions/bazel-test\n'
    [ -z "$text_gate" ] || printf '%s\n' "$text_gate"
    [ -z "$text_env" ] || printf '%s\n' "$text_env"
    cat <<'YAML'
        with:
          job: text-checks
          unit: text-checks
          workflow: ${{ job.workflow_file_path }}
          changes: ${{ inputs.ci-ok-changes }}
YAML
    printf '          flags: %s\n' "$text_flags"
    [ -z "$text_after" ] || printf '%s\n' "$text_after"
  } | called "$root" text-checks text-checks //later/... 'READS_BASE: "true"'
  { [ -z "$slow_steps" ] || printf '%s\n' "$slow_steps"; cat; } <<'YAML' | called "$root" slow slow //slow/...
      - uses: ./.github/actions/bazel-test
        with:
          job: slow
          unit: slow
          workflow: ${{ job.workflow_file_path }}
          changes: ${{ inputs.ci-ok-changes }}
          flags: --config=slow
YAML
  if [[ $mode == graph-* ]]; then
    cat > "$root/bazel/fixture-graph.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[ -z "${GRAPH_AUDIT_RECORDS+x}" ] && [ -z "${GRAPH_AUDIT_HEAD+x}" ]
python3 - <<'PY'
import json
import os
import shutil
import signal
with open(os.environ["PROBE_GRAPH"], "a") as output:
    output.write(json.dumps({"bazel": os.environ["BAZEL"], "path_bazel": shutil.which("bazel")}) + "\n")
if open("case").read().strip() == "graph-bound":
    signal.pause()
PY
if [ "$(cat case)" = graph-preparation ]; then
  touch "$BAZEL_PATTERNS_STAGING/.recording-failed"
  exit 70
fi
python3 bazel/bazel_patterns.py query -- //checks:quality
SH
    cp "$root/bazel/fixture-graph.sh" "$root/bazel/test-inventory.sh"
    cp "$root/bazel/fixture-graph.sh" "$root/.github/scripts/check-image-trigger-paths.sh"
    cat > "$root/.github/workflows/ci-job-lint.yaml" <<'YAML'
on:
  workflow_call:
    inputs:
      ci-ok-changes:
        type: string
jobs:
  lint:
    runs-on: ubuntu-24.04
    timeout-minutes: 1
    env:
      BAZEL_UNIT: lint/graph
      BAZEL_TARGETS: //checks:quality
    steps:
      - uses: ./.github/actions/setup-bazel
      - &step
        uses: ./.github/actions/bazel-test
        with: &inputs
          job: lint
          unit: graph
          workflow: ${{ job.workflow_file_path }}
          changes: ${{ inputs.ci-ok-changes }}
          always-whole: 'true'
          startup-flags: --host_jvm_args=-Xmx1g
          flags: --config=workflow-quality
          graph-checker: test_inventory
YAML
    if [ "$mode" = graph-groups ]; then
      cat >> "$root/.github/workflows/ci-job-lint.yaml" <<'YAML'
      - <<: *step
        with:
          <<: *inputs
          graph-checker: check_image_trigger_paths
      - &plain
        <<: *step
        with:
          <<: *inputs
          graph-checker: ""
      - *plain
YAML
    fi
  fi
  git_at "$root" init -q
  git_at "$root" add -A
  git_at "$root" commit -qm base
  git_at "$root" tag base
  printf 'the default branch moved on\n' > "$root/tip.txt"
  git_at "$root" add tip.txt
  git_at "$root" commit -qm tip
  git_at "$root" tag tip
  git_at "$root" reset -q --hard base
  printf 'committed-head\n' > "$root/source.txt"
  git_at "$root" add source.txt
  git_at "$root" commit -qm head
  head=$(git_at "$root" rev-parse HEAD)
  base_commit=$(git_at "$root" rev-parse base)
  tip_commit=$(git_at "$root" rev-parse tip)
}

# run_case [--wait-for-runner-temp-lock] <ref> [VAR=value...]: the consumer on H and ref from the
# fixture's root, as the push step runs it, with the runtime's Git settings and the variables given.
# Sets status, out (its standard error) and evidence (the directory it named). The optional flag
# runs the bounded lock-wait probe supplied on stdin around the consumer.
run_case() {
  local wait_for_lock=false ref
  if [ "$1" = --wait-for-runner-temp-lock ]; then
    wait_for_lock=true
    shift
  fi
  ref=$1
  shift
  local command=(bash "$consumer" "$head" "$ref")
  if [ "$wait_for_lock" = true ]; then
    command=(python3 - "$consumer" "$head" "$ref")
  fi
  mkdir -p "$root/scratch-parent" "$root/probe-bin"
  rm -f "$root/failures"
  : > "$root/bazel.jsonl"
  : > "$root/reader.log"
  : > "$root/setup.log"
  : > "$root/affected.log"
  : > "$root/git.jsonl"
  : > "$root/graph.jsonl"
  status=0
  (cd "$root" && "${fixture_env[@]}" "PATH=$work/bin:$PATH" \
    "PREPUSH_CACHE=$root/cache" "PREPUSH_SCRATCH_PARENT=$root/scratch-parent" \
    "PREPUSH_FAILURE_MARKER=$root/failures" "PROBE_LOG=$root/bazel.jsonl" \
    "PROBE_READER_LOG=$root/reader.log" "PROBE_BIN=$root/probe-bin" "PROBE_SETUP=$root/setup.log" \
    "PROBE_AFFECTED=$root/affected.log" "PROBE_NATIVE=$native_reader" "PROBE_GIT_LOG=$root/git.jsonl" \
    "PROBE_GRAPH=$root/graph.jsonl" \
    GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=fixture.kept GIT_CONFIG_VALUE_0=kept GIT_TERMINAL_PROMPT=0 "$@" \
    "${command[@]}") > "$root/stdout" 2> "$root/stderr" || status=$?
  out=$(cat "$root/stderr")
  evidence=$(sed -n 's/^prepush: native evidence: //p' "$root/stderr")
}

# rows <python expression over tests, rows>: the expression's value, lowercase, over the stand-in
# Bazel's log of this run: rows, every call; tests, its test calls.
rows() {
  python3 - "$root/bazel.jsonl" "$1" <<'PY'
import json
import sys
rows = [json.loads(line) for line in open(sys.argv[1])]
tests = [row for row in rows if row["command"] == "test"]
print(str(eval(sys.argv[2])).lower())
PY
}

# executed: each test call as the labels it ran and its words that name no path, in order.
executed() {
  python3 - "$root/bazel.jsonl" <<'PY'
import json
import sys
rows = [json.loads(line) for line in open(sys.argv[1])]
print(json.dumps([[row["requested"], [word for word in row["argv"] if "/" not in word]]
                  for row in rows if row["command"] == "test"], separators=(",", ":")))
PY
}
# The test calls of the router at H: lint's unit whole (the always-run job's step, which no leg file
# lists) and text-checks' reached target, each with its step's startup flags and flags and then the
# quality configuration; never slow's.
lint_call='[["//checks:quality"],["--nosystem_rc","--nohome_rc","--host_jvm_args=-Xmx1g","--batch","test","--config=ci","--config=workflow-quality","--test_env=FORWARDED","--test_arg=\\literal","--config=quality","--nozip_undeclared_test_outputs","--keep_going"]]'
later_call='[["//later:quality"],["--nosystem_rc","--nohome_rc","--batch","test","--config=ci","--config=later","--config=quality","--nozip_undeclared_test_outputs","--keep_going"]]'
expected_calls="[$lint_call,$later_call]"
# tag_queries: the consumer's queries of the selected tests' tags in this run (streamed_jsonproto),
# as the stand-in logged them.
tag_queries() { rows "[row['query'] for row in rows if row['command'] == 'query' and '--output=streamed_jsonproto' in row['argv']]"; }
runtime_id() { (cd "$root" && "${fixture_env[@]}" bash bazel/bazel-select.sh runtime-id "$1"); }
marker_label() { if [ -s "$root/failures" ]; then jq -r .label "$root/failures" | sort -u | paste -sd ' '; fi; }
is_true() { "$@" && echo true || echo false; }
# without_go: this PATH with go taken off it: each directory of PATH that holds no go, and in place
# of one that does, a directory of links to its other commands.
without_go() {
  python3 - "$work/no-go" <<'PY'
import os
import sys

entries = []
for number, directory in enumerate(os.environ["PATH"].split(os.pathsep)):
    go = os.path.join(directory, "go")
    if not (os.path.isfile(go) and os.access(go, os.X_OK)):
        entries.append(directory)
        continue
    links = os.path.join(sys.argv[1], str(number))
    os.makedirs(links)
    for name in os.listdir(directory):
        path = os.path.join(directory, name)
        if name != "go" and os.path.isfile(path) and os.access(path, os.X_OK):
            os.symlink(os.path.abspath(path), os.path.join(links, name))
    entries.append(links)
print(os.pathsep.join(entries))
PY
}

echo "case: clean H passes from a caller whose working tree, index, Git context and CI_COMPARISON_KIND are not H's"
repo pass
lint_id=$(runtime_id .github/workflows/ci-job-lint.yaml)
text_id=$(runtime_id .github/workflows/ci-job-text-checks.yaml)
mkdir -p "$root/foreign"
git_at "$root/foreign" init -q
printf 'dirty caller\n' > "$root/source.txt"
git_at "$root" add source.txt
printf 'exit 91\n' > "$root/bazel/bazel-select.sh"
printf 'caller-pin\n' > "$root/.bazelversion"
printf 'setup_bazel_install() { return 92; }\n' > "$root/.github/actions/setup-bazel/bootstrap.sh"
printf 'jobs: {}\n' > "$root/.github/workflows/ci.yaml"
run_case tip "GIT_DIR=$root/foreign/.git" "GIT_INDEX_FILE=$root/foreign/.git/index" \
  "GIT_WORK_TREE=$root/foreign" "GIT_OBJECT_DIRECTORY=$root/foreign/.git/objects" \
  "GIT_ALTERNATE_OBJECT_DIRECTORIES=$root/foreign/.git/objects" "GIT_COMMON_DIR=$root/foreign/.git" \
  GIT_PREFIX=foreign/ GIT_CONFIG_PARAMETERS=invalid-caller-context CI_COMPARISON_KIND=none
check 'exits 0 with its PASS line, and prints nothing on standard output' \
  "$(is "$status/$(contains "$out" '^prepush: PASS$')/$(cat "$root/stdout")" '0/true/')"
check 'every Bazel call ran in the private worktree of H, on its committed source' \
  "$(rows "bool(rows) and all(row['source'] == 'committed-head' and row['head'] == '$head' and row['cwd'].startswith('$root/scratch-parent/prepush.') and row['cwd'].endswith('/worktrees/head') for row in rows)")"
check "no Bazel call's PATH holds the run's bounded directory" \
  "$(rows "bool(rows) and all(row['cwd'][:-len('/worktrees/head')] + '/bounded' not in row['env']['PATH'].split(':') for row in rows)")"
check 'both groups ran with their invocation and the quality configuration, the held-back lane did not, and each had its env: and runtime identity' \
  "$(is "$(executed)/$(rows "[(t['env']['PRECEDENCE'], t['env']['FORWARDED'], t['env']['READS_BASE'], t['env']['LEGION_TEST_RUNTIME_ID']) for t in tests] == [('step', 'step-value', None, '$lint_id'), (None, None, 'true', '$text_id')]")" "$expected_calls/true")"
check 'one query asked the tags of the two selected tests, and no target was left to CI and the builds or not run' \
  "$(is "$(tag_queries)/$(contains "$out" 'CI/builds work')/$(contains "$out" 'not run here')" \
    '['"'"'"//checks:quality" + "//later:quality"\n'"'"']/false/false')"
check 'every Bazel call has one output base and its own execution log, profile, BEP and target file' \
  "$(rows "len({w for row in rows for w in row['argv'] if w.startswith('--output_base=')}) == 1 and all(sum(w.startswith(f) for w in t['argv']) == 1 for t in tests for f in ('--execution_log_compact_file=', '--profile=', '--build_event_json_file=', '--target_pattern_file='))")"
check "no Git command saw the caller's Git context, and each kept the runtime's settings" "$(python3 - "$root/git.jsonl" <<'PY'
import json
import sys
rows = [json.loads(line) for line in open(sys.argv[1])]
context = ('GIT_DIR', 'GIT_WORK_TREE', 'GIT_INDEX_FILE', 'GIT_OBJECT_DIRECTORY',
           'GIT_ALTERNATE_OBJECT_DIRECTORIES', 'GIT_COMMON_DIR', 'GIT_PREFIX', 'GIT_CONFIG_PARAMETERS')
print(str(bool(rows) and all(all(row[key] is None for key in context) and row['GIT_CONFIG_COUNT'] == '1'
                             and row['GIT_CONFIG_KEY_0'] == 'fixture.kept' and row['GIT_CONFIG_VALUE_0'] == 'kept'
                             and row['GIT_TERMINAL_PROMPT'] == '0' for row in rows)).lower())
PY
)"
check "with a base, the caller's CI_COMPARISON_KIND reaches no Bazel call, and every call's TMPDIR is the run's own" \
  "$(rows "all(row['env']['CI_COMPARISON_KIND'] is None and row['env']['TMPDIR'] == row['cwd'][:-len('/worktrees/head')] + '/tmp' for row in rows)")"
check "the native reader read each group's BEP for the test command, following it" \
  "$(is "$(grep -c -- '^verdict --command test --requested .* --follow --failure-marker .*/groups/[12]/native-failures .*/groups/[12]/bep.json$' "$root/reader.log")" 2)"
check "each group's native files and the selection's are kept as evidence" \
  "$(is_true test -s "$evidence/groups/1/bep.json" -a -s "$evidence/groups/1/profile.json.gz" -a -s "$evidence/groups/1/execution-log.binpb.zst" -a -s "$evidence/groups/2/verdict.json" -a -s "$evidence/select/effective.json")"

echo "case: the worktree, its registration and the scratch directory are gone at the end"
check 'no worktree registration names the scratch parent, which holds nothing, and remains' \
  "$(is "$(contains "$(git_at "$root" worktree list --porcelain)" "$root/scratch-parent")/$(ls -A "$root/scratch-parent")/$(is_true test -d "$root/scratch-parent")" false//true)"

echo "case: the worktree is exactly H, and B is the merge base of H and the ref, not the ref's tip"
check 'prints B as the merge base, beside the tip T' "$(contains "$out" "^prepush: B=$base_commit (merge base with T=$tip_commit)\$")"
check "the plan and bazel-diff measured H from that base, with H's bazel-diff from a verified, reused cache" \
  "$(is "$(jq -r '.base + " " + .head' "$evidence/select/plan.json")/$(cat "$root/affected.log")/$(cat "$root/setup.log")" "$base_commit $head/$base_commit $head bazel-diff/with bazel-diff true, reuse verified cache true")"
check 'every Bazel call saw BASE and HEAD as those commits, in a worktree of H' \
  "$(rows "all(row['env']['BASE'] == '$base_commit' and row['env']['HEAD'] == '$head' and row['head'] == '$head' for row in rows)")"

echo "case: a failing check is FAIL naming its target, and its native record reaches the failure marker"
repo failed-check
run_case tip
check 'exits 1 with its FAIL line' "$(is "$status/$(contains "$out" '^prepush: FAIL$')" 1/true)"
check 'the FAIL names its target, its group fails and the other group passes' \
  "$(is "$(contains "$out" '^prepush: //checks:quality: FAIL;')/$(contains "$out" '^prepush: group 1: FAIL$')/$(contains "$out" '^prepush: group 2: PASS$')" true/true/true)"
check "the failed target's native record is in PREPUSH_FAILURE_MARKER" "$(is "$(marker_label)" //checks:quality)"

for kind in no-ref missing-ref orphan; do
  echo "case: $kind: a run with no base exports CI_COMPARISON_KIND=none and records the no-base fact"
  repo "$kind" pass
  case "$kind" in
    no-ref) ref= reason='no default-branch ref was given' ;;
    missing-ref) ref=not-a-ref reason='the default-branch ref not-a-ref names no commit here' ;;
    orphan)
      ref=$(git_at "$root" commit-tree "$(git_at "$root" rev-parse 'HEAD^{tree}')" -m orphan)
      reason="H and the default-branch tip $ref have no common ancestor"
      ;;
  esac
  run_case "$ref"
  check 'exits 3, incomplete, naming why there is no base' "$(is "$status/$(contains "$out" "^prepush: no B: $reason\$")/$(contains "$out" '^prepush: INCOMPLETE$')" 3/true/true)"
  check 'every check ran whole with CI_COMPARISON_KIND=none, the reason and no BASE' \
    "$(rows "len(tests) == 2 and all(t['env']['CI_COMPARISON_KIND'] == 'none' and t['env']['NO_BASE_REASON'] == '''$reason''' and t['env']['BASE'] == '' for t in tests)")"
  check "the selection's plan and effective.json record the no-base fact, and no bazel-diff ran" \
    "$(is "$(jq -c '[.decision.mode, .decision.base, .decision.base_fact]' "$evidence/select/effective.json")/$(cat "$root/affected.log")" "[\"no-base\",null,\"$reason\"]/")"
done

for kind in failed-setup failed-affected failed-reader; do
  echo "case: $kind: a failed preparation is incomplete, not FAIL, and runs no check"
  repo "$kind"
  run_case tip
  case "$kind" in
    failed-setup) reason="Bazel's preparation failed: setup-bazel's setup_bazel_install exited 7" ;;
    failed-affected) reason='bazel/affected.sh exited 8' ;;
    failed-reader) reason="the preparation of H's native verdict reader failed: bazel build exited 1" ;;
  esac
  check 'exits 3 with its reason, and no FAIL' \
    "$(is "$status/$(contains "$out" "^prepush: INCOMPLETE: $reason\$")/$(contains "$out" 'FAIL')/$(marker_label)" 3/true/false/)"
  check 'no check ran' "$(is "$(executed)" '[]')"
done

for kind in no-home cache-file; do
  echo "case: $kind: a setup that cannot name or make the cache is incomplete, not FAIL, and runs no Bazel command"
  repo "$kind" pass
  case "$kind" in
    no-home)
      # A Python with no home directory: no HOME and no passwd entry for its uid, so Path.home()
      # raises, as it does for a container's uid with no such entry.
      mkdir -p "$work/no-home-python"
      cat > "$work/no-home-python/sitecustomize.py" <<'PY'
import os
import pwd


def getpwuid(uid):
    raise KeyError(f"getpwuid(): uid not found: {uid}")


os.environ.pop("HOME", None)
pwd.getpwuid = getpwuid
PY
      run_case tip PREPUSH_CACHE= XDG_CACHE_HOME= "PYTHONPATH=$work/no-home-python"
      error=RuntimeError
      ;;
    cache-file)
      printf 'a file where the cache directory would be\n' > "$root/cache-file"
      run_case tip "PREPUSH_CACHE=$root/cache-file"
      error=FileExistsError
      ;;
  esac
  check 'exits 3 with its reason, and no FAIL' \
    "$(is "$status/$(contains "$out" "^prepush: INCOMPLETE: $error: ")/$(contains "$out" '^prepush: INCOMPLETE$')/$(contains "$out" 'FAIL')" 3/true/true/false)"
  check 'no Bazel command ran' "$(rows 'rows == []')"
done

echo "case: Bazel's exit 1 with no failed check in complete, passing build events is incomplete"
repo exit-one-no-failure
run_case tip
check 'exits 3, its group incomplete for that exit, and no FAIL' \
  "$(is "$status/$(contains "$out" '^prepush: INCOMPLETE: group 1: Bazel exited 1 with no failed check in its build events$')/$(contains "$out" '^prepush: group 1: INCOMPLETE$')/$(contains "$out" 'FAIL')" 3/true/true/false)"

echo "case: a FAIL with another group incomplete stays FAIL"
repo fail-then-incomplete
run_case tip
check 'exits 1 with its FAIL line' "$(is "$status/$(contains "$out" '^prepush: FAIL$')" 1/true)"
check 'group 1 fails and group 2 is incomplete for its missing evidence' \
  "$(is "$(contains "$out" '^prepush: group 1: FAIL$')/$(contains "$out" '^prepush: group 2: INCOMPLETE$')/$(contains "$out" '^prepush: INCOMPLETE: group 2: no native bep.json$')" true/true/true)"
check "the failed target's native record is in PREPUSH_FAILURE_MARKER" "$(is "$(marker_label)" //checks:quality)"

echo "case: a marked check step of a job CI runs is not run here, with its line, and the verdict is incomplete; a step without the mark prints nothing"
repo plain-step
run_case tip
check 'exits 3, incomplete, for the two marked steps' \
  "$(is "$status/$(contains "$out" '^prepush: INCOMPLETE$')/$(contains "$out" '^prepush: INCOMPLETE: 2 check step(s) CI runs outside Bazel are not run here$')" 3/true/true)"
check "prints the always-run job's marked step with why it was not run" \
  "$(contains "$out" "^prepush $head: not run here: lint/Check the fixture tree with its own linter (a check CI runs outside Bazel, which no Bazel target runs yet)\$")"
check "prints the marked step of text-checks, a job its output selects and not one CI runs on every change" \
  "$(contains "$out" "^prepush $head: not run here: text-checks/Check the fixture text with its own rule (a check CI runs outside Bazel, which no Bazel target runs yet)\$")"
check "prints nothing for lint's step without the mark, nor for the marked step of slow, a lane CI does not run on this answer" \
  "$(is "$(contains "$out" "Install the fixture tree's tools")/$(contains "$out" 'not run here: slow/')" false/false)"
check 'the Bazel checks still ran and passed' \
  "$(is "$(executed)/$(contains "$out" '^prepush: group 1: PASS$')/$(contains "$out" '^prepush: group 2: PASS$')" "$expected_calls/true/true")"

echo "case: a selected test with no quality tag is left to CI and the builds: it does not run here, and the verdict stays PASS"
repo untagged
run_case tip
check 'exits 0 with its PASS line' "$(is "$status/$(contains "$out" '^prepush: PASS$')" 0/true)"
check 'names the untagged target as CI/builds work, with its pair' \
  "$(contains "$out" "^prepush $head: CI/builds work: //later:quality (text-checks/text-checks leg 1: no quality tag)\$")"
check 'only the tagged target ran, with the quality configuration, in the one group' \
  "$(is "$(executed)/$(contains "$out" '^prepush: group 1: PASS$')/$(contains "$out" '^prepush: group 2:')" "[$lint_call]/true/false")"

echo "case: a query of the tags that fails is incomplete, and no test runs"
repo failed-query
run_case tip
check 'exits 3 for the failed query, with no FAIL' \
  "$(is "$status/$(contains "$out" '^prepush: INCOMPLETE: the query of the selected tests. tags exited 1, so no test of CI.s selection runs here$')/$(contains "$out" 'FAIL')" 3/true/false)"
check 'it asked the query once, and no test ran' \
  "$(is "$(rows "len([row for row in rows if row['command'] == 'query' and '--output=streamed_jsonproto' in row['argv']])")/$(executed)" '1/[]')"

echo "case: a selected quality check that needs Docker is not run here, with its line, and the verdict is incomplete, not FAIL"
repo docker
run_case tip
check 'exits 3, incomplete for the one check that needs Docker, with no FAIL' \
  "$(is "$status/$(contains "$out" '^prepush: INCOMPLETE$')/$(contains "$out" '^prepush: INCOMPLETE: 1 selected quality check(s) that run Docker are not run here$')/$(contains "$out" 'FAIL')" 3/true/true/false)"
check 'names it not run here, with its pair and why' \
  "$(contains "$out" "^prepush $head: not run here: //later:quality (text-checks/text-checks leg 1: needs Docker, as its tag requires-docker says, until a native target replaces it)\$")"
check 'it reached no bazel test, and its pair, which holds no other target, ran no Bazel command and passed nothing' \
  "$(is "$(executed)/$(contains "$out" '^prepush: text-checks/text-checks leg 1: no target of its leg runs here$')/$(contains "$out" '^prepush: group 2:')" "[$lint_call]/true/false")"
check 'the other check ran and passed' "$(contains "$out" '^prepush: group 1: PASS$')"

echo "case: a FAIL of another check beside a check that needs Docker stays FAIL"
repo docker-fail
run_case tip
check 'exits 1 with its FAIL line, the failed target named' \
  "$(is "$status/$(contains "$out" '^prepush: FAIL$')/$(contains "$out" '^prepush: //checks:quality: FAIL;')" 1/true/true)"
check 'the check that needs Docker is still named not run here, and was not requested' \
  "$(is "$(contains "$out" "^prepush $head: not run here: //later:quality (text-checks/text-checks leg 1: needs Docker")/$(executed)" "true/[$lint_call]")"
check "the failed target's native record is in PREPUSH_FAILURE_MARKER" "$(is "$(marker_label)" //checks:quality)"

echo "case: the caller's GITHUB_EVENT_NAME, GITHUB_ACTIONS, CI, RUNNER_TEMP and GITHUB_OUTPUT change nothing"
repo ci-variables pass
run_case tip GITHUB_EVENT_NAME=merge_group GITHUB_ACTIONS=true CI=true GITHUB_EVENT_PATH=/nonexistent \
  "RUNNER_TEMP=$root/caller-runner-temp" "GITHUB_OUTPUT=$root/caller-output"
check 'exits 0 with its PASS line, and runs the same checks as a run without them' \
  "$(is "$status/$(contains "$out" '^prepush: PASS$')/$(executed)" "0/true/$expected_calls")"
check 'no Bazel call saw any of them, and the selection answered for the local event' \
  "$(is "$(rows "all(all(row['env'][name] is None for name in ('GITHUB_EVENT_NAME', 'GITHUB_ACTIONS', 'CI', 'GITHUB_OUTPUT', 'RUNNER_TEMP')) for row in rows)")/$(jq -r .decision.event "$evidence/select/effective.json")" true/local)"
check "nothing was written to the caller's GITHUB_OUTPUT or RUNNER_TEMP" \
  "$(is "$(is_true test -e "$root/caller-output")/$(is_true test -e "$root/caller-runner-temp")" false/false)"


for kind in untagged-output untagged-admission; do
  echo "case: $kind: untagged pairs need no invocation or admission facts"
  repo "$kind"
  run_case tip
  check "$kind: exits 0 with PASS, never INCOMPLETE or FAIL" \
    "$(is "$status/$(contains "$out" '^prepush: PASS$')/$(contains "$out" 'INCOMPLETE\|FAIL')" 0/true/false)"
  check "$kind: both selected targets print CI/builds work" \
    "$(is "$(contains "$out" "^prepush $head: CI/builds work: //checks:quality (lint/lint leg 1: no quality tag)\$")/$(contains "$out" "^prepush $head: CI/builds work: //later:quality (text-checks/text-checks leg 1: no quality tag)\$")" true/true)"
  check "$kind: no Bazel execution or native reader build, one tag query" \
    "$(is "$(rows "all(row['command'] == 'query' for row in rows)")/$(tag_queries)" \
      'true/['"'"'"//checks:quality" + "//later:quality"\n'"'"']')"
  check "$kind: its unresolved fact remains unknown in effective.json" \
    "$(is "$(jq -c --arg kind "$kind" '.pairs[] | select(.job == "text-checks") | if $kind == "untagged-admission" then [.admitted == null, .complete == false] else [(.unresolved | index("flags") != null), .complete == false] end' "$evidence/select/effective.json")" '[true,true]')"
done

echo "case: quality-output: a runnable quality pair's earlier step output stays incomplete"
repo quality-output
run_case tip
check 'quality-output: exits 3, INCOMPLETE, never PASS or FAIL for the commit' \
  "$(is "$status/$(contains "$out" '^prepush: INCOMPLETE$')/$(contains "$out" '^prepush: PASS$\|^prepush: FAIL$')" 3/true/false)"
check 'quality-output: names the unresolved expression and its pair' \
  "$(contains "$out" 'text-checks/text-checks leg 1: CI runs it, and its invocation is not known here:.*steps.other.outputs.filter')"
check 'quality-output: the unresolved pair did not run, the independent quality pair did' \
  "$(is "$(executed)" "[$lint_call]")"

echo "case: no-host-go: a pair whose setup-bazel exports the host go's environment is incomplete with no go on PATH, and the independent pair still runs"
repo no-host-go
no_go_path=$(without_go)
run_case tip "PATH=$work/bin:$no_go_path"
check "no-host-go: the run's PATH holds no go" "$(is "$(PATH=$no_go_path; command -v go || true)" '')"
check 'no-host-go: exits 3, INCOMPLETE, never PASS or FAIL for the commit' \
  "$(is "$status/$(contains "$out" '^prepush: INCOMPLETE$')/$(contains "$out" '^prepush: PASS$\|FAIL')" 3/true/false)"
check "no-host-go: names the pair whose setup-bazel exports the host go's environment" \
  "$(contains "$out" "^prepush: INCOMPLETE: text-checks/text-checks leg 1: setup-bazel exports the host go's environment, and no host go answers here\$")"
check 'no-host-go: the independent pair ran and passed, and the other ran no Bazel command' \
  "$(is "$(executed)/$(contains "$out" '^prepush: group 1: PASS$')/$(contains "$out" '^prepush: group 2:')" "[$lint_call]/true/false")"

echo "case: runner-temp: a quality pair uses one empty, locked cache directory without exporting RUNNER_TEMP"
repo runner-temp
mkdir -p "$root/scratch parent" "$root/another scratch parent" "$root/caller-runner-temp" "$root/cache/runner-temp"
printf 'caller scratch stays untouched\n' > "$root/caller-runner-temp/sentinel"
printf 'left by an earlier run\n' > "$root/cache/runner-temp/planted"
run_case tip "PREPUSH_SCRATCH_PARENT=$root/scratch parent" "RUNNER_TEMP=$root/caller-runner-temp" \
  "PROBE_RUNNER_TEMP=$root/cache/runner-temp"
check 'runner-temp: exits 0, PASS, both quality groups ran' \
  "$(is "$status/$(contains "$out" '^prepush: PASS$')/$(executed)" "0/true/$expected_calls")"
check 'runner-temp: GOCACHE uses the fixed cache directory and RUNNER_TEMP stays absent' \
  "$(rows "len(tests) == 2 and tests[1]['env']['GOCACHE'] == '$root/cache/runner-temp/go-build-darwin' and all(row['env']['RUNNER_TEMP'] is None for row in rows)")"
check 'runner-temp: the planted file is gone when each test command runs' \
  "$(rows "len(tests) == 2 and all(not row['runner_temp_planted'] for row in tests)")"
check 'runner-temp: the exclusive lock is held while each test command runs' \
  "$(rows "len(tests) == 2 and all(row['runner_temp_locked'] for row in tests)")"
check 'runner-temp: a GOCACHE without an earlier CI restore is not linked' \
  "$(is "$(is_true test -L "$root/cache/runner-temp/go-build-darwin")/$(is_true test -e "$root/cache/go-caches")" false/false)"
check 'runner-temp: effective.json records the resolved GOCACHE' \
  "$(is "$(jq -r '.pairs[] | select(.job == "text-checks") | .env.step.GOCACHE' "$evidence/select/effective.json")" \
    "$(python3 -c 'import json,sys; print([json.loads(line) for line in open(sys.argv[1]) if json.loads(line)["command"] == "test"][1]["env"]["GOCACHE"])' "$root/bazel.jsonl")")"
check 'runner-temp: caller scratch remains unchanged' \
  "$(is "$(cat "$root/caller-runner-temp/sentinel")/$(find "$root/caller-runner-temp" -type f | wc -l | tr -d ' ')" 'caller scratch stays untouched/1')"
first_gocache=$(jq -r 'select(.command == "test" and .env.GOCACHE != null) | .env.GOCACHE' "$root/bazel.jsonl")
printf 'left by the first run\n' > "$root/cache/runner-temp/planted"
mkdir -p "$root/cache/runner-temp/go-build-darwin"
printf 'not restored by CI\n' > "$root/cache/runner-temp/go-build-darwin/sentinel"
run_case tip "PREPUSH_SCRATCH_PARENT=$root/another scratch parent" "RUNNER_TEMP=$root/caller-runner-temp" \
  "PROBE_RUNNER_TEMP=$root/cache/runner-temp"
check 'runner-temp: another scratch parent keeps the same GOCACHE and both groups pass' \
  "$(is "$status/$(executed)/$(rows "len(tests) == 2 and tests[1]['env']['GOCACHE'] == '$first_gocache'")" "0/$expected_calls/true")"
check 'runner-temp: the second run also empties and locks the directory while RUNNER_TEMP stays absent' \
  "$(rows "len(tests) == 2 and all(not row['runner_temp_planted'] and row['runner_temp_locked'] for row in tests) and all(row['env']['RUNNER_TEMP'] is None for row in rows)")"
check 'runner-temp: the non-restored GOCACHE sentinel is gone and the path is still not linked' \
  "$(is "$(is_true test -e "$root/cache/runner-temp/go-build-darwin/sentinel")/$(is_true test -L "$root/cache/runner-temp/go-build-darwin")" false/false)"

echo "case: runner-temp-restored: only the CI-restored GOCACHE persists at its exact CI path"
repo runner-temp-restored
mkdir -p "$root/scratch parent" "$root/another scratch parent"
run_case tip "PREPUSH_SCRATCH_PARENT=$root/scratch parent" \
  "PROBE_RUNNER_TEMP=$root/cache/runner-temp" PROBE_GO_CACHE=true PROBE_WRITE_GO_CACHE=true
check 'runner-temp-restored: both quality groups pass, and the GOCACHE starts empty behind a link' \
  "$(is "$status/$(executed)/$(rows "len(tests) == 2 and tests[1]['go_cache_link'] and tests[1]['go_cache_sentinel'] is None")" \
    "0/$expected_calls/true")"
check 'runner-temp-restored: the link points to the persistent backing directory' \
  "$(is "$(readlink "$root/cache/runner-temp/go-build-darwin")" "$root/cache/go-caches/go-build-darwin")"
first_gocache=$(jq -r 'select(.command == "test" and .env.GOCACHE != null) | .env.GOCACHE' "$root/bazel.jsonl")
mkdir -p "$root/cache/runner-temp/ci-unit-openapi"
printf 'unrelated runtime file\n' > "$root/cache/runner-temp/planted"
printf 'not a Go cache\n' > "$root/cache/runner-temp/ci-unit-openapi/receipt"
run_case tip "PREPUSH_SCRATCH_PARENT=$root/another scratch parent" \
  "PROBE_RUNNER_TEMP=$root/cache/runner-temp" PROBE_GO_CACHE=true
check 'runner-temp-restored: another scratch parent keeps the exact CI GOCACHE and both quality groups pass' \
  "$(is "$status/$(executed)/$(rows "len(tests) == 2 and tests[1]['env']['GOCACHE'] == '$first_gocache' == '$root/cache/runner-temp/go-build-darwin'")" \
    "0/$expected_calls/true")"
check 'runner-temp-restored: the sentinel survives inside GOCACHE on the second run' \
  "$(rows "len(tests) == 2 and tests[1]['go_cache_link'] and tests[1]['go_cache_sentinel'] == 'written by the first run\n'")"
check 'runner-temp-restored: planted files and the other restored path are cleared before every test' \
  "$(rows "len(tests) == 2 and all(not row['runner_temp_planted'] and not row['runner_temp_receipt'] for row in tests)")"
check 'runner-temp-restored: no backing directory or link preserves the other restored path' \
  "$(is "$(is_true test -e "$root/cache/go-caches/ci-unit-openapi")/$(is_true test -L "$root/cache/runner-temp/ci-unit-openapi")" false/false)"
check 'runner-temp-restored: RUNNER_TEMP stays absent and the exclusive lock stays held' \
  "$(rows "len(tests) == 2 and all(row['runner_temp_locked'] for row in tests) and all(row['env']['RUNNER_TEMP'] is None for row in rows)")"
check 'runner-temp-restored: CI names both restore paths, but its GOCACHE is unchanged' \
  "$(is "$(jq -c --arg temp "$root/cache/runner-temp" '.pairs[] | select(.job == "text-checks") | [.env.step.GOCACHE == ($temp + "/go-build-darwin"), .cache_restore_paths == [($temp + "/ci-unit-openapi"), ($temp + "/go-build-darwin")]]' \
    "$evidence/select/effective.json")" '[true,true]')"

echo "case: runner-temp-outside: an exact CI restore outside runner.temp does not move or delete GOCACHE"
repo runner-temp-outside
mkdir -p "$root/cache/runner-temp-outside"
printf 'outside cache stays untouched\n' > "$root/cache/runner-temp-outside/sentinel"
outside_inode=$(stat -c '%d:%i' "$root/cache/runner-temp-outside")
run_case tip PROBE_GO_CACHE=true
check 'runner-temp-outside: both quality groups pass with the exact outside GOCACHE and no link' \
  "$(is "$status/$(executed)/$(rows "len(tests) == 2 and tests[1]['env']['GOCACHE'] == '$root/cache/runner-temp-outside' and not tests[1]['go_cache_link'] and tests[1]['go_cache_sentinel'] == 'outside cache stays untouched\n'")" \
    "0/$expected_calls/true")"
check 'runner-temp-outside: the directory keeps its inode and contents, with no persistent backing directory' \
  "$(is "$(stat -c '%d:%i' "$root/cache/runner-temp-outside")/$(cat "$root/cache/runner-temp-outside/sentinel")/$(is_true test -e "$root/cache/go-caches")" \
    "$outside_inode/outside cache stays untouched/false")"
check 'runner-temp-outside: CI really does restore the exact outside GOCACHE' \
  "$(is "$(jq -c '.pairs[] | select(.job == "text-checks") | .env.step.GOCACHE as $gocache | .cache_restore_paths == [$gocache]' "$evidence/select/effective.json")" true)"

echo "case: runner-temp-late-restore: a restore after the Bazel step cannot preserve GOCACHE"
repo runner-temp-late-restore
mkdir -p "$root/cache/runner-temp/go-build-darwin"
printf 'left by an earlier run\n' > "$root/cache/runner-temp/go-build-darwin/sentinel"
run_case tip PROBE_GO_CACHE=true
check 'runner-temp-late-restore: both quality groups pass with a cold, unlinked GOCACHE' \
  "$(is "$status/$(executed)/$(rows "len(tests) == 2 and not tests[1]['go_cache_link'] and tests[1]['go_cache_sentinel'] is None")" \
    "0/$expected_calls/true")"
check 'runner-temp-late-restore: the later restore is absent from the pair and makes no backing directory' \
  "$(is "$(jq -c '.pairs[] | select(.job == "text-checks") | .cache_restore_paths' "$evidence/select/effective.json")/$(is_true test -e "$root/cache/go-caches")" '[]/false')"

echo "case: runner-temp-wait: another run holds the lock until this run reports that it is waiting"
repo runner-temp-wait runner-temp
mkdir -p "$root/cache"
run_case --wait-for-runner-temp-lock tip <<'PY'
import json
import os
from pathlib import Path
import selectors
import signal
import subprocess
import sys
import time

root = Path(os.environ["PROBE_LOG"]).parent
started = time.monotonic()
deadline = started + 12
facts = {"ready": False, "waiting": False, "no_bazel_calls": False}
holder = consumer = None
status = 125


def remaining(end):
    seconds = end - time.monotonic()
    if seconds <= 0:
        raise TimeoutError("lock-wait probe deadline reached")
    return seconds


def read_until(stream, expected, end, echo=False):
    """Wait for a whole line, or EOF when expected is None, without blocking on a partial line."""
    os.set_blocking(stream.fileno(), False)
    pending = b""
    with selectors.DefaultSelector() as events:
        events.register(stream, selectors.EVENT_READ)
        while True:
            if not events.select(remaining(end)):
                raise TimeoutError("lock-wait probe received no expected message")
            data = os.read(stream.fileno(), 65536)
            if not data:
                return expected is None
            if echo:
                sys.stderr.buffer.write(data)
                sys.stderr.buffer.flush()
            if expected is not None:
                lines = (pending + data).split(b"\n")
                pending = lines.pop()
                if expected in lines:
                    return True


try:
    # Pipes open without waiting for another process. The holder releases on stdin EOF, so
    # releasing it cannot block on a FIFO open or on a write to a helper that has already failed.
    holder = subprocess.Popen(
        [sys.executable, "-c", """import fcntl, sys
with open(sys.argv[1], "a") as lock:
    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    print("locked", flush=True)
    sys.stdin.buffer.read(1)
""", str(root / "cache/runner-temp.lock")],
        stdin=subprocess.PIPE, stdout=subprocess.PIPE, start_new_session=True)
    facts["ready"] = read_until(holder.stdout, b"locked", min(deadline, time.monotonic() + 3))
    if not facts["ready"]:
        raise RuntimeError("lock holder ended before its ready message")
    consumer = subprocess.Popen(["bash", *sys.argv[1:]], stdin=subprocess.DEVNULL,
                                stderr=subprocess.PIPE, start_new_session=True)
    expected = f"prepush: waiting for {root}/cache/runner-temp.lock, which another run of this cache holds".encode()
    try:
        facts["waiting"] = read_until(consumer.stderr, expected, min(deadline, time.monotonic() + 5), echo=True)
    except TimeoutError as error:
        print(f"lock-wait probe: {error}", file=sys.stderr, flush=True)
    facts["no_bazel_calls"] = (root / "bazel.jsonl").stat().st_size == 0
    holder.stdin.close()
    holder.wait(timeout=remaining(deadline))
    read_until(consumer.stderr, None, deadline, echo=True)
    status = consumer.wait(timeout=remaining(deadline))
except (OSError, RuntimeError, TimeoutError, subprocess.TimeoutExpired) as error:
    print(f"lock-wait probe: {error}", file=sys.stderr, flush=True)
finally:
    # Each group belongs to a process this probe started. Bound both TERM and KILL reaps,
    # including when readiness or the wait message never arrived.
    if holder is not None:
        holder.stdin.close()
    for process in (holder, consumer):
        if process is None:
            continue
        for signum in (signal.SIGTERM, signal.SIGKILL):
            try:
                os.killpg(process.pid, signum)
            except ProcessLookupError:
                pass
            try:
                process.wait(timeout=1)
                break
            except subprocess.TimeoutExpired:
                status = 125
        for stream in (process.stdin, process.stdout, process.stderr):
            if stream is not None:
                stream.close()
    facts["seconds"] = time.monotonic() - started
    (root / "lock-wait.json").write_text(json.dumps(facts))
sys.exit(status)
PY
check 'runner-temp-wait: reports the held lock before any Bazel call' \
  "$(jq -r '.ready and .waiting and .no_bazel_calls and (.seconds < 20)' "$root/lock-wait.json")"
check 'runner-temp-wait: after release, exits 0 with PASS and both quality groups ran' \
  "$(is "$status/$(contains "$out" '^prepush: PASS$')/$(executed)" "0/true/$expected_calls")"
printf 'runner-temp-wait: %s seconds (20-second bound)\n' "$(jq -r .seconds "$root/lock-wait.json")"

echo "case: incremental-evidence: group 1 is published completely before group 2 starts"
repo incremental-evidence
run_case tip "PREPUSH_EVIDENCE_DIR=$root/evidence" "PROBE_EVIDENCE=$root/evidence" "PROBE_INCREMENTAL=$root/incremental"
check 'incremental-evidence: exits 0, PASS, and the second group observed complete first-group evidence' \
  "$(is "$status/$(contains "$out" '^prepush: PASS$')/$(cat "$root/incremental" 2>/dev/null)" '0/true/group 1 complete before group 2')"
check 'incremental-evidence: final preservation keeps both groups and prints the evidence path once' \
  "$(is "$(is_true test -s "$evidence/groups/1/bep.json" -a -s "$evidence/groups/2/bep.json")/$(grep -c '^prepush: native evidence:' "$root/stderr")/$(find "$evidence/groups" -name '*.tmp' | wc -l | tr -d ' ')" true/1/0)"

echo "case: interrupted-evidence: final preservation retains an interrupted group's native files"
repo interrupted-evidence
run_case tip "PREPUSH_EVIDENCE_DIR=$root/evidence"
check 'interrupted-evidence: exits 3, INCOMPLETE, with no final PASS or FAIL' \
  "$(is "$status/$(contains "$out" '^prepush: INCOMPLETE: interrupted;')/$(contains "$out" '^prepush: PASS$\|^prepush: FAIL$')" 3/true/false)"
check 'interrupted-evidence: completed group 1 and partial group 2 are both retained' \
  "$(is_true test -s "$evidence/groups/1/bep.json" -a -s "$evidence/groups/1/verdict.json" \
    -a -s "$evidence/groups/2/requested.txt" -a -s "$evidence/groups/2/argv" -a -s "$evidence/groups/2/profile.json.gz")"
check 'interrupted-evidence: its evidence path is printed once' \
  "$(is "$(grep -c '^prepush: native evidence:' "$root/stderr")" 1)"

echo "case: interrupted-fail: a failure the native follower recorded in the running group stays FAIL when a signal reaches only the consumer's Python process"
repo interrupted-fail
run_case tip "PROBE_INTERRUPT=$root/interrupt"
check 'interrupted-fail: the stand-in signalled once the follower had recorded its failed check, and the cleanup ended it' \
  "$(is "$(cat "$root/interrupt" 2>/dev/null)" "$(printf 'recorded //later:quality\nended by the cleanup')")"
check 'interrupted-fail: exits 1 with its FAIL line, after the interruption' \
  "$(is "$status/$(contains "$out" '^prepush: FAIL$')/$(contains "$out" '^prepush: INCOMPLETE: interrupted;')" 1/true/true)"
check 'interrupted-fail: neither the run nor the interrupted group or its target reads as PASS' \
  "$(is "$(contains "$out" '^prepush: PASS$')/$(contains "$out" '^prepush: group 2: PASS$')/$(contains "$out" '^prepush: //later:quality: PASS')" false/false/false)"
check "interrupted-fail: the failed target's native record is in PREPUSH_FAILURE_MARKER and in its group's kept evidence" \
  "$(is "$(marker_label) $(jq -r .label "$evidence/groups/2/native-failures" 2>/dev/null)" '//later:quality //later:quality')"
check 'interrupted-fail: the real native reader retains FAIL with incomplete later evidence' \
  "$(is "$("$native_reader" verdict --command test --requested "$evidence/groups/2/requested.txt" \
    "$evidence/groups/2/bep.json" | jq -c '[.outcome, .complete]')" '["FAIL",false]')"

echo "case: fail-then-interrupted: a completed group's FAIL stays FAIL when a signal reaches only the consumer's Python process in a later group"
repo fail-then-interrupted
run_case tip "PROBE_INTERRUPT=$root/interrupt"
check 'fail-then-interrupted: the stand-in of group 2 signalled, and the cleanup ended it' \
  "$(is "$(cat "$root/interrupt" 2>/dev/null)" 'ended by the cleanup')"
check 'fail-then-interrupted: exits 1 with its FAIL line after the interruption, group 1 FAIL, and no PASS' \
  "$(is "$status/$(contains "$out" '^prepush: FAIL$')/$(contains "$out" '^prepush: group 1: FAIL$')/$(contains "$out" '^prepush: INCOMPLETE: interrupted;')/$(contains "$out" '^prepush: PASS$')" 1/true/true/true/false)"
check "fail-then-interrupted: the failed target's native record is in PREPUSH_FAILURE_MARKER" "$(is "$(marker_label)" //checks:quality)"

echo "case: graph-groups: graph context separates equal invocations while ordinary pairs still merge"
repo graph-groups
run_case tip GRAPH_AUDIT_RECORDS=/caller/records GRAPH_AUDIT_HEAD=caller-head
check 'two graph pairs and two ordinary pairs make three passing groups' \
  "$(is "$status/$(rows "len(tests) == 3")/$(grep -c '^prepush: group [123]: PASS$' "$root/stderr")" 0/true/3)"
check 'all native argv retain the invocation flags and their own requested files and outputs' \
  "$(rows "len(tests) == 3 and len({next(w for w in t['argv'] if w.startswith('--target_pattern_file=')) for t in tests}) == 3 and all(t['requested'] == ['//checks:quality'] and '--host_jvm_args=-Xmx1g' in t['argv'] and '--config=workflow-quality' in t['argv'] and '--config=quality' in t['argv'] for t in tests)")"
check 'each graph group keeps all three exit files and records, while the ordinary group has no graph directory' \
  "$(is "$(cat "$evidence/groups/1/graph/prepare.exit" "$evidence/groups/1/graph/native.exit" "$evidence/groups/1/graph/verify.exit" "$evidence/groups/2/graph/prepare.exit" "$evidence/groups/2/graph/native.exit" "$evidence/groups/2/graph/verify.exit" | tr '\n' ' ')/$(is_true test -d "$evidence/groups/3/graph")" '0 0 0 0 0 0 /false')"
check 'each checker receives only its published records and H, and ordinary Bazel receives neither' \
  "$(rows "tests[0]['env']['GRAPH_AUDIT_RECORDS'].endswith('/groups/1/graph/records') and tests[1]['env']['GRAPH_AUDIT_RECORDS'].endswith('/groups/2/graph/records') and all(t['env']['GRAPH_AUDIT_HEAD'] == '$head' for t in tests[:2]) and tests[2]['env']['GRAPH_AUDIT_RECORDS'] is None and tests[2]['env']['GRAPH_AUDIT_HEAD'] is None")"
check 'preparation queries use the bounded wrapper, native output base and native startup flags' \
  "$(rows "len([r for r in rows if r['command'] == 'query' and '--host_jvm_args=-Xmx1g' in r['argv']]) == 2 and all(next(w for w in r['argv'] if w.startswith('--output_base=')) == next(w for w in tests[0]['argv'] if w.startswith('--output_base=')) for r in rows)")"
check 'BAZEL and PATH both give preparation the same bounded wrapper' \
  "$(python3 - "$root/graph.jsonl" <<'PY'
import json
import sys
rows = [json.loads(line) for line in open(sys.argv[1])]
print(str(len(rows) == 2 and all(row["bazel"] == row["path_bazel"] and row["bazel"].endswith("/bounded/bazel") for row in rows)).lower())
PY
)"

echo "case: graph-preparation: incomplete preparation starts no native Bazel"
repo graph-preparation
run_case tip
check 'preparation failure is incomplete, not FAIL, and starts no native test' \
  "$(is "$status/$(executed)/$(contains "$out" 'prepare exited 4; native did not finish (no native.exit); verify did not finish (no verify.exit)')/$(contains "$out" '^prepush: FAIL$')" '3/[]/true/false')"
check 'only preparation has a finished exit file' \
  "$(is "$(cat "$evidence/groups/1/graph/prepare.exit")/$(is_true test -e "$evidence/groups/1/graph/native.exit")/$(is_true test -e "$evidence/groups/1/graph/verify.exit")" 4/false/false)"

echo "case: graph-native-fail: a native failure with complete preparation and gate has no gap"
repo graph-native-fail
run_case tip
check 'confirmed native failure with successful preparation and gate prints FAIL and no INCOMPLETE' \
  "$(is "$status/$(marker_label)/$(contains "$out" '^prepush: group 1: FAIL$')/$(contains "$out" '^prepush: FAIL$')/$(contains "$out" 'INCOMPLETE')" '1///checks:quality/true/true/false')"
check 'the graph native failure keeps prepare 0, native 3 and verify 0' \
  "$(is "$(cat "$evidence/groups/1/graph/prepare.exit")/$(cat "$evidence/groups/1/graph/native.exit")/$(cat "$evidence/groups/1/graph/verify.exit")" 0/3/0)"

echo "case: graph-gate-fail: a native failure survives an incomplete final gate"
repo graph-gate-fail
run_case tip
check 'confirmed native failure stays FAIL and the graph gap names its failed final gate' \
  "$(is "$status/$(marker_label)/$(contains "$out" '^prepush: group 1: FAIL$')/$(contains "$out" 'native exited 3; verify exited 4')" '1///checks:quality/true/true')"
check 'native and gate exit evidence are retained together' \
  "$(is "$(cat "$evidence/groups/1/graph/native.exit")/$(cat "$evidence/groups/1/graph/verify.exit")" 3/4)"

echo "case: graph-bound: the combined bound ends preparation without a native failure"
repo graph-bound
mkdir -p "$root/clock"
real_timeout=$(command -v timeout)
# Only the graph's 60-second timer is accelerated. Other bounds and GNU timeout's process-group
# and exit behavior stay real; the probe records exactly what the consumer passed the helper.
cat > "$root/clock/timeout" <<'SH'
#!/usr/bin/env bash
if [ "$#" -ge 7 ] && [ "$1/$2/$3" = '-k/1/60' ] && [[ $5 == */bazel/graph-records.sh ]] && [ "$6" = run ]; then
  printf '%s\0' "$@" >> "$PROBE_BOUND"
  shift 3
  exec "$PROBE_TIMEOUT" -k 1 0.5 "$@"
fi
exec "$PROBE_TIMEOUT" "$@"
SH
chmod +x "$root/clock/timeout"
run_case tip "PATH=$root/clock:$work/bin:$PATH" "PROBE_TIMEOUT=$real_timeout" "PROBE_BOUND=$root/bound"
check 'the helper receives the effective bound, checker, own directory, H and unchanged native command' \
  "$(python3 - "$root/bound" "$evidence/groups/1/argv" "$head" <<'PY'
from pathlib import Path
import sys
args = [word.decode() for word in Path(sys.argv[1]).read_bytes().split(b"\0")[:-1]]
native = [word.decode() for word in Path(sys.argv[2]).read_bytes().split(b"\0")[:-1]]
print(str(args[:4] == ["-k", "1", "60", "bash"]
          and args[4].endswith("/bazel/graph-records.sh")
          and args[5:7] == ["run", "test_inventory"]
          and args[7].endswith("/groups/1/graph") and args[8:10] == [sys.argv[3], "--"]
          and args[10].endswith("/bounded/bazel") and args[11:] == native).lower())
PY
)"
check 'the bound is incomplete, never FAIL or PASS, and reports unfinished parts' \
  "$(is "$status/$(executed)/$(contains "$out" "the check's bound ended it: prepare did not finish (no prepare.exit); native did not finish (no native.exit); verify did not finish (no verify.exit)")/$(contains "$out" '^prepush: FAIL$\|^prepush: PASS$')" '3/[]/true/false')"

summary 'bazel/prepush.sh'

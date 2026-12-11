#!/usr/bin/env bash
# bazel/prepush.sh <commit> <default-branch-ref>: the check of one commit before a push, on the
# selection CI makes for that commit on `main`. The push step runs it for each pushed commit
# (packages/daemon/docker/githooks/prepush-check, whose header holds the contract this script
# meets: its arguments, working directory, standard input, environment, statuses, worktrees and
# native failure records), and a person can run it the same way from the root of a checkout.
#
# H and B. H is <commit>. B is `git merge-base H <ref>` where <ref> names a commit here and the
# two share history. Otherwise the run has no base, and NO_BASE_REASON says why: no ref was given,
# the ref names no commit here, or H and the ref's commit have no common ancestor. A failed
# merge-base is incomplete, not a missing base. H is checked out alone, detached, in a private
# worktree, <PREPUSH_SCRATCH_PARENT>/prepush.<random>/worktrees/head, so nothing of the caller's
# working tree, index or uncommitted files is read, and every command runs there. Every git
# command is bounded, and runs with the caller's eight Git context variables cleared; Git's
# runtime settings (GIT_CONFIG_COUNT, GIT_CONFIG_KEY_n, GIT_CONFIG_VALUE_n) pass through.
#
# The selection is H's own, through the route of ci.yaml's first job (`changes`) and the verbs of
# H's bazel/bazel-select.sh, whose header documents each verb and every field of effective.json.
# This script selects nothing and lists no check of its own:
#   event-fields --local   the fixed local event, a pull request with no labels;
#   plan                   with BASE and HEAD, or in the no-base mode with NO_BASE_REASON;
#   bazel/affected.sh B H  in the plan's query mode, with H's bazel-diff;
#   answer                 with OUTCOMES, as the select step runs it;
#   effective --runner-temp <cache>/runner-temp   what CI runs on that answer, effective.json.
# A selection that fails, fails open (selector_failed) or answers for another head, base or event
# is incomplete, and no check runs.
#
# The checks. Resolve the selected test targets' tags before requiring their pair's admission or
# invocation: only a pair with a runnable quality target needs those facts. Each bazel-test step
# CI runs on this answer, on its leg, is read, the jobs CI runs on every change (always_run) among
# them. Only targets tagged quality run, the tag of a test target that is a quality check, and of
# those none also tagged requires-docker, a quality check that runs Docker: one
# `bazel query --output=streamed_jsonproto` gives every selected test target's tags.
# A target with no quality tag prints
# `prepush <H>: CI/builds work: <label> (<job>/<unit> leg <n>: no quality tag)` and changes no
# verdict: CI and the builds run it. A quality check tagged requires-docker prints
# `prepush <H>: not run here: <label> (<job>/<unit> leg <n>: needs Docker ...)`, and the verdict
# is incomplete, never a FAIL for want of Docker. A pair none of whose targets runs here runs no
# Bazel command, so it neither fails for want of a test target nor passes anything. A pair of the
# build command, a compile check, runs whole. The pairs of one invocation and one environment are
# one group; a graph pair also groups by its checker and bound, apart from non-graph pairs.
# Each graph group runs graph-records.sh run around preparation, its native test and its final
# HEAD/tracked-state gate, with the effective source's bound in seconds covering all three.
# Each group is one Bazel command: the invocation verb's argv with --keep_going,
# the cache's output base, --batch, a compact execution log and a profile, and on a test command
# --quality (.bazelrc's test:quality, which runs the tests tagged quality and not requires-docker
# alone), in the pair's env: (its workflow's, its sub-job's and its step's), with
# LEGION_TEST_RUNTIME_ID the runtime-id verb's value for the pair's workflow (effective.json's
# runtime_id) and, with no B, CI_COMPARISON_KIND=none, the no-base fact
# (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against). A pair that is not admitted
# does not run: a slow lane that a pull request without its label holds back, a job CI does not
# start on this answer. Nor does any step that only CI runs. A step CI runs outside Bazel whose
# env: marks it a check, CHECK_CLASS: quality (effective.json's plain_checks), is no Bazel
# target, so it does not run here either: each such step of a job CI runs on this answer prints
# `prepush <H>: not run here: <job>/<step name> (<why>)`, and the commit's verdict is incomplete
# while any such step remains. A step without the mark only prepares a run, and prints nothing. A
# runnable pair whose invocation or admission this run cannot read is incomplete, with its reason,
# and so is a query of the tags that fails or leaves out a target, after which no test pair runs.
#
# Bazel. Bazel and bazelisk are H's pins, installed by H's .github/actions/setup-bazel/bootstrap.sh
# (setup_bazel_install, with bazel-diff in the query mode) as CI installs them, into a cache that
# outlives the push: $PREPUSH_CACHE, else ${XDG_CACHE_HOME:-$HOME/.cache}/legion-prepush, keyed by
# H's pin files. Since that cache outlives the push, the install reuses a cached binary once it
# matches its row, and fetches only what is missing. Those rows are Linux binaries, and the
# bootstrap refuses any other kernel, so a run elsewhere is incomplete at that preparation. Every
# Bazel command, those of the selection among them, runs in batch mode on that cache's one output
# base, with its disk and repository caches and no system or home rc file.
#
# Verdicts come from native results alone. H's //tools/bazelci/cmd/bazel-cache, built with that
# Bazel, reads each group's BEP while Bazel writes it: `verdict --command <command> --requested
# <targets> --follow --failure-marker <group>/native-failures <bep>`, so each failed check is
# recorded as it happens. Statuses:
#   0  PASS: every requested check passed, and nothing is incomplete;
#   1  FAIL: a group's build events show a failed check. A known FAIL outranks anything incomplete;
#   3  INCOMPLETE: no B; a marked check step or a quality check that needs Docker not run; a
#      selection, a preparation or the query of the tags that failed; a result that is missing,
#      unreadable or cancelled; an interruption; or a Bazel exit other than 0, exit 1 among them,
#      with no failed check in its build events;
#   2  usage.
# It prints on standard error alone: H and B, or why there is no B; each group with its target
# count and verdict, and each target's native verdict; each target left to CI and the builds;
# each target and step not run; the evidence directory, once it names one; and the verdict.
#
# Its environment: PREPUSH_SCRATCH_PARENT (default $TMPDIR, else /tmp) holds this run's directory,
# prepush.<random>, whose tmp is every child's TMPDIR; PREPUSH_FAILURE_MARKER (default
# <that directory>/native-failures) receives each group's native failure records, which the
# follower writes to <that directory>/groups/<n>/native-failures as each check fails and this
# script then joins into it; PREPUSH_EVIDENCE_DIR (default <cache>/evidence/<H>/prepush.<random>)
# receives head, the selection's files (select/) and bazel-diff's (affected/) before execution,
# then each group's native files (bep.json, profile.json.gz, execution-log.binpb.zst, verdict.json),
# graph directory where present, argv and targets by atomic directory rename as that group ends.
# The final copy also retains an interrupted group's files. runner.temp is <cache>/runner-temp,
# supplied to the evaluator, not exported as RUNNER_TEMP. Each run holds <cache>/runner-temp.lock
# exclusively until exit and empties the directory before use, so another run cannot remove its
# files. Only a step's GOCACHE
# strictly inside it, restored by CI before that step, links to persistent <cache>/go-caches;
# its environment keeps CI's exact path. Every other runner.temp file starts absent.
# The Bazel launcher also removes the run's bounded directory from PATH. A per-run path in an
# action's environment changes its key, so equal inputs would not reuse a cached result. A graph
# group's preparation finds that launcher both as BAZEL and first on PATH, and its queries take
# the native invocation's startup flags beside the launcher's batch output base.
# Nothing else of the caller's environment chooses anything: every GITHUB_*, ACTIONS_*, RUNNER_*,
# CI and each variable the selection, the bazel-test action or this script reads as an input is
# taken out first. When it ends, it removes its worktree and its directory, unless a native failure
# record there may not yet be joined into the marker (an interruption), where it leaves the
# directory and says so.
#
# It needs python3, PyYAML (for bazel-select.sh), jq, git and coreutils' timeout. Its harness is
# bazel/prepush.test.sh; packages/daemon/internal/leakguard/prepush_consumer_test.go pushes commits
# that hold it through the pod's wrappers, pre-push hook and push step.
exec >&2
if [ "$#" -ne 2 ]; then
  echo 'usage: bazel/prepush.sh <commit> <default-branch-ref>'
  exit 2
fi
# The caller's Git context: no Git command of this script, of H's helpers or of a check reads it.
git_context=(GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY
  GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_PREFIX GIT_CONFIG_PARAMETERS)
unset "${git_context[@]}"
export PYTHONDONTWRITEBYTECODE=1
PREPUSH_GIT_COMMAND=$(command -v git) || exit 3
PREPUSH_RM_COMMAND=$(command -v rm) || exit 3
export PREPUSH_GIT_COMMAND PREPUSH_RM_COMMAND
# A git command that reads metadata has 3 seconds. One that writes or removes a whole tree (the
# checkout of H, H's helpers, which check out a base in the worktree, and the removal of the
# worktree) has 60, inside the push step's 215-second work bound.
tree_bound=60
bounded_git() { timeout -k 1 3 "$PREPUSH_GIT_COMMAND" "$@"; }
root=$(bounded_git rev-parse --show-toplevel) && [ -n "$root" ] || {
  echo 'prepush: INCOMPLETE: the caller has no readable working repository'
  exit 3
}
head=$(bounded_git rev-parse --verify --quiet --end-of-options "$1^{commit}") && [ -n "$head" ] || {
  echo 'prepush: INCOMPLETE: the pushed object names no readable commit'
  exit 3
}
echo "prepush: H=$head"
base= no_base= tip=
if [ -z "$2" ]; then
  no_base='no default-branch ref was given'
elif ! tip=$(bounded_git rev-parse --verify --quiet --end-of-options "$2^{commit}"); then
  no_base="the default-branch ref $2 names no commit here"
elif base=$(bounded_git merge-base "$head" "$tip"); then
  echo "prepush: B=$base (merge base with T=$tip)"
else
  merge_status=$?
  base=
  if [ "$merge_status" -eq 1 ]; then
    no_base="H and the default-branch tip $tip have no common ancestor"
  else
    echo "prepush: INCOMPLETE: merge-base preparation exited $merge_status"
    exit 3
  fi
fi
[ -z "$no_base" ] || echo "prepush: no B: $no_base"

# No trap can remove anything until mktemp has returned a nonempty owned directory.
scratch=$(mktemp -d "${PREPUSH_SCRATCH_PARENT:-${TMPDIR:-/tmp}}/prepush.XXXXXX") && [ -n "$scratch" ] || {
  echo 'prepush: INCOMPLETE: no scratch directory could be made; nothing removed'
  exit 3
}
case "$scratch" in /*) ;; *) scratch="$PWD/$scratch" ;; esac
child=
consumer_started=false
preserve_scratch=false
cleanup() {
  local result=$? physical common entry gitdir owned cleanup_failed=false
  # Both reads must succeed before removing a worktree, registration or directory.
  physical=$(cd "$scratch" && pwd -P) && [ -n "$physical" ] || {
    echo "prepush: INCOMPLETE: scratch physical path unreadable; left $scratch"
    [ "$result" -ne 0 ] || exit 3
    return
  }
  common=$(bounded_git -C "$root" rev-parse --path-format=absolute --git-common-dir) && [ -n "$common" ] || {
    echo "prepush: INCOMPLETE: Git common directory unreadable; left $scratch"
    [ "$result" -ne 0 ] || exit 3
    return
  }
  for entry in "$common"/worktrees/*; do
    [ -f "$entry/gitdir" ] || continue
    IFS= read -r gitdir < "$entry/gitdir" || continue
    case "$gitdir" in
      "$scratch"/worktrees/*/.git | "$physical"/worktrees/*/.git)
        owned=${gitdir%/.git}
        timeout -k 1 "$tree_bound" "$PREPUSH_GIT_COMMAND" -C "$root" worktree remove --force --force "$owned" || true
        if ! timeout -k 1 3 "$PREPUSH_RM_COMMAND" -rf -- "$entry"; then
          echo "prepush: INCOMPLETE: registration left $entry"
          cleanup_failed=true
        fi
        ;;
    esac
  done
  if [ "$preserve_scratch" = true ] || [ -e "$scratch/retain" ] ||
    { [ "$consumer_started" = true ] && [ ! -e "$scratch/aggregation-complete" ]; }; then
    echo "prepush: recovery scratch retained: $scratch (groups/*/native-failures)"
  elif ! timeout -k 1 "$tree_bound" "$PREPUSH_RM_COMMAND" -rf -- "$scratch"; then
    echo "prepush: INCOMPLETE: scratch left $scratch"
    cleanup_failed=true
  fi
  if [ "$result" -eq 0 ] && [ "$cleanup_failed" = true ]; then
    exit 3
  fi
}
stop() {
  local child_status=0 native_marker
  trap '' INT TERM HUP
  # Do not erase records a killed follower has not yet aggregated, even if the disk is full.
  preserve_scratch=true
  touch "$scratch/retain" || true
  if [ -n "$child" ]; then
    kill -TERM "$child" 2>/dev/null || true
    wait "$child" || child_status=$?
  fi
  echo 'prepush: INCOMPLETE: interrupted; native records remain available for recovery'
  # Only the consumer's exit 1 is a FAIL; no status of the checkout child is a verdict.
  [ "$consumer_started" != true ] || [ "$child_status" -ne 1 ] || exit 1
  for native_marker in "$scratch"/groups/*/native-failures; do
    [ ! -s "$native_marker" ] || exit 1
  done
  [ ! -s "${PREPUSH_FAILURE_MARKER:-$scratch/native-failures}" ] || exit 1
  exit 3
}
trap cleanup EXIT
trap stop INT TERM HUP
mkdir -p "$scratch/worktrees" "$scratch/bounded" "$scratch/groups" "$scratch/tmp" || exit 3
printf '%s\n' "$head" > "$scratch/head" || exit 3
echo "prepush: scratch=$scratch; failure marker=${PREPUSH_FAILURE_MARKER:-$scratch/native-failures}"
# The checkout runs as the child stop ends, since bash runs a trap only after a foreground command
# ends.
timeout -k 1 "$tree_bound" "$PREPUSH_GIT_COMMAND" -C "$root" worktree add --quiet --detach "$scratch/worktrees/head" "$head" &
child=$!
wait "$child"
checkout_status=$?
child=
if [ "$checkout_status" -ne 0 ]; then
  echo "prepush: INCOMPLETE: private H worktree preparation exited $checkout_status"
  exit 3
fi
# H's helpers find git and rm on PATH: these bounded wrappers come first, and embed the command
# paths, so they hold whatever PATH or environment a helper gives its own children. The Bazel
# launcher removes this directory from its own PATH; helpers outside Bazel keep the wrappers.
# The caller's Git context was cleared at the top; each helper's own context and Git's runtime
# settings pass through. These wrappers remain in the work session.
bounded_timeout=$(command -v timeout) || exit 3
printf '#!/usr/bin/env bash\nexec %q -k 1 %q %q "$@"\n' \
  "$bounded_timeout" "$tree_bound" "$PREPUSH_GIT_COMMAND" > "$scratch/bounded/git"
printf '#!/usr/bin/env bash\nexec %q -k 1 3 %q "$@"\n' \
  "$bounded_timeout" "$PREPUSH_RM_COMMAND" > "$scratch/bounded/rm"
chmod +x "$scratch/bounded/git" "$scratch/bounded/rm" || exit 3
export PATH="$scratch/bounded:$PATH"
consumer_started=true
python3 - "$scratch" "$head" "$base" "$no_base" <<'PY' &
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import subprocess
import sys

scratch, head, base, no_base = sys.argv[1:]
scratch = Path(scratch)
workspace = scratch / "worktrees/head"
# main() names the cache, the failure marker and the evidence directory inside the try below, so a
# run that cannot name one (Path.home() with no home directory) is incomplete, not an exit 1.
cache = marker = evidence = None
select_dir, reached_dir, affected_dir = scratch / "select", scratch / "reached", scratch / "affected"
active = set()
incomplete = bool(no_base)
failed = False
interrupted = False
aggregated = set()

# What the selection, the bazel-test action and this script read as their inputs. A caller's value
# of one of them, as of any GITHUB_*, ACTIONS_*, RUNNER_* or CI, would choose this run's event,
# base, invocation or paths, so none reaches a child: this script sets those it needs.
INPUTS = ("CI", "CI_COMPARISON_KIND", "CI_TOOLS_MANIFEST", "BASE", "DAEMON_API_CONTRACT_BASE", "HEAD", "NO_BASE_REASON",
          "EVENT_FIELDS", "EVERY_JOB", "TWO_BUILDS_ALONE", "FORMAL_MODELS_ALONE", "OUTCOMES",
          "BAZEL", "BAZEL_DIFF", "BAZEL_SELECT_DIR", "BAZEL_REACHED_DIR", "BAZEL_AFFECTED_DIR",
          "COMMAND", "STARTUP_FLAGS", "FLAGS", "GO_CPU_EXEC", "LEGION_TEST_RUNTIME_ID",
          "BAZELISK_HOME", "BAZELISK_VERIFY_SHA256", "PREPUSH_BAZEL", "PREPUSH_BAZEL_RC",
          "PREPUSH_OUTPUT_BASE", "PREPUSH_CACHE", "PREPUSH_EVIDENCE_DIR", "PREPUSH_GRAPH_STARTUP_FLAGS",
          "GRAPH_AUDIT_RECORDS", "GRAPH_AUDIT_HEAD")
env = {name: value for name, value in os.environ.items()
       if not name.startswith(("GITHUB_", "ACTIONS_", "RUNNER_")) and name not in INPUTS}
env.update(TMPDIR=str(scratch / "tmp"), HEAD=head, BASE=base, EVENT_FIELDS=str(scratch / "event-fields.json"),
           BAZEL_SELECT_DIR=str(select_dir), BAZEL_REACHED_DIR=str(reached_dir),
           BAZEL_AFFECTED_DIR=str(affected_dir), CI_TOOLS_MANIFEST=str(workspace / ".github/ci-tools.yaml"))
if no_base:
    # The no-base fact every base-reading checker honours, and the plan's no-base reason.
    env.update(NO_BASE_REASON=no_base, CI_COMPARISON_KIND="none")


def say(text):
    print(f"prepush: {text}", file=sys.stderr, flush=True)


def missing(why):
    global incomplete
    incomplete = True
    say(f"INCOMPLETE: {why}")


def keep_scratch():
    # Absence of aggregation-complete also fences cleanup when no file can be written.
    try:
        (scratch / "retain").touch()
    except OSError:
        pass


class Stopped(Exception):
    pass


def stop(_number, _frame):
    global interrupted
    interrupted = True
    keep_scratch()
    raise Stopped()


for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
    signal.signal(signum, stop)


def start(argv, environment=None, **options):
    # Process groups, not new sessions: the hook can still end the entire work session.
    process = subprocess.Popen([str(word) for word in argv], cwd=workspace,
                               env=env if environment is None else environment,
                               preexec_fn=os.setpgrp, **options)
    active.add(process)
    return process


def finish(process):
    status = process.wait()
    active.discard(process)
    return status


def run(argv, output=None, environment=None):
    return finish(start(argv, environment, stdin=subprocess.DEVNULL, stdout=output or sys.stderr, stderr=sys.stderr))


def end_children():
    # Stop and join followers and producers before aggregating or removing any of their files.
    for process in active:
        try:
            os.killpg(process.pid, signal.SIGTERM)
        except ProcessLookupError:
            pass
    for process in list(active):
        try:
            process.wait(timeout=1)
        except subprocess.TimeoutExpired:
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            process.wait()
        active.discard(process)


def aggregate():
    global failed
    if marker is None:
        # main() names the marker before any group runs, so no group's record awaits it.
        return
    for path in sorted((scratch / "groups").glob("*/native-failures")):
        if path in aggregated:
            continue
        data = path.read_bytes()
        if data:
            failed = True
            # Native JSONL bytes only. No event interpretation, cache or receipt is added.
            with marker.open("ab", buffering=0) as target:
                if target.write(data) != len(data):
                    raise OSError("short native failure-marker append")
                os.fsync(target.fileno())
        aggregated.add(path)


def select(*arguments, output=None):
    return run(["bash", workspace / "bazel/bazel-select.sh", *arguments], output=output)


def bootstrap(with_diff):
    """H's Bazel and bazelisk (and bazel-diff where with_diff), as setup-bazel installs them, in the
    cache's directory of H's pin bytes: the installation's root, or None where it failed."""
    try:
        pins = b"\0".join((workspace / path).read_bytes() for path in (".bazelversion", ".github/ci-tools.yaml"))
    except OSError as error:
        missing(f"Bazel's preparation failed: H's pins cannot be read: {error}")
        return None
    # Installations are keyed by H's pin bytes, not by a second version or digest table: a pin
    # change gets its own, and the installer verifies each cached binary against its row before it
    # reuses it (its fifth argument), since this cache outlives the push.
    tool_root = cache / "tools" / hashlib.sha256(pins).hexdigest() / f"{sys.platform}-{os.uname().machine}"
    shell = '''source "$1" || exit 1
setup_bazel_install "$2" "$3" "$4" "$5" "$6" || exit $?
printf '%s\\0' "$PATH" "$BAZELISK_HOME" "$BAZELISK_VERIFY_SHA256" > "$7"
'''
    exported = scratch / "bootstrap-env"
    status = run(["bash", "-c", shell, "prepush-bootstrap", workspace / ".github/actions/setup-bazel/bootstrap.sh",
                  workspace, tool_root / "bin", tool_root / "bazelisk", "true" if with_diff else "false", "true",
                  exported])
    if status:
        missing(f"Bazel's preparation failed: setup-bazel's setup_bazel_install exited {status}")
        return None
    values = exported.read_bytes().split(b"\0")
    if len(values) != 4 or values[-1]:
        missing("Bazel's preparation failed: setup_bazel_install left no PATH, BAZELISK_HOME and BAZELISK_VERIFY_SHA256")
        return None
    env.update(zip(("PATH", "BAZELISK_HOME", "BAZELISK_VERIFY_SHA256"), (os.fsdecode(value) for value in values[:3])))
    if with_diff:
        env["BAZEL_DIFF"] = str(tool_root / "bin/bazel-diff")
    return tool_root


def bazel_wrapper(tool_root):
    # One verified launcher, one batch output base and the cache's disk and repository caches for
    # every Bazel command: the selection's queries, bazel-diff's, the reader's build and the checks.
    # The invocation verb supplies its own --batch and --output_base; the wrapper never repeats them.
    # It also removes its own directory from Bazel's PATH, leaving the helpers' PATH unchanged.
    rc = scratch / "cache.bazelrc"
    rc.write_text("".join(f"common --{name}={shlex.quote(str(cache / directory))}\n"
                          for name, directory in (("disk_cache", "disk-cache"), ("repository_cache", "repository-cache"))))
    wrapper = scratch / "bounded/bazel"
    wrapper.write_text('''#!/usr/bin/env python3
import json
import os
import sys
args = sys.argv[1:]
commands = {"query", "cquery", "aquery", "build", "test", "run", "info", "clean", "mod", "version", "shutdown"}
index = next((i for i, word in enumerate(args) if word in commands), None)
if index is None:
    sys.exit("prepush: unsupported Bazel command plumbing")
startup = args[:index]
# A graph group's preparation queries take the native invocation's startup flags.
if args[index] in ("query", "cquery", "aquery") and os.environ.get("PREPUSH_GRAPH_STARTUP_FLAGS"):
    args = [*json.loads(os.environ["PREPUSH_GRAPH_STARTUP_FLAGS"]), *args]
extra = ["--nosystem_rc", "--nohome_rc", "--bazelrc=" + os.environ["PREPUSH_BAZEL_RC"]]
if not any(word == "--batch" for word in startup):
    extra.append("--batch")
if not any(word == "--output_base" or word.startswith("--output_base=") for word in startup):
    extra.append("--output_base=" + os.environ["PREPUSH_OUTPUT_BASE"])
bounded = os.path.realpath(os.path.dirname(__file__))
os.environ["PATH"] = os.pathsep.join(entry for entry in os.environ["PATH"].split(os.pathsep)
                                    if os.path.realpath(entry) != bounded)
os.execv(os.environ["PREPUSH_BAZEL"], [os.environ["PREPUSH_BAZEL"], *extra, *args])
''')
    wrapper.chmod(0o700)
    env.update(BAZEL=str(wrapper), PREPUSH_BAZEL=str(tool_root / "bin/bazel"), PREPUSH_BAZEL_RC=str(rc),
               PREPUSH_OUTPUT_BASE=str(cache / "output-base"))


def words(value):
    """Whether value is a list of words that round-trip through the invocation verb, which splits
    its inputs on white space."""
    return isinstance(value, list) and all(isinstance(word, str) and word.split() == [word] for word in value)


def label_list(pair):
    """A pair's labels where effective.json holds them as a resolved list of labels; None otherwise."""
    labels = pair.get("labels")
    if (isinstance(labels, list) and all(isinstance(label, str) and label for label in labels)
            and "labels" not in (pair.get("unresolved") or [])):
        return labels
    return None


# The tag of a test target that is a quality check, and the tag of one that runs Docker as it runs,
# which .bazelrc's test:quality leaves out.
QUALITY_TAG = "quality"
DOCKER_TAG = "requires-docker"


def tags_of(labels):
    """{label: [tag, ...]} of labels, CI's selected test targets, by one bazel query whose
    streamed_jsonproto output holds each rule's attributes; None where the query failed or left a
    label out, which is incomplete."""
    if not labels:
        return {}
    query, answer = scratch / "tags.query", scratch / "tags.jsonl"
    query.write_text(" + ".join(json.dumps(label) for label in labels) + "\n")
    with answer.open("wb") as output:
        status = run([env["BAZEL"], "query", "--output=streamed_jsonproto", f"--query_file={query}"], output=output)
    tags, why = {}, f"exited {status}"
    if status == 0:
        try:
            with answer.open() as handle:
                for line in handle:
                    rule = (json.loads(line).get("rule") or {}) if line.strip() else {}
                    if rule.get("name"):
                        # An empty list is no stringListValue in Bazel's JSON.
                        tags[rule["name"]] = next((attribute.get("stringListValue", []) for attribute in rule.get("attribute", [])
                                                   if attribute.get("name") == "tags"), [])
            left = sorted(set(labels) - set(tags))
            why = f"answered for no rule {', '.join(left)}" if left else None
        except ValueError as error:
            why = f"answered no JSON: {error}"
    if why:
        missing(f"the query of the selected tests' tags {why}, so no test of CI's selection runs here")
        return None
    return tags


def groups_of(record, runner_temp):
    """Group runnable checks by invocation and environment after querying the selected tests' tags.
    Untagged targets need no admission or invocation; Docker quality checks remain incomplete.
    A runnable or unreadable pair needs all CI admission and invocation facts. Return the groups
    and the relative GOCACHE paths CI restores for their runnable pairs."""
    if type(record.get("schema")) is not int or record["schema"] != 1:
        raise ValueError("H's effective.json has a schema this script does not read")
    decision = record["decision"]
    say(f"selection at H: event {decision.get('event')}, mode {decision.get('mode')}: {decision.get('why')}")
    if decision.get("event") != "local" or decision.get("head") != head or decision.get("base") != (base or None):
        raise ValueError(f"H's selection answered for event {decision.get('event')}, head {decision.get('head')} "
                         f"and base {decision.get('base')}, not this run's")
    if no_base and decision.get("base_fact") != no_base:
        raise ValueError(f"H's selection records the no-base fact {decision.get('base_fact')!r}, not {no_base!r}")
    if decision.get("selector_failed") is not False:
        raise ValueError(f"H's selection failed open, which CI's ci-ok fails: {decision.get('why')}")
    if decision.get("changes_unresolved") is not None or not isinstance(decision.get("changes_outputs"), dict):
        raise ValueError(f"ci.yaml's changes outputs cannot be read on this run: {decision.get('changes_unresolved')}")
    pairs = record["pairs"]
    if not isinstance(pairs, list):
        raise ValueError("H's effective.json holds no list of pairs")
    held = unknown = 0
    grouped, needs_docker = {}, set()
    go_environments = {}
    go_caches = set()
    tags = tags_of(sorted({label for pair in pairs if pair.get("admitted") is not False
                           and (pair.get("inputs") or {}).get("command") == "test"
                           for label in label_list(pair) or []}))
    for pair in pairs:
        name = f"{pair['job']}/{pair['unit']} leg {pair.get('leg')}"
        admitted = pair.get("admitted")
        if admitted is False:
            held += 1
            continue
        inputs = pair.get("inputs") or {}
        labels = pair.get("labels")
        readable_labels = label_list(pair) is not None
        if inputs.get("command") == "test" and readable_labels:
            if not labels:
                say(f"{name}: its leg takes no target ({pair.get('why') or pair.get('source')})")
                continue
            if tags is None:
                if admitted is not True:
                    unknown += 1
                continue
            here = []
            for label in labels:
                if QUALITY_TAG not in tags[label]:
                    print(f"prepush {head}: CI/builds work: {label} ({name}: no quality tag)", file=sys.stderr, flush=True)
                elif DOCKER_TAG in tags[label]:
                    needs_docker.add(label)
                    print(f"prepush {head}: not run here: {label} ({name}: needs Docker, as its tag {DOCKER_TAG} says, "
                          "until a native target replaces it)", file=sys.stderr, flush=True)
                else:
                    here.append(label)
            if not here:
                say(f"{name}: no target of its leg runs here")
                continue
            labels = here
        elif (labels == [] and readable_labels and pair.get("source") is not None
              and inputs.get("command") == "build"):
            say(f"{name}: its leg takes no target ({pair.get('why') or pair.get('source')})")
            continue
        if admitted is not True:
            unknown += 1
            why = [gate.get("unresolved") for gate in pair.get("admission") or [] if gate.get("admitted") is None]
            missing(f"{name}: whether CI runs it cannot be read on this run: {'; '.join(map(str, why))}")
            continue
        if pair.get("complete") is not True:
            missing(f"{name}: CI runs it, and its invocation is not known here: unresolved {pair.get('unresolved')}; "
                    f"inputs {inputs}{'; ' + pair['why'] if pair.get('why') else ''}")
            continue
        if not isinstance(labels, list) or any(not isinstance(label, str) or not label for label in labels):
            missing(f"{name}: its targets are not a list of labels")
            continue
        if not labels:
            say(f"{name}: its leg takes no target ({pair.get('why') or pair.get('source')})")
            continue
        if not words(inputs["startup-flags"]) or not words(inputs["flags"]):
            missing(f"{name}: its flags cannot round-trip through the invocation verb without changing its argv")
            continue
        if inputs["command"] not in ("test", "build") or not isinstance(inputs["go-cpu-exec"], str):
            missing(f"{name}: unsupported invocation inputs {inputs}")
            continue
        graph = pair.get("graph")
        if graph is not None and not (
                isinstance(graph, dict) and isinstance(graph.get("checker"), str) and graph["checker"]
                and type(graph.get("bound_seconds")) is int and graph["bound_seconds"] > 0):
            missing(f"{name}: its graph preparation and bound are not known here: {graph}")
            continue
        if any(word.split("=", 1)[0] in ("--output_base", "--batch", "--nobatch") for word in inputs["startup-flags"]):
            missing(f"{name}: CI's startup flags conflict with this run's batch output base")
            continue
        blocks = pair["env"]
        if any(not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", key) or not isinstance(value, str)
               for level in ("workflow", "job", "step") for key, value in blocks[level].items()):
            missing(f"{name}: its env: is not known here")
            continue
        started = {**env, **blocks["workflow"], **blocks["job"]}
        setup = pair.get("setup_bazel_calls") or []
        if any(type(call.get("export_go_env")) is not bool for call in setup):
            missing(f"{name}: setup-bazel's export of the Go environment is not known here")
            continue
        if any(call["export_go_env"] for call in setup):
            # setup-bazel exports the host go's GOCACHE, GOMODCACHE and GOROOT for such a job.
            key = json.dumps(started, sort_keys=True)
            if key not in go_environments:
                try:
                    read = subprocess.run(["go", "env", "-json", "GOCACHE", "GOMODCACHE", "GOROOT"], cwd=workspace,
                                          env=started, stdin=subprocess.DEVNULL, capture_output=True)
                except OSError:
                    # No go on the pair's PATH: no host go answers, as when one fails.
                    go_environments[key] = {}
                else:
                    go_environments[key] = json.loads(read.stdout) if read.returncode == 0 else {}
            go_env = go_environments[key]
            if not all(isinstance(go_env.get(field), str) and go_env[field] for field in ("GOCACHE", "GOMODCACHE", "GOROOT")):
                missing(f"{name}: setup-bazel exports the host go's environment, and no host go answers here")
                continue
            started.update(go_env)
        started.update(blocks["step"])
        if inputs["go-cpu-exec"] and not all(started.get(field) for field in ("GITHUB_JOB", "GITHUB_ACTION")):
            missing(f"{name}: its CPU record wrapper reads GITHUB_JOB and GITHUB_ACTION, which only a CI runner gives")
            continue
        runtime = pair.get("runtime_id")
        if not isinstance(runtime, str) or not runtime:
            missing(f"{name}: no test runtime identity (the runtime-id verb's) for its workflow")
            continue
        started["LEGION_TEST_RUNTIME_ID"] = runtime
        gocache = started.get("GOCACHE")
        if isinstance(gocache, str) and gocache:
            normalized = os.path.normpath(gocache)
            relative = os.path.relpath(normalized, os.path.normpath(str(runner_temp)))
            if (relative not in ("", ".") and not os.path.isabs(relative) and ".." not in Path(relative).parts
                    and any(isinstance(path, str) and os.path.normpath(path) == normalized
                            for path in pair.get("cache_restore_paths") or [])):
                go_caches.add(relative)
        key = json.dumps([inputs, started] if graph is None else [inputs, started, graph], sort_keys=True)
        group = grouped.setdefault(key, {"inputs": inputs, "env": started, "graph": graph, "labels": [], "names": []})
        group["labels"].extend(label for label in labels if label not in group["labels"])
        group["names"].append(name)
    say(f"CI's bazel-test steps on this answer: {len(pairs)} on their legs; "
        f"{sum(pair.get('admitted') is True for pair in pairs)} admitted, "
        f"{held} not admitted (CI does not run them on this run), "
        f"{unknown} runnable or unreadable pairs whose admission this run cannot read")
    if needs_docker:
        missing(f"{len(needs_docker)} selected quality check(s) that run Docker are not run here")
    return list(grouped.values()), go_caches


def prepare_go_caches(paths, runner_temp):
    """Link only the runnable pairs' CI-restored Go caches, keeping their environment unchanged."""
    for relative in sorted(paths):
        ancestor = next((parent for parent in Path(relative).parents if str(parent) in paths), None)
        if ancestor is not None:
            missing(f"CI-restored Go cache paths overlap: {ancestor} and {relative}")
            return False
    for relative in sorted(paths):
        backing, link_path = cache / "go-caches" / relative, runner_temp / relative
        backing.mkdir(parents=True, exist_ok=True)
        link_path.parent.mkdir(parents=True, exist_ok=True)
        if link_path.is_symlink() and os.readlink(link_path) == str(backing):
            continue
        os.symlink(backing, link_path)
    return True


def plain_steps(record):
    """Each step of a job CI runs on this answer that effective.json's plain_checks holds: a check
    CI runs outside Bazel, which its env: marks CHECK_CLASS: quality and no Bazel target runs yet,
    one line each, and the verdict incomplete while any remains."""
    checks = record.get("plain_checks")
    if not isinstance(checks, dict):
        missing("H's effective.json holds no plain_checks, so the checks CI runs outside Bazel are not known")
        return
    lines = []
    for job_id, job in sorted(checks.items()):
        if job.get("admitted") is False:
            continue
        for sub in job.get("runs") or []:
            if sub.get("admitted") is False:
                continue
            for step in sub.get("steps") or []:
                if step.get("admitted") is False or (step.get("env") or {}).get("CHECK_CLASS") != "quality":
                    continue
                name = step.get("name") or step.get("id") or f"step {step.get('index')} of {sub.get('workflow')} job {sub.get('job')}"
                why = ("a check CI runs outside Bazel, which no Bazel target runs yet" if step.get("admitted") is True else
                       "a check CI runs outside Bazel, which no Bazel target runs yet, whose if: reads a fact a run "
                       "outside CI does not give")
                line = f"prepush {head}: not run here: {job_id}/{name} ({why})"
                if line not in lines:
                    lines.append(line)
    for line in lines:
        print(line, file=sys.stderr, flush=True)
    if lines:
        missing(f"{len(lines)} check step(s) CI runs outside Bazel are not run here")


def report_native(path, labels):
    """The reader's report: (whether a check failed, what is incomplete), each target's verdict
    printed."""
    report = json.loads(path.read_text())
    if (report.get("outcome") not in ("PASS", "FAIL", "INCOMPLETE") or type(report.get("complete")) is not bool
            or not isinstance(report.get("targets"), list)):
        raise ValueError("malformed native verdict")
    seen, confirmed, gaps = set(), report["outcome"] == "FAIL", []
    for target in report["targets"]:
        if target["label"] not in labels or target["label"] in seen:
            raise ValueError("native verdict has an unexpected or duplicate requested target")
        seen.add(target["label"])
        for configuration in target["configurations"]:
            say(f"{target['label']} configuration={configuration['configuration']}: "
                f"{configuration['outcome']}; complete={configuration['complete']}; reasons={configuration['reasons']}")
        say(f"{target['label']}: {target['outcome']}; complete={target['complete']}; reasons={target['reasons']}")
        if target["outcome"] == "FAIL":
            confirmed = True
        elif target["outcome"] != "PASS" or target["complete"] is not True:
            gaps.append(f"{target['label']}: {target.get('reasons')}")
    if seen != set(labels) or report["complete"] is not True or report["outcome"] == "INCOMPLETE":
        gaps.append(f"native result incomplete: {report.get('reasons')}; missing={sorted(set(labels) - seen)}")
    return confirmed, gaps


def native_reader():
    """H's //tools/bazelci/cmd/bazel-cache, built with H's Bazel: its path, or None."""
    status = run([env["BAZEL"], "build", "--config=ci", "//tools/bazelci/cmd/bazel-cache"])
    if status:
        missing(f"the preparation of H's native verdict reader failed: bazel build exited {status}")
        return None
    output = scratch / "bazel-bin"
    with output.open("wb") as written:
        status = run([env["BAZEL"], "info", "--config=ci", "bazel-bin"], output=written)
    if status:
        missing(f"the preparation of H's native verdict reader failed: bazel info exited {status}")
        return None
    reader = Path(os.fsdecode(output.read_bytes()).strip()) / "tools/bazelci/cmd/bazel-cache/bazel-cache_/bazel-cache"
    if not reader.is_file() or not os.access(reader, os.X_OK):
        missing(f"the preparation of H's native verdict reader failed: no program at {reader}")
        return None
    return reader


def preserve_selection():
    for name in ("select", "affected"):
        source, target = scratch / name, evidence / name
        if source.exists() and not target.exists():
            shutil.copytree(source, target)
    if not (evidence / "head").exists():
        shutil.copy2(scratch / "head", evidence / "head")


def preserve_group(directory):
    groups = evidence / "groups"
    groups.mkdir(exist_ok=True)
    target = groups / directory.name
    if not target.exists():
        temporary = groups / f".{directory.name}.tmp"
        if temporary.exists():
            shutil.rmtree(temporary)
        shutil.copytree(directory, temporary)
        os.rename(temporary, target)


def execute(groups):
    global failed
    reader = native_reader()
    if reader is None:
        return
    for number, group in enumerate(groups, 1):
        inputs, labels, command = group["inputs"], group["labels"], group["inputs"]["command"]
        gaps, group_failed = [], False
        directory = scratch / "groups" / str(number)
        directory.mkdir()
        requested, bep, verdict = directory / "requested.txt", directory / "bep.json", directory / "verdict.json"
        native_marker, argv_path, cpu = directory / "native-failures", directory / "argv", directory / "cpu"
        requested.write_text("".join(label + "\n" for label in labels))
        cpu.mkdir()
        say(f"group {number}: {len(labels)} target(s) of {', '.join(group['names'])}: bazel {command} "
            f"{' '.join(inputs['flags'])}".rstrip())
        # The bazel-test action's step environment, its inputs beside the pair's env:, which Bazel's
        # client starts in; the invocation verb takes those inputs as its options, as the action
        # passes them, each as --<name>=<value> so a value that starts with - stays a value. A test
        # command adds --quality, .bazelrc's test:quality, which runs the tagged tests alone.
        step_env = dict(group["env"], COMMAND=command, STARTUP_FLAGS=" ".join(inputs["startup-flags"]),
                        FLAGS=" ".join(inputs["flags"]), GO_CPU_EXEC=inputs["go-cpu-exec"])
        with argv_path.open("wb") as output:
            status = run(["bash", workspace / "bazel/bazel-select.sh", "invocation", "--workspace", workspace,
                          "--go-cpu-dir", cpu, "--bep-file", bep, "--target-pattern-file", requested,
                          f"--command={command}", f"--startup-flags={step_env['STARTUP_FLAGS']}",
                          f"--flags={step_env['FLAGS']}", f"--go-cpu-exec={step_env['GO_CPU_EXEC']}",
                          *(["--quality"] if command == "test" else []),
                          "--output_base", cache / "output-base", "--batch", "--keep_going",
                          "--execution_log_compact_file", directory / "execution-log.binpb.zst",
                          "--profile", directory / "profile.json.gz"], output=output, environment=step_env)
        raw = argv_path.read_bytes()
        if status or not raw.endswith(b"\0"):
            missing(f"group {number}: the invocation verb gave no argv (exit {status})")
            say(f"group {number}: INCOMPLETE")
            preserve_group(directory)
            continue
        argv = [os.fsdecode(word) for word in raw.split(b"\0")[:-1]]
        producer_argv = [env["BAZEL"], *argv]
        graph = group["graph"]
        if graph is not None:
            # The record backend reads BAZEL; helpers that find it on PATH get the same bounded
            # wrapper too. Its query startup options match the native invocation's.
            step_env.update(PATH=str(scratch / "bounded") + os.pathsep + step_env["PATH"],
                            PREPUSH_GRAPH_STARTUP_FLAGS=json.dumps(inputs["startup-flags"]))
            producer_argv = ["bash", workspace / "bazel/graph-records.sh", "run", "--timeout",
                             str(graph["bound_seconds"]), graph["checker"], directory / "graph", head,
                             "--", *producer_argv]
        # A regular, stable inode exists before the native follower starts. H's bootstrap installs
        # Linux binaries alone and refuses any other kernel, so a run that gets here is on Linux,
        # where the follower reads the BEP while Bazel writes it.
        bep.touch()
        with verdict.open("wb") as output:
            read_fd, write_fd = os.pipe()
            try:
                follower = start([reader, "verdict", "--command", command, "--requested", requested, "--follow",
                                  "--failure-marker", native_marker, bep],
                                 stdin=read_fd, stdout=output, stderr=sys.stderr)
                producer = start(producer_argv, step_env, stdin=subprocess.DEVNULL,
                                 stdout=sys.stderr, stderr=sys.stderr)
                producer_status = finish(producer)
            except BaseException:
                end_children()
                raise
            finally:
                os.close(read_fd)
                os.close(write_fd)  # EOF follows the producer's exit and reap, cancellation included.
            reader_status = finish(follower)
        aggregate()
        group_failed = native_marker.is_file() and native_marker.stat().st_size > 0
        if reader_status == 3:
            failed = group_failed = True
            keep_scratch()
            say(f"FAIL: group {number}: the native reader confirmed a failure but could not record it (exit 3)")
        elif reader_status:
            gaps.append(f"the native verdict reader exited {reader_status}")
        else:
            try:
                confirmed, read_gaps = report_native(verdict, labels)
            except (OSError, ValueError, KeyError, TypeError) as error:
                confirmed, read_gaps = False, [f"unreadable native verdict: {error}"]
            if confirmed:
                failed = group_failed = True
            gaps.extend(read_gaps)
        if producer_status:
            if graph is not None:
                # Each part's exit file exists only once that part finished (graph-records.sh run).
                parts = []
                part_statuses = {}
                for part in ("prepare", "native", "verify"):
                    try:
                        part_status = int((directory / "graph" / f"{part}.exit").read_text().strip())
                    except FileNotFoundError:
                        parts.append(f"{part} did not finish (no {part}.exit)")
                    except (OSError, ValueError) as error:
                        parts.append(f"{part}.exit unreadable: {error}")
                    else:
                        part_statuses[part] = part_status
                        if part_status:
                            parts.append(f"{part} exited {part_status}")
                # GNU timeout exits 124 when the bound ends the check. 137 is a SIGKILL: timeout's
                # -k kill after the bound, or any other kill (the kernel's OOM killer included).
                ended = {
                    124: "; the check's bound ended it",
                    137: "; SIGKILL ended it (the bound's kill or another kill)",
                }.get(producer_status, "")
                if producer_status < 0:
                    ended = f"; signal {-producer_status} ended it"
                if (not group_failed or "native" not in part_statuses
                        or any(part_statuses.get(part) != 0 for part in ("prepare", "verify"))):
                    gaps.append(f"graph check {graph['checker']} exited {producer_status}{ended}: "
                                + ("; ".join(parts) or "all parts recorded exit 0"))
            elif not group_failed:
                gaps.append(f"Bazel exited {producer_status} with no failed check in its build events")
        for name in ("bep.json", "profile.json.gz", "execution-log.binpb.zst"):
            path = directory / name
            if not path.is_file() or path.stat().st_size == 0:
                gaps.append(f"no native {name}")
        for gap in gaps:
            missing(f"group {number}: {gap}")
        say(f"group {number}: {'FAIL' if group_failed else 'INCOMPLETE' if gaps else 'PASS'}")
        preserve_group(directory)


def main():
    global cache, marker, evidence, runner_temp_lock
    cache = Path(os.environ.get("PREPUSH_CACHE") or (Path(os.environ.get("XDG_CACHE_HOME") or
                 str(Path.home() / ".cache")) / "legion-prepush")).absolute()
    marker = Path(os.environ.get("PREPUSH_FAILURE_MARKER") or scratch / "native-failures").absolute()
    evidence = Path(os.environ.get("PREPUSH_EVIDENCE_DIR") or cache / "evidence" / head / scratch.name).absolute()
    cache.mkdir(parents=True, exist_ok=True)
    runner_temp_lock_path = cache / "runner-temp.lock"
    # A global: keep the lock until process exit, including finally's child cleanup and evidence
    # retention after main() returns.
    runner_temp_lock = runner_temp_lock_path.open("a")
    try:
        fcntl.flock(runner_temp_lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        say(f"waiting for {runner_temp_lock_path}, which another run of this cache holds")
        fcntl.flock(runner_temp_lock, fcntl.LOCK_EX)
    runner_temp = cache / "runner-temp"
    if runner_temp.exists():
        shutil.rmtree(runner_temp)
    runner_temp.mkdir()
    with open(env["EVENT_FIELDS"], "wb") as output:
        event_status = select("event-fields", "--local", output=output)
    plan_status = select("plan") if event_status == 0 else None
    plan = json.loads((select_dir / "plan.json").read_text()) if plan_status == 0 else {}
    mode = plan.get("mode")
    tool_root = bootstrap(mode == "query")
    if tool_root is not None:
        bazel_wrapper(tool_root)
    setup = affected = "skipped"
    if mode == "query":
        setup = "success" if tool_root is not None else "failure"
        if tool_root is not None:
            affected_dir.mkdir(exist_ok=True)
            with (affected_dir / "reached.txt").open("wb") as output:
                affected_status = run(["bash", workspace / "bazel/affected.sh", base, head], output=output)
            affected = "success" if affected_status == 0 else "failure"
            if affected_status:
                missing(f"bazel/affected.sh exited {affected_status}")
    env["OUTCOMES"] = f"plan={'success' if plan_status == 0 else 'failure'} setup={setup} affected={affected}"
    answer_status = select("answer") if event_status == 0 else None
    effective_status = (select("effective", "--runner-temp", str(runner_temp))
                        if answer_status == 0 and tool_root is not None else None)
    if event_status or plan_status or answer_status or effective_status != 0:
        missing(f"H's selection did not complete: event-fields exited {event_status}, plan {plan_status}, "
                f"answer {answer_status}, effective {effective_status}")
        return
    record = json.loads((select_dir / "effective.json").read_text())
    groups, go_caches = groups_of(record, runner_temp)
    plain_steps(record)
    evidence.mkdir(parents=True, exist_ok=False)
    preserve_selection()
    if groups:
        if prepare_go_caches(go_caches, runner_temp):
            execute(groups)
    else:
        say("no check of CI's selection runs on this commit")


try:
    main()
except Stopped:
    missing("interrupted; no new check verdict issued")
except Exception as error:
    missing(f"{type(error).__name__}: {error}")
finally:
    # Cancellation can arrive again while ending children; keep recovery records intact.
    for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(signum, signal.SIG_IGN)
    end_children()
    # Join stopped followers' records too: interruption before execute() aggregates must not erase
    # a confirmed failure. Keep aggregation-complete absent on interruption so cleanup retains
    # recovery files even when retain could not be written.
    try:
        aggregate()
        if not interrupted:
            (scratch / "aggregation-complete").touch()
    except OSError as error:
        keep_scratch()
        missing(f"native failure aggregation failed: {error}")
    if evidence is not None:
        try:
            evidence.mkdir(parents=True, exist_ok=True)
            preserve_selection()
            for directory in sorted((scratch / "groups").iterdir()):
                if directory.is_dir():
                    preserve_group(directory)
        except OSError as error:
            keep_scratch()
            missing(f"native evidence could not be retained: {error}; left {scratch}")
        say(f"native evidence: {evidence}")
# An interruption issues no verdict of its own, but a failure confirmed before it is still FAIL.
if failed or not interrupted:
    say("FAIL" if failed else "INCOMPLETE" if incomplete else "PASS")
sys.exit(1 if failed else 3 if incomplete or interrupted else 0)
PY
child=$!
wait "$child"
status=$?
child=
case "$status" in
  0 | 1 | 3) ;;
  *)
    echo "prepush: INCOMPLETE: consumer process ended with status $status"
    status=3
    ;;
esac
# Only this run's owned group markers may promote an incomplete consumer exit to FAIL, including
# when aggregation could not read or join their records.
if [ "$status" -eq 3 ]; then
  for native_marker in "$scratch"/groups/*/native-failures; do
    if [ -s "$native_marker" ]; then
      echo "prepush: FAIL: $native_marker holds a native failure record"
      status=1
    fi
  done
fi
exit "$status"

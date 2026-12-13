#!/usr/bin/env bash
# Check immutable H against its merge base B with a local default-branch ref.
# H alone supplies the configured catalog, planner/list/run helpers, bootstrap and workflows.
# This consumer owns isolation, the cache lock and evidence retention. It selects no targets,
# reconstructs no invocation and interprets no BEP. The shared runner owns the native lifecycle.
#
# Status: PASS 0, confirmed native FAIL 1, INCOMPLETE 3, usage 2. Known failure dominates an
# interruption or later incomplete work. No base, missing setup/tool/evidence, native quality
# work without an execution port, and quality work requiring Docker cannot establish PASS.
#
# Metadata Git reads have 3 seconds; whole-tree operations have 60. The enclosing push step
# retains its 215-second work and 240-second total bounds. All eight caller Git context names
# are cleared; Git runtime settings remain. No caller worktree/index or CI event is an input.
#
# PREPUSH_CACHE (else XDG_CACHE_HOME/HOME's legion-prepush cache) holds one batch output base,
# native disk/repository caches and tools verified against H's pins. Before selected native work,
# the final launcher binds disk-cache and output-base to its host-runner identity; missing or
# changed bindings discard both. Pure helper preparation precedes that guard. runner.temp
# is the cache's fixed runner-temp path, locked for the whole run and cleared before any Bazel
# call. It is not exported as RUNNER_TEMP. The shared invocation projection preserves only an
# earlier admitted CI-restored GOCACHE strictly below it, without changing the action's environment.
#
# PREPUSH_SCRATCH_PARENT (else TMPDIR, else /tmp) holds this run's owned directory. Standalone
# helpers are copied there before use, outside enclosing Bazel locks and expunged outputs.
# PREPUSH_FAILURE_MARKER receives the existing follower's native JSONL records. Evidence is kept
# at PREPUSH_EVIDENCE_DIR (else <cache>/evidence/<H>/<run>): head, select/configured-plan.json,
# digest-bound label files and each group's raw evidence. Each completed group is published by
# directory rename before the next begins. Interrupted/unaggregated records retain scratch.
exec >&2
if [ "$#" -ne 2 ]; then
  echo 'usage: bazel/prepush.sh <commit> <default-branch-ref>'
  exit 2
fi
git_context=(GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY
  GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_PREFIX GIT_CONFIG_PARAMETERS)
unset "${git_context[@]}"
export PYTHONDONTWRITEBYTECODE=1
PREPUSH_GIT_COMMAND=$(command -v git) || exit 3
PREPUSH_RM_COMMAND=$(command -v rm) || exit 3
export PREPUSH_GIT_COMMAND PREPUSH_RM_COMMAND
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
  if [ "$result" -eq 0 ] && [ "$cleanup_failed" = true ]; then exit 3; fi
}
stop() {
  local child_status=0 native_marker
  trap '' INT TERM HUP
  preserve_scratch=true
  touch "$scratch/retain" || true
  if [ -n "$child" ]; then
    kill -TERM "$child" 2>/dev/null || true
    wait "$child" || child_status=$?
  fi
  echo 'prepush: INCOMPLETE: interrupted; native records remain available for recovery'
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
timeout -k 1 "$tree_bound" "$PREPUSH_GIT_COMMAND" -C "$root" worktree add --quiet --detach "$scratch/worktrees/head" "$head" &
child=$!
wait "$child"
checkout_status=$?
child=
if [ "$checkout_status" -ne 0 ]; then
  echo "prepush: INCOMPLETE: private H worktree preparation exited $checkout_status"
  exit 3
fi
bounded_timeout=$(command -v timeout) || exit 3
printf '#!/usr/bin/env bash\nbound=3\ncase " $* " in *" worktree add "*|*" worktree remove "*) bound=60 ;; esac\nexec %q -k 1 "$bound" %q "$@"\n' \
  "$bounded_timeout" "$PREPUSH_GIT_COMMAND" > "$scratch/bounded/git"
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
import shlex
import shutil
import signal
import subprocess
import sys

scratch, head, base, no_base = sys.argv[1:]
scratch = Path(scratch)
workspace = scratch / "worktrees/head"
cache = marker = evidence = None
active, runners, aggregated, aggregated_files = set(), set(), set(), set()
failed, incomplete, interrupted = False, bool(no_base), False
recovery_needed = False
INPUTS = ("CI", "CI_BASE_SHA", "CI_COMPARISON_KIND", "CI_TOOLS_MANIFEST", "BASE", "HEAD", "NO_BASE_REASON",
          "EVENT_FIELDS", "EVERY_JOB", "TWO_BUILDS_ALONE", "FORMAL_MODELS_ALONE", "OUTCOMES", "MIGRATION_BASE", "DAEMON_API_CONTRACT_BASE",
          "BAZEL", "BAZEL_DIFF", "BAZEL_SELECT_DIR", "BAZEL_REACHED_DIR", "BAZEL_AFFECTED_DIR",
          "COMMAND", "STARTUP_FLAGS", "FLAGS", "GO_CPU_EXEC", "LEGION_TEST_RUNTIME_ID", "LEGION_RUNNER_TOOLS",
          "LEGION_SERVICE_IMAGES", "LEGION_SERVICE_SETTINGS", "REGISTRY_MODE", "REGISTRY_HEAD_SHA",
          "BAZELISK_HOME", "BAZELISK_VERIFY_SHA256", "BUILD_WORKSPACE_DIRECTORY", "BUILD_WORKING_DIRECTORY",
          "PREPUSH_BAZEL", "PREPUSH_BAZEL_RC", "PREPUSH_OUTPUT_BASE", "PREPUSH_CACHE", "PREPUSH_EVIDENCE_DIR")
env = {name: value for name, value in os.environ.items()
       if not name.startswith(("GITHUB_", "ACTIONS_", "RUNNER_")) and name not in INPUTS}
env.update(TMPDIR=str(scratch / "tmp"), HEAD=head, BASE=base,
           CI_TOOLS_MANIFEST=str(workspace / ".github/ci-tools.yaml"))
if no_base:
    env.update(NO_BASE_REASON=no_base, CI_COMPARISON_KIND="none")


def say(text):
    print(f"prepush: {text}", file=sys.stderr, flush=True)


def missing(why):
    global incomplete
    incomplete = True
    say(f"INCOMPLETE: {why}")


def retain():
    try:
        (scratch / "retain").touch()
    except OSError:
        pass


class Stopped(Exception):
    pass


def stop(_number, _frame):
    global interrupted
    interrupted = True
    retain()
    raise Stopped()


for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
    signal.signal(signum, stop)


def start(argv, output=None, runner=False, environment=None):
    process = subprocess.Popen([str(word) for word in argv], cwd=workspace, env=environment or env,
                               stdin=subprocess.DEVNULL, stdout=output or sys.stderr, stderr=sys.stderr,
                               start_new_session=False, preexec_fn=os.setpgrp)
    active.add(process)
    if runner:
        runners.add(process)
    return process


def finish(process):
    global failed, recovery_needed
    status = process.wait()
    owned_runner = process in runners
    active.discard(process)
    runners.discard(process)
    if owned_runner and status == 1:
        failed = True  # Only the shared runner's exclusive confirmed-native-failure exit domain.
        try:
            recorded = any(path.is_file() and path.stat().st_size
                           for path in (scratch / "groups").rglob("native-failures") if path not in aggregated)
        except OSError:
            recorded = False
        # An unrecordable native failure has no durable marker. Keep its direct owner verdict in
        # memory and leave the aggregation fence absent, even if writing retain also fails.
        recovery_needed = recovery_needed or not recorded
    return status


def run(argv, output=None, environment=None):
    return finish(start(argv, output, environment=environment))


def end_children():
    # The runner owns its producer/follower. Signal it first and retain its status after recovery.
    for process in active:
        try:
            if process in runners:
                process.send_signal(signal.SIGTERM)
            else:
                os.killpg(process.pid, signal.SIGTERM)
        except ProcessLookupError:
            pass
    for process in list(active):
        if process in runners:
            # Await the owner's bounded producer/follower cleanup, not a competing grace.
            # The enclosing push still owns its unchanged 215/240-second session bounds.
            finish(process)
            continue
        try:
            process.wait(timeout=1)
        except subprocess.TimeoutExpired:
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
        finish(process)


def aggregate():
    global failed
    if marker is None:
        return
    for path in sorted((scratch / "groups").rglob("native-failures")):
        if path in aggregated:
            continue
        info = path.stat()
        identity = (info.st_dev, info.st_ino)
        if identity in aggregated_files:
            aggregated.add(path)
            continue
        data = path.read_bytes()
        if data:
            failed = True
            with marker.open("ab", buffering=0) as target:
                if target.write(data) != len(data):
                    raise OSError("short native failure-marker append")
                os.fsync(target.fileno())
        aggregated.add(path)
        aggregated_files.add(identity)


def preserve_selection():
    source, target = scratch / "select", evidence / "select"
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
        shutil.copytree(directory, temporary)
        os.rename(temporary, target)


def bootstrap():
    pins = b"\0".join((workspace / path).read_bytes() for path in (".bazelversion", ".github/ci-tools.yaml"))
    tool_root = cache / "tools" / hashlib.sha256(pins).hexdigest() / f"{sys.platform}-{os.uname().machine}"
    exported = scratch / "bootstrap-env"
    shell = '''source "$1" || exit 1
setup_bazel_install "$2" "$3" "$4" true true || exit $?
printf '%s\\0' "$PATH" "$BAZELISK_HOME" "$BAZELISK_VERIFY_SHA256" > "$5"
'''
    status = run(["bash", "-c", shell, "prepush-bootstrap", workspace / ".github/actions/setup-bazel/bootstrap.sh",
                  workspace, tool_root / "bin", tool_root / "bazelisk", exported])
    if status:
        missing(f"Bazel's preparation failed: setup-bazel's setup_bazel_install exited {status}")
        return None
    values = exported.read_bytes().split(b"\0")
    if len(values) != 4 or values[-1]:
        raise ValueError("setup_bazel_install left no PATH, BAZELISK_HOME and BAZELISK_VERIFY_SHA256")
    env.update(zip(("PATH", "BAZELISK_HOME", "BAZELISK_VERIFY_SHA256"), map(os.fsdecode, values[:3])))
    env["BAZEL_DIFF"] = str(tool_root / "bin/bazel-diff")
    return tool_root


def bazel_wrapper(tool_root):
    # The selected workflow can replace PATH before the disk-cache reset.
    chmod = shutil.which("chmod")
    if chmod is None:
        raise ValueError("chmod is unavailable for the owned disk-cache reset")
    rc = scratch / "cache.bazelrc"
    rc.write_text("".join(f"common --{name}={shlex.quote(str(cache / directory))}\n"
                          for name, directory in (("disk_cache", "disk-cache"), ("repository_cache", "repository-cache"))))
    wrapper = scratch / "bounded/bazel"
    wrapper.write_text('''#!/usr/bin/env python3
import os
from pathlib import Path
import shutil
import subprocess
import sys
''' + f"cache = Path({str(cache)!r})\nchmod = {os.path.abspath(chmod)!r}\n" + '''
args = sys.argv[1:]
commands = {"query", "cquery", "aquery", "build", "test", "run", "info", "clean", "mod", "version", "shutdown"}
index = next((i for i, word in enumerate(args) if word in commands), None)
if index is None:
    sys.exit("prepush: unsupported Bazel command plumbing")
startup = args[:index]
extra = ["--nosystem_rc", "--nohome_rc", "--bazelrc=" + os.environ["PREPUSH_BAZEL_RC"]]
if not any(word == "--batch" for word in startup):
    extra.append("--batch")
if not any(word == "--output_base" or word.startswith("--output_base=") for word in startup):
    extra.append("--output_base=" + os.environ["PREPUSH_OUTPUT_BASE"])
bounded = os.path.realpath(os.path.dirname(__file__))
os.environ["PATH"] = os.pathsep.join(entry for entry in os.environ["PATH"].split(os.pathsep)
                                    if os.path.realpath(entry) != bounded)
owned = Path(__file__).resolve().parent.parent
if (owned / "runtime-cache-ready").exists():
    binding = cache / "runner-inputs"
    try:
        if cache.is_symlink():
            raise ValueError("the owned cache root must not be a symlink")
        try:
            previous = binding.read_text()
        except (OSError, UnicodeError):
            previous = None
        # A failed probe or partial reset must not leave prior results authorized.
        binding.unlink(missing_ok=True)
        if any(path.is_symlink() for path in (cache / "disk-cache", cache / "output-base")):
            raise ValueError("the owned result stores must not be symlinks")
        done = subprocess.run([owned / "helpers/runtime-inputs", "runner"], stdin=subprocess.DEVNULL,
                              stdout=subprocess.PIPE, text=True, check=True)
        values = dict(line.split("=", 1) for line in done.stdout.splitlines())
        names = ("LEGION_RUNNER_TOOLS", "LEGION_SERVICE_IMAGES", "LEGION_SERVICE_SETTINGS")
        if set(values) != set(names) or not all(values.values()):
            raise ValueError("the runner input identity is incomplete")
        identity = values["LEGION_RUNNER_TOOLS"] + "\\n"
        if identity != previous:
            subprocess.run([os.environ["PREPUSH_BAZEL"], *extra, *startup, "clean", "--expunge"],
                           stdin=subprocess.DEVNULL, check=True)
            disk_cache = cache / "disk-cache"
            if disk_cache.exists():
                subprocess.run([chmod, "-R", "u+w", disk_cache], stdin=subprocess.DEVNULL, check=True)
                shutil.rmtree(disk_cache)
        binding.write_text(identity)
    except Exception as error:
        print(f"prepush: INCOMPLETE: runner cache identity: {error}", file=sys.stderr, flush=True)
        # Launcher failure is not a completed Bazel query refusal.
        sys.exit(70)
os.execv(os.environ["PREPUSH_BAZEL"], [os.environ["PREPUSH_BAZEL"], *extra, *args])
''')
    wrapper.chmod(0o700)
    env.update(BAZEL=str(wrapper), PREPUSH_BAZEL=str(tool_root / "bin/bazel"), PREPUSH_BAZEL_RC=str(rc),
               PREPUSH_OUTPUT_BASE=str(cache / "output-base"))


def stage_helpers(names):
    # Copy real built executables outside anything a later bazel-diff expunge can remove.
    helpers = scratch / "helpers"
    helpers.mkdir(exist_ok=True)
    if run([env["BAZEL"], "build", "--config=ci", "--@rules_go//go/config:pure",
            *(f"//tools/bazelci/cmd/{name}" for name in names)]):
        raise ValueError("the preparation of H's configured helpers failed: bazel build")
    output = scratch / "helper-path"
    with output.open("wb") as handle:
        if run([env["BAZEL"], "info", "--config=ci", "execution_root"], handle):
            raise ValueError("the preparation of H's configured helpers failed: bazel info")
    execution_root = Path(output.read_text().strip())
    for name in names:
        with output.open("wb") as handle:
            if run([env["BAZEL"], "cquery", "--config=ci", "--@rules_go//go/config:pure",
                    "--output=files", f"//tools/bazelci/cmd/{name}"], handle):
                raise ValueError(f"the preparation of H's {name} failed: bazel cquery")
        source = execution_root / output.read_text().strip()
        if not source.is_file() or not os.access(source, os.X_OK):
            raise ValueError(f"the preparation of H's {name} failed: no executable at {source}")
        shutil.copy2(source, helpers / name)
    return helpers


def main():
    global cache, marker, evidence, runner_temp_lock
    cache = Path(os.environ.get("PREPUSH_CACHE") or (Path(os.environ.get("XDG_CACHE_HOME") or
                 str(Path.home() / ".cache")) / "legion-prepush")).absolute()
    if cache.is_symlink():
        raise ValueError("the owned cache root must not be a symlink")
    marker = Path(os.environ.get("PREPUSH_FAILURE_MARKER") or scratch / "native-failures").absolute()
    evidence = Path(os.environ.get("PREPUSH_EVIDENCE_DIR") or cache / "evidence" / head / scratch.name).absolute()
    cache.mkdir(parents=True, exist_ok=True)
    runner_temp_lock_path = cache / "runner-temp.lock"
    runner_temp_lock = runner_temp_lock_path.open("a")
    try:
        fcntl.flock(runner_temp_lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        say(f"waiting for {runner_temp_lock_path}, which another run of this cache holds")
        fcntl.flock(runner_temp_lock, fcntl.LOCK_EX)
    if any(path.is_symlink() for path in (cache / "disk-cache", cache / "output-base")):
        (cache / "runner-inputs").unlink(missing_ok=True)
        raise ValueError("the owned result stores must not be symlinks")
    runner_temp = cache / "runner-temp"
    if runner_temp.exists():
        shutil.rmtree(runner_temp)
    runner_temp.mkdir()
    tool_root = bootstrap()
    if tool_root is None:
        return
    bazel_wrapper(tool_root)
    helpers = stage_helpers(("bazel-shards",))
    select_dir = scratch / "select"
    select_dir.mkdir()
    plan_path = select_dir / "configured-plan.json"
    if run([helpers / "bazel-shards", "plan", "--configurations", workspace / ".github/ci/configurations.json",
            "--workflow", workspace / ".github/workflows/ci.yaml", "--out", plan_path, "--registry-mode", "head",
            "--quality", "--event-name", "", "--root", workspace, "--bazel", env["BAZEL"],
            *(["--base", base] if base else ["--no-base"])],
           environment={**env, "TMPDIR": str(scratch / "worktrees")}):
        missing("H's configured selection did not complete")
        return
    plan = json.loads(plan_path.read_text())
    if (plan["head"] != head or plan["event"] != "" or plan["registry_mode"] != "head"
            or plan.get("ci_base_sha", "") != base or plan["selection_complete"] is not True
            or plan["outputs"]["planner_failed"] != "false"):
        raise ValueError("H's configured selection answered for another head, base, event or incomplete plan")
    evidence.mkdir(parents=True, exist_ok=False)
    preserve_selection()
    checks = scratch / "plain-checks.json"
    with checks.open("wb") as output:
        if run(["python3", workspace / "bazel/bazel_patterns.py", "checks", plan_path], output):
            raise ValueError("the shared invocation projection could not read marked checks")
    for check in json.loads(checks.read_text()):
        print(f"prepush {head}: not run here: {check} (a check CI runs outside Bazel, which no Bazel target runs yet)",
              file=sys.stderr, flush=True)
        missing(f"{check}: a required quality check outside Bazel is not run here")
    number = 0
    native_helpers_staged = False
    for entry in plan["entries"]:
        for group in entry["groups"]:
            for label in group.get("ci_only", []):
                print(f"prepush {head}: CI/builds work: {label} ({entry['caller']}/{entry['unit']} leg {entry['leg']}: no quality tag)",
                      file=sys.stderr, flush=True)
        listed = select_dir / f"{entry['entry']}.json"
        with listed.open("wb") as output:
            if run([helpers / "bazel-shards", "list", "--plan", plan_path, "--entry", entry["entry"], "--root", workspace], output):
                missing(f"{entry['entry']}: configured list did not complete")
                continue
        selection = json.loads(listed.read_text())
        if not selection["selected"]:
            continue  # A complete digest-bound list, never a nonempty raw labels file, admits work.
        needs_native = any(group["execution"] == "bazel" and group["count"] > len(group.get("docker", []))
                           for group in entry["groups"])
        if needs_native and not native_helpers_staged:
            stage_helpers(("bazel-cache", "runtime-inputs"))
            (scratch / "runtime-cache-ready").touch()
            native_helpers_staged = True
        number += 1
        directory = scratch / "groups" / str(number)
        directory.mkdir()
        say(f"group {number}: {len(selection['labels'])} target(s) of {entry['caller']}/{entry['unit']} leg {entry['leg']}")
        process = start([helpers / "bazel-shards", "run", "--local", "--follow", "--plan", plan_path,
                         "--entry", entry["entry"], "--root", workspace, "--selection", selection["selection"],
                         "--keep", directory, "--bazel", env["BAZEL"], "--verdict-reader", helpers / "bazel-cache",
                         "--runner-temp", runner_temp], runner=True)
        status = finish(process)
        aggregate()
        for verdict in directory.rglob("verdict.json"):
            try:
                report = json.loads(verdict.read_text())
                for target in report.get("targets", []):
                    say(f"{target['label']}: {target['outcome']}; complete={target['complete']}; reasons={target['reasons']}")
            except (OSError, ValueError, KeyError, TypeError):
                pass  # The runner, not this display of its report, owns the verdict.
        if status not in (0, 1):
            missing(f"group {number}: configured execution ended incomplete (exit {status})")
        say(f"group {number}: {'FAIL' if status == 1 else 'PASS' if status == 0 else 'INCOMPLETE'}")
        preserve_group(directory)
    if number == 0:
        say("no check of CI's selection runs on this commit")


try:
    main()
except Stopped:
    missing("interrupted; no new check verdict issued")
except Exception as error:
    missing(f"{type(error).__name__}: {error}")
finally:
    for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(signum, signal.SIG_IGN)
    end_children()
    try:
        aggregate()
        if not interrupted and not recovery_needed:
            (scratch / "aggregation-complete").touch()
    except OSError as error:
        retain()
        missing(f"native failure aggregation failed: {error}")
    if evidence is not None:
        try:
            evidence.mkdir(parents=True, exist_ok=True)
            preserve_selection()
            for directory in sorted((scratch / "groups").iterdir()):
                if directory.is_dir():
                    preserve_group(directory)
        except OSError as error:
            retain()
            missing(f"native evidence could not be retained: {error}; left {scratch}")
        say(f"native evidence: {evidence}")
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
  *) echo "prepush: INCOMPLETE: consumer process ended with status $status"; status=3 ;;
esac
if [ "$status" -eq 3 ]; then
  for native_marker in "$scratch"/groups/*/native-failures; do
    if [ -s "$native_marker" ]; then
      echo "prepush: FAIL: $native_marker holds a native failure record"
      status=1
    fi
  done
fi
exit "$status"

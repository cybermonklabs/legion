#!/usr/bin/env bash
# Direct consumer of H's required-target plan. H's shared tools select targets,
# construct commands and read native verdicts; this file supplies Git/Bazel plumbing.
exec >&2
if [ "$#" -ne 2 ]; then
  echo 'usage: bazel/prepush.sh <commit> <default-branch-ref>'
  exit 2
fi
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY \
  GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_PREFIX GIT_CONFIG_PARAMETERS
export PYTHONDONTWRITEBYTECODE=1
PREPUSH_GIT_COMMAND=$(command -v git) || exit 3
PREPUSH_RM_COMMAND=$(command -v rm) || exit 3
export PREPUSH_GIT_COMMAND PREPUSH_RM_COMMAND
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
base= no_base=
if [ -z "$2" ] || ! tip=$(bounded_git rev-parse --verify --quiet --end-of-options "$2^{commit}"); then
  no_base='the default-branch ref is not available locally'
elif base=$(bounded_git merge-base "$head" "$tip"); then
  echo "prepush: B=$base (merge base with T=$tip)"
else
  merge_status=$?
  base=
  if [ "$merge_status" -eq 1 ]; then
    no_base='H and the default-branch tip have no common ancestor'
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
        bounded_git -C "$root" worktree remove --force --force "$owned" || true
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
  elif ! timeout -k 1 3 "$PREPUSH_RM_COMMAND" -rf -- "$scratch"; then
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
  [ "$child_status" -ne 1 ] || exit 1
  for native_marker in "$scratch"/groups/*/native-failures; do
    [ ! -s "$native_marker" ] || exit 1
  done
  [ ! -s "${PREPUSH_FAILURE_MARKER:-$scratch/native-failures}" ] || exit 1
  exit 3
}
trap cleanup EXIT
trap stop INT TERM HUP
mkdir -p "$scratch/worktrees" "$scratch/bounded" "$scratch/groups" || exit 3
printf '%s\n' "$head" > "$scratch/head" || exit 3
echo "prepush: scratch=$scratch; failure marker=${PREPUSH_FAILURE_MARKER:-$scratch/native-failures}"
if ! bounded_git -C "$root" worktree add --quiet --detach "$scratch/worktrees/head" "$head"; then
  echo 'prepush: INCOMPLETE: private H worktree preparation failed'
  exit 3
fi
# H's helpers also call Git and rm. Bound those commands without changing Git's retained
# runtime configuration or the helpers themselves. These wrappers remain in the work session.
cat > "$scratch/bounded/git" <<'SH'
#!/usr/bin/env bash
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY \
  GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR GIT_PREFIX GIT_CONFIG_PARAMETERS
exec timeout -k 1 3 "$PREPUSH_GIT_COMMAND" "$@"
SH
cat > "$scratch/bounded/rm" <<'SH'
#!/usr/bin/env bash
exec timeout -k 1 3 "$PREPUSH_RM_COMMAND" "$@"
SH
chmod +x "$scratch/bounded/git" "$scratch/bounded/rm" || exit 3
export PATH="$scratch/bounded:$PATH"
consumer_started=true
python3 - "$scratch" "$head" "$base" "$no_base" <<'PY' &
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

try:
    import yaml
except ImportError:
    print("prepush: INCOMPLETE: Python 3 with PyYAML is required", file=sys.stderr)
    sys.exit(3)

scratch, head, base, no_base = sys.argv[1:]
scratch = Path(scratch)
workspace = scratch / "worktrees/head"
cache = Path(os.environ.get("PREPUSH_CACHE") or (Path(os.environ.get("XDG_CACHE_HOME") or
             str(Path.home() / ".cache")) / "legion-prepush")).absolute()
marker = Path(os.environ.get("PREPUSH_FAILURE_MARKER") or scratch / "native-failures").absolute()
evidence = Path(os.environ.get("PREPUSH_EVIDENCE_DIR") or cache / "evidence" / head / scratch.name).absolute()
active = set()
incomplete = bool(no_base)
failed = False
interrupted = False
aggregated = set()
git_context = ("GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
               "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_PREFIX", "GIT_CONFIG_PARAMETERS")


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


def clean_env(given):
    result = dict(given)
    for name in git_context:
        result.pop(name, None)
    return result


env = clean_env(os.environ)
# Neither the planner's event nor the collector's local mode comes from the caller.
for name in list(env):
    if name.startswith(("GITHUB_", "ACTIONS_", "RUNNER_")) or name in (
            "CI", "LEGION_LINT_INPUTS_DIR", "CI_TOOLS_MANIFEST"):
        env.pop(name)
tmp = scratch / "tmp"
tmp.mkdir(exist_ok=True)
env["TMPDIR"] = str(tmp)
env["CI_TOOLS_MANIFEST"] = str(workspace / ".github/ci-tools.yaml")


class Stopped(Exception):
    pass


def stop(_number, _frame):
    global interrupted
    interrupted = True
    keep_scratch()
    raise Stopped()


for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
    signal.signal(signum, stop)


def start(argv, **options):
    # Process groups, not new sessions: the hook can still end the entire work session.
    process = subprocess.Popen([str(word) for word in argv], cwd=workspace,
                               env=clean_env(options.pop("env", env)),
                               preexec_fn=os.setpgrp, **options)
    active.add(process)
    return process


def finish(process):
    status = process.wait()
    active.discard(process)
    return status


def run(argv, *, capture=False, merge_stderr=False, output=None):
    process = start(argv, stdin=subprocess.DEVNULL,
                    stdout=subprocess.PIPE if capture else output or sys.stderr,
                    stderr=subprocess.STDOUT if merge_stderr else sys.stderr)
    data, _ = process.communicate()
    active.discard(process)
    return process.returncode, data


def end_children():
    # Stop and join followers/producers before aggregating or removing any of their files.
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


def supported_interface():
    if not (workspace / "tools/bazelci/cmd/bazel-shards").is_dir():
        return False
    workflow = workspace / ".github/workflows/ci.yaml"
    if not workflow.is_file():
        return False
    document = yaml.safe_load(workflow.read_text())
    for step in document.get("jobs", {}).get("changes", {}).get("steps", []):
        words = shlex.split(str(step.get("run", "")).replace("\\\n", " "), comments=True)
        for index, word in enumerate(words):
            if word == "//tools/bazelci/cmd/bazel-shards" and words[index + 1:index + 3] == ["--", "plan"]:
                return True
    return False


def bootstrap():
    global tool_root
    # H's pin bytes name the installation. The installer still verifies cached bytes.
    pins = b"\0".join((workspace / path).read_bytes()
                      for path in (".bazelversion", ".github/ci-tools.yaml"))
    tool_root = cache / "tools" / hashlib.sha256(pins).hexdigest() / f"{sys.platform}-{os.uname().machine}"
    shell = '''source "$1" || exit 1
setup_bazel_install "$2" "$3" "$4" false || exit $?
printf '%s\\0' "$PATH" "$BAZELISK_HOME" "$BAZELISK_VERIFY_SHA256" > "$5"
'''
    exported = scratch / "bootstrap-env"
    status, _ = run(["bash", "-c", shell, "prepush-bootstrap",
                     workspace / ".github/actions/setup-bazel/bootstrap.sh", workspace,
                     tool_root / "bin", tool_root / "bazelisk", exported])
    if status:
        missing(f"setup-bazel exited {status}")
        return False
    values = exported.read_bytes().split(b"\0")
    if len(values) != 4 or values[-1]:
        raise ValueError("setup-bazel left incomplete exported facts")
    env.update(zip(("PATH", "BAZELISK_HOME", "BAZELISK_VERIFY_SHA256"),
                   (os.fsdecode(value) for value in values[:3])))
    return True


def bazel_wrapper():
    # One verified launcher, batch output base and native disk/repository caches for
    # preparation, queries, drivers and the commands the shared runner constructs.
    rc = scratch / "cache.bazelrc"
    rc.write_text("".join(f"common --{name}={shlex.quote(str(cache / directory))}\n"
                          for name, directory in (("disk_cache", "disk-cache"), ("repository_cache", "repository-cache"))))
    wrapper = scratch / "bounded/bazel"
    wrapper.write_text('''#!/usr/bin/env python3
import os
from pathlib import Path
import sys
args = sys.argv[1:]
commands = {"query", "cquery", "aquery", "build", "test", "run", "info", "clean", "mod", "version"}
index = next((i for i, word in enumerate(args) if word in commands), None)
if index is None:
    sys.exit("prepush: unsupported Bazel command plumbing")
startup = args[:index]
extra = ["--nosystem_rc", "--nohome_rc", "--bazelrc=" + os.environ["PREPUSH_BAZEL_RC"]]
if not any(word == "--batch" for word in startup):
    extra.append("--batch")
if not any(word == "--output_base" or word.startswith("--output_base=") for word in startup):
    extra.append("--output_base=" + os.environ["PREPUSH_OUTPUT_BASE"])
# The shared runner owns execution flags. Add only the native action-profile evidence,
# beside the BEP whose path the runner supplied, without changing target membership.
if "--" not in args:
    bep = next((word.split("=", 1)[1] for word in args if word.startswith("--build_event_json_file=")), None)
    if bep and not any(word == "--profile" or word.startswith("--profile=") for word in args):
        args.append("--profile=" + str(Path(bep).parent / "profile.json.gz"))
os.execv(os.environ["PREPUSH_BAZEL"], [os.environ["PREPUSH_BAZEL"], *extra, *args])
''')
    wrapper.chmod(0o700)
    env.update(BAZEL=str(wrapper), PREPUSH_BAZEL=str(tool_root / "bin/bazel"), PREPUSH_BAZEL_RC=str(rc),
               PREPUSH_OUTPUT_BASE=str(cache / "output-base"))


def documented_incomplete_status():
    # This head predates the distinct status unless its own CLI documentation says
    # otherwise. Unknown statuses are incomplete too, never guessed passes or FAILs.
    comments = []
    for name in ("main.go", "run.go"):
        path = workspace / "tools/bazelci/cmd/bazel-shards" / name
        if path.is_file():
            comments.extend(line.lstrip()[2:].strip() for line in path.read_text().splitlines()
                            if line.lstrip().startswith("//"))
    text = " ".join(comments)
    statuses = {int(match[1]) for match in re.finditer(r"\b(\d+)\s+[^;.\n]*\bincomplete\b[^;.\n]*", text)
                if int(match[1]) not in (0, 1, 2)}
    return next(iter(statuses)) if len(statuses) == 1 else None


def plan_entries(path):
    plan = json.loads(path.read_text())
    if plan.get("head") != head or plan.get("ci_base_sha", "") != base or plan.get("registry_mode") != "head":
        raise ValueError("required-target plan has unequal H/B or registry mode")
    entries = []
    for job in ("shard", "browser", "lint"):
        for entry in plan[job]:
            for group in entry["groups"]:
                if any(word.split("=", 1)[0] in ("--output_base", "--batch", "--nobatch")
                       for word in group.get("startup_flags", [])):
                    raise ValueError(f"{group['configuration']}: startup flags conflict with the owned batch output base")
                labels = (path.parent / group["labels_file"]).read_text().split()
                if len(labels) != group["count"] or not labels or len(labels) != len(set(labels)):
                    raise ValueError(f"{group['configuration']}: planned labels disagree with count or are empty/duplicated")
                say(f"planned {job}/{entry['entry']}: {group['configuration']}, {len(labels)} labels")
            entries.append((job, entry))
    return entries


def report_native(path, labels):
    global failed
    report = json.loads(path.read_text())
    if report.get("outcome") not in ("PASS", "FAIL", "INCOMPLETE") or type(report.get("complete")) is not bool:
        raise ValueError("malformed native verdict")
    seen, confirmed = set(), False
    for target in report["targets"]:
        if target["label"] not in labels or target["label"] in seen:
            raise ValueError("native verdict has an unexpected or duplicate requested target")
        seen.add(target["label"])
        if target["outcome"] == "FAIL":
            failed = confirmed = True
        elif target["outcome"] != "PASS" or target["complete"] is not True:
            missing(f"{target['label']}: {target.get('reasons')}")
        for configuration in target["configurations"]:
            say(f"{target['label']} configuration={configuration['configuration']}: "
                f"{configuration['outcome']}; complete={configuration['complete']}; reasons={configuration['reasons']}")
        say(f"{target['label']}: {target['outcome']}; complete={target['complete']}; reasons={target['reasons']}")
    if seen != set(labels) or report["complete"] is not True or report["outcome"] == "INCOMPLETE":
        missing(f"native result incomplete: {report.get('reasons')}; missing={sorted(set(labels) - seen)}")
    return confirmed


def native_reader():
    status, _ = run([env["BAZEL"], "build", "--config=ci", "//tools/bazelci/cmd/bazel-cache"])
    if status:
        missing(f"native verdict reader build exited {status}")
        return None
    status, data = run([env["BAZEL"], "info", "--config=ci", "bazel-bin"], capture=True)
    if status:
        missing(f"native reader output location exited {status}")
        return None
    reader = Path(os.fsdecode(data).strip()) / "tools/bazelci/cmd/bazel-cache/bazel-cache_/bazel-cache"
    if not reader.is_file() or not os.access(reader, os.X_OK):
        missing(f"H's built native verdict reader is unavailable: {reader}")
        return None
    return reader


def execute_entries(path, entries, reader):
    global failed
    number = 0
    incomplete_status = documented_incomplete_status()
    for job, entry in entries:
        followers = []
        try:
            # The runner owns the command order. Observe every group before it starts,
            # so a kill cannot lose a confirmed failure between native events and output.
            for group in entry["groups"]:
                number += 1
                directory = scratch / "groups" / str(number)
                directory.mkdir()
                requested = path.parent / group["labels_file"]
                labels = requested.read_text().split()
                kept = scratch / "keep" / (group["configuration"] + "-0000")
                kept.mkdir(parents=True)
                bep = kept / "bep.json"
                bep.touch()
                verdict = directory / "verdict.json"
                native_marker = directory / "native-failures"
                output = verdict.open("wb")
                follower, write_fd = None, None
                if sys.platform.startswith("linux"):
                    read_fd, write_fd = os.pipe()
                    try:
                        follower = start([reader, "verdict", "--command", group["command"], "--requested", requested, "--follow",
                                          "--failure-marker", native_marker, bep],
                                         stdin=read_fd, stdout=output, stderr=sys.stderr)
                    finally:
                        os.close(read_fd)
                followers.append((follower, write_fd, output, verdict, requested, labels, bep, native_marker))
            run_status, _ = run([env["BAZEL"], "run", "--config=ci", "//tools/bazelci/cmd/bazel-shards", "--", "run",
                                 "--plan", path, "--job", job, "--entry", entry["entry"],
                                 "--keep", scratch / "keep", "--results", scratch / "results",
                                 "--cache", scratch / "cache", "--root", workspace, "--bazel", env["BAZEL"]])
        except BaseException:
            end_children()
            raise
        finally:
            # A pipe's EOF follows the producer's exit/reap, including cancellation.
            for _, write_fd, _, _, _, _, _, _ in followers:
                if write_fd is not None:
                    os.close(write_fd)
        completed = []
        for group, (follower, _, output, verdict, requested, labels, bep, native_marker) in zip(entry["groups"], followers):
            try:
                if follower is not None:
                    reader_status = finish(follower)
                else:
                    reader_status = run([reader, "verdict", "--command", group["command"], "--requested", requested, bep], output=output)[0]
            finally:
                output.close()
            if follower is None and reader_status == 0:
                # Completed-BEP platforms retain the same native records before output.
                report = json.loads(verdict.read_text())
                records = [{"label": target["label"], "configuration": configuration["configuration"],
                            "reasons": configuration["reasons"]}
                           for target in report["targets"] for configuration in target["configurations"]
                           if configuration["outcome"] == "FAIL"]
                native_marker.write_text("".join(json.dumps(record) + "\n" for record in records))
            completed.append((reader_status, follower, verdict, labels, bep, native_marker))
        if any(status == 3 and follower is not None for status, follower, _, _, _, _ in completed):
            failed = True
            keep_scratch()
        # Join every follower before aggregating. Another group's marker must not be
        # marked aggregated while that follower can still append a failed target.
        aggregate()
        entry_failed = False
        for reader_status, follower, verdict, labels, bep, native_marker in completed:
            if native_marker.exists() and native_marker.stat().st_size:
                entry_failed = True
            if reader_status == 3 and follower is not None:
                failed = entry_failed = True
                keep_scratch()
                say("FAIL: native reader confirmed failure but could not record it (exit 3)")
            elif reader_status:
                missing(f"{bep}: native verdict reader exited {reader_status}")
            else:
                try:
                    entry_failed = report_native(verdict, labels) or entry_failed
                except (OSError, ValueError, KeyError, TypeError) as error:
                    missing(f"{bep}: unreadable native verdict: {error}")
            for name in ("bep.json", "profile.json.gz", "execution-log.binpb.zst"):
                native_path = bep.parent / name
                if not native_path.is_file() or native_path.stat().st_size == 0:
                    missing(f"{native_path}: missing or empty native {name}")
        context = f"{job}/{entry['entry']}"
        if run_status == 1 and not entry_failed:
            missing(f"{context}: run exited 1 without a confirmed failed check")
        elif run_status not in (0, 1):
            if run_status == incomplete_status:
                missing(f"{context}: run reported incomplete (exit {run_status}); see target reasons above")
            else:
                missing(f"{context}: run exited undocumented status {run_status}")
        if entry_failed:
            say(f"{context}: FAIL")


def main():
    cache.mkdir(parents=True, exist_ok=True)
    if not supported_interface():
        missing("H has no required-target planner")
        return
    say("interface=required-target (H's CI definition)")
    if not bootstrap():
        return
    bazel_wrapper()
    carrier = scratch / "lint-inputs"
    collect = [env["BAZEL"], "run", "--config=ci", "//tools/bazelci/cmd/lint-inputs", "--", "collect", "--head", head]
    collect.extend(["--base", base] if base else ["--no-base"])
    status, _ = run([*collect, "--event", "local", "--out", carrier])
    if status:
        missing(f"lint-inputs preparation exited {status}")
        return
    env["LEGION_LINT_INPUTS_DIR"] = str(carrier)
    planner = [env["BAZEL"], "run", "--config=ci", "//tools/bazelci/cmd/bazel-shards", "--"]
    if not base:
        _, help_text = run([*planner, "plan", "--help"], capture=True, merge_stderr=True)
        if not re.search(rb"(?m)^\s*--?no-base(?:\s|=|$)", help_text or b""):
            missing("H's planner has no no-base mode")
            return
    path = scratch / "plan/plan.json"
    path.parent.mkdir()
    argv = [*planner, "plan", "--quality", "--configurations", ".github/ci/configurations.json",
            "--workflow", ".github/workflows/ci.yaml", "--cold-seconds", ".github/ci/cold-seconds.tsv",
            "--shards-x64", "1", "--shards-arm64", "1", "--event-name", ""]
    argv.extend(["--base", base] if base else ["--no-base"])
    status, _ = run([*argv, "--registry-mode", "head", "--out", path, "--bazel", env["BAZEL"], "--root", workspace])
    if status:
        missing(f"required-target plan exited {status}")
        return
    entries = plan_entries(path)
    if entries:
        reader = native_reader()
        if reader is not None:
            execute_entries(path, entries, reader)
    else:
        say("no entries in the successful required-target plan")


try:
    main()
except Stopped:
    missing("interrupted; no new check verdict issued")
except Exception as error:
    missing(str(error))
finally:
    # Cancellation can arrive again while ending children; keep recovery records intact.
    for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(signum, signal.SIG_IGN)
    end_children()
    if not interrupted:
        try:
            aggregate()
            (scratch / "aggregation-complete").touch()
        except OSError as error:
            keep_scratch()
            missing(f"native failure aggregation failed: {error}")
    try:
        evidence.mkdir(parents=True, exist_ok=False)
        for name in ("groups", "plan", "keep", "results"):
            source = scratch / name
            if source.exists():
                shutil.copytree(source, evidence / name)
        shutil.copy2(scratch / "head", evidence / "head")
        say(f"native evidence: {evidence}")
    except OSError as error:
        keep_scratch()
        missing(f"native evidence could not be retained: {error}; left {scratch}")
if not interrupted:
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
    for native_marker in "$scratch"/groups/*/native-failures; do
      [ ! -s "$native_marker" ] || status=1
    done
    ;;
esac
exit "$status"

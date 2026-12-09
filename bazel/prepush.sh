#!/usr/bin/env bash
# Direct consumer of H's CI export. Selection, command construction and native verdicts
# belong to H's shared tools; this file supplies private Git/Bazel invocation plumbing.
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
  if [ "$preserve_scratch" = true ] || [ -e "$scratch/keep" ] ||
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
  touch "$scratch/keep" || true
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
        (scratch / "keep").touch()
    except OSError:
        pass


def clean_env(given):
    result = dict(given)
    for name in git_context:
        result.pop(name, None)
    return result


env = clean_env(os.environ)
# A fixed local event and invocation-owned paths, never a caller's CI selection inputs.
for name in ("GITHUB_OUTPUT", "GITHUB_ENV", "GITHUB_PATH", "EVERY_JOB", "TWO_BUILDS_ALONE",
             "FORMAL_MODELS_ALONE", "COMMAND", "STARTUP_FLAGS", "FLAGS", "GO_CPU_EXEC",
             "LEGION_LINT_INPUTS_DIR", "BAZEL_DIFF"):
    env.pop(name, None)
env.update(HEAD=head, BASE=base, NO_BASE_REASON=no_base, RUNNER_TEMP=str(scratch / "worktrees"),
           BAZEL_SELECT_DIR=str(scratch / "select"), BAZEL_REACHED_DIR=str(scratch / "reached"),
           BAZEL_AFFECTED_DIR=str(scratch / "affected"), EVENT_FIELDS=str(scratch / "event-fields.json"),
           CI_TOOLS_MANIFEST=str(workspace / ".github/ci-tools.yaml"))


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


def run(argv, *, capture=False, env=None, output=None):
    process = start(argv, env=globals()["env"] if env is None else env,
                    stdin=subprocess.DEVNULL,
                    stdout=subprocess.PIPE if capture else output or sys.stderr,
                    stderr=sys.stderr)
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
    document = yaml.safe_load((workspace / ".github/workflows/ci.yaml").read_text())
    steps = document["jobs"]["changes"]["steps"]
    # Recognize the actual shared route, not its admission or selection logic.
    calls = []
    for step in steps:
        words = shlex.split(str(step.get("run", "")), comments=True)
        for index, word in enumerate(words):
            if word.removeprefix("./") == "bazel/bazel-select.sh" and index + 1 < len(words):
                calls.append(words[index + 1])
            elif word.removeprefix("./") == "bazel/affected.sh":
                calls.append("affected")
    wanted = ["event-fields", "plan", "affected", "answer"]
    return [word for word in calls if word in wanted] == wanted


def bootstrap(with_diff):
    global tool_root
    # Cache installations by H's pin bytes, not by a second version/digest table. A pin
    # change gets its own installation; tampered bytes at that installation still refuse.
    pins = b"\0".join((workspace / path).read_bytes()
                      for path in (".bazelversion", ".github/ci-tools.yaml"))
    tool_root = cache / "tools" / hashlib.sha256(pins).hexdigest() / f"{sys.platform}-{os.uname().machine}"
    # The installer's own status reaches the report, so its reason is never rewritten as 1.
    shell = '''source "$1" || exit 1
setup_bazel_install "$2" "$3" "$4" "$5" || exit $?
printf '%s\\0' "$PATH" "$BAZELISK_HOME" "$BAZELISK_VERIFY_SHA256" > "$6"
'''
    exported = scratch / "bootstrap-env"
    status, _ = run(["bash", "-c", shell, "prepush-bootstrap",
                     workspace / ".github/actions/setup-bazel/bootstrap.sh", workspace,
                     tool_root / "bin", tool_root / "bazelisk", "true" if with_diff else "false", exported])
    if status:
        missing(f"setup-bazel exited {status}")
        return False
    values = exported.read_bytes().split(b"\0")
    if len(values) != 4 or values[-1]:
        raise ValueError("setup-bazel left incomplete exported facts")
    env.update(zip(("PATH", "BAZELISK_HOME", "BAZELISK_VERIFY_SHA256"),
                   (os.fsdecode(value) for value in values[:3])))
    env["BAZEL_DIFF"] = str(tool_root / "bin/bazel-diff")
    return True


def select(verb, **options):
    return run(["bash", workspace / "bazel/bazel-select.sh", verb], **options)[0]


def groups_of(record):
    if type(record.get("schema")) is not int or record["schema"] != 1:
        raise ValueError("unsupported effective schema")
    decision = record["decision"]
    say(f"interface=affected; mode={decision.get('mode')}; reason={decision.get('why')}")
    if (decision.get("head") != head or decision.get("base") != (base or None)
            or decision.get("event") != "local" or decision.get("selector_failed") is not False
            or decision.get("changes_unresolved") is not None
            or not isinstance(decision.get("changes_outputs"), dict)):
        raise ValueError("CI decision has failed selection, unresolved facts or unequal H/B/event")
    catalog = record["catalog"]
    if catalog.get("present") is not True or catalog.get("error") is not None:
        raise ValueError(f"quality catalog missing or unreadable: {catalog.get('error')}")
    pairs, sets = record["pairs"], catalog["sets"]
    if not isinstance(pairs, list) or not isinstance(sets, list):
        raise ValueError("CI pairs or catalog sets are not arrays")
    by_id = {}
    for entry in sets:
        identity = (entry["configuration"], entry["set"])
        if (not isinstance(identity[0], str) or type(identity[1]) is not int
                or identity in by_id or type(entry.get("quality")) is not bool
                or entry.get("error") is not None or not isinstance(entry.get("from"), str)
                or not isinstance(entry.get("outside_unit"), list)
                or not isinstance(entry.get("differs"), list)):
            raise ValueError("invalid quality catalog facts")
        by_id[identity] = entry
        if entry["quality"] and (entry.get("unit_found") is not True or entry["outside_unit"]
                or not any(f"{pair['job']}/{pair['unit']}" == entry["from"] for pair in pairs)):
            raise ValueError(f"unmatched claimed quality membership: {identity!r} from {entry['from']}")
    if not any(entry["quality"] for entry in sets):
        raise ValueError("catalog has no quality marks; an empty selection is not proved")
    grouped = {}
    go_environments = {}
    for pair in pairs:
        name = f"{pair['job']}/{pair['unit']} leg={pair.get('leg')} step={pair.get('step')}"
        if pair.get("admitted") is False:
            say(f"not admitted: {name}")
            continue
        labels = pair.get("labels")
        if not isinstance(labels, list) or any(not isinstance(label, str) for label in labels):
            missing(f"{name}: unknown labels")
            continue
        quality, classes = [], pair.get("quality", {})
        for label in labels:
            covering = classes.get(label, [])
            if not covering:
                missing(f"{name}: {label}: no covering catalog membership")
                continue
            marked = False
            valid = True
            for membership in covering:
                entry = by_id.get((membership.get("configuration"), membership.get("set")))
                if (entry is None or type(membership.get("quality")) is not bool
                        or membership["quality"] != entry["quality"] or membership.get("from") != entry["from"]):
                    valid = False
                    break
                marked |= membership["quality"]
            if not valid:
                missing(f"{name}: {label}: invalid catalog membership")
            elif marked:
                quality.append(label)
                say(f"selected quality: {label}; {name}; inputs={json.dumps(pair.get('inputs'), sort_keys=True)}")
            else:
                say(f"excluded behavior (CI/off-pod): {label}; {name}; inputs={json.dumps(pair.get('inputs'), sort_keys=True)}")
        if pair.get("admitted") is not True:
            missing(f"{name}: unresolved admission")
            continue
        if not quality:
            # Unknown execution facts on behavior-only work cannot run behavior here.
            if not labels and pair.get("complete") is not True:
                missing(f"{name}: empty labels without a complete CI export")
            continue
        if pair.get("complete") is not True or pair.get("unresolved"):
            missing(f"{name}: unresolved execution data {pair.get('unresolved')}")
            continue
        inputs = pair["inputs"]
        for field in ("startup-flags", "flags"):
            words = inputs[field]
            if not isinstance(words, list) or any(not isinstance(word, str) or word.split() != [word] for word in words):
                raise ValueError(f"{name}: {field} cannot round-trip through invocation without changing argv")
        if inputs["command"] not in ("test", "build") or not isinstance(inputs["go-cpu-exec"], str):
            missing(f"{name}: unsupported invocation inputs")
            continue
        if any(word.split("=", 1)[0] in ("--output_base", "--batch", "--nobatch")
               for word in inputs["startup-flags"]):
            missing(f"{name}: CI startup flags conflict with the owned batch output base")
            continue
        blocks = pair["env"]
        for level in ("workflow", "job", "step"):
            for key, value in blocks[level].items():
                if not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", key) or not isinstance(value, str):
                    raise ValueError(f"{name}: unresolved environment {level}.{key}")
        started = {**env, **blocks["workflow"], **blocks["job"]}
        setup = pair.get("setup_bazel_calls", [])
        if any(type(call.get("export_go_env")) is not bool for call in setup):
            missing(f"{name}: unresolved setup-bazel environment export")
            continue
        if any(call["export_go_env"] for call in setup):
            environment_key = json.dumps(started, sort_keys=True)
            if environment_key not in go_environments:
                status, data = run(["go", "env", "-json", "GOCACHE", "GOMODCACHE", "GOROOT"],
                                   env=started, capture=True)
                go_environments[environment_key] = json.loads(data) if status == 0 else {}
            go_env = go_environments[environment_key]
            if not all(isinstance(go_env.get(key), str) and go_env[key] for key in ("GOCACHE", "GOMODCACHE", "GOROOT")):
                missing(f"{name}: setup-bazel's required host Go environment is unavailable")
                continue
            started.update(go_env)
        started.update(blocks["step"])
        if any(value == "unresolved" for value in pair.get("forwarded", {}).values()):
            missing(f"{name}: unresolved forwarded environment")
            continue
        if inputs["go-cpu-exec"] and not all(started.get(key) for key in ("GITHUB_JOB", "GITHUB_ACTION")):
            missing(f"{name}: CPU wrapper requires unavailable GitHub job/action facts")
            continue
        started = clean_env(started)
        key = json.dumps([inputs, started], sort_keys=True)
        if key not in grouped:
            grouped[key] = (inputs, started, [])
        grouped[key][2].extend(label for label in quality if label not in grouped[key][2])
    return list(grouped.values())


def report_native(path, labels):
    global failed
    report = json.loads(path.read_text())
    # Accept only the documented native outcome fields, never a Bazel subprocess status.
    targets = report["targets"]
    if report.get("outcome") == "FAIL":
        failed = True
    if report.get("outcome") not in ("PASS", "FAIL", "INCOMPLETE") or type(report.get("complete")) is not bool:
        raise ValueError("malformed native verdict")
    seen = set()
    for target in targets:
        if target["label"] not in labels or target["label"] in seen:
            raise ValueError("native verdict has an unexpected or duplicate requested target")
        seen.add(target["label"])
        if target["outcome"] == "FAIL":
            failed = True
        elif target["outcome"] != "PASS" or target["complete"] is not True:
            missing(f"{target['label']}: {target.get('reasons')}")
        configurations = target["configurations"]
        for configuration in configurations:
            say(f"{target['label']} configuration={configuration['configuration']}: "
                f"{configuration['outcome']}; complete={configuration['complete']}; reasons={configuration['reasons']}")
        say(f"{target['label']}: {target['outcome']}; complete={target['complete']}; reasons={target['reasons']}")
    if seen != set(labels) or report["complete"] is not True or report["outcome"] == "INCOMPLETE":
        missing(f"native result incomplete: {report.get('reasons')}; missing={sorted(set(labels) - seen)}")


def execute_groups(groups):
    global failed
    # The producer is a prerequisite, not a collector reimplemented by this consumer.
    producer = "//tools/bazelci/cmd/lint-inputs"
    status, data = run([env["BAZEL"], "query", "--output=label", producer], capture=True)
    if status or (data or b"").decode().splitlines() != [producer + ":lint-inputs"]:
        missing(f"selected native quality checks lack declared producer {producer}")
        return
    carrier = scratch / "lint-inputs"
    collect = [env["BAZEL"], "run", "--config=ci", producer, "--", "collect", "--head", head]
    collect.extend(["--base", base] if base else ["--no-base"])
    status, _ = run([*collect, "--event", "local", "--out", carrier])
    if status:
        missing(f"lint-inputs preparation exited {status}")
        return
    status, _ = run([env["BAZEL"], "build", "--config=ci", "//tools/bazelci/cmd/bazel-cache"])
    if status:
        missing(f"native verdict reader build exited {status}")
        return
    status, data = run([env["BAZEL"], "info", "--config=ci", "bazel-bin"], capture=True)
    if status:
        missing(f"native reader output location exited {status}")
        return
    reader = Path(os.fsdecode(data).strip()) / "tools/bazelci/cmd/bazel-cache/bazel-cache_/bazel-cache"
    if not reader.is_file() or not os.access(reader, os.X_OK):
        missing(f"H's built native verdict reader is unavailable: {reader}")
        return
    for number, (inputs, started, labels) in enumerate(groups, 1):
        directory = scratch / "groups" / str(number)
        directory.mkdir()
        requested, bep = directory / "requested.txt", directory / "bep.json"
        requested.write_text("".join(label + "\n" for label in labels))
        started = dict(started, LEGION_LINT_INPUTS_DIR=str(carrier),
                       COMMAND=inputs["command"], STARTUP_FLAGS=" ".join(inputs["startup-flags"]),
                       FLAGS=" ".join(inputs["flags"]), GO_CPU_EXEC=inputs["go-cpu-exec"])
        cpu = directory / "cpu"
        cpu.mkdir()
        argv_path, verdict = directory / "argv", directory / "verdict.json"
        with argv_path.open("wb") as output:
            status = run(["bash", workspace / "bazel/bazel-select.sh", "invocation", "--workspace", workspace,
                          "--go-cpu-dir", cpu, "--bep-file", bep, "--target-pattern-file", requested,
                          "--output_base", cache / "output-base", "--batch", "--keep_going", "--lint-inputs-env",
                          "--execution_log_compact_file", directory / "execution.log", "--profile", directory / "profile.json"],
                         env=started, output=output)[0]
        if status:
            missing(f"group {number}: shared invocation refused, exit {status}")
            continue
        raw = argv_path.read_bytes()
        if not raw.endswith(b"\0"):
            missing(f"group {number}: shared invocation supplied no complete argv")
            continue
        argv = [os.fsdecode(word) for word in raw.split(b"\0")[:-1]]
        # A regular, stable inode exists before the native Linux follower starts.
        bep.touch()
        native_marker = directory / "native-failures"
        with verdict.open("wb") as output:
            if sys.platform.startswith("linux"):
                read_fd, write_fd = os.pipe()
                try:
                    follower = start([reader, "verdict", "--requested", requested, "--follow",
                                      "--failure-marker", native_marker, bep], stdin=read_fd,
                                     stdout=output, stderr=sys.stderr)
                    producer_process = start([env["BAZEL"], *argv], env=started,
                                             stdin=subprocess.DEVNULL, stdout=sys.stderr, stderr=sys.stderr)
                    producer_status = finish(producer_process)
                except BaseException:
                    end_children()
                    raise
                finally:
                    os.close(read_fd)
                    os.close(write_fd)  # EOF follows producer exit/reap, including on cancellation.
                reader_status = finish(follower)
            else:
                producer_status = run([env["BAZEL"], *argv], env=started)[0]
                reader_status = run([reader, "verdict", "--requested", requested, bep], output=output)[0]
        if not sys.platform.startswith("linux") and reader_status == 0:
            # Completed-BEP platforms have no live marker CLI. Retain its native report before output.
            report = json.loads(verdict.read_text())
            records = [{"label": target["label"], "configuration": configuration["configuration"],
                        "reasons": configuration["reasons"]}
                       for target in report["targets"] for configuration in target["configurations"]
                       if configuration["outcome"] == "FAIL"]
            native_marker.write_text("".join(json.dumps(record) + "\n" for record in records))
        aggregate()
        if reader_status == 3 and sys.platform.startswith("linux"):
            failed = True
            keep_scratch()
            say(f"FAIL: group {number}: native reader confirmed failure but could not record it (exit 3)")
        elif reader_status:
            missing(f"group {number}: native verdict reader exited {reader_status}")
        else:
            report_native(verdict, labels)
        if producer_status:
            missing(f"group {number}: Bazel exited {producer_status}; only native check evidence supplies FAIL")
        for name in ("bep.json", "profile.json", "execution.log"):
            path = directory / name
            if not path.is_file() or path.stat().st_size == 0:
                missing(f"group {number}: missing native {name}")


def main():
    cache.mkdir(parents=True, exist_ok=True)
    if not supported_interface():
        say("interface=unsupported; mode=unknown")
        missing("unsupported CI interface; required-target integration is not implemented")
        return
    say("interface=affected (H's CI definition)")
    with open(env["EVENT_FIELDS"], "wb") as output:
        status = run(["bash", workspace / "bazel/bazel-select.sh", "event-fields", "--local"], output=output)[0]
    plan_status = select("plan") if status == 0 else status
    plan = json.loads((scratch / "select/plan.json").read_text()) if plan_status == 0 else {}
    mode = plan.get("mode")
    say(f"mode={mode if mode is not None else 'unknown'}")
    setup_ok = bootstrap(mode == "query")
    # Every Bazel call uses the one verified launcher/output base and native caches. The
    # shared invocation supplies its own --batch/output_base; the wrapper never repeats them.
    rc = scratch / "cache.bazelrc"
    rc.write_text("".join(f"common --{name}={shlex.quote(str(cache / directory))}\n"
                          for name, directory in (("disk_cache", "disk-cache"), ("repository_cache", "repository-cache"))))
    wrapper = scratch / "bounded/bazel"
    wrapper.write_text('''#!/usr/bin/env python3
import os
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
os.execv(os.environ["PREPUSH_BAZEL"], [os.environ["PREPUSH_BAZEL"], *extra, *args])
''')
    wrapper.chmod(0o700)
    env.update(BAZEL=str(wrapper), PREPUSH_BAZEL=str(tool_root / "bin/bazel"), PREPUSH_BAZEL_RC=str(rc),
               PREPUSH_OUTPUT_BASE=str(cache / "output-base"))
    affected_status = None
    if mode == "query" and setup_ok:
        (scratch / "affected").mkdir(exist_ok=True)
        with (scratch / "affected/reached.txt").open("wb") as output:
            affected_status = run(["bash", workspace / "bazel/affected.sh", base, head], output=output)[0]
        if affected_status:
            missing(f"affected preparation exited {affected_status}")
    env["OUTCOMES"] = (f"plan={'success' if plan_status == 0 else 'failure'} "
                       f"setup={'success' if setup_ok else 'failure'} "
                       f"affected={'skipped' if affected_status is None else 'success' if affected_status == 0 else 'failure'}")
    answer_status = select("answer")
    effective_status = select("effective") if answer_status == 0 and setup_ok else 1
    if plan_status or answer_status or effective_status:
        missing(f"selector failed: plan={plan_status}, answer={answer_status}, effective={effective_status}")
        return
    groups = groups_of(json.loads((scratch / "select/effective.json").read_text()))
    if groups:
        execute_groups(groups)
    else:
        say("no eligible quality labels in the successful CI export")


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
        for name in ("groups", "select", "affected"):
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

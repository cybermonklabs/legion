#!/usr/bin/env bash
set -euo pipefail

rules=""
base_rules=""
usage() {
  echo "usage: bazel/test-inventory.sh [--rules FILE] [--base-rules FILE]" >&2
  exit 2
}
while (( $# > 0 )); do
  [[ $# -ge 2 && -n $2 ]] || usage
  case $2 in /*) file=$2 ;; *) file=$PWD/$2 ;; esac
  case $1 in
    --rules) [[ -z $rules ]] || usage; rules=$file ;;
    --base-rules) [[ -z $base_rules ]] || usage; base_rules=$file ;;
    *) usage ;;
  esac
  shift 2
done

cd "$(dirname "${BASH_SOURCE[0]}")/.."

bazel=${BAZEL:-bazel}
if [[ $bazel == */* && $bazel != /* ]]; then
  bazel=$PWD/$bazel
fi

excluded_patterns=()
while read -r pattern _; do
  [ -n "$pattern" ] || continue
  excluded_patterns+=("$pattern")
done <<'EXCLUDED'
scripts/nats-census/* a Go module with no test, which no job runs
packages/envoy/alerts/check/*_test.go //packages/envoy/alerts:test_rules runs the four named expression checks in their isolated PromQL parser module
packages/envoy/internal/dispatch/specgraph/testdata/citations/repo/* the module that the specgraph tests read as testdata, whose files no job runs as tests
packages/envoy-client/test/fixtures/*_test.go Go sources that the envoy-client ci-report tests read as their fixtures, in no Go module
packages/envoy/infra/frontdoor-tailscale/servetest/*_test.go a Go module of its own outside go.work, on the Go of Tailscale, that requires tailscale.com, which no Bazel repository holds: the front-door image build runs it (packages/envoy/infra/frontdoor-tailscale/frontdoor-tailscale.Dockerfile, .github/workflows/frontdoor-tailscale-image.yaml)
packages/envoy/infra/gcp/clusteredhub_file_kind_test.go no CI job runs it: scripts/e2e/hub-file-restart-kind.sh builds it with go test -c -tags gcpautomation,hubkind and runs it on a kind cluster; //packages/envoy/infra/gcp:gcp_hubkind_build_test compiles it
packages/pi-legion/scripts/skill-scenarios/daemon-pane_test.go //packages/pi-legion:bun_test runs these tests through daemon-pane.test.ts: go test -c -overlay compiles this file as packages/daemon/cmd/daemon-pane/main_test.go, then the Bun row runs that real test binary; no standalone Go package lives at this path
packages/envoy/internal/dispatch/legion/legionbench/*_farm_test.go no job runs it today: the tests of the benchmark farm behind //go:build farm && testhooks, which r7.sh builds with go test -c -tags farm,testhooks by hand
packages/envoy/internal/dispatch/legionfacts/*_farm_test.go no job runs it today: measurements behind //go:build farm, which a developer runs from packages/envoy with go test -tags farm,testhooks -run <test> ./internal/dispatch/legionfacts; the touched_scope files fill a database of their own on the server that DISPATCH_TEST_DATABASE_URL names, and the others read the seeded one that DISPATCH_BENCH_DATABASE_URL names
packages/envoy/cmd/cipher/secret_moto_test.go no job runs it today: packages/envoy/scripts/aws-moto-check.sh runs it by hand against a moto server
packages/envoy/agentloop/gateway_live_test.go no job runs it today: packages/envoy/agentloop/prove-live-gateway.sh runs its live calls to the model gateway by hand
packages/envoy/cmd/dispatch/ci_reads_at_boot_e2e_test.go no job runs it today: it waits more than ten minutes on the real clock, so a developer runs it from packages/envoy with DISPATCH_TEST_DATABASE_URL=<server> go test -timeout 30m -tags e2e,testhooks ./cmd/dispatch -run ^TestTheServerAtBootReadsNoCI
packages/envoy/cmd/dispatch/restore_approvals_test.go no job runs it today: it starts a build of an earlier release
packages/envoy/cmd/dispatch/standalone_version_readers_test.go no job runs it today: it builds the commit of a clean checkout with Bun and Go
packages/envoy/cmd/dispatch/proof_failover_test.go no CI job runs it: the DPoP proof-store failover drill behind //go:build failover runs with go test -tags failover,multiprocess,testhooks in an external build Job as a before-merge check
packages/envoy/cmd/dispatch/version_size_test.go the version-size before-merge measurement runs by name with go test -tags versionmeasure,testhooks ./cmd/dispatch in an external build Job
packages/envoy/cmd/dispatch/versions_repack_check_test.go the real repack-command before-merge check runs by name with go test -tags versionmeasure,testhooks ./cmd/dispatch in an external build Job with PostgreSQL 18 binaries and extensions
packages/envoy/internal/dispatch/mdengine/merge2_test.go the external editor-engine proof job runs bundle parity and isolate recovery from packages/envoy with go test -tags dispatch_editor_engine ./internal/dispatch/mdengine
packages/envoy/internal/dispatch/mdengine/limit_controls_test.go the external editor-engine proof job runs the resource limit controls from packages/envoy with go test -tags dispatch_editor_engine ./internal/dispatch/mdengine
packages/envoy/internal/dispatch/mdengine/host_lifetime_test.go the external editor-engine proof job runs the isolate lifetime checks from packages/envoy with go test -tags dispatch_editor_engine ./internal/dispatch/mdengine
packages/envoy/internal/catchup/loadrun/*_test.go no CI job runs it: the catch-up load workloads behind //go:build catchupload run with go test -tags catchupload in builds Jobs as a before-merge check
packages/envoy/internal/storeaudit/release_test.go no CI job runs it: the release check of the store audit behind //go:build storerelease, whose runs watch each program for longer than the case cap of Bazel, runs with go test -tags storerelease,testhooks in builds Jobs (docs/testing/the-store-audit.md)
packages/envoy/internal/cipher/jws/recordproofs_test.go no job runs it today: the program behind //go:build recordproofs that writes synthetic proof serialization fixtures into the directory its -out flag names, which a developer runs by hand with go test -tags recordproofs,testhooks -args -out <dir> (testdata/provenance.json)
EXCLUDED

excluded() {
  local pattern
  for pattern in "${excluded_patterns[@]}"; do
    # shellcheck disable=SC2053 # the right-hand side is a pattern on purpose
    [[ $1 == $pattern ]] && return 0
  done
  return 1
}

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
: > "$scratch/finding-fields"

inventory_error() {
  local message=$1 file=${2:-}
  if [[ -n $file ]]; then
    printf '::error file=%s::%s\n' "$file" "$message"
  else
    printf '::error::%s\n' "$message"
  fi
  printf '%s\0%s\0' "$file" "$message" >> "$scratch/finding-fields"
}

tracked=$(git ls-files)
go_tests=$(grep -E '(^|/)[^/]*_test\.go$' <<< "$tracked" | grep -Ev '(^|/)(testdata|[._][^/]*)/' || true)
other_tests=$(grep -E '(\.test\.(ts|tsx|sh)|_test\.py)$|(^|/)test_[^/]*\.py$' <<< "$tracked" || true)

excluded_count=0
while IFS= read -r path; do
  [ -n "$path" ] || continue
  if excluded "$path"; then
    excluded_count=$((excluded_count + 1))
  else
    printf '%s\n' "$path"
  fi
done <<< "$go_tests" > "$scratch/go"
while IFS= read -r path; do
  [ -n "$path" ] || continue
  if excluded "$path"; then
    excluded_count=$((excluded_count + 1))
  else
    printf '%s\n' "$path"
  fi
done <<< "$other_tests" > "$scratch/other"

WRAPPER_ATTRS=tags,target_compatible_with,env,env_inherit,args,data,size,timeout

read -r -d '' READ_GRAPH <<'PY' || true
import atexit
import errno
import json
import os
import signal
import subprocess
import sys
import time
from pathlib import Path

sys.path.insert(0, "bazel")
from bazel_patterns import QueryFailed, RuleGraph, path_of  # noqa: E402
from casecap.bun_timeouts import _CHECK_PATH as BUN_TIMEOUTS_CHECK, held_files, registration_scope, tracked_files  # noqa: E402
from casecap.graph import check as check_test_cases  # noqa: E402
from size_ratchet import change_base, check as check_test_sizes, check_deadlines  # noqa: E402
import slow_tests  # noqa: E402

sys.path.insert(0, "bazel/go")
from go_name_lists import (  # noqa: E402
    Manifests as name_list_manifests, field as name_list_field, logged as name_list_log,
    verdict as name_list_verdict)

scratch = Path(sys.argv[1])
BUN_RUNNER = "//bazel/bun:runner.sh"
# Every test target bazel/bun/defs.bzl's macros make carries this tag, whatever runs first: the
# runner, deadline.sh before it, or with-tools.sh.
BUN_TAG = "bun-runner"


def report_errors(problems):
    with (scratch / "finding-fields").open("ab") as fields:
        for message in problems:
            print(f"::error::{message}")
            fields.write(b"\0" + message.encode() + b"\0")


# Two parts of the checks below need nothing from this tree's rule graph, so they start beside its
# query instead of after it. Each only does ahead what its check would do itself; where it fails, the
# check does that part again, as it would without it, and reports what went wrong.
# - The change base's rule graph, which the size ratchet compares. Its query runs in a worktree of the
#   base and changes directory, so it runs in a process of its own.
# - Beside Build and test, where each Bazel server of the inventory has an output base of its own, so
#   that it takes no lock from this tree's query: the build of the TypeScript compiler that the Bun
#   timeout ratchet loads when the change can move the limit of every Bun test source
#   (registration_scope), so it parses them all.
early = []
signalled = set()
early_base_rules = None
EARLY_BASE_GRAPH = """
import ctypes
import os
import signal
import subprocess
import sys
import time
from pathlib import Path
sys.path.insert(0, "bazel")
from size_ratchet import base_graph, base_tree
SIGNALS = (signal.SIGTERM, signal.SIGINT, signal.SIGHUP)
# This process leads a process group of its own, and every process it starts (the Bazel query, and
# whatever that starts) is in it, also after its parent ends; an unrelated process never is. The
# inventory passes its signals on here, and where the inventory ends without that, the kernel sends
# SIGTERM (PR_SET_PDEATHSIG). So it starts no query where that cannot be set, or where the inventory
# has already ended; the size ratchet then queries the base itself.
try:
    death_signal = ctypes.CDLL(None, use_errno=True).prctl(1, signal.SIGTERM) == 0
except (AttributeError, OSError):
    death_signal = False
if not death_signal:
    sys.exit("the kernel does not send this process SIGTERM when the inventory ends (PR_SET_PDEATHSIG)")
if os.getppid() != int(sys.argv[4]):
    sys.exit("the inventory has ended")
os.setpgid(0, 0)


def in_group(pid):
    try:
        fields = Path(f"/proc/{pid}/stat").read_bytes().rsplit(b")", 1)[1].split()
    except (OSError, IndexError):
        return False
    return fields[0] != b"Z" and fields[2] == str(os.getpgrp()).encode()


def members():
    return [int(entry.name) for entry in Path("/proc").glob("[0-9]*")
            if int(entry.name) != os.getpid() and in_group(entry.name)]


def kill(pid):
    # The pidfd holds the process, so a PID that a new process took since the scan is left alone.
    try:
        handle = os.pidfd_open(pid)
    except (AttributeError, OSError):
        return
    try:
        if in_group(pid):
            signal.pidfd_send_signal(handle, signal.SIGKILL)
    except OSError:
        pass
    finally:
        os.close(handle)


def stop(signum, frame):
    # On the first signal, end the rest of this process group: SIGTERM, then SIGKILL after 5 s to each
    # that still runs. So the query returns and the worktree is removed below; later signals do not cut
    # that short.
    for each in SIGNALS:
        signal.signal(each, signal.SIG_IGN)
    os.killpg(0, signal.SIGTERM)
    deadline = time.monotonic() + 5
    while time.monotonic() < deadline and members():
        time.sleep(0.1)
    deadline = time.monotonic() + 5
    while time.monotonic() < deadline and members():
        for pid in members():
            kill(pid)
        time.sleep(0.1)
    raise SystemExit(128 + signum)


for each in SIGNALS:
    signal.signal(each, stop)
base, scratch, answer = sys.argv[1], Path(sys.argv[2]), sys.argv[3]
try:
    graph = base_graph(base, scratch)
finally:
    # base_graph removes its worktree, unless a signal came while Git added or removed it.
    tree = base_tree(scratch)
    listed = subprocess.run(["git", "worktree", "list", "--porcelain", "-z"], capture_output=True)
    if b"worktree " + os.fsencode(tree) in listed.stdout.split(b"\\0"):
        subprocess.run(["git", "worktree", "remove", "--force", str(tree)], capture_output=True)
with open(answer + ".partial", "w") as out:
    out.writelines(f"{rule.line}\\n" for rule in graph.rules.values())
os.replace(answer + ".partial", answer)
"""


def start_early(args, log, stop_signal):
    with open(scratch / log, "w") as out:
        child = subprocess.Popen(args, stdout=out, stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL)
    early.append((child, stop_signal))
    return child


def signal_early():
    # Each process started ahead that still runs gets its stop signal, once. It does not wait, so the
    # signal handler below calls it too: Popen.send_signal polls without waiting for the lock that an
    # interrupted wait holds.
    for child, stop_signal in early:
        if child not in signalled:
            signalled.add(child)
            child.send_signal(stop_signal)


def stop_early():
    # Each process started ahead that still runs is stopped, and waited for: the worker of the base
    # graph ends its query and removes its worktree first, and a Bazel client cancels its build on SIGINT.
    signal_early()
    for child, _ in early:
        try:
            child.wait(timeout=30)
        except subprocess.TimeoutExpired:
            child.kill()


def stop_on_signal(signum, frame):
    # The worker of the base graph leads a process group of its own, so a signal to the inventory's
    # group (a cancelled job, the checker's timeout) does not reach it: it gets its stop signal here,
    # before this process waits for anything else (a query of the tree that ignores SIGTERM, for one).
    # The exit then unwinds what this process was doing, and atexit waits for the processes started ahead.
    for each in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(each, signal.SIG_IGN)
    signal_early()
    raise SystemExit(128 + signum)


atexit.register(stop_early)
for each in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
    signal.signal(each, stop_on_signal)
early_base = early_compiler = None
try:
    early_change_base = change_base()
    size_lists = all(Path(path).is_file() for path in ("bazel/test-size-exceptions.tsv", "bazel/test-case-exceptions.tsv"))
    if early_change_base and size_lists and not sys.argv[3]:
        early_base_rules = scratch / "early" / "base-rules.jsonl"
        early_base_rules.parent.mkdir()
        early_base = start_early([sys.executable, "-c", EARLY_BASE_GRAPH, early_change_base,
                                  str(early_base_rules.parent), str(early_base_rules), str(os.getpid())],
                                 "early-base-graph.log", signal.SIGTERM)
    if early_change_base and size_lists and os.environ.get("LEGION_INVENTORY_OWN_OUTPUT_BASES") == "true":
        changed = set(subprocess.run(["git", "diff", "--name-only", "--no-renames", "-z", early_change_base, "--"],
                                     capture_output=True, text=True, check=True).stdout.split("\0")) - {""}
        if registration_scope(changed, introduced=BUN_TIMEOUTS_CHECK in tracked_files(early_change_base)) is None:
            early_compiler = start_early([os.environ.get("BAZEL", "bazel"), "build", "//bazel/bun:typescript"],
                                         "early-typescript.log", signal.SIGINT)
except (OSError, ValueError, subprocess.CalledProcessError) as error:
    print(f"test inventory: nothing starts ahead of the rule graph query: {error}", file=sys.stderr)

try:
    graph = RuleGraph.load(sys.argv[2])
except QueryFailed as error:
    print(f"::error::bazel query {RuleGraph.QUERY} failed, so this check cannot say which test files a target holds, "
          "how the wrappers hold their inner tests, what the Bun tests read, what budgets the tests declare or "
          "whether the Go test name lists hold:", file=sys.stderr)
    print(error.stderr or error.reason, file=sys.stderr)
    sys.exit(1)
names_started = time.monotonic()
with open(scratch / "go-name-problems", "w") as names_out, open(scratch / "go-name-errors", "w") as names_err:
    go_names = subprocess.Popen([sys.executable, "bazel/go/go_name_lists.py", "--rules", sys.argv[2],
                                 "--findings", str(scratch / "go-name-records")],
                                stdout=names_out, stderr=names_err)
tests = graph.tests()
go_binaries = {name for name, rule in graph.rules.items()
               if rule.kind == "go_test_binary" and graph.listed(name, "tags", r"\bci-inner\b")}

test_names = set(tests)
timed_services = {service for name in tests if graph.rules[name].kind == "timed_service_test"
                  for service in graph.values(name, "service")}
service_wrappers = {name for name in test_names | timed_services if name in graph.rules
                    and graph.rules[name].kind in ("service_test", "service_test_binary")}
service_runners = {runner for name in service_wrappers for runner in graph.values(name, "test")}
service_shell_binaries = {name for name in service_runners if name in graph.rules
                          and graph.rules[name].kind == "sh_binary"}
test_file_targets = test_names | service_shell_binaries

tracked = set(subprocess.run(["git", "ls-files"], capture_output=True, text=True, check=True).stdout.splitlines())

# One loader owns every package.json this run reads: it opens, reads and shapes each path once,
# and every consumer (the reader of the test files a Bun command runs, the Bun lock inputs, the Bun
# timeout ratchet and its workspace exports and manifest commands) takes what it read. No consumer
# opens a manifest itself.
manifests = name_list_manifests()
workspace_manifest_paths = manifests.workspace_manifests("package.json")
for path in tracked:
    if path.rsplit("/", 1)[-1] == "package.json":
        manifests.load(path)
root_manifest = (manifests.value("package.json"), manifests.reason("package.json"), manifests.warnings)


def manifest_text(path):
    return manifests.text(path) if path in tracked else None


# A Bun runner holds the test files its command runs, read as Bun reads the command
# (casecap.bun_timeouts.files_run); where that gives None, the test files of its data count as
# run. Where the reader cannot tell which files the command runs, the runner holds none of its
# data, and the inventory names it (casecap.bun_timeouts.held_files).
wrappers_of = {}
for wrapper in service_wrappers:
    for runner in graph.values(wrapper, "test"):
        wrappers_of.setdefault(runner, []).append(wrapper)
holders = set()
unjudged = []
for name in test_file_targets | go_binaries:
    kind = graph.rules[name].kind
    runs = held_files(graph, name, manifest_text, tracked, wrappers_of.get(name, ()), unjudged)
    data = graph.values(name, "data") if kind in ("sh_test", "sh_binary") and runs is None else ()
    for label in graph.values(name, "srcs") + data:
        path = path_of(label)
        if path is not None:
            holders.add((path, name))
    holders.update((path, name) for path in runs or ())
go_held = {path for path, name in holders if graph.rules[name].kind in ("go_test", "go_test_binary")}
(scratch / "go-held").write_text("".join(f"{path}\n" for path in sorted(go_held)))
(scratch / "holders").write_text("".join(f"{path}\t{name}\n" for path, name in sorted(holders)))
in_data = {label for name in tests for label in graph.values(name, "data")}
inners = go_binaries | {name for name in tests
                       if graph.listed(name, "tags", r"\bci-inner\b") or (graph.listed(name, "tags", r"\bmanual\b") and name in in_data)}
inners.update(timed_services | service_runners)
test_closure = graph.deps(tests)
wrapper_rules = inners | {name for inner in inners for name in graph.dependents.get(inner, ()) if name in test_closure}
with open(scratch / "wrappers.jsonl", "w") as wrappers:
    for name in graph.rules:
        if name in wrapper_rules:
            wrappers.write(graph.rules[name].line + "\n")

problems = []


def label_of(path):
    """The label of a tracked file: its name under the nearest directory with a BUILD file."""
    parts = path.split("/")
    for cut in range(len(parts) - 1, 0, -1):
        package = "/".join(parts[:cut])
        if any(Path(package, name).is_file() for name in ("BUILD.bazel", "BUILD")):
            return f"//{package}:{'/'.join(parts[cut:])}"
    return f"//:{path}"


def held_by(paths, universe, what):
    """Each path is an input of every target of universe."""
    for path in paths:
        if path not in tracked:
            problems.append(f"{path}: git tracks no such file, so {what} cannot hold it")
            continue
        label = label_of(path)
        for target in sorted(set(universe) - graph.reaching(label)):
            problems.append(f"{target}: {label} is no input of it, and {what} must hold it")


def workspace_inputs():
    """The inputs every installing Bun test target must hold, or None where the root package.json
    cannot be read.

    The root package.json is one of those inputs and names the workspaces, so a root this check
    cannot read leaves the whole list unknown: that is the one UNKNOWN here, and it names the
    file. A workspace's own package.json is one workspace's input, so one this check cannot read
    is a refusal naming that workspace, and every other workspace still reports: its manifest
    stays in the inputs, and only the file: dependencies it would have named are missing."""
    root, trouble, warnings = root_manifest
    for warning in warnings:
        print(warning, file=sys.stderr)
    if root is None:
        problems.append(f"Bun lock inputs: {trouble}, so which inputs every Bun test target must hold is UNKNOWN")
        return None
    inputs = ["bun.lock", "package.json"]
    for workspace in root.get("workspaces") or []:
        manifest = f"{workspace}/package.json"
        inputs.append(manifest)
        # No permission question is asked of the path, and no second open: the loader read it,
        # so a workspace a permission denies is a refusal of that workspace, not a silent nothing.
        data, trouble = manifests.value(manifest), manifests.reason(manifest)
        if data is None:
            if not trouble.endswith(f"({os.strerror(errno.ENOENT)})"):
                problems.append(f"Bun lock inputs: {trouble}, so the inputs {workspace} names are unread, and the "
                                "other workspaces' inputs stand")
            data = {}
        for field in ("dependencies", "devDependencies", "optionalDependencies"):
            for spec in (data.get(field) or {}).values():
                if isinstance(spec, str) and spec.startswith("file:"):
                    inputs.append(os.path.normpath(f"{workspace}/{spec[len('file:'):]}"))
    return inputs + sorted(path for path in tracked if path.startswith("patches/"))


# A Bun test target carries the tag bazel/bun/defs.bzl's macros give it, whatever runs first (the
# runner, deadline.sh before it, or with-tools.sh); it installs unless tagged bun-no-install.
bun = sorted(name for name in test_file_targets if graph.listed(name, "tags", rf"\b{BUN_TAG}\b"))
if not bun:
    problems.append(f"no test target carries the tag {BUN_TAG}, which bazel/bun/defs.bzl gives each that runs "
                    f"{BUN_RUNNER}, so no Bun test target exists")
else:
    for name in bun:
        if graph.rules[name].kind in ("service_test", "timed_service_test"):
            problems.append(f"{name}: a {graph.rules[name].kind} carries the tag {BUN_TAG}, which belongs on "
                            f"the inner test that runs {BUN_RUNNER}, not on the service test that starts its servers")
    installing = [name for name in bun if not graph.listed(name, "tags", "bun-no-install")]
    lock_inputs = workspace_inputs()
    if lock_inputs is not None:
        held_by(lock_inputs, installing, "every Bun test target that installs")
# Every other package.json this run read and could not shape is a reason naming it: a consumer met
# it as that reason, not as a raise, and the good manifests' findings above stand.
for path in sorted(manifests.rejected - set(workspace_manifest_paths)):
    reason = manifests.reason(path)
    if not reason.endswith(f"({os.strerror(errno.ENOENT)})"):
        problems.append(f"Bun manifests: {reason}, so no check reads it, and the other manifests stand")
if not problems:
    print("every Bun test target that installs holds the lock inputs")
problems.extend(sorted(unjudged))
# The test case ratchet (the Go case-cap check among it) reads no package.json and runs whatever
# the root manifest says; the root's one UNKNOWN comes only from the Bun lock input check above.
# The ratchet runs while its lists are in the tree; the change that deletes them leaves the limits
# to bazel/slow_tests.py below, so that this checker, replayed as the base's, does not judge a tree
# without its lists.
result = None
old_lists = [Path(path).is_file() for path in ("bazel/test-size-exceptions.tsv", "bazel/test-case-exceptions.tsv")]
if any(old_lists) and not all(old_lists):
    problems.append("test size ratchet: bazel/test-size-exceptions.tsv and bazel/test-case-exceptions.tsv "
                    "go together; this tree holds only one of them")
elif all(old_lists):
    saved_base_rules = Path(sys.argv[3]) if sys.argv[3] else None
    if early_base is not None and early_base.wait() == 0 and early_base_rules.is_file():
        saved_base_rules = early_base_rules
    elif early_base is not None:
        try:
            early_log = (scratch / "early-base-graph.log").read_text(errors="replace")[-2000:]
        except OSError as error:
            early_log = f"unreadable: {error}"
        print(f"test inventory: the early query of the change base's rule graph failed, so the size ratchet "
              f"queries it again (log: {early_log})", file=sys.stderr)
    result = check_test_sizes(graph, scratch, check_cases=check_test_cases, base_rules=saved_base_rules)
    problems.extend(result.errors)
    for warning in result.warnings:
        print(f"::warning::{warning}")
else:
    print("test size ratchet: its lists are not in this tree, so bazel/slow_tests.py alone judges the limits")
if result is None or root_manifest[0] is None:
    # The root manifest is the run's one UNKNOWN, already reported; the Bun timeout ratchet reads
    # it too, so it cannot run, and it adds no second UNKNOWN of its own.
    pass
elif any("--junit" in graph.values(name, "args") for name in tests):
    from casecap.bun_timeouts import check as check_bun_timeouts

    bun_problems = []
    # The Bun timeout ratchet reads the same manifests; hand it the ones this run already read, so
    # no package.json is read a second time.
    check_bun_timeouts(graph, result.base, result.base_graph, bun_problems,
                       preloaded=manifests.texts(), rejected=manifests.rejected)
    if bun_problems:
        problems.append("Bun timeout ratchet: " + "\n".join(bun_problems))
else:
    problems.append("test case ratchet: Bun timeout ratchet UNKNOWN: no Bun test target passes --junit, so it read no Bun timeout")
base = os.environ.get("LEGION_BASE_SHA", "")
if os.environ.get("GITHUB_ACTIONS") == "true" and not base:
    problems.append("slow tests: comparison UNKNOWN: LEGION_BASE_SHA is required in GitHub Actions")
try:
    if result is not None and result.base_graph is not None:
        base_graph = result.base_graph
    elif base and sys.argv[3]:
        # Read the saved answer itself: RuleGraph.load would query this tree where the file is absent.
        with open(sys.argv[3]) as answer:
            base_graph = RuleGraph(line for line in answer if line.strip())
    elif base:
        base_graph = slow_tests.base_graph_at(base, scratch)
    else:
        base_graph = None
    problems.extend(f"slow tests: {problem}" for problem in
                    slow_tests.check(graph, base_graph, slow_tests.Tree(), slow_tests.Tree(base) if base else None))
except (QueryFailed, AttributeError, KeyError, OSError, TypeError, ValueError,
        subprocess.CalledProcessError) as error:
    problems.append(f"slow tests: comparison UNKNOWN: {error}")
# A row whose test target is gone shows in the tree alone, with or without a change base. A file that
# cannot be read or parsed already gave a finding in the block above (slow_tests.check's refusal, or
# comparison UNKNOWN), so it gives no second one here.
try:
    slow_rows = slow_tests.read_rows(slow_tests.Tree().read(slow_tests.EXCEPTIONS) or "", slow_tests.EXCEPTIONS)
except (OSError, ValueError):
    slow_rows = {}
problems.extend(f"slow tests: {problem}" for problem in slow_tests.targetless_rows(graph, slow_rows))
go_name_status = go_names.wait()
print(f"test inventory: bazel/go/go_name_lists.py ended {time.monotonic() - names_started:.0f} s after it started")
go_name_problems, go_name_warnings = name_list_verdict(scratch / "go-name-records", go_name_status)
wrote, log_problems, log_warnings = name_list_log(scratch / "go-name-errors")
sys.stderr.buffer.write(wrote)
for warning in go_name_warnings + log_warnings:
    print(warning, file=sys.stderr)
go_name_problems += log_problems
if go_name_problems:
    problems.extend(f"Go test name lists: {name_list_field(problem)}" for problem in go_name_problems)
else:
    print("the Go test name lists hold every rule of bazel/go/go_name_lists.py")
if result is not None and result.caps is not None:
    deadline_problems = []
    status = check_deadlines(graph, result.caps, deadline_problems)
    if status == 2:
        problems.extend(deadline_problems)
        report_errors(problems)
        sys.exit(status)
    problems.extend(deadline_problems)
report_errors(problems)
PY

BAZEL=$bazel PYTHONDONTWRITEBYTECODE=1 python3 -c "$READ_GRAPH" "$scratch" "${rules:-$scratch/rules.jsonl}" "$base_rules" || exit 1
cut -f 1 "$scratch/holders" | LC_ALL=C sort -u > "$scratch/other-held"

LC_ALL=C sort -u -o "$scratch/go" "$scratch/go"
LC_ALL=C sort -u -o "$scratch/other" "$scratch/other"
LC_ALL=C comm -23 "$scratch/go" "$scratch/go-held" > "$scratch/go-missing"
LC_ALL=C comm -23 "$scratch/other" "$scratch/other-held" > "$scratch/other-missing"

checked=$(cat "$scratch/go" "$scratch/other" | wc -l)
missing=$(cat "$scratch/go-missing" "$scratch/other-missing" | wc -l)

while IFS= read -r path; do
  inventory_error "$path is in the srcs of no go_test target: add it to its Go test target, or name it in EXCLUDED of bazel/test-inventory.sh with the reason" "$path"
done < "$scratch/go-missing"
while IFS= read -r path; do
  inventory_error "$path is in no Bazel test target: add it to a test target, or name it in EXCLUDED of bazel/test-inventory.sh with the reason" "$path"
done < "$scratch/other-missing"

# Bazel builds each test of the envoy module with testhooks (packages/envoy/test_tags.bzl).
python3 bazel/go/testhooks_off.py < "$scratch/go" > "$scratch/needs-testhooks-off"
while IFS= read -r path; do
  inventory_error "$path holds a test that its build line leaves out under testhooks, with which Bazel builds every test of the module, so no target runs it without that tag: test the production binary in dispatch_production_build_test, or take !testhooks off the file" "$path"
done < "$scratch/needs-testhooks-off"

if [ "$missing" -gt 0 ]; then
  count() { grep -cE "$1" "$scratch/go-missing" "$scratch/other-missing" | awk -F: '{ n += $2 } END { print n }'; }
  inventory_error "$missing of $checked test files are in no Bazel test target (Go $(wc -l < "$scratch/go-missing"), Bun $(count '\.test\.tsx?$'), shell $(count '\.test\.sh$'), Python $(count '\.py$')); $excluded_count more are excluded with a reason"
else
  echo "every test file git tracks is in a Bazel test target ($checked files; $excluded_count excluded with a reason)"
fi

# shellcheck disable=SC2016 # a jq program, whose $ are jq's
wrapper_problems='
def tagged($tag): (.attrs.tags.values // []) | any(.[]; . == $tag);
[inputs | select(.type == "RULE") | .rule | {
  name, class: .ruleClass,
  attrs: ([.attribute[]? | {key: .name, value: {
    set: (.explicitlySpecified // false),
    values: (if .stringListValue then .stringListValue
             elif .stringDictValue then [.stringDictValue[] | "\(.key)=\(.value)"]
             elif .stringValue then [.stringValue]
             else [] end)
  }}] | from_entries)
}] as $rules
| [$rules[] | select(.class == "timed_service_test") | .attrs.service.values[]?] as $service_internals
| [$rules[] | select(.class == "service_test" or .class == "service_test_binary") | .attrs.test.values[]?] as $run_internals
| INDEX($rules[]; .name) as $by_name
| INDEX(($service_internals + $run_internals)[]; .) as $internal
| INDEX($rules[] | select(tagged("manual") or tagged("ci-inner")); .name) as $held_names
| (reduce $rules[] as $rule ({}; reduce ($rule.attrs.data.values // [] | unique[] |
      select($held_names[.] != null)) as $data (.; .[$data] += [$rule.name]))) as $by_data
| ($rules[] | select(tagged("manual") and (tagged("ci-inner") | not)) | . as $held
   | [($by_data[$held.name] // [])[] | $by_name[.]
      | select((.class == "timed_service_test" and
                ((.attrs.service.values // []) | index($held.name) != null)) | not)] as $holders
   | select($holders | length > 0)
   | "\($held.name) is tagged manual but not ci-inner, and \([$holders[].name] | join(", ")) holds it in its data: tag it ci-inner to identify it as a test run by a wrapper"),
  ($rules[] | select(.class == "service_test" or .class == "service_test_binary") | . as $wrapper | (.attrs.test.values // [])[] as $run
   | $by_name[$run] as $runner
   | select($runner != null and ($runner | tagged("ci-service-inner") | not))
   | "\($run) is the test of the service wrapper \($wrapper.name) but is not tagged ci-service-inner: tag it ci-service-inner and manual so wildcard test runs cannot start it without the servers and environment that the wrapper supplies"),
  ($rules[] | select(.class == "timed_service_test") | . as $wrapper | (.attrs.service.values // [])[] as $svc
   | $by_name[$svc] as $service
   | select($service != null and ($service | tagged("ci-service-inner") | not))
   | "\($svc) is the service of the timed service wrapper \($wrapper.name) but is not tagged ci-service-inner: tag it ci-service-inner and manual so wildcard test runs cannot start it apart from its timed wrapper"),
  ($rules[] | select(tagged("ci-inner")) | . as $inner
  | [($by_data[$inner.name] // [])[] | select($internal[.] == null) | $by_name[.]
     | select(tagged("ci-inner") | not)] as $wrappers
  | (if tagged("manual") or (.class | endswith("_test") | not) then empty else
       "\($inner.name) is tagged ci-inner but not manual: tag it manual too, so that no wildcard builds or runs it apart from its wrapper"
     end),
    (if ($wrappers | length) > 0 then empty else
       "\($inner.name) is tagged ci-inner, and no test that is not ci-inner holds it in its data, so nothing runs it: put it in the data of the test that wraps it, or drop the tag"
     end),
    ($wrappers[] as $wrapper
     | ($attrs | split(","))[] as $attr
     | ($inner.attrs[$attr] // {set: false, values: []}) as $i
     | select($i.set)
     | (if $wrapper.class == "timed_service_test" and ($attr == "env" or $attr == "env_inherit") then
          ($by_name[$wrapper.attrs.service.values[0]].attrs[$attr] // {set: false, values: []})
        else ($wrapper.attrs[$attr] // {set: false, values: []}) end) as $w
     | (if $attr == "size" or $attr == "timeout" then (if $w.set then [] else $i.values end)
        else [$i.values[]
              | select($attr != "tags" or (. != "ci-inner" and . != "manual"))
              | select(. as $v | $w.values | any(.[]; . == $v) | not)]
        end) as $missing
     | select($missing | length > 0)
     | "\($inner.name) sets \($attr) \($missing | join(" ")) and its wrapper \($wrapper.name) does not: Bazel selects and runs the wrapper, never the inner, so the wrapper carries all of the test; put it on \($wrapper.name)"))
'
jq -rn --arg attrs "$WRAPPER_ATTRS" "$wrapper_problems" < "$scratch/wrappers.jsonl" > "$scratch/wrapper-problems"
inners=$(jq -n '[inputs | select(.type == "RULE") | .rule | select(any(.attribute[]? | select(.name == "tags") | .stringListValue[]?; . == "ci-inner"))] | length' < "$scratch/wrappers.jsonl")
problems=$(wc -l < "$scratch/wrapper-problems")

while IFS= read -r problem; do
  inventory_error "$problem"
done < "$scratch/wrapper-problems"
if [ "$problems" -gt 0 ]; then
  inventory_error "$problems problems with the $inners inner tests of wrappers (tag ci-inner)"
else
  echo "each of the $inners inner tests of wrappers (tag ci-inner) is manual, run by a test that holds it in its data, and sets nothing that test does not"
fi
if [[ -n ${LEGION_INVENTORY_FINDINGS:-} ]]; then
  jq -Rsc '
    split("\u0000") as $fields
    | range(0; ($fields | length) - 1; 2) as $i
    | {file: $fields[$i], message: $fields[$i + 1]}
  ' < "$scratch/finding-fields" > "$LEGION_INVENTORY_FINDINGS"
fi
echo "test inventory: complete"
[[ ! -s "$scratch/finding-fields" ]]

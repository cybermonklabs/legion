#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

parts=(query-graph coverage wrappers names duplicate-runs builds-and-resources)
group=${1-all}
if [ "$#" -gt 1 ]; then
  echo "usage: ${0##*/} [PART]" >&2
  exit 2
fi
known=
for part in all "${parts[@]}"; do [ "$group" != "$part" ] || known=1; done
if [ -z "$known" ]; then
  printf 'Unknown Go name lists test part: %s\n' "$group" >&2
  exit 2
fi
if [[ ${GO_NAME_LISTS_DECLARED_PARTS-${parts[*]}} != "${parts[*]}" ]]; then
  printf 'bazel/go/BUILD.bazel declares the parts [%s], and this script has [%s]\n' "$GO_NAME_LISTS_DECLARED_PARTS" "${parts[*]}" >&2
  exit 1
fi

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../sh/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

root="$work/root"
dir=packages/daemon/internal/daemon
pkg="//$dir"
mkdir -p "$root/bazel/go" "$root/$dir"
mkdir -p "$root/tests/models"
printf '{"schema":1,"models":[]}\n' > "$root/tests/models/manifest.json"
cp "$script_dir/go_name_lists.py" "$script_dir/go_build_tags.py" "$root/bazel/go/"
cp "$script_dir/../bazel_patterns.py" "$root/bazel/"
printf 'module example.com/daemon\n\ngo 1.21\n' > "$root/packages/daemon/go.mod"
printf 'package daemon\n\nimport "testing"\n\nfunc TestA(t *testing.T) {}\n\nfunc TestB(t *testing.T) {}\n\nfunc TestC(t *testing.T) {}\n\nfunc TestD(t *testing.T) {}\n\nfunc TestE(t *testing.T) {}\n' \
  > "$root/$dir/daemon_test.go"
printf 'package daemon\n\nimport "testing"\n\nfunc TestPackOne(t *testing.T) {}\n\nfunc TestPackTwo(t *testing.T) {}\n' \
  > "$root/$dir/agentmodels_omp_test.go"
printf '//go:build !race\n\npackage daemon\n\nimport "testing"\n\nfunc TestPlainOnly(t *testing.T) {}\n' \
  > "$root/$dir/plain_norace_test.go"
printf '//go:build smoke\n\npackage daemon\n\nimport "testing"\n\nfunc TestSmoke(t *testing.T) {}\n' \
  > "$root/$dir/smoke_test.go"
printf 'package daemon\n\nimport "testing"\n\nfunc BenchmarkKeystroke(b *testing.B) {}\n' > "$root/$dir/bench_test.go"

cat > "$work/bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[ "${1:-}" = query ] || { echo "stand-in bazel: $* is no query" >&2; exit 2; }
for arg in "$@"; do
  case $arg in
    --query_file=*) cat "${arg#--query_file=}" >> "$STUB_LOG" ;;
  esac
done
[[ " $* " == *" --output=streamed_jsonproto "* ]] || { echo "stand-in bazel: no streamed_jsonproto" >&2; exit 2; }
if [ -n "${STUB_FAIL:-}" ]; then
  echo "ERROR: $STUB_FAIL" >&2
  exit 7
fi
cat "$STUB_QUERY"
STUB
chmod +x "$work/bazel"

cat > "$work/check.py" <<'PY'
from functools import cache, partial
from hashlib import sha256
from pathlib import Path
import errno
import os
import re
import runpy
import subprocess
import sys
from types import SimpleNamespace

import go_build_tags

listing_dir = Path(__file__).with_name("go-listings")
listing_dir.mkdir(exist_ok=True)
list_prefix = ["go", "list", "-e", "-find", f"-json=Dir,{','.join(go_build_tags.LISTED)}", "-tags"]
bazel_stub_variables = {"STUB_LOG", "STUB_QUERY", "STUB_FAIL"}


@cache
def fixture_module_inputs(module):
    manifest = (module / "go.mod").read_bytes()
    if not re.fullmatch(rb"module \S+\n\ngo [0-9.]+\n", manifest):
        return None
    if any((directory / "go.work").is_file() for directory in (module, *module.parents)):
        return None
    go_sum = module / "go.sum"
    sources = [(path.relative_to(module).as_posix(), path.read_bytes())
               for path in sorted(module.rglob("*.go")) if path.is_file()]
    return sha256(repr((manifest, go_sum.read_bytes() if go_sum.is_file() else None, sources)).encode()).digest()


def run_go(command, *, cwd, env, **kwargs):
    local_listing = command[:6] == list_prefix and all(
        arg == "." or (arg.startswith("./") and ".." not in Path(arg).parts and "..." not in arg)
        for arg in command[7:]
    )
    if ((not local_listing and command != ["go", "tool", "dist", "list"])
            or env.get("GOFLAGS") or env.get("GOWORK", "auto") not in {"auto", "off"}):
        return subprocess.run(command, cwd=cwd, env=env, **kwargs)
    module = Path(cwd).resolve()
    inputs = fixture_module_inputs(module)
    if inputs is None:
        return subprocess.run(command, cwd=cwd, env=env, **kwargs)
    go_env = sorted((name, value) for name, value in env.items() if name not in bazel_stub_variables)
    key = sha256(repr((str(module), inputs, command, go_env)).encode()).hexdigest()
    listing = listing_dir / key
    try:
        return subprocess.CompletedProcess(command, 0, listing.read_text(encoding="utf-8"))
    except FileNotFoundError:
        pass
    result = subprocess.run(command, cwd=cwd, env=env, stderr=subprocess.PIPE, **kwargs)
    if result.stderr:
        sys.stderr.write(result.stderr)
    elif result.returncode == 0:
        listing.write_text(result.stdout, encoding="utf-8")
    return result


go_build_tags.subprocess = SimpleNamespace(run=run_go, PIPE=subprocess.PIPE)
go_build_tags.go = partial(go_build_tags.go, GOMAXPROCS="1")

# A fault the case asks for, in the one system call the checker makes on the path that holds
# FAULT_PATH, so the rest of the run, this program's own pipes among them, is untouched.
fault, fault_path = os.environ.get("FAULT", ""), os.environ.get("FAULT_PATH", "")
if fault:
    opened, closed, read, stated = os.open, os.close, os.read, os.fstat
    held = set()

    def open_faulting(path, flags, *rest, **kept):
        if fault_path not in str(path):
            return opened(path, flags, *rest, **kept)
        if fault == "open":
            raise OSError(errno.EACCES, "Permission denied")
        descriptor = opened(path, flags, *rest, **kept)
        held.add(descriptor)
        if fault in ("pipe", "unlink"):
            os.unlink(path)
            if fault == "pipe":
                os.mkfifo(path)
            Path(os.environ["FAULT_MARK"]).write_text(fault)
        return descriptor

    def close_faulting(descriptor):
        closed(descriptor)
        if descriptor in held:
            held.discard(descriptor)
            if fault == "close":
                raise OSError(errno.EIO, "Input/output error")

    def read_faulting(descriptor, size):
        if fault == "read" and descriptor in held:
            raise OSError(errno.EIO, "Input/output error")
        return read(descriptor, size)

    def fstat_faulting(descriptor):
        if fault == "fstat" and descriptor in held:
            raise OSError(errno.EIO, "Input/output error")
        return stated(descriptor)

    os.open, os.close, os.read, os.fstat = open_faulting, close_faulting, read_faulting, fstat_faulting

runpy.run_path("bazel/go/go_name_lists.py", run_name="__main__")
PY

check_names() {
  (cd "$root" && PYTHONPATH=bazel/go PYTHONDONTWRITEBYTECODE=1 python3 "$work/check.py" "$@")
}

rule() {
  local IFS=$'\t' field
  local -a fields=("${RULE_SRCS-}" "${RULE_ENV-}" "${RULE_TEST-}" "${RULE_SERVICE-}" "${RULE_BINARIES-}"
    "${RULE_GOTAGS-}" "${RULE_GC_GOOPTS-}" "${RULE_X_DEFS-}" "${RULE_SERVICES-}" "$@")
  for field in "${fields[@]}"; do
    if [[ $field == *$'\t'* || $field == *$'\n'* ]]; then
      printf 'Go name-list fixture fields must not contain tabs or newlines: %q\n' "$field" >&2
      return 1
    fi
  done
  printf '%s\n' "${fields[*]}"
}

encode_graph() {
  python3 /dev/fd/3 3<<'PY'
import json
import sys

def listed(text):
    return [] if text == "-" else text.split(",")

for line in sys.stdin:
    sources, env, test, service, binaries, gotags, gc_goopts, x_defs, services, label, kind, race, tags, data, *args = (
        line.removesuffix("\n").split("\t")
    )
    attributes = [{"name": "args", "stringListValue": args}, {"name": "tags", "stringListValue": listed(tags)},
                  {"name": "data", "stringListValue": listed(data)}]
    if sources:
        attributes.append({"name": "srcs", "stringListValue": listed(sources)})
    if race != "-":
        attributes.append({"name": "race", "stringValue": race})
    if env:
        entries = [entry.partition("=") for entry in env.split("\x1e")]
        attributes.append({"name": "env", "stringDictValue": [{"key": key, "value": value} for key, _, value in entries]})
    for name, text in (("test", test), ("service", service)):
        if text:
            attributes.append({"name": name, "stringValue": text})
    for name, text in (("binaries", binaries), ("gotags", gotags), ("gc_goopts", gc_goopts), ("services", services)):
        if text:
            attributes.append({"name": name, "stringListValue": text.split(",")})
    if x_defs:
        key, _, value = x_defs.partition("=")
        attributes.append({"name": "x_defs", "stringDictValue": [{"key": key, "value": value}]})
    print(json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": kind, "attribute": attributes}}))
PY
}

part() {
  local name=$1 race=$2 run=$3
  shift 3
  rule "$pkg:$name" sh_test - "deadline:1800" "$pkg:${name}_inner" 1800 "\$(rootpath :${name}_inner)" -test.run "$run" "$@"
  rule "$pkg:${name}_inner" go_test "$race" "ci-inner,manual" "$pkg:all_files" -test.run "$run" "$@"
}

service_part() {
  local name=$1 services=$2
  shift 2
  RULE_SERVICES="$services" RULE_TEST="$pkg:${name}_run" rule "$pkg:$name" service_test - - "$pkg:${name}_inner" "$@"
  rule "$pkg:${name}_run" sh_binary - ci-service-inner "$pkg:${name}_inner"
  rule "$pkg:${name}_inner" go_test on "ci-inner,manual" "$pkg:all_files" "$@"
}

timed_service_part() {
  local name=$1 services=$2
  shift 2
  RULE_SERVICE="$pkg:${name}_service" rule "$pkg:$name" timed_service_test - - "$pkg:${name}_service,$pkg:${name}_inner" \
    900 "\$(rootpath :${name}_service)" "$@"
  RULE_SERVICES="$services" RULE_TEST="$pkg:${name}_run" rule "$pkg:${name}_service" service_test_binary - ci-service-inner "$pkg:${name}_inner" "$@"
  rule "$pkg:${name}_run" sh_binary - ci-service-inner "$pkg:${name}_inner"
  rule "$pkg:${name}_inner" go_test on "ci-inner,manual" "$pkg:all_files" "$@"
}

defaults() {
  skip='^(TestA|TestPackOne|TestPackTwo)$$'
  group1_run='^(TestA)$$'
  group1_skip=
  group1_race=on
  pack_run='^(TestPackOne|TestPackTwo)$$'
  pack_inner='$(rootpath :daemon_plugin_pack_test_inner)'
  norace_race=auto
  norace_run='^(TestPlainOnly)$$'
  norace_skip=
  tools_inner='$(rlocationpath :daemon_tools_test_inner)'
  tools_run='^(TestC)$$'
  service_run='^(TestD)$$'
  timed_run='^(TestE)$$'
  service_runner="$pkg:daemon_service_test_run"
  tagged_inner='$(rootpath :daemon_tagged_service_test_inner)'
}

graph() {
  {
    rule "$pkg:daemon_test" sh_test - "x86_64,deadline:1800" "$pkg:daemon_test_inner,//:bazel_pins" \
      1800 '$(rootpath :daemon_test_inner)' -test.skip "$skip"
    rule "$pkg:daemon_test_inner" go_test on "ci-inner,manual" "$pkg:all_files,//:bazel_pins" -test.skip "$skip"
    rule "$pkg:daemon_group1_test" sh_test - "deadline:1800" "$pkg:daemon_group1_test_inner" \
      1800 '$(rootpath :daemon_group1_test_inner)' -test.run "$group1_run" \
      ${group1_skip:+-test.skip} ${group1_skip:+"$group1_skip"}
    rule "$pkg:daemon_group1_test_inner" go_test "$group1_race" "ci-inner,manual" "$pkg:all_files" -test.run "$group1_run" \
      ${group1_skip:+-test.skip} ${group1_skip:+"$group1_skip"}
    rule "$pkg:daemon_plugin_pack_test" sh_test - "deadline:900" "$pkg:daemon_plugin_pack_test_inner,//:package.json" \
      900 "$pack_inner" -test.run "$pack_run"
    rule "$pkg:daemon_plugin_pack_test_inner" go_test auto "ci-inner,manual" "$pkg:all_files" -test.run "$pack_run"
    rule "$pkg:daemon_norace_test" go_test "$norace_race" - "$pkg:all_files" -test.run "$norace_run" \
      ${norace_skip:+-test.skip} ${norace_skip:+"$norace_skip"}
    rule "$pkg:daemon_smoke_test" sh_test - - "$pkg:daemon_smoke_test_inner,//tools/tagged-tests:tagged-tests" \
      --tagged '$(rootpath //tools/tagged-tests)' smoke "$dir" '$(rootpath :daemon_smoke_test_inner)'
    rule "$pkg:daemon_smoke_test_inner" go_test auto "ci-inner,manual" "$pkg:all_files"
    RULE_ENV="LEGION_WRAPPED_TEST=$tools_inner" rule "$pkg:daemon_tools_test" sh_test - - \
      "$pkg:daemon_tools_test_inner,//bazel/tools:go" -test.run "$tools_run"
    rule "$pkg:daemon_tools_test_inner" go_test auto "ci-inner,manual" "$pkg:all_files" -test.run "$tools_run"
    RULE_TEST="$service_runner" rule "$pkg:daemon_service_test" service_test - - "$pkg:daemon_service_test_inner" -test.run "$service_run"
    rule "$pkg:daemon_service_test_run" sh_test - manual "$pkg:daemon_service_test_inner"
    rule "$pkg:daemon_service_test_inner" go_test auto "ci-inner,manual" "$pkg:all_files" -test.run "$service_run"
    RULE_SERVICE="$pkg:daemon_timed_test_service" rule "$pkg:daemon_timed_test" timed_service_test - - "$pkg:daemon_timed_test_service,$pkg:daemon_timed_test_inner" \
      900 '$(rootpath :daemon_timed_test_service)' -test.run "$timed_run"
    RULE_TEST="$pkg:daemon_timed_test_run" rule "$pkg:daemon_timed_test_service" service_test - manual "$pkg:daemon_timed_test_inner" -test.run "$timed_run"
    rule "$pkg:daemon_timed_test_run" sh_test - manual "$pkg:daemon_timed_test_inner"
    rule "$pkg:daemon_timed_test_inner" go_test auto "ci-inner,manual" "$pkg:all_files" -test.run "$timed_run"
    RULE_TEST="$pkg:daemon_tagged_service_test_run" rule "$pkg:daemon_tagged_service_test" service_test - - \
      "$pkg:daemon_tagged_service_test_inner" --tagged '$(rootpath //tools/tagged-tests)' \
      smoke "$dir" "$tagged_inner"
    rule "$pkg:daemon_tagged_service_test_run" sh_test - manual "$pkg:daemon_tagged_service_test_inner"
    rule "$pkg:daemon_tagged_service_test_inner" go_test auto "ci-inner,manual" "$pkg:all_files"
    rule "$pkg:steps_test" sh_test - - "//bazel/sh:harness.sh" steps.test.sh
    printf '%s' "${extra:-}"
  } | encode_graph > "$1"
}

run_check() {
  graph "$work/$1.jsonl"
  status=0
  out=$(BAZEL="$work/bazel" STUB_LOG="$work/$1.log" STUB_QUERY="$work/$1.jsonl" check_names 2>&1) || status=$?
}

if [[ $group == all || $group == query-graph ]]; then

echo "case: shard inventory does not count as another Go test runner"
defaults
extra="$(RULE_SRCS='//bazel/go:shard-partition-check.sh' rule "$pkg:daemon_shards_test" \
  sh_test - - "$pkg:daemon_test_inner" "\$(rootpath :daemon_test_inner)" 8)"$'\n'
run_check shard_inventory
check "the shard inventory is not a second Go test target" "$(is "$status:$out" '0:')"
status=0
out=$(cd "$root" && PYTHONPATH=bazel/go python3 - "$work/shard_inventory.jsonl" "$pkg" <<'PY'
import sys

from go_name_lists import go_tests

graph, package = sys.argv[1:]
targets = go_tests(graph)
print(package + ":daemon_test" in targets, package + ":daemon_shards_test" in targets)
PY
) || status=$?
check "the ordinary target is present but the shard inventory target is not" "$(is "$status:$out" '0:True False')"

echo "case: a wrapper's --test names the one test its inner runs, unless the inner's own -test.run replaces it"
inner='$(rootpath :daemon_test_inner)'
named_rules() {
  local name=$1
  shift
  rule "$pkg:daemon_${name}_test" sh_test - - "$pkg:daemon_test_inner" "$@"
  RULE_TEST="$pkg:daemon_${name}_service_run" rule "$pkg:daemon_${name}_service_test" service_test - - \
    "$pkg:daemon_test_inner" "$@"
  rule "$pkg:daemon_${name}_service_run" sh_test - manual "$pkg:daemon_test_inner"
}
extra="$(named_rules named --test TestA "$inner")
$(named_rules both --test TestA "$inner" -test.run '^TestB$$')
$(named_rules inners "$inner" --test TestC)
$(named_rules twice --test TestA "$inner" --test TestC)"$'\n'
graph "$work/named.jsonl"
status=0
out=$(cd "$root" && PYTHONPATH=bazel/go python3 - "$work/named.jsonl" "$pkg" <<'PY'
import sys

from go_name_lists import flag_value, go_tests

graph, package = sys.argv[1:]
targets = go_tests(graph)
print(*(f"{name}{kind}={flag_value(targets[f'{package}:daemon_{name}{kind}_test'].args, '-test.run')}"
        for name in ("named", "both", "inners", "twice") for kind in ("", "_service")))
PY
) || status=$?
check "each reading of --test is the runner's" "$(is "$status:$out" \
  '0:named=^TestA$ named_service=^TestA$ both=^TestB$ both_service=^TestB$ inners=None inners_service=None twice=^TestA$ twice_service=^TestA$')"
extra=

echo "case: the problems a run writes come back as they were written, whatever bytes they hold"
status=0
out=$(cd "$root" && PYTHONPATH=bazel/go python3 - "$work/name-records" <<'INNER'
import random
import sys
from pathlib import Path

from go_name_lists import field, read_findings, write_findings

path = Path(sys.argv[1])
pieces = [
    "packages/a/test_groups.bzl:2: its group names TestOne, which no _test.go file declares",
    "a line feed:\n", "a carriage return:\r", "a line separator:\u2028",
    "a paragraph separator:\u2029", "a NUL:\x00", "a vertical tab:\x0b", "a form feed:\x0c",
    "a next line:\x85", "bytes that are no UTF-8 text:" + b"\xff\xfe".decode(errors="surrogateescape"),
    "a count of its own:12\n", "9\n123456789\n", "findings 2\n", "", " ", "\\", "\u0000\u0000", "x" * 3000,
]
random.seed(6759)
written = ["".join(random.choices(pieces, k=random.randint(1, 6))) for _ in range(400)]
written += pieces
write_findings(path, written)
read = read_findings(path)
same = sum(1 for was, now in zip(written, read) if was == now)
clean = all('\x00' not in field(problem) for problem in read)

# A file that is not what it says: a count too small (which lands on a line feed, so a reader
# that trusts the count reads a shorter problem and runs on), a count too large, a count that
# is no number, and a file with no header. Each must refuse, not merge or drop.
held = ['one', 'two\nlines', 'three', 'x' * 50]
write_findings(path, held)
whole = path.read_bytes()
first = whole.index(b'\n') + 1
second = whole.index(b'\n', whole.index(b'\n', first) + 1) + 1
damaged = {'a count too small': whole[:second] + whole[second:].replace(b'9 ', b'3 ', 1),
           'a count too large': whole[:first] + b'300' + whole[first + 1:],
           'a count that is no number': whole[:first] + b'x' + whole[first + 1:],
           'no header': whole[first:],
           'a record too many': whole + whole[second:]}
refused = 0
merged = 0
for kind, bytes_on_disk in damaged.items():
    path.write_bytes(bytes_on_disk)
    read_back = read_findings(path)
    refused += any('cannot read' in problem or 'header names' in problem
                   or 'more records than' in problem for problem in read_back)
    merged += read_back == held
print(len(written), len(read), same, clean, refused, merged, sep='|')
INNER
) || status=$?
check "every written problem reads back as itself, and each damaged file refuses instead of reading as whole" \
  "$(is "$status:$out" '0:418|418|418|True|5|0')"

echo "case: a changed byte anywhere in a findings file gives back what was written, or a refusal"
status=0
out=$(cd "$root" && PYTHONPATH=bazel/go python3 - "$work/mutated-records" <<'INNER'
import sys
from pathlib import Path

from go_name_lists import read_findings, write_findings

path = Path(sys.argv[1])
written = ['packages/a/test_groups.bzl:2: its group names TestOne, which no _test.go file declares',
           'two\nlines', 'a NUL:\x00', 'x' * 40,
           'bytes that are no UTF-8 text:' + b'\xff\xfe'.decode(errors='surrogateescape')]
write_findings(path, written)
whole = path.read_bytes()
exact = refused = other = 0
# Every byte of the file, each turned into each of these, is a mutation: a digit, a letter, a
# line feed, a space and a NUL cover a changed length, a changed check and changed text.
for at in range(len(whole)):
    for byte in (b'0', b'9', b'a', b'\n', b' ', b'\x00'):
        if whole[at:at + 1] == byte:
            continue
        path.write_bytes(whole[:at] + byte + whole[at + 1:])
        read = read_findings(path)
        if read == written:
            exact += 1
        elif any('go_name_lists.py' in problem and ('cannot read' in problem or 'not what that run wrote' in problem
                                                   or 'more records than' in problem) for problem in read):
            refused += 1
        else:
            other += 1
print(exact + refused + other > 900, other, sep='|')
INNER
) || status=$?
check "no single changed byte gives a different finding: every mutation is the written list or a refusal" \
  "$(is "$status:$out" '0:True|0')"

echo "case: a run whose output cannot print keeps its findings, and the inventory reads them, not UNKNOWN"
status=0
out=$(cd "$root" && PYTHONPATH=bazel/go python3 - "$work/unprintable-records" <<'INNER'
import io
import sys

from go_name_lists import emit, verdict

path = sys.argv[1]
found = ['packages/a/test_groups.bzl:2: its group names TestOne, which no _test.go file declares',
         'packages/b/test_groups.bzl:3: its group names TestTwo, which no _test.go file declares']

class Full(io.StringIO):
    def write(self, text):
        raise OSError(28, 'No space left on device')

warned = io.StringIO()
kept, sys.stdout, sys.stderr = (sys.stdout, sys.stderr), Full(), warned
try:
    emit(found, path)
finally:
    sys.stdout, sys.stderr = kept
# The inventory's verdict of that run: a status of its own, a complete file.
problems, warning = verdict(path, 120)
missing, _ = verdict(path + '.gone', 120)
print(problems == found, warning is not None, 'cannot read the findings' in missing[0],
      not any('UNKNOWN' in problem for problem in problems + missing),
      warned.getvalue().count('cannot print one problem'), sep='|')
INNER
) || status=$?
check "the findings stand as the result, the exit is a warning, and a file it cannot read is a refusal" \
  "$(is "$status:$out" '0:True|True|True|True|2')"

echo "case: a findings file this check cannot open is one refusal naming it, and the rest still report"
status=0
out=$(cd "$root" && PYTHONPATH=bazel/go python3 - "$work/spools" <<'INNER'
import os
import sys
from pathlib import Path

from go_name_lists import read_findings, verdict, write_findings

root = Path(sys.argv[1])
root.mkdir(parents=True, exist_ok=True)
written = ['packages/a/test_groups.bzl:2: its group names TestOne, which no _test.go file declares']
good = root / 'good'
write_findings(good, written)
denied = root / 'denied'
write_findings(denied, written)
denied.chmod(0)
folder = root / 'folder'
folder.mkdir(exist_ok=True)
dangling = root / 'dangling'
if not dangling.is_symlink():
    os.symlink('nowhere', dangling)
removed = root / 'removed'
write_findings(removed, written)
removed.unlink()
shapes = {'a permission denies': denied, 'a directory': folder, 'a dangling symlink': dangling,
          'a file removed before the open': removed}
refusals = named = unknown = 0
for shape, path in shapes.items():
    found, warning = verdict(path, 1)
    refusals += len(found) == 1 and 'cannot read the findings' in found[0]
    named += len(found) == 1 and found[0].startswith(str(path) + ':')
    unknown += any('UNKNOWN' in problem for problem in found)
# Every other findings file of the run still reports, and a good one is unchanged.
stands = read_findings(good) == written and verdict(good, 0) == (written, [])
denied.chmod(0o644)
print(len(shapes), refusals, named, unknown, stands, sep='|')
INNER
) || status=$?
check "each unreadable findings file is one refusal naming its path, with no UNKNOWN, and the good one stands" \
  "$(is "$status:$out" '0:4|4|4|0|True')"

echo "case: a standard-error log it cannot read refuses that path, and a close failure is a warning, not a loss"
status=0
out=$(cd "$root" && PYTHONPATH=bazel/go python3 - "$work/logs" <<'INNER'
import os
import sys
from pathlib import Path

import go_name_lists as g

root = Path(sys.argv[1]); root.mkdir(parents=True, exist_ok=True)
good = root / 'good'; good.write_bytes(b'a diagnostic line\n')
shapes = {}
denied = root / 'denied'; denied.write_bytes(b'x'); denied.chmod(0); shapes['a permission denies'] = denied
folder = root / 'folder'; folder.mkdir(exist_ok=True); shapes['a directory'] = folder
dangling = root / 'dangling'
if not dangling.is_symlink():
    os.symlink('nowhere', dangling)
shapes['a dangling symlink'] = dangling
removed = root / 'removed'; removed.write_bytes(b'x'); removed.unlink(); shapes['a file removed before the open'] = removed
refusals = named = 0
for shape, path in shapes.items():
    raw, problems, warnings = g.logged(path)
    refusals += len(problems) == 1 and raw == b'' and 'cannot read what' in problems[0]
    named += len(problems) == 1 and problems[0].startswith(str(path) + ':')
denied.chmod(0o644)
# a close that fails once the whole log is read loses none of it: a warning naming the path, not a refusal
close = os.close
state = {'left': 1}
def failing(descriptor):
    close(descriptor)
    if state['left']:
        state['left'] -= 1
        raise OSError(5, 'Input/output error')
g.os.close = failing
try:
    raw, problems, warnings = g.logged(good)
finally:
    g.os.close = close
close_warn = raw == b'a diagnostic line\n' and not problems and len(warnings) == 1 and 'read whole, and' in warnings[0]
print(len(shapes), refusals, named, close_warn, g.logged(good) == (b'a diagnostic line\n', [], []), sep='|')
INNER
) || status=$?
check "each unreadable log is one refusal naming it, a close failure is a lossless warning, and a good log stands" \
  "$(is "$status:$out" '0:4|4|4|True|True')"

echo "case: a findings file whose close fails after a whole read keeps its findings, with a warning"
status=0
out=$(cd "$root" && PYTHONPATH=bazel/go python3 - "$work/close-records" <<'INNER'
import os
import sys

import go_name_lists as g

path = sys.argv[1]
written = ['packages/a/test_groups.bzl:2: its group names TestOne, which no _test.go file declares',
           'packages/b/test_groups.bzl:3: its group names TestTwo, which no _test.go file declares']
g.write_findings(path, written)
close = os.close
state = {'left': 1}
def failing(descriptor):
    close(descriptor)
    if state['left']:
        state['left'] -= 1
        raise OSError(5, 'Input/output error')
g.os.close = failing
try:
    found, warnings = g.verdict(path, 0)
finally:
    g.os.close = close
print(found == written, len(warnings), warnings and 'read whole, and' in warnings[0],
      any('UNKNOWN' in problem for problem in found), sep='|')
INNER
) || status=$?
check "the findings stand after a close failure, with one warning and no refusal or UNKNOWN" \
  "$(is "$status:$out" '0:True|1|True|False')"

echo "case: a package.json this check cannot read or parse is a reason naming it, never a raise"
status=0
out=$(cd "$root" && PYTHONPATH=bazel/go python3 - "$work/manifests" <<'INNER'
import os
import sys
from pathlib import Path

import go_name_lists as g

root = Path(sys.argv[1]); root.mkdir(parents=True, exist_ok=True)
good = root / 'good'; good.write_text('{"workspaces": ["a"]}')
good_reads = g.read_manifest(good) == ({'workspaces': ['a']}, None, [])
bun_form = root / 'bunform'; bun_form.write_text('{"workspaces": {"packages": ["p"]}}')
bun_reads = g.read_manifest(bun_form)[0] == {'workspaces': ['p']}
shapes = {}
malformed = root / 'malformed'; malformed.write_text('{not json'); shapes['no JSON'] = malformed
nonutf8 = root / 'nonutf8'; nonutf8.write_bytes(b'{"a": "\xff"}'); shapes['no UTF-8'] = nonutf8
denied = root / 'denied'; denied.write_text('{}'); denied.chmod(0); shapes['a permission denies'] = denied
folder = root / 'folder'; folder.mkdir(exist_ok=True); shapes['a directory'] = folder
dangling = root / 'dangling'
if not dangling.is_symlink():
    os.symlink('nowhere', dangling)
shapes['a dangling symlink'] = dangling
missing = root / 'missing'; shapes['a missing file'] = missing
# Valid JSON of the wrong shape is as unread as a broken file: a reason naming the path.
for name, text in (('a list', '[1]'), ('a number', '42'), ('a string', '"x"'),
                   ('workspaces not a list', '{"workspaces": "a"}'),
                   ('a workspace that is no string', '{"workspaces": [1]}'),
                   ('dependencies not an object', '{"dependencies": ["x"]}'),
                   ('a dependency spec that is no string', '{"dependencies": {"x": 1}}')):
    path = root / name.replace(' ', '_'); path.write_text(text); shapes[name] = path
reasons = named = raised = 0
for shape, path in shapes.items():
    try:
        value, trouble, warnings = g.read_manifest(path)
    except BaseException:
        raised += 1
        continue
    reasons += value is None and trouble is not None
    named += trouble is not None and trouble.startswith(str(path) + ':')
denied.chmod(0o644)

# The root is read exactly once, and its text comes back with its value, so the Bun timeout
# ratchet is handed the same bytes rather than reading the file again. A root this check cannot
# read gives exactly one reason naming it: the inventory's one UNKNOWN for the whole run.
opened = []
real_open = os.open
os.open = lambda path, *a, **k: (opened.append(str(path)), real_open(path, *a, **k))[1]
try:
    value, trouble, warnings, text = g.read_manifest_text(good)
    read_once = opened.count(str(good)) == 1 and value == {'workspaces': ['a']} and text == good.read_text()
    opened.clear()
    denied.chmod(0)
    v2, trouble2, w2, text2 = g.read_manifest_text(denied)
    one_reason = v2 is None and text2 is None and trouble2.startswith(str(denied) + ':') and opened.count(str(denied)) == 1
finally:
    os.open = real_open
    denied.chmod(0o644)
print(good_reads, bun_reads, len(shapes), reasons, named, raised, read_once, one_reason, sep='|')
INNER
) || status=$?
check "every package.json this check cannot read, parse or shape is a reason naming it, read once, none raises" \
  "$(is "$status:$out" '0:True|True|13|13|13|0|True|True')"

echo "case: one loader reads every manifest once by its real path, and every route is watched"
status=0
out=$(cd "$root" && PYTHONPATH="bazel/go:bazel:$script_dir/.." python3 - "$work/loader" <<'INNER'
import builtins
import io
import os
import sys
from collections import Counter
from pathlib import Path

import go_name_lists as g
from casecap import bun_timeouts
from casecap.bun_timeouts import head_texts, manifest_commands, workspace_exports

root = Path(sys.argv[1]); root.mkdir(parents=True, exist_ok=True)
os.chdir(root)
Path('package.json').write_text(
    '{"workspaces": ["good", "./good", "array", "denied", "broken", "gone", "scriptlist"]}')
for name in ('good', 'array', 'denied', 'broken', 'gone', 'scriptlist'):
    Path(name).mkdir(exist_ok=True)
Path('good/package.json').write_text('{"name": "good", "exports": {".": "./index.ts"},'
                                     ' "scripts": {"test": "bun test --timeout 5000"}}')
Path('array/package.json').write_text('[1, 2, 3]')
Path('denied/package.json').write_text('{"name": "denied"}')
Path('denied/package.json').chmod(0)
Path('broken/package.json').write_text('{not json')
Path('gone/package.json').unlink(missing_ok=True)
Path('scriptlist/package.json').write_text('{"name": "scripts-as-a-list", "scripts": ["bun test"]}')

# The counter watches every route to the file system this package can take, patched where the
# name lives rather than in one module: the built-in open, which io.open is, the system call
# os.open, and pathlib's own readers.
opened = []
real = {'open': builtins.open, 'os.open': os.open, 'read_text': Path.read_text,
        'read_bytes': Path.read_bytes, 'Path.open': Path.open}


def watch(name, call, of_path=lambda args: args[0]):
    def watched(*args, **kept):
        path = str(of_path(args))
        if path.endswith('package.json'):
            opened.append(os.path.relpath(os.path.realpath(path)))
        return call(*args, **kept)
    return watched


def watching():
    builtins.open = io.open = watch('open', real['open'])
    os.open = watch('os.open', real['os.open'])
    Path.read_text = watch('read_text', real['read_text'], lambda args: args[0])
    Path.read_bytes = watch('read_bytes', real['read_bytes'], lambda args: args[0])
    Path.open = watch('Path.open', real['Path.open'], lambda args: args[0])


def unwatching():
    builtins.open = io.open = real['open']
    os.open = real['os.open']
    Path.read_text, Path.read_bytes, Path.open = real['read_text'], real['read_bytes'], real['Path.open']


def run_consumers():
    """One run: the loader, then every consumer of a manifest, each taking what the loader read."""
    loader = g.Manifests()
    paths = loader.workspace_manifests('package.json')
    texts, rejected = loader.texts(), loader.rejected
    [loader.value(path) for path in paths]
    at_head = head_texts(set(paths), texts, rejected)
    return loader, paths, at_head, workspace_exports(at_head), list(manifest_commands(at_head))


watching()
try:
    loader, paths, at_head, exports, commands = run_consumers()
    from_base = workspace_exports({'array/package.json': '[1,2,3]'})
finally:
    unwatching()
counts = Counter(opened)
clean = all(count == 1 for count in counts.values())
alias_once = counts['good/package.json'] == 1

# The instrument proves itself: a consumer that opens a manifest directly, by the built-in open
# no earlier counter watched, must make the count rise and the property fail.
opened.clear()
plain_exports = bun_timeouts.workspace_exports


def bypassing(files):
    with open('good/package.json') as manifest:  # noqa: PTH123 - the injected bypass
        manifest.read()
    return plain_exports(files)


bun_timeouts.workspace_exports = bypassing
watching()
try:
    run_consumers()
    bun_timeouts.workspace_exports(at_head)
finally:
    unwatching()
    bun_timeouts.workspace_exports = plain_exports
    Path('denied/package.json').chmod(0o644)
caught = not all(count == 1 for count in Counter(opened).values())

reasons = {path: loader.reason(path) for path in loader.rejected}
print(clean, alias_once, len(counts),
      sorted(path.split('/')[0] for path in loader.rejected),
      all(reason.startswith(path + ':') for path, reason in reasons.items()),
      sorted(exports), sorted(command[0][0] for command in commands), from_base == {}, caught,
      sep='|')
INNER
) || status=$?
check "each manifest opens once whatever its spelling, each bad one is its reason, and an injected open is caught" \
  "$(is "$status:$out" "0:True|True|7|['array', 'broken', 'denied', 'gone', 'scriptlist']|True|['good']|['good/package.json']|True|True")"

echo "case: a base file this check cannot read, in bytes or in shape, is a reason, and the head still reports"
status=0
out=$(cd "$root" && PYTHONPATH="bazel/go:bazel:$script_dir/.." python3 - <<'INNER'
import os
import subprocess
import sys
import tempfile

from casecap.bun_timeouts import git_files, manifest_commands, shaped_manifests, workspace_exports

# A change base nobody can fix: one manifest of it is unreadable in each way, and the head's good
# manifest must still give its command and its exports.
head = {'good/package.json': '{"name": "good", "exports": {".": "./index.ts"},'
                             ' "scripts": {"test": "bun test --timeout 5000"}}'}
base = {'good/package.json': head['good/package.json'],
        'scriptlist/package.json': '{"name": "s", "scripts": ["bun test"]}',
        'array/package.json': '[1, 2, 3]',
        'broken/package.json': '{not json',
        'numeric/package.json': '{"name": 7, "exports": {".": "./i.ts"}}',
        'exportkey/package.json': '{"name": "e", "exports": {"7": 1}}',  # exports is not a shape the rule judges: read
        'notes.txt': 'not a manifest'}
problems = []
kept_head = shaped_manifests(head, problems, '')
kept_base = shaped_manifests(base, problems, 'deadbeef:')
missing_costs_nothing = not any('gone/package.json' in problem for problem in problems)
shaped = len(problems)
named = all(problem.startswith('deadbeef:') for problem in problems)

# Bytes of the base that are no UTF-8 text: read by the same path as the head's, a reason naming
# that path, with the other files of the same read still given back.
store = tempfile.mkdtemp()
run = lambda *words: subprocess.run(words, cwd=store, check=True, capture_output=True)
run('git', 'init', '-q', '-b', 'main')
run('git', 'config', 'user.email', 'inventory@example.com')
run('git', 'config', 'user.name', 'inventory')
os.makedirs(os.path.join(store, 'bytes'), exist_ok=True)
with open(os.path.join(store, 'bytes', 'package.json'), 'wb') as manifest:
    manifest.write(b'{"name": "\xff\xfe"}')
with open(os.path.join(store, 'good.json'), 'w') as good:
    good.write('{}')
run('git', 'add', '-A')
run('git', 'commit', '-qm', 'base')
here = os.getcwd()
os.chdir(store)
try:
    byte_problems = []
    read = git_files('HEAD', {'bytes/package.json', 'good.json'}, byte_problems)
finally:
    os.chdir(here)
bytes_reason = (len(byte_problems) == 1 and byte_problems[0].startswith('HEAD:bytes/package.json:')
                and 'no UTF-8 text' in byte_problems[0])
others_stand = sorted(read) == ['good.json']

commands = sorted(command[0][0] for command in manifest_commands({**kept_head, **kept_base}))
print(sorted(kept_base), shaped, named, missing_costs_nothing, bytes_reason, others_stand,
      commands, sorted(workspace_exports(kept_head)), sep='|')
INNER
) || status=$?
check "each unreadable base file is a reason naming it, and the head's command and exports stand" \
  "$(is "$status:$out" "0:['exportkey/package.json', 'good/package.json', 'notes.txt']|4|True|True|True|True|['good/package.json']|['good']")"

echo "case: a null is no shape: every field the rule constrains refuses one, on the head and in the base"
status=0
out=$(cd "$root" && PYTHONPATH="bazel/go:bazel:$script_dir/..:$script_dir/../.." python3 - "$work/nulls" <<'INNER'
import json
import os
import sys
from pathlib import Path

import go_name_lists as g
from bazel_patterns import MANIFEST_FIELDS, MANIFEST_NAMES
from casecap.bun_timeouts import command_words, manifest_commands, shaped_manifests, workspace_exports

root = Path(sys.argv[1]); root.mkdir(parents=True, exist_ok=True)
os.chdir(root)
# Bun and Node read a null as an exports target: a blocked subpath, or a fallback it skips. It
# is no shape anywhere else, so the fields this case drives are every constrained field but that.
fields = (*MANIFEST_FIELDS, *MANIFEST_NAMES, 'workspaces')
good = '{"name": "good", "exports": {".": "./index.ts"}, "scripts": {"test": "bun test --timeout 5000"}}'

# The head: a manifest whose field is null, one field at a time, each read by the loader.
head_reasons, head_taken = [], []
for field in fields:
    where = Path(f'head-{field}')
    where.mkdir(exist_ok=True)
    (where / 'package.json').write_text(json.dumps({'name': 'p', field: None}))
    value, trouble, _warnings = g.read_manifest(where / 'package.json')
    if value is None and trouble.startswith(f'head-{field}/package.json:') and 'null' in trouble:
        head_reasons.append(field)
    else:
        head_taken.append(field)

# The change base: the same nulls, read by the same rule, with a good manifest beside them.
base = {'good/package.json': good}
base.update({f'base-{field}/package.json': json.dumps({'name': 'p', field: None}) for field in fields})
problems = []
kept = shaped_manifests(base, problems, 'deadbeef:')
base_reasons = sorted(problem.split(':', 2)[1].split('/')[0].removeprefix('base-')
                      for problem in problems)
named = all(problem.startswith('deadbeef:base-') and 'null' in problem for problem in problems)

# A null manifest, and the one reader that takes a manifest's text by itself.
null_manifest = g.read_manifest_text.__doc__ is not None and shaped_manifests(
    {'null/package.json': 'null'}, [], 'deadbeef:') == {}
try:
    command_words(['bun', 'run', 'test'], '{"scripts": null}')
    words_raised = 'took it'
except ValueError:
    words_raised = 'a reason'
except Exception as error:  # noqa: BLE001 - a raise of another kind is the fault this case finds
    words_raised = f'raised {type(error).__name__}'

# The other direction: the exports Bun resolves are read, and their findings report. A blocked
# subpath, a blocked condition and a fallback array are each a manifest this check takes.
honoured = {
    'a blocked subpath': '{"name": "blocked", "exports": {".": "./i.ts", "./x": null},'
                         ' "scripts": {"test": "bun test --timeout 4000"}}',
    'a blocked condition': '{"name": "cond", "exports": {".": {"bun": null, "default": "./i.ts"}}}',
    'a fallback array': '{"name": "fall", "exports": {".": [null, "./i.ts"]}}',
    'no exports at all': '{"name": "none", "exports": null}',
}
taken, honoured_problems = {}, []
for which, text in honoured.items():
    where = Path(f'honoured-{len(taken)}')
    where.mkdir(exist_ok=True)
    (where / 'package.json').write_text(text)
    taken[which] = g.read_manifest(where / 'package.json')[0] is not None
honoured_files = {f'blocked/package.json': honoured['a blocked subpath']}
kept_honoured = shaped_manifests(honoured_files, honoured_problems, 'deadbeef:')
blocked_reports = (sorted(command[0][0] for command in manifest_commands(kept_honoured))
                   == ['blocked/package.json']
                   and sorted(workspace_exports(kept_honoured)) == ['blocked']
                   and not honoured_problems)

print(sorted(head_reasons) == sorted(fields), head_taken,
      base_reasons == sorted(fields), named, null_manifest, words_raised,
      sorted(command[0][0] for command in manifest_commands(kept)),
      sorted(workspace_exports(kept)),
      all(taken.values()), sorted(which for which, read in taken.items() if not read),
      blocked_reports, sep='|')
INNER
) || status=$?
check "a null is refused where Bun refuses it and read where Bun reads it, with the findings of both" \
  "$(is "$status:$out" "0:True|[]|True|True|True|a reason|['good/package.json']|['good']|True|[]|True")"

echo "case: exports of any shape never refuse the manifest or raise, and its other findings report"
status=0
out=$(cd "$root" && PYTHONPATH="bazel/go:bazel:$script_dir/..:$script_dir/../.." python3 - <<'INNER'
import os
import tempfile
_root = tempfile.mkdtemp()
os.chdir(_root)
os.makedirs('pkg', exist_ok=True)


def _write(text):
    with open('pkg/package.json', 'w') as manifest:
        manifest.write(text)
    return 'pkg/package.json'


import json
import random
import sys

import go_name_lists as g
from casecap import bun_timeouts
from casecap.bun_timeouts import export_target, manifest_commands, shaped_manifests, workspace_exports

seed = 6759
random.seed(seed)


def value(depth):
    """An arbitrary JSON value, every type in every position, to a bounded depth."""
    kinds = ['null', 'bool', 'int', 'float', 'str', 'dotstr']
    if depth > 0:
        kinds += ['list', 'dict']
    kind = random.choice(kinds)
    if kind == 'null':
        return None
    if kind == 'bool':
        return random.choice([True, False])
    if kind == 'int':
        return random.randint(-5, 5)
    if kind == 'float':
        return random.random()
    if kind == 'str':
        return random.choice(['x', 'bun', 'import', 'default', 'types', './', 'a/b'])
    if kind == 'dotstr':
        return './' + random.choice(['index.ts', 'a.js', 'src/x.ts'])
    if kind == 'list':
        return [value(depth - 1) for _ in range(random.randint(0, 4))]
    keys = random.sample(['.', './x', 'bun', 'import', 'default', 'types', 'node', '7', ''], random.randint(0, 4))
    return {key: value(depth - 1) for key in keys}


# Named members: r33's nested null, and r34's two inputs (a legal boolean arm, and deep nesting).
named = [
    {'.': './i.ts', './x': None},
    {'.': {'bun': './i.ts', 'types': True}},
    # r35: the manifest declares default before bun, and the runtime takes the first that
    # matches, so a reader with a preference of its own reads the wrong file.
    {'.': {'default': './runtime.ts', 'bun': './other.ts'}},
    # r36: pinned Bun activates node, so a node branch before default is the file it reads.
    {'.': {'node': './node.ts', 'default': './d.ts'}},
    # r36: only module-sync, which Bun does not activate, so the reader finds no usable target.
    {'.': {'module-sync': './m.ts'}},
    # r37: node is active and its value is null, which Bun reads as a block, not a miss: the
    # export resolves to nothing, not to the later default.
    {'.': {'node': None, 'default': './d.ts'}},
    # r38: a nested condition object misses, so Bun falls through to the outer default.
    {'.': {'bun': {'types': './t.ts'}, 'default': './d.ts'}},
    # r38: an empty array blocks, as Bun's resolver does.
    {'.': []},
]
deep = './i.ts'
for _ in range(9000):
    deep = [deep]
named.append({'.': deep})
exports_values = named + [value(random.randint(0, 6)) for _ in range(1000)]

raised = refused_over_exports = lost = 0
for exports in exports_values:
    # The manifest's own field, a scripts command, must report whatever its exports hold.
    manifest = {'name': 'pkg', 'scripts': {'test': 'bun test --timeout 5000'}, 'exports': exports}
    text = json.dumps(manifest)
    try:
        value_head, trouble, _warnings = g.read_manifest(_write(text))
    except Exception:  # noqa: BLE001 - any raise is the fault this property finds
        raised += 1
        continue
    if value_head is None:
        refused_over_exports += 1
        continue
    # The consumers walk it without raising, and the scripts command still reports.
    try:
        problems = []
        kept = shaped_manifests({'pkg/package.json': text}, problems, 'deadbeef:')
        commands = list(manifest_commands(kept))
        workspace_exports(kept)
        export_target(exports)
    except Exception:  # noqa: BLE001
        raised += 1
        continue
    if problems or not commands:
        lost += 1
# Order, against what the runtime resolves: the first condition the manifest declares that the
# reader matches, never a preference of this reader's own.
order = [
    ("default before bun", {'default': './runtime.ts', 'bun': './other.ts'}, './runtime.ts'),
    ("bun before default", {'bun': './other.ts', 'default': './runtime.ts'}, './other.ts'),
    # Bun's active set, read from Bun 1.4.5: node and node-addons are in, module-sync and require out.
    ("node is active, so a node branch before default wins",
     {'node': './node.ts', 'default': './d.ts'}, './node.ts'),
    ("node-addons is active", {'node-addons': './na.ts', 'default': './d.ts'}, './na.ts'),
    ("module-sync is not active, so only it finds no target", {'module-sync': './m.ts'}, None),
    # r38: a nested condition object that misses keeps the outer default; an empty array blocks.
    ("a nested miss keeps the outer default", {'bun': {'types': './t.ts'}, 'default': './d.ts'}, './d.ts'),
    ("an empty array blocks", [], None),
    ("an empty array inside an array blocks", [[], './x.ts'], None),
    ("require is not active, so the reader falls to default",
     {'require': './r.ts', 'default': './d.ts'}, './d.ts'),
    # Bun reads a matched key whose value is null as an explicit block, not a miss: it resolves
    # to nothing and does not fall through. Read from Bun 1.4.5 on this box.
    ("a node null blocks, not falls through to default",
     {'node': None, 'default': './d.ts'}, None),
    ("an inactive key that is null falls through", {'types': None, 'default': './d.ts'}, './d.ts'),
    ("a fallback array stops at a null", [None, './second.ts'], None),
    ("a fallback array goes on past an object with no active key",
     [{'types': './t.ts'}, './second.ts'], './second.ts'),
    ("a fallback array of non-null first takes it", ['./first.ts', './second.ts'], './first.ts'),
    ("nested: the declared order inside a fallback",
     [{'default': './runtime.ts', 'bun': './other.ts'}], './runtime.ts'),
]
# The mutation this case refuses: a walk that falls through a matched null to a later target.
def fall_through(value, conditions=bun_timeouts.BUN_CONDITIONS):
    stack = [value]
    while stack:
        current = stack.pop(0)
        if isinstance(current, str):
            if current.startswith('./'):
                return current
        elif isinstance(current, dict):
            stack[0:0] = [held for name, held in current.items()
                          if isinstance(name, str) and (name == 'default' or name in conditions)]
        elif isinstance(current, list):
            stack[0:0] = current
    return None
mutation_blocked = fall_through({'node': None, 'default': './d.ts'}) == './d.ts'
in_order = [which for which, exports, want in order if export_target(exports) != want]
print(len(exports_values), raised, refused_over_exports, lost, in_order, mutation_blocked, sep='|')
INNER
) || status=$?
check "over 1009 exports values of every shape resolve as Bun does, and a matched null blocks not falls through" \
  "$(is "$status:$out" '0:1009|0|0|0|[]|True')"

echo "case: two group files read end to end, framed as the inventory reads them, with a NUL in one file's bytes"
printf 'GROUPS = [\n    "TestGoneCarried",\n]\nX = "a\000b" + unread\n' > "$root/$dir/test_groups.bzl"
other=packages/daemon/internal/other
mkdir -p "$root/$other"
printf 'GROUPS = [\n    "TestGoneOther",\n]\n' > "$root/$other/test_groups.bzl"
defaults
graph "$work/carried.jsonl"
status=0
(cd "$root" && BAZEL="$work/bazel" STUB_LOG="$work/carried.log" STUB_QUERY="$work/carried.jsonl" \
  PYTHONPATH=bazel/go PYTHONDONTWRITEBYTECODE=1 python3 "$work/check.py" --findings "$work/carried-records" \
  > "$work/carried-printed") || status=$?
check "the checker fails on the two group files" "$(is "$status" 1)"
out=$(cd "$root" && PYTHONPATH=bazel/go python3 - "$work/carried-records" "$work/carried-printed" <<'INNER'
import sys
from pathlib import Path

from go_name_lists import field, read_findings

read = read_findings(sys.argv[1])
printed = Path(sys.argv[2]).read_bytes().decode(errors='surrogateescape')
print(len(read),
      sum('TestGoneCarried' in problem for problem in read),
      sum('TestGoneOther' in problem for problem in read),
      all(problem in printed for problem in read),
      any(chr(0) in field(problem) for problem in read), sep='|')
INNER
)
check "both files name their missing test, the records match what was printed, and no field holds a NUL" \
  "$(is "$out" '3|1|1|True|False')"
rm -rf "$root/$dir/test_groups.bzl" "${root:?}/$other"

echo "case: the wrapped targets' lists pass, each wrapper read as its inner under its own label"
defaults
extra=
run_check pass
check "exits 0" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"
check "asks one query, of every rule" "$(is "$(cat "$work/pass.log")" '//...')"

echo "case: a rig's test, a test outside //packages and //tools and no Go test class are no targets"
defaults
ghost=(go_test auto - "$pkg:all_files" -test.run '^(TestGhostTarget)$$')
extra="$(RULE_BINARIES="$pkg:daemon_rig_test" rule "$pkg:daemon_rig" rig_binaries - - -)
$(rule "$pkg:daemon_rig_test" "${ghost[@]}")
$(rule //docs/research:ghost_test "${ghost[@]}")
$(rule "$pkg:daemon_py_test" py_test - - "$pkg:all_files" -test.run '^(TestGhostTarget)$$')
"
run_check outside
check "exits 0" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"
extra="$(rule "$pkg:daemon_rig_test" "${ghost[@]}")
"
run_check rig_alone
check "the rig's test without its collector is a target, which fails naming it" \
  "$(contains "$out" "^$pkg:daemon_rig_test: its -test.run names TestGhostTarget")"
extra=

echo "case: a service test a rig collector holds takes its runner out with it"
defaults
rig_service() {
  RULE_BINARIES="$pkg:daemon_rig_service_test" rule "$pkg:daemon_rig" rig_binaries - - -
  RULE_TEST="$pkg:daemon_rig_service_test_run" rule "$pkg:daemon_rig_service_test" service_test - manual \
    "$pkg:daemon_rig_service_test_inner"
  rule "$pkg:$1" sh_test - "manual,ci-service-inner" "$pkg:daemon_rig_service_test_inner"
  rule "$pkg:daemon_rig_service_test_inner" go_test auto "ci-inner,manual" "$pkg:all_files"
}
extra="$(rig_service daemon_rig_service_test_run)"$'\n'
run_check rig_service
check "exits 0" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"
extra="$(rig_service daemon_rig_other_run)"$'\n'
run_check rig_service_control
check "the control: exits 1 with a runner the held service test does not name" "$(is "$status" 1)"
check "the control names that runner as a wrapper that hides what it passes its inner" \
  "$(contains "$out" "^$pkg:daemon_rig_other_run: its data holds the inner test $pkg:daemon_rig_service_test_inner, and its args name it in no \$(rootpath ...) and its env in no LEGION_WRAPPED_TEST")"
check "the control names nothing else" "$(is "$(grep -c . <<<"$out")" 1)"
extra=

echo "case: with --rules naming a file of the graph, the check asks Bazel nothing"
status=0
out=$(BAZEL="$work/bazel" STUB_LOG="$work/shared.log" STUB_QUERY="$work/none.jsonl" \
  check_names --rules "$work/pass.jsonl" 2>&1) || status=$?
check "exits 0" "$(is "$status" 0)"
check "asks no query" "$(is "$([ -e "$work/shared.log" ] && echo asked || echo none)" none)"

echo "case: a failed query fails the check"
status=0
out=$(BAZEL="$work/bazel" STUB_LOG="$work/failed.log" STUB_QUERY="$work/pass.jsonl" \
  STUB_FAIL="no such package" check_names 2>&1) || status=$?
check "exits 1" "$(is "$status" 1)"
check "names the query and Bazel's error" "$(contains "$out" "^go_name_lists.py: bazel query //... failed: ERROR: no such package")"

fi

if [[ $group == all || $group == coverage ]]; then

echo "case: a failed Go discovery fails build-tag coverage before producing flags"
python_bin=$(python3 -I -c 'import sys; print(sys.executable)')
mkdir -p "$work/refusing-go"
cat > "$work/refusing-go/go" <<'SH'
#!/bin/sh
printf 'refusing-go: %s\n' "$*" >&2
exit 7
SH
chmod +x "$work/refusing-go/go"
status=0
out=$(PATH="$work/refusing-go:$PATH" "$python_bin" "$script_dir/go_build_tags.py" \
  "$root/packages/daemon" darwin arm64 2>"$work/refusing-go.err") || status=$?
check "the helper refuses the failed discovery" "$(is "$status" 1)"
check "the failure produces no build-tag flags" "$(is "$out" "")"
expected="refusing-go: tool dist list
go_build_tags.py: in $root/packages/daemon, go tool dist list ... exited 7; its standard error is above"
check "Go's diagnostic precedes the helper's explanation" "$(is "$(cat "$work/refusing-go.err")" "$expected")"

echo "case: rule 2 fails naming a plugin-pack test the plugin-pack wrapper does not run"
defaults
pack_run='^(TestPackOne)$$'
run_check pack
check "exits 1" "$(is "$status" 1)"
check "names the test and the wrapper's public label" \
  "$(contains "$out" "^$dir/agentmodels_omp_test.go declares TestPackTwo, which $pkg:daemon_plugin_pack_test does not name")"
pack_run='^TestPackOne$$/^one$$|^TestPackTwo$$'
run_check pack_subtest
check "a plugin-pack part naming only a subtest fails rule 2: exits 1" "$(is "$status" 1)"
check "names the test not run whole" \
  "$(contains "$out" "^$dir/agentmodels_omp_test.go declares TestPackOne, which $pkg:daemon_plugin_pack_test does not name")"

echo "case: rule 4 fails naming a test the race wrapper skips that no part runs"
defaults
skip='^(TestA|TestB|TestPackOne|TestPackTwo)$$'
run_check skip
check "exits 1" "$(is "$status" 1)"
check "names the skipped test no part runs" \
  "$(contains "$out" "^$pkg:daemon_test: its -test.skip takes TestB, which no other Go test target of $dir runs by its -test.run without skipping it")"
check "names no other test" "$(is "$(grep -c . <<<"$out")" 1)"

echo "case: a skipped test run by the model command is covered"
cat > "$root/tests/models/manifest.json" <<'JSON'
{"schema":1,"models":[{"id":"fixture","kind":"quint","properties":[{"name":"modelAgrees","kind":"hold","go_test":"replay"}],"go_tests":[{"name":"replay","module":"packages/daemon","package":"./internal/daemon","run":"^TestB$"}],"depths":{"ci":{"legs":[{"name":"quint","stages":["typecheck"]},{"name":"go-tests","stages":["go-tests"]}]}}}]}
JSON
defaults
skip='^(TestA|TestB|TestPackOne|TestPackTwo)$$'
run_check model_covered
check "exits 0 when the model's CI leg runs TestB" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"

echo "case: a model's test list must not name a nonexistent test"
cat > "$root/tests/models/manifest.json" <<'JSON'
{"schema":1,"models":[{"id":"fixture","kind":"quint","properties":[{"name":"modelAgrees","kind":"hold","go_test":"replay"}],"go_tests":[{"name":"replay","module":"packages/daemon","package":"./internal/daemon","run":"^(TestB|TestGhost)$"}],"depths":{"ci":{"legs":[{"name":"quint","stages":["typecheck"]},{"name":"go-tests","stages":["go-tests"]}]}}}]}
JSON
run_check model_missing
check "exits 1" "$(is "$status" 1)"
check "names the nonexistent test and the manifest" "$(contains "$out" "tests/models/manifest.json.*TestGhost")"

echo "case: a model test selected only at deep does not cover a CI skip"
cat > "$root/tests/models/manifest.json" <<'JSON'
{"schema":1,"models":[{"id":"fixture","kind":"quint","properties":[{"name":"modelAgrees","kind":"hold","go_test":"replay","depths":["deep"]}],"go_tests":[{"name":"replay","module":"packages/daemon","package":"./internal/daemon","run":"^TestB$"}],"depths":{"ci":{},"deep":{}}}]}
JSON
run_check model_deep_only
check "exits 1" "$(is "$status" 1)"
check "names TestB as uncovered" "$(contains "$out" "^$pkg:daemon_test: its -test.skip takes TestB")"
printf '{"schema":1,"models":[]}\n' > "$root/tests/models/manifest.json"

echo "case: a model test covers only what its selector names"
cat > "$root/tests/models/manifest.json" <<'JSON'
{"schema":1,"models":[{"id":"fixture","kind":"quint","properties":[{"name":"modelAgrees","kind":"hold","go_test":"replay"}],"go_tests":[{"name":"replay","module":"packages/daemon","package":"./internal/daemon","run":"^TestA$/^one$"}],"depths":{"ci":{"legs":[{"name":"quint","stages":["typecheck"]},{"name":"go-tests","stages":["go-tests"]}]}}}]}
JSON
defaults
group1_run='^TestB$$'
skip='^(TestPackOne|TestPackTwo|TestB)$$|^TestA$$/^two$$'
run_check model_subtest_mismatch
check "a model running TestA/one does not cover a skip of TestA/two: exits 1" "$(is "$status" 1)"
check "names the uncovered subtest" "$(contains "$out" "^$pkg:daemon_test: its -test.skip takes TestA/two")"
skip='^(TestPackOne|TestPackTwo|TestB)$$|^TestA$$/^one$$'
run_check model_subtest_match
check "a model running TestA/one covers a skip of TestA/one: exits 0" "$(is "$status:$out" '0:')"
skip='^(TestA|TestB|TestPackOne|TestPackTwo)$$'
run_check model_subtest_whole
check "a model running TestA/one does not cover a whole-test skip of TestA: exits 1" "$(is "$status" 1)"
check "names the uncovered whole test" "$(contains "$out" "^$pkg:daemon_test: its -test.skip takes TestA,")"
cat > "$root/tests/models/manifest.json" <<'JSON'
{"schema":1,"models":[{"id":"fixture","kind":"quint","properties":[{"name":"modelAgrees","kind":"hold","go_test":"replay"}],"go_tests":[{"name":"replay","module":"packages/daemon","package":"./internal/daemon","run":"^TestA$"}],"depths":{"ci":{"legs":[{"name":"quint","stages":["typecheck"]},{"name":"go-tests","stages":["go-tests"]}]}}}]}
JSON
skip='^(TestPackOne|TestPackTwo|TestB)$$|^TestA$$/^two$$'
run_check model_whole_covers_subtest
check "a model running all of TestA covers a subtest skip: exits 0" "$(is "$status:$out" '0:')"
printf '{"schema":1,"models":[]}\n' > "$root/tests/models/manifest.json"

echo "case: rule 4 holds a skip to a single covering route and excludes race coverage for !race tests"
defaults
group1_run='^TestA$$/^one$$'
extra="$(part daemon_group2_test on '^TestA$$/^two$$')"$'\n'
run_check whole_skip_split_subtests
check "subtest parts do not cover a whole-test skip: exits 1" "$(is "$status" 1)"
check "names the uncovered whole-test skip" "$(contains "$out" "^$pkg:daemon_test: its -test.skip takes TestA,")"
check "names no other finding" "$(is "$(grep -c . <<<"$out")" 1)"
defaults
group1_run='^TestA$$'
group1_skip='^TestA$$/^one$$'
extra="$(part daemon_group2_test auto '^TestA$$' -test.skip '^TestA$$/^one$$')"$'\n'
run_check both_skip_subtest
check "race and plain parts that each skip TestA/one leave it uncovered: exits 1" "$(is "$status" 1)"
check "names both parts' uncovered skips" "$(is "$(grep -c 'its -test.skip takes TestA/one' <<<"$out")" 2)"
extra="$(part daemon_group2_test auto '^TestA$$' -test.skip '^TestA$$/^(one|two)$$')"$'\n'
run_check both_skip_list
check "with a list skip on the second part, only the shared TestA/one fails: exits 1" "$(is "$status" 1)"
check "names TestA/one on both parts and not TestA/two" \
  "$(is "$(grep -c 'takes TestA/one' <<<"$out"):$(grep -c 'takes TestA/two' <<<"$out")" '2:0')"
defaults
skip='^(TestPackOne|TestPackTwo)$$|^TestA$$/^(one|two)$$'
group1_run='^TestA$$/^(one|two)$$'
run_check subtest_list_same
check "matching subtest lists pass" "$(is "$status:$out" '0:')"
group1_run='^TestA$$/^one$$'
extra="$(part daemon_group2_test on '^TestA$$/^two$$')"$'\n'
run_check subtest_list_split
check "two parts covering a subtest skip list pass" "$(is "$status:$out" '0:')"
extra=
run_check subtest_list_missing
check "an uncovered alternative of a subtest skip list fails: exits 1" "$(is "$status" 1)"
check "names only the uncovered subtest" \
  "$(is "$(grep -c . <<<"$out"):$(contains "$out" "^$pkg:daemon_test: its -test.skip takes TestA/two")" '1:true')"
defaults
skip='^(TestPackOne|TestPackTwo)$$|^TestA$$/^one$$'
group1_run='^TestA$$/^one$$/^deep$$'
run_check deeper_route_no_cover
check "a deeper subtest route does not cover a shallower skip: exits 1" "$(is "$status" 1)"
check "names the uncovered shallower skip" "$(contains "$out" "^$pkg:daemon_test: its -test.skip takes TestA/one")"
defaults
skip='^(TestPackOne|TestPackTwo)$$|^TestA$$/^one$$|^TestA$$/^two$$|^TestA$$/^three$$'
group1_run='^TestA$$/^one$$'
group1_skip='^TestA$$/^two$$'
extra="$(part daemon_group2_test on '^TestA$$/^three$$')"$'\n'
run_check sibling_route_no_cover
check "a sibling part running TestA/three does not cover a skip of TestA/two: exits 1" "$(is "$status" 1)"
check "names both skips of TestA/two" "$(is "$(grep -c 'takes TestA/two' <<<"$out")" 2)"
defaults
group1_run='^TestA$$'
group1_skip='^TestA$$/^two$$'
extra=
run_check own_route_no_cover
check "a part cannot cover its own subtest skip: exits 1" "$(is "$status" 1)"
check "names only the part's own uncovered subtest skip" \
  "$(is "$(grep -c . <<<"$out"):$(contains "$out" "^$pkg:daemon_group1_test: its -test.skip takes TestA/two")" '1:true')"

echo "case: rule 4 counts a part's run of a name its own -test.skip takes as no run"
defaults
skip='^(TestA|TestB|TestPackOne|TestPackTwo)$$'
group1_run='^(TestA|TestB)$$'
run_check run_skip_control
check "the control: exits 0 while the part runs TestB and does not skip it" "$(is "$status" 0)"
check "the control says nothing" "$(is "$out" "")"
group1_skip='^(TestB)$$'
run_check run_skip
check "exits 1 once the part skips TestB too" "$(is "$status" 1)"
check "names daemon_test's skip of TestB, which the part's run no longer covers" \
  "$(contains "$out" "^$pkg:daemon_test: its -test.skip takes TestB, which no other Go test target of $dir runs by its -test.run without skipping it")"
check "names the part's own skip of TestB, which no other target runs" \
  "$(contains "$out" "^$pkg:daemon_group1_test: its -test.skip takes TestB, which no other Go test target of $dir runs")"
check "names no other test" "$(is "$(grep -c . <<<"$out")" 2)"

echo "case: rule 3 fails naming a !race test once no plain target runs it"
defaults
norace_race=on
run_check norace
check "exits 1" "$(is "$status" 1)"
check "names the test and the race builds of its package; the tagged wrapper covers none of it" \
  "$(contains "$out" "^$pkg: TestPlainOnly runs only in a plain build (\`//go:build !race\`, or its body reads raceEnabled), the race build of $pkg:daemon_group1_test, $pkg:daemon_norace_test, $pkg:daemon_test runs the package, and no plain target runs it")"
check "rule 5 reads no second run of the !race test in the race builds, which compile none of it" \
  "$(is "$(grep -c . <<<"$out")" 1)"
defaults
norace_run='^TestPlainOnly$$/^one$$'
run_check norace_subtest
check "a plain part running only one subtest fails rule 3: exits 1" "$(is "$status" 1)"
check "names the !race test not run whole" "$(contains "$out" "^$pkg: TestPlainOnly runs only in a plain build")"
defaults
norace_skip='^TestPlainOnly$$/^one$$'
extra="$(part daemon_race_plain_sub_test on '^TestPlainOnly$$/^one$$')"$'\n'
run_check norace_skip_race_only
check "a race part does not cover a plain part's skip of a !race subtest: exits 1" "$(is "$status" 1)"
check "names the uncovered !race subtest skip" \
  "$(contains "$out" "^$pkg:daemon_norace_test: its -test.skip takes TestPlainOnly/one")"
extra="$(part daemon_plain_sub_test auto '^TestPlainOnly$$/^one$$')"$'\n'
run_check norace_skip_plain_cover
check "a plain part covers the !race subtest skip: exits 0" "$(is "$status:$out" '0:')"
extra=

for constraint in '!race && testhooks' 'linux && !race && testhooks'; do
  echo "case: $constraint declares a test that only its plain testhooks part covers"
  printf '//go:build %s\n\npackage daemon\n\nimport "testing"\n\nfunc TestTesthooksPlainOnly(t *testing.T) {}\n' \
    "$constraint" > "$root/$dir/testhooks_plain_test.go"
  status=0
  out=$(cd "$root" && PYTHONPATH=bazel/go PYTHONDONTWRITEBYTECODE=1 python3 - "$dir/testhooks_plain_test.go" <<'PY'
from pathlib import Path
import sys

from go_name_lists import race_impossible_tests_of

print(",".join(sorted(race_impossible_tests_of(Path(sys.argv[1])))))
PY
  ) || status=$?
  check "the parser returns the declared test name for $constraint" "$(is "$status:$out" '0:TestTesthooksPlainOnly')"

  defaults
  extra="$(RULE_GOTAGS=testhooks part daemon_testhooks_test auto '^(TestTesthooksPlainOnly)$$')"$'\n'
  run_check testhooks_plain
  check "$constraint exits 0 with one plain testhooks part" "$(is "$status" 0)"
  check "$constraint says nothing with its plain coverage" "$(is "$out" "")"

  extra="$(RULE_GOTAGS=testhooks part daemon_testhooks_test on '^(TestTesthooksPlainOnly)$$')"$'\n'
  run_check testhooks_race
  check "$constraint exits 1 when its only runner is a race build" "$(is "$status" 1)"
  check "$constraint names the test with missing plain coverage" \
    "$(contains "$out" "^$pkg: TestTesthooksPlainOnly runs only in a plain build .*no plain target runs it")"

  extra=
  run_check testhooks_missing
  check "$constraint exits 1 when its runner is removed" "$(is "$status" 1)"
  check "$constraint still names the test with missing plain coverage" \
    "$(contains "$out" "^$pkg: TestTesthooksPlainOnly runs only in a plain build .*no plain target runs it")"
done
rm "$root/$dir/testhooks_plain_test.go"

for constraint in 'race && testhooks' '!race || testhooks'; do
  echo "case: $constraint remains an unsupported race constraint"
  printf '//go:build %s\n\npackage daemon\n\nimport "testing"\n\nfunc TestUnsupportedRaceForm(t *testing.T) {}\n' \
    "$constraint" > "$root/$dir/unsupported_race_test.go"
  defaults
  run_check unsupported_race
  check "$constraint exits 1" "$(is "$status" 1)"
  check "$constraint refuses the fixture and names its unsupported race form" \
    "$(contains "$out" "^$dir/unsupported_race_test.go: \`//go:build $constraint\` names race in a form this check does not read")"
done
rm "$root/$dir/unsupported_race_test.go"

fi

if [[ $group == all || $group == wrappers ]]; then

echo "case: a wrapper whose args name its inner in no \$(rootpath) fails by name"
defaults
pack_inner=bazel-bin/daemon_plugin_pack_test_inner
run_check unnamed
check "exits 1" "$(is "$status" 1)"
check "names the wrapper and its inner" \
  "$(contains "$out" "^$pkg:daemon_plugin_pack_test: its data holds the inner test $pkg:daemon_plugin_pack_test_inner, and its args name it in no \$(rootpath ...)")"

echo "case: a with_tools_test's args are read as what it passes the inner its env names"
defaults
tools_run='^(TestA|TestGone)$$'
run_check tools_run
check "exits 1" "$(is "$status" 1)"
check "names the name under the wrapper's public label" \
  "$(contains "$out" "^$pkg:daemon_tools_test: its -test.run names TestGone, which no _test.go file of $dir")"

echo "case: a with_tools_test whose env names no inner it holds fails by name"
defaults
tools_inner='$(rlocationpath //bazel/tools:with-tools.sh)'
run_check tools_unnamed
check "exits 1" "$(is "$status" 1)"
check "names the wrapper, its inner and both forms" \
  "$(contains "$out" "^$pkg:daemon_tools_test: its data holds the inner test $pkg:daemon_tools_test_inner, and its args name it in no \$(rootpath ...) and its env in no LEGION_WRAPPED_TEST")"

echo "case: an untimed service wrapper's list is checked under the public label"
defaults
service_run='^(TestGone)$$'
run_check service_run
check "exits 1" "$(is "$status" 1)"
check "names the public service target" \
  "$(contains "$out" "^$pkg:daemon_service_test: its -test.run names TestGone, which no _test.go file of $dir")"
check "does not name its internal run" "$(is "$(contains "$out" "daemon_service_test_run:")" false)"

echo "case: a timed service wrapper's list is checked under the public label"
defaults
timed_run='^(TestGone)$$'
run_check timed_run
check "exits 1" "$(is "$status" 1)"
check "names the public timed target" \
  "$(contains "$out" "^$pkg:daemon_timed_test: its -test.run names TestGone, which no _test.go file of $dir")"
check "does not name its internal service or run" "$(is "$(contains "$out" 'daemon_timed_test_(service|run):')" false)"

echo "case: a service wrapper whose test does not name its runner fails"
defaults
service_runner="$pkg:missing_runner"
run_check service_missing_runner
check "exits 1" "$(is "$status" 1)"
check "names the broken public chain" \
  "$(contains "$out" "^$pkg:daemon_service_test:.*service.*runner")"

echo "case: a tagged service wrapper must name its inner in its arguments"
defaults
tagged_inner='not-a-label'
run_check service_tagged_unnamed
check "exits 1" "$(is "$status" 1)"
check "names the public target" \
  "$(contains "$out" "^$pkg:daemon_tagged_service_test: its service wrapper arguments do not name the inner Go test")"

echo "case: a plain go_test's and a service test's args are tokenized as a wrapper's are"
defaults
norace_run="'^TestPlainOnly\$\$'"
service_run="'^TestD\$\$'"
run_check quoted_plain_and_service
check "quoted plain go_test and service_test selectors pass" "$(is "$status:$out" '0:')"

echo "case: a Lean model's leg test runs what the model manifest gives its leg"
defaults
group1_race=auto
other=packages/daemon/internal/other
mkdir -p "$root/$other"
printf 'package other\n\nimport "testing"\n\nfunc TestA(t *testing.T) {}\n' > "$root/$other/other_test.go"
model_manifest() {
  python3 - "$dir" "$root/tests/models/manifest.json" "${1-}" <<'PY'
import json
import sys

module, path, change = sys.argv[1:]


def go_tests(**runs):
    return [{"name": name, "module": module, "package": ".", "run": run} for name, run in runs.items()]


def holds(**tests):
    return [{"name": name, "kind": "hold", "go_test": test} for name, test in tests.items()]


def legs(**tests):
    return {"ci": {"legs": [{"name": name, "stages": ["go-tests"], "go_tests": names} for name, names in tests.items()]}}


demo = {"id": "demo", "kind": "lean",
        "properties": [{"name": "proved", "kind": "hold", "theorem": "Demo.proved"},
                       *holds(agrees="comparison", seedsAgree="seeds", deepAgrees="deep", nightlyAgrees="nightly")],
        "go_tests": go_tests(comparison="^TestA$", seeds="^TestC$", deep="^TestE$", nightly="^TestB$"),
        "faults": [{"name": name, "patch": f"faults/{name}.patch", "violates": violates} for name, violates in
                   (("wrong-proof", "proved"), ("wrong-answer", "agrees"), ("stale-input", "deepAgrees"))],
        "depths": legs(compare=["comparison"], seeds=["seeds"], both=["seeds", "comparison"])}
demo["properties"][-2:] = [dict(prop, depths=["deep"]) for prop in demo["properties"][-2:]]
demo["depths"]["ci"]["legs"].append({"name": "proofs", "stages": ["build", "axioms"]})
other = {"id": "other", "kind": "lean", "properties": holds(agrees="comparison", seedsAgree="seeds"),
         "go_tests": go_tests(comparison="^TestA$", seeds="^TestC$"),
         "depths": legs(compare=["comparison"], seeds=["seeds"])}
other["go_tests"][0]["module"] = "packages/daemon/internal/other"
machine = {"id": "machine", "kind": "quint", "properties": holds(agrees="comparison"),
           "go_tests": go_tests(comparison="^TestA$"), "depths": legs(compare=["comparison"])}
exec(change)
with open(path, "w") as manifest:
    json.dump({"schema": 1, "models": [other, demo, machine]}, manifest)
PY
}
model_manifest
leg_rule() {
  python3 - "$pkg" "$@" <<'PY'
import json
import sys

package, name, leg, change = sys.argv[1:]
go_test, fault = "$(rlocationpath :daemon_group1_test_inner)", "$(rlocationpath :daemon_tools_test_inner)"
go_tests = {name: {"binary": go_test, "import_path": "example.com/daemon"} for name in ("comparison", "seeds", "deep")}
go_faults = {
    "wrong-answer": {"binary": fault, "patch": "faults/wrong-answer.patch", "baseline": "comparison"},
    "stale-input": {"binary": go_test, "patch": "faults/stale-input.patch", "baseline": "deep",
                    "files": {"input.txt": "$(rlocationpath :stale_input)"}},
}
declared = {"model": "demo", "lean_verdicts": ["_main/library.json"], "test2json": "$(rlocationpath //bazel/go:test2json)",
            "go_tests": go_tests, "go_faults": go_faults}
source = "//bazel/tools:with-tools.sh"
args = ["--", "bash", "tests/models/matrix-leg.sh", "run",
        "$${TEST_SRCDIR}/_main/$(rootpath //tools/models/cmd/models)", f"demo/{leg}", "ci"]
data = [f"{package}:daemon_group1_test_inner", f"{package}:daemon_tools_test_inner", f"{package}:stale_input",
        "//bazel/go:test2json"]
env, tags, run = {"LEGION_WRAPPED_TEST": "$(rlocationpath //bazel/sh:checkout.sh)"}, ["block-network"], None
if leg != "proofs":
    run = {"binary": go_test, "run": {"seeds": "^TestC$$", "both": "^TestA$$|^TestC$$"}.get(leg, "^TestA$$")}
    env["LEGION_MODELS_GO_EXEC"] = "$(rlocationpath //bazel/go:wrapper.sh)"
    data.append("//bazel/go:wrapper.sh")
    tags.append("go-case-cap")
exec(change)
if declared is not None:
    env["MODELS_DECLARED"] = json.dumps(declared)
if run is not None:
    env["MODELS_LEG_GO_RUN"] = json.dumps(run)
print(source, "\x1e".join("=".join(entry) for entry in env.items()), *[""] * 7, f"{package}:demo_{name}", "sh_test", "-",
      ",".join(tags), ",".join(data), *args, sep="\t")
PY
}
accepted() {
  extra="$(leg_rule leg "$2" "${3-}")"$'\n'
  run_check model_leg_accepted
  check "$1 is accepted" "$(is "$status:$out" '0:')"
  [ -z "$out" ] || printf '    %s\n' "$out"
}
descriptions=() findings=()
refused() {
  descriptions+=("$1")
  findings+=("$pkg:demo_${#descriptions[@]}: $3")
  extra+="$(leg_rule "${#descriptions[@]}" "$2" "$4")"$'\n'
}
accepted "a leg that runs one Go test and holds the binaries of the whole model" compare
accepted "a leg that runs another Go test of the same binary" seeds
accepted "a leg that runs two Go tests of one binary" both
accepted "a leg that runs no Go test" proofs
accepted "a control that expects its leg to fail" proofs 'args[1:1] = ["bash", "bazel/lean/expect-failure.sh"]'

extra=
no_leg='sets MODELS_DECLARED and runs no leg of a model as lean_model_tests does'
refused "an ordinary Go test wrapper with a model's declaration" compare "$no_leg" \
  'source, args = "//bazel/go:wrapper.sh", ["$(rootpath :daemon_group1_test_inner)", "-test.run", "^TestA$$"]'
refused "an ordinary Go test wrapper with a model's declaration and a leg's command" compare "$no_leg" \
  'source = "//bazel/go:wrapper.sh"'
refused "a tools test that runs an inner test with a model's declaration" compare "$no_leg" \
  'env["LEGION_WRAPPED_TEST"] = "$(rlocationpath :daemon_group1_test_inner)"'
refused "a leg's command that wraps no script" compare "$no_leg" 'del env["LEGION_WRAPPED_TEST"]'
refused "a leg's command with another word ahead of it" compare "$no_leg" 'args[1:1] = ["true"]'
refused "a leg's command with another program at the end of the models path" compare "$no_leg" \
  'args[-3] = "wrong/$(rootpath //tools/models/cmd/models)"'
refused "a leg's command with another verb than run" compare "$no_leg" 'args[-4] = "validate"'
refused "a leg's command at another depth than ci" compare "$no_leg" 'args[-1] = "deep"'
refused "a leg that also declares a Go test binary as the models of main do" compare "$no_leg" \
  'env["MODELS_GO_TEST_BINARY"] = json.dumps({"model": "demo", "module": package[2:], "package": ".", **go_tests["comparison"], "test2json": declared["test2json"]}); data.remove(f"{package}:daemon_tools_test_inner")'
refused "a leg the manifest does not give the model" fuzz \
  'runs demo/fuzz, which is no ci leg that the model manifest gives the Lean model demo' ''
refused "a leg of another model than the declaration's, which has a leg of that name too" compare \
  'runs demo/compare, which is no ci leg that the model manifest gives the Lean model other' 'declared["model"] = "other"'
refused "a leg of a model that is no Lean model, for which the models command reads no declaration" compare \
  'runs machine/compare, which is no ci leg that the model manifest gives the Lean model machine' \
  'declared["model"], args[-2] = "machine", "machine/compare"'

unread='its MODELS_DECLARED or MODELS_LEG_GO_RUN cannot be read'
refused "an empty declaration" compare "$unread" 'declared = {}'
refused "a declaration that is no JSON" compare "$unread" 'env["MODELS_DECLARED"], declared = "{", None'
refused "a declaration with a list of Go tests" compare "$unread" 'declared["go_tests"] = []'
refused "a Go test with an empty output" compare "$unread" 'go_tests["seeds"]["binary"] = ""'
refused "a declaration with an empty converter" compare "$unread" 'declared["test2json"] = ""'
refused "a Go fault with an empty output" compare "$unread" 'go_faults["wrong-answer"]["binary"] = ""'
refused "a Go fault with no output" compare "$unread" 'del go_faults["wrong-answer"]["binary"]'
refused "a Go fault with no patch" compare "$unread" 'del go_faults["wrong-answer"]["patch"]'
refused "a Go fault with no baseline" compare "$unread" 'del go_faults["wrong-answer"]["baseline"]'
refused "an empty declaration of the leg's Go run" compare "$unread" 'run = {}'
refused "a Go fault with a second binary under another spelling of the field" compare "$unread" 'go_faults["wrong-answer"]["Binary"] = go_test'
refused "a Go test with a second binary under another spelling of the field" compare "$unread" 'go_tests["seeds"]["BINARY"] = fault'
refused "a declaration with other Go faults under another spelling of the field" compare "$unread" \
  'declared["Go_Faults"] = {"wrong-answer": dict(go_faults["wrong-answer"], binary=go_test)}'
refused "a declaration with a field in a letter that Go reads as an s" compare "$unread" 'declared["te\u017ft2json"] = go_test'
refused "a Go fault with a second binary under a name that Bazel expands to the field" compare "$unread" \
  'go_faults["wrong-answer"]["$(rootpath //:binary)"] = go_test; data.append("//:binary")'
refused "a declaration with a field given twice" compare "$unread" \
  'env["MODELS_DECLARED"], declared = json.dumps(declared).replace("\"files\": {", "\"files\": {\"other.txt\": \"\"}, \"files\": {"), None'

refused "a declaration of no Go test" compare 'MODELS_DECLARED names the Go tests none, and' 'go_tests.clear()'
refused "a declaration that lacks a Go test which only another leg runs" compare \
  'MODELS_DECLARED names the Go tests comparison, deep, and' 'del go_tests["seeds"]'
refused "a declaration that lacks a Go test which only a planted fault needs" compare \
  'MODELS_DECLARED names the Go tests comparison, seeds, and' 'del go_tests["deep"]'
refused "a declaration with a Go test that no ci leg and no planted fault needs" compare \
  'MODELS_DECLARED names the Go tests comparison, deep, nightly, seeds, and' 'go_tests["nightly"] = go_tests["seeds"]'

differs='MODELS_DECLARED and the model manifest differ in the Go faults'
refused "a Go fault with the patch of another fault" compare "$differs wrong-answer:" \
  'go_faults["wrong-answer"]["patch"] = "faults/stale-input.patch"'
refused "a Go fault with the baseline of another fault" compare "$differs wrong-answer:" \
  'go_faults["wrong-answer"]["baseline"] = "seeds"'
refused "a declaration that lacks a Go fault" compare "$differs wrong-answer:" 'del go_faults["wrong-answer"]'
refused "a Go fault the manifest does not have" compare "$differs unknown:" 'go_faults["unknown"] = go_faults["wrong-answer"]'
refused "a Lean fault as a Go fault" compare "$differs wrong-proof:" \
  'go_faults["wrong-proof"] = dict(go_faults["wrong-answer"], patch="faults/wrong-proof.patch")'

refused "a compiled fault with the output of its own baseline" compare \
  "MODELS_DECLARED gives Go fault wrong-answer the output $pkg:daemon_group1_test_inner, which another fault or Go test" \
  'go_faults["wrong-answer"]["binary"] = go_test; data.remove(f"{package}:daemon_tools_test_inner")'
refused "two compiled faults with one output" compare \
  "MODELS_DECLARED gives Go fault stale-input the output $pkg:daemon_tools_test_inner, which another fault or Go test" \
  'go_faults["stale-input"] = dict(go_faults["wrong-answer"], patch="faults/stale-input.patch", baseline="deep")'
refused "a compiled fault with the output of another Go test" compare \
  "MODELS_DECLARED gives Go fault wrong-answer the output $pkg:daemon_tools_test_inner, which another fault or Go test" \
  'go_tests["seeds"]["binary"] = fault'
refused "a file fault with another binary than its Go test's" compare \
  'Go fault stale-input patches only files, so it runs the binary of its go_test' 'go_faults["stale-input"]["binary"] = fault'
refused "a patched copy that is a test binary" compare "MODELS_DECLARED gives $pkg:daemon_group1_test_inner more than one use" \
  'go_faults["stale-input"]["files"] = {"input.txt": go_test}'
refused "two file faults with one patched copy" compare "MODELS_DECLARED gives $pkg:stale_input more than one use" \
  'go_faults["wrong-answer"].update(binary=go_test, files=go_faults["stale-input"]["files"]); data.remove(f"{package}:daemon_tools_test_inner")'

refused "an inner test in data that the declaration does not name" compare \
  "its data and MODELS_DECLARED differ in the inner tests $pkg:daemon_plugin_pack_test_inner" \
  'data.append(f"{package}:daemon_plugin_pack_test_inner")'
refused "a declared output that data does not hold" compare \
  "its data and MODELS_DECLARED differ in the inner tests $pkg:daemon_tools_test_inner" \
  'data.remove(f"{package}:daemon_tools_test_inner")'
refused "a converter that data does not hold" compare \
  "MODELS_DECLARED names //bazel/go:test2json, which its data does not hold" 'data.remove("//bazel/go:test2json")'
refused "a converter that is another program" compare "MODELS_DECLARED names the converter $pkg:own_converter, and it runs" \
  'declared["test2json"] = "$(rlocationpath :own_converter)"; data.append(f"{package}:own_converter")'
refused "a patched copy that data does not hold" compare "MODELS_DECLARED names $pkg:stale_input, which its data does not hold" \
  'data.remove(f"{package}:stale_input")'
refused "a Go test in the binary of another package, which another Go test of the model shares" compare \
  "MODELS_DECLARED runs the go_test comparison of packages/daemon/internal/other in $pkg:daemon_group1_test_inner" \
  'declared["model"], args[-2] = "other", "other/compare"; go_faults.clear(); del go_tests["deep"]; data.remove(f"{package}:daemon_tools_test_inner")'

run_differs='its go_runs differ from the Go tests the model manifest gives its leg'
refused "a leg that runs a Go test and does not declare it" compare "$run_differs" 'run = None'
refused "a leg that declares the pattern of another leg" compare "$run_differs" 'run["run"] = "^TestC$$"'
refused "a leg that declares a wider pattern than its own" compare "$run_differs" 'run["run"] = "^TestA$$|^TestC$$"'
refused "a leg that declares a fault's binary as its own" compare "$run_differs" 'run["binary"] = fault'
refused "a leg that runs two Go tests of two binaries" both "$run_differs" \
  'go_tests["seeds"]["binary"] = "$(rlocationpath :daemon_plugin_pack_test_inner)"; data.append(f"{package}:daemon_plugin_pack_test_inner")'
refused "a leg that runs no Go test and declares one" proofs "$run_differs" 'run = {"binary": go_test, "run": "^TestA$$"}'

no_cap='its leg runs Go tests without //bazel/go:wrapper.sh and the tag go-case-cap'
refused "a leg without the tag that has the case cap checked" compare "$no_cap" 'tags.remove("go-case-cap")'
refused "a leg that does not run its Go tests under the case wrapper" compare "$no_cap" 'del env["LEGION_MODELS_GO_EXEC"]'
refused "a leg that runs its Go tests under another program" compare "$no_cap" \
  'env["LEGION_MODELS_GO_EXEC"] = "$(rlocationpath //bazel/go:test2json)"'
refused "a leg that does not hold the case wrapper" compare "$no_cap" 'data.remove("//bazel/go:wrapper.sh")'

refused "the same test without a declaration" compare \
  "its data holds the inner test $pkg:daemon_group1_test_inner, $pkg:daemon_tools_test_inner, and its args name it in no" \
  'declared = run = None'

extra+="$(leg_rule accepted compare '')"$'\n'
run_check model_legs_refused
for at in "${!findings[@]}"; do
  found=$(grep -F "$pkg:demo_$((at + 1)): " <<<"$out" || true)
  check "${descriptions[at]} is refused, with one finding" \
    "$(is "$(wc -l <<<"$found"):${found:0:${#findings[at]}}" "1:${findings[at]}")"
  [[ $found == "${findings[at]}"* ]] || printf '    %s\n' "${found:-no finding}"
done
check "each of them is a finding of its own, and the accepted leg beside them has none" \
  "$(is "$status:$(wc -l <<<"$out")" "1:${#findings[@]}")"

extra="$(leg_rule manifest compare '')"$'\n'
group1_run='^(TestA|TestRenamed)$$'
manifest_refused() {
  model_manifest "$2"
  run_check model_leg_manifest
  check "$1 is refused, with that finding once" "$(is "$status:$(grep -c "^$pkg:demo_manifest: $3" <<<"$out")" 1:1)"
  check "and the finding of another target beside it stays" \
    "$(contains "$out" "^$pkg:daemon_group1_test: its -test.run names TestRenamed, which no _test.go file of $dir")"
}
manifest_refused "a manifest whose leg names a Go test that it does not hold" 'del demo["go_tests"][1]' \
  'the model manifest names the Go tests seeds in a ci leg'
manifest_refused "a manifest with no list of legs" 'demo["depths"]["ci"]["legs"] = None' \
  'this check cannot read what the model manifest gives demo'
manifest_refused "a manifest with a Go fault that has no patch" 'del demo["faults"][1]["patch"]' \
  'this check cannot read what the model manifest gives demo'
manifest_refused "a manifest whose leg holds a Go test that is no name" 'demo["depths"]["ci"]["legs"][0]["go_tests"].append(None)' \
  'this check cannot read what the model manifest gives demo'
extra="$(leg_rule manifest compare 'declared["model"], args[-2] = "other", "other/compare"; del go_faults["stale-input"], go_tests["deep"]')"$'\n'
manifest_refused "a compiled fault in a binary of another package" \
  'other["faults"] = [{"name": "wrong-answer", "patch": "faults/wrong-answer.patch", "violates": "agrees"}]' \
  "MODELS_DECLARED runs the go_test comparison of $other in $pkg:daemon_tools_test_inner"
rm -r "${root:?}/$other"
printf '{"schema":1,"models":[]}\n' > "$root/tests/models/manifest.json"

echo "case: a test that compares the binaries of planted faults names each inner test it holds once"
defaults
group1_race=auto
baseline='$(rootpath :daemon_group1_test_inner)' fault='$(rootpath :daemon_tools_test_inner)'
other_fault='$(rootpath :daemon_plugin_pack_test_inner)' converter='$(rootpath //bazel/go:test2json)'
two="$pkg:daemon_group1_test_inner,$pkg:daemon_tools_test_inner"
faults_check() {
  local source=$1 data=$2
  shift 2
  extra="$(RULE_SRCS="$source" rule "$pkg:demo_faults" sh_test - - "$data,//bazel/go:test2json" \
    --test2json "$converter" --import-path example.com/daemon --run '^TestA$$' "$@")"$'\n'
  run_check fault_binaries
}
command=//tools/models/cmd/faultbinaries:faultbinaries
unnamed="$pkg:demo_faults: its args do not name a baseline and then each other inner test it holds once"
faults_refused() {
  local description=$1
  shift
  faults_check "$command" "$@"
  check "$description is refused, with one finding" "$(is "$status:$(wc -l <<<"$out"):${out:0:${#unnamed}}" "1:1:$unnamed")"
  [[ $out == "$unnamed"* ]] || printf '    %s\n' "${out:-no finding}"
}
faults_check "$command" "$two,$pkg:daemon_plugin_pack_test_inner" --baseline "$baseline" "$other_fault" "$fault"
check "a baseline and the binaries of two faults are accepted" "$(is "$status:$out" '0:')"
[ -z "$out" ] || printf '    %s\n' "$out"
faults_check "$command" "$two" --baseline "$baseline" "$fault"
check "a baseline and the binary of one fault are accepted" "$(is "$status:$out" '0:')"
[ -z "$out" ] || printf '    %s\n' "$out"
faults_refused "a held binary that the args do not name" "$two" --baseline "$baseline"
faults_refused "another flag in the place of --baseline" "$two" --wrong "$baseline" "$fault"
converter=$baseline faults_refused "a held binary as the converter" "$two" --baseline "$baseline" "$fault"
faults_refused "a binary ahead of --baseline, where the program stops reading flags" "$two" "$baseline" --baseline "$baseline" "$fault"
faults_refused "a -- ahead of --baseline, where the program stops reading flags" "$two" -- --baseline "$baseline" "$fault"
faults_refused "a baseline with no fault" "$pkg:daemon_group1_test_inner" --baseline "$baseline"
faults_refused "a binary named twice" "$two" --baseline "$baseline" "$fault" "$fault"
faults_refused "the baseline as its own fault" "$two" --baseline "$baseline" "$baseline"
faults_refused "a binary that data does not hold" "$pkg:daemon_group1_test_inner" --baseline "$baseline" "$fault"
faults_refused "two binaries of which none is the baseline" "$two" "$baseline" "$fault"
faults_refused "two labels that Bazel makes no path of" "$two" --baseline "$pkg:daemon_group1_test_inner" "$pkg:daemon_tools_test_inner"
faults_check //bazel/go:wrapper.sh "$two" --baseline "$baseline" "$fault"
check "an ordinary wrapper that names two inner tests is still refused" \
  "$(contains "$status:$out" "^1:$pkg:demo_faults: .* and its args name it in more than one \$(rootpath ...)")"
extra=

echo "case: the binary of a planted fault is built as the baseline it is compared with"
defaults
mkdir -p "$root/$other"
printf 'package other\n\nimport "testing"\n\nfunc TestA(t *testing.T) {}\n' > "$root/$other/other_test.go"
model_manifest
built_inner() {
  local race gotags goopts x_defs
  read -r race gotags goopts x_defs <<<"$2"
  RULE_GOTAGS="${gotags#none}" RULE_GC_GOOPTS="${goopts#none}" RULE_X_DEFS="${x_defs#none}" \
    rule "$1" go_test "$race" "ci-inner,manual" "$pkg:all_files" -test.run '^TestA$$'
}
faults_rule() {
  local name=$1 baseline=$2 fault data args=()
  shift 2
  data="$baseline"
  for fault in "$@"; do
    data+=",$fault" args+=("\$(rootpath $fault)")
  done
  RULE_SRCS="$command" rule "$pkg:demo_$name" sh_test - - "$data,//bazel/go:test2json" --test2json "$converter" \
    --import-path example.com/daemon --run '^TestA$$' --baseline "\$(rootpath $baseline)" "${args[@]}"
}
model_leg() {
  leg_rule "$1" compare "$(printf 'comparison, others, fault = "%s", "%s", "%s"\n' "$2" "$3" "$4")"'
for test, entry in go_tests.items():
    entry["binary"] = "$(rlocationpath %s)" % (comparison if test == "comparison" else others)
go_faults["stale-input"]["binary"] = go_tests["deep"]["binary"]
go_faults["wrong-answer"]["binary"] = "$(rlocationpath %s)" % fault
run["binary"] = go_tests["comparison"]["binary"]
data[:2] = sorted({comparison, others, fault})'
}
descriptions=() targets=() findings=() extra=
expected() {
  descriptions+=("$1") targets+=("$pkg:demo_$2") findings+=("${3:+$pkg:demo_$2: $3}")
}
differ() {
  printf 'the binary of a planted fault, %s, and its baseline %s are not seen to have the same %s, so' "$1" "$2" "$3"
}
compared() {
  local at=${#targets[@]} description=$1 names=$2 baseline fault finding=
  baseline="$pkg:demo_baseline_$at" fault="${5:-$pkg}:demo_fault_$at"
  extra+="$(built_inner "$baseline" "$3")"$'\n'"$(built_inner "$fault" "$4")"$'\n'
  extra+="$(faults_rule "faults_$at" "$baseline" "$fault")"$'\n'"$(model_leg "leg_$at" "$baseline" "$baseline" "$fault")"$'\n'
  [ -z "$names" ] || finding=$(differ "$fault" "$baseline" "$names")
  expected "$description, in a test of cmd/faultbinaries," "faults_$at" "$finding"
  [ "$names" != package ] || finding="MODELS_DECLARED runs the go_test comparison of $dir in $fault"
  expected "$description, in a leg," "leg_$at" "$finding"
}
compared "a fault with the default of the baseline's configured tags" '' 'auto testhooks,smoke,testhooks' 'auto testhooks'
compared "a fault with the baseline's tags in another order" '' 'auto alpha,beta' 'auto beta,alpha'
compared "a fault with one tag more" gotags 'auto testhooks' 'auto testhooks,smoke'
compared "a fault with one tag more than the default of the configured tags" gotags 'auto testhooks,smoke,testhooks' 'auto testhooks,smoke'
compared "a fault with another tag" gotags 'auto leanlink' 'auto smoke'
compared "a fault with a tag where the baseline has none" gotags auto 'auto testhooks'
compared "a fault with no tag where the baseline has one" gotags 'auto leanlink' auto
compared "a fault with another race setting" race auto on
compared "a fault with a race setting that the graph prints with no value" race auto -
compared "a fault and a baseline with a race setting that the graph prints with no value" race - -
compared "a fault with other compiler options" gc_goopts auto 'auto none -l'
compared "a fault with another value linked in" x_defs 'auto none none example.com/daemon.build=one' 'auto none none example.com/daemon.build=two'
compared "a fault of another package" package auto auto "//$other"
for name in plain plain_fault; do extra+="$(built_inner "$pkg:demo_$name" auto)"$'\n'; done
for name in race race_fault; do extra+="$(built_inner "$pkg:demo_$name" on)"$'\n'; done
extra+="$(faults_rule second "$pkg:demo_plain" "$pkg:demo_plain_fault" "$pkg:demo_race_fault")"$'\n'
expected "a second fault with another race setting" second "$(differ "$pkg:demo_race_fault" "$pkg:demo_plain" race)"
extra+="$(faults_rule first "$pkg:demo_plain" "$pkg:demo_race_fault" "$pkg:demo_plain_fault")"$'\n'
expected "a first fault with another race setting" first "$(differ "$pkg:demo_race_fault" "$pkg:demo_plain" race)"
extra+="$(model_leg other_test "$pkg:demo_plain" "$pkg:demo_race" "$pkg:demo_race_fault")"$'\n'
expected "a fault built as another Go test's binary is, and not as its own Go test's," other_test \
  "$(differ "$pkg:demo_race_fault" "$pkg:demo_plain" race)"
extra+="$(model_leg own_test "$pkg:demo_race" "$pkg:demo_plain" "$pkg:demo_race_fault")"$'\n'
expected "a fault built as its own Go test's binary is, and not as another's," own_test ''
run_check fault_builds
refusals=0
for at in "${!targets[@]}"; do
  found=$(grep -F "${targets[at]}: " <<<"$out" || true)
  if [ -z "${findings[at]}" ]; then
    check "${descriptions[at]} is accepted" "$(is "$(grep -cF $'\t'"${targets[at]}"$'\t' <<<"$extra"):$found" '1:')"
  else
    refusals=$((refusals + 1))
    check "${descriptions[at]} is refused, with one finding" \
      "$(is "$(wc -l <<<"$found"):${found:0:${#findings[at]}}" "1:${findings[at]}")"
  fi
  [[ -z $found && -z ${findings[at]} || -n ${findings[at]} && $found == "${findings[at]}"* ]] || printf '    %s\n' "${found:-no finding}"
done
check "each refusal is a finding of its own, and nothing else has one" "$(is "$status:$(wc -l <<<"$out")" "1:$refusals")"
extra=
rm -r "${root:?}/$other"
printf '{"schema":1,"models":[]}\n' > "$root/tests/models/manifest.json"

fi

if [[ $group == all || $group == names ]]; then

echo "case: rule 1 fails naming a name of a wrapper's -test.run no test file declares"
defaults
group1_run='^(TestA|TestRenamed)$$'
run_check run
check "exits 1" "$(is "$status" 1)"
check "names the name under the wrapper's public label" \
  "$(contains "$out" "^$pkg:daemon_group1_test: its -test.run names TestRenamed, which no _test.go file of $dir")"
check "names no inner test" "$(is "$(contains "$out" "_inner")" false)"

echo "case: rule 1 reads shell-quoted subtest selectors and still checks every top-level name"
defaults
quoted_subtest=$(cat <<'ARG'
'^TestA$$/^a_rerun'\''s_STEP\.INFO$$'
ARG
)
skip=$(cat <<'ARG'
'^(TestPackOne|TestPackTwo)$$|^TestA$$/^a_rerun'\''s_STEP\.INFO$$'
ARG
)
group1_run=$quoted_subtest
run_check quoted_subtest
check "a quoted apostrophe and escaped dot name TestA" "$(is "$status:$out" '0:')"
skip='^(TestPackOne|TestPackTwo)$$|^TestA$$/^first$$/^leaf$$|^TestA$$/^second$$'
group1_run='^TestA$$/^first$$/^leaf$$|^TestA$$/^second$$'
run_check unquoted_subtest
check "an unquoted nested selector names TestA and covers its listed subtest skips" "$(is "$status:$out" '0:')"
skip='^(TestB|TestPackOne|TestPackTwo)$$|^TestA$$/^first$$/^leaf$$|^TestA$$/^second$$'
run_check subtest_orphan
check "a slash-selected TestA does not cover TestB's whole-test skip" "$(is "$status" 1)"
check "names only the test no part selects" \
  "$(contains "$out" "^$pkg:daemon_test: its -test.skip takes TestB, which no other Go test target")"
check "the unselected test is the only finding" "$(is "$(grep -c . <<<"$out")" 1)"
defaults
skip='^(TestPackOne|TestPackTwo)$$|^TestA$$/^(one|two)$$'
group1_run='^(TestA|TestGone)$$/^one$$|^(TestA|TestGone)$$/^two$$'
run_check subtest_missing_top
check "a missing top-level alternative exits 1" "$(is "$status" 1)"
check "names the missing top-level test once, not the subtest path" \
  "$(is "$(grep -c . <<<"$out"):$(contains "$out" "^$pkg:daemon_group1_test: its -test.run names TestGone, which no _test.go file of $dir")" '1:true')"
group1_run="'^TestA"
run_check subtest_bad_quote
check "an unterminated argument quote exits 1" "$(is "$status" 1)"
check "names the public target and the unreadable Bazel argument" \
  "$(contains "$out" "^$pkg:daemon_group1_test: Bazel cannot tokenize its args:")"

echo "case: Go selectors split slashes and alternatives only outside brackets and parentheses, and skip order matters"
status=0
out=$(cd "$root" && PYTHONPATH=bazel/go python3 - <<'PY'
from go_name_lists import select_go_names, selector_levels

for pattern, want in [
    ("^TestA$/[/|]/(x/y|z)", (("^TestA$", "[/|]", "(x/y|z)"),)),
    (r"^TestA$/x\/y", (("^TestA$", r"x\/y"),)),
    ("^TestA$/one", (("^TestA$", "one"),)),
    ("^TestA$/^(a[|]b|c)$", (("^TestA$", "^(a[|]b|c)$"),)),
    ("^TestA$/^(?:one|two)$", (("^TestA$", "^one$"), ("^TestA$", "^two$"))),
    ("^TestA$/^()$", (("^TestA$", "^$"),)),
]:
    assert selector_levels(pattern) == want, (pattern, selector_levels(pattern))
names = {"TestA", "TestB", "TestC"}
for run, skip, want in [
    ("^TestA$/^one$", "^TestA$/^two$", {"TestA"}),
    (None, "^TestA$/^one$|^TestB$", {"TestA", "TestC"}),
    (None, "^TestA$/^one$|^TestA$", {"TestA", "TestB", "TestC"}),
    (None, "^TestA$|^TestA$/^one$", {"TestB", "TestC"}),
]:
    assert select_go_names(names, run, skip) == want, (run, skip)
PY
) || status=$?
check "a grouped or escaped slash splits no level, unanchored levels stay unanchored, a list below a slash is read name by name, and skip order follows Go" "$(is "$status:$out" '0:')"

echo "case: rule 1 passes a benchmark part's -test.run ^\$, which names no test, and fails one with no -test.bench"
defaults
extra="$(part daemon_bench_test auto '^$$' -test.bench . -test.benchtime 1x)
$(part daemon_bench_one_test auto '^$$' -test.bench '^(BenchmarkKeystroke)$$' -test.benchtime 1x)
$(part daemon_bench_sub_test auto '^$$' -test.bench Keystroke/enter -test.benchtime 1x)
"
run_check bench
check "exits 0" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"
extra="$(part daemon_bench_test auto '^$$')
"
run_check bench_none
check "the control: exits 1 once the part gives no -test.bench" "$(is "$status" 1)"
check "names the part, which runs nothing" \
  "$(contains "$out" "^$pkg:daemon_bench_test: its -test.run ^\\\$ runs no test, and it gives no -test.bench, so it runs nothing")"
check "names nothing else" "$(is "$(grep -c . <<<"$out")" 1)"
extra=

echo "case: rule 1 fails naming a name of a part's -test.bench no benchmark of its package has"
defaults
extra="$(part daemon_bench_test auto '^$$' -test.bench '^(BenchmarkKeystroke|BenchmarkGone)$$' -test.benchtime 1x)
$(part daemon_bench_one_test auto '^$$' -test.bench TestA -test.benchtime 1x)
$(part daemon_bench_sub_test auto '^$$' -test.bench 'BenchmarkKeystroke|BenchmarkGone/enter' -test.benchtime 1x)
"
run_check bench_gone
check "exits 1" "$(is "$status" 1)"
check "names the benchmark no file declares, not the one it does" \
  "$(contains "$out" "^$pkg:daemon_bench_test: its -test.bench names BenchmarkGone, which no _test.go file of $dir")"
check "names a test's name, which is no benchmark" \
  "$(contains "$out" "^$pkg:daemon_bench_one_test: its -test.bench names TestA, which no _test.go file of $dir")"
check "names the alternative before a sub-benchmark's / that no file declares" \
  "$(contains "$out" "^$pkg:daemon_bench_sub_test: its -test.bench names BenchmarkGone, which no _test.go file of $dir")"
check "names nothing else" "$(is "$(grep -c . <<<"$out")" 3)"
extra=

echo "case: rule 1 reads no test out of a block comment or a raw string"
cat > "$root/$dir/ghost_test.go" <<'GO'
package daemon

/*
func TestGhost(t *testing.T) {}
*/

var ghost = `
func TestGhost(t *testing.T) {}
`
GO
defaults
group1_run='^(TestA|TestGhost)$$'
run_check ghost
check "exits 1" "$(is "$status" 1)"
check "names TestGhost under the wrapper's public label" \
  "$(contains "$out" "^$pkg:daemon_group1_test: its -test.run names TestGhost, which no _test.go file of $dir")"

echo "case: a string's escaped backslash and a rune's escaped quote end where Go ends them"
cat > "$root/$dir/escape_test.go" <<'GO'
package daemon

import "testing"

var backslash = "ends in a backslash\\"
var quote = '\''

func TestReal(t *testing.T) {}
GO
defaults
skip='^(TestA|TestReal|TestPackOne|TestPackTwo)$$'
group1_run='^(TestA|TestReal)$$'
run_check escape
check "exits 0" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"
rm "$root/$dir/ghost_test.go" "$root/$dir/escape_test.go"

echo "case: rule 1 reads a -test.run as Go's flag package does, and fails args Go reads otherwise than a scan"
defaults
extra="$(rule "$pkg:daemon_dashes_test" go_test auto - "$pkg:all_files" '--test.run=^(TestB|TestRenamed)$$')
$(rule "$pkg:daemon_dashes_words_test" go_test auto - "$pkg:all_files" --test.run '^(TestGone)$$')
$(rule "$pkg:daemon_dashes_value_test" go_test auto - "$pkg:all_files" -test.run '-test.run=^(TestA)$$')
$(rule "$pkg:daemon_dashes_outputdir_test" go_test auto - "$pkg:all_files" '-test.run=^(TestRenamed)$$' \
  -test.outputdir '--test.run=^(TestB)$$')
$(rule "$pkg:daemon_dashes_unknown_test" go_test auto - "$pkg:all_files" -update '-test.run=^(TestGoneUnknown)$$')
$(rule "$pkg:daemon_dashes_bool_test" go_test auto - "$pkg:all_files" -test.v=1 '-test.run=^(TestGoneBool)$$')
$(rule "$pkg:daemon_dashes_chatty_test" go_test auto - "$pkg:all_files" -test.v=test2json -test.short=1 '-test.run=^(TestGoneChatty)$$')
"
run_check dashes
check "exits 1" "$(is "$status" 1)"
check "names the name of --test.run=... no test file declares" \
  "$(contains "$out" "^$pkg:daemon_dashes_test: its -test.run names TestRenamed, which no _test.go file of $dir")"
check "names the name of --test.run ... no test file declares" \
  "$(contains "$out" "^$pkg:daemon_dashes_words_test: its -test.run names TestGone, which no _test.go file of $dir")"
check "fails a -test.run whose value word a scan reads as a second -test.run" \
  "$(contains "$out" "^$pkg:daemon_dashes_value_test: Go reads its -test.run as '-test.run=")"
check "reads a --test.run=... that is -test.outputdir's value as no -test.run" \
  "$(contains "$out" "^$pkg:daemon_dashes_outputdir_test: its -test.run names TestRenamed, which no _test.go file of $dir")"
check "fails a flag of no known kind ahead of the -test.run, and still checks what a scan reads" \
  "$(contains "$out" "^$pkg:daemon_dashes_unknown_test: Go cannot read its args: -update is no flag of the testing package")"
check "names the name the scan reads behind that flag" \
  "$(contains "$out" "^$pkg:daemon_dashes_unknown_test: its -test.run names TestGoneUnknown, which no _test.go file")"
check "fails a -test.v=1, which a test binary refuses with exit 2" \
  "$(contains "$out" "^$pkg:daemon_dashes_bool_test: Go cannot read its args: invalid boolean value \"1\" for -test.v, which takes false, test2json, true")"
check "still checks the list of a target whose flag Go refuses" \
  "$(contains "$out" "^$pkg:daemon_dashes_bool_test: its -test.run names TestGoneBool, which no _test.go file")"
check "takes a -test.v=test2json, which a test binary runs, and a plain bool flag's 1" \
  "$(is "$(contains "$out" "^$pkg:daemon_dashes_chatty_test: Go cannot read its args")" false)"
check "still checks that target's list" \
  "$(contains "$out" "^$pkg:daemon_dashes_chatty_test: its -test.run names TestGoneChatty, which no _test.go file")"
check "names nothing else" "$(is "$(grep -c . <<<"$out")" 9)"
extra=

echo "case: a filter written ^(?:A|B)$ is read name by name"
defaults
extra="$(rule "$pkg:daemon_bare_group_test" go_test auto - "$pkg:all_files" -test.run '^(?:TestB|TestGoneBare)$$')
$(rule "$pkg:daemon_bare_twin_test" go_test auto - "$pkg:all_files" -test.run '^(TestB)$$')
"
run_check bare_group
check "exits 1" "$(is "$status" 1)"
check "names the one name no test file declares, without the ?:" \
  "$(contains "$out" "^$pkg:daemon_bare_group_test: its -test.run names TestGoneBare, which no _test.go file of $dir")"
check "holds the other name against a target that runs it too" \
  "$(contains "$out" "TestB is in the -test.run of both $pkg:daemon_bare_group_test and $pkg:daemon_bare_twin_test")"
check "names nothing else" "$(is "$(grep -c . <<<"$out")" 2)"

echo "case: a filter this check cannot read is refused by its target, and only the other packages are checked"
other=packages/daemon/internal/other
mkdir -p "$root/$other"
printf 'package other\n\nimport "testing"\n\nfunc TestOther(t *testing.T) {}\n' > "$root/$other/other_test.go"
extra="$(rule "$pkg:daemon_flag_group_test" go_test auto - "$pkg:all_files" -test.run '^(?i:testa|testgoneflag)$$')
$(rule "$pkg:daemon_named_group_test" go_test auto - "$pkg:all_files" -test.run '^(?P<name>TestA|TestGoneNamed)$$')
$(rule "$pkg:daemon_bracket_test" go_test auto - "$pkg:all_files" -test.run '^(TestB|Test[A|B])$$')
$(rule "$pkg:daemon_unread_skip_test" go_test auto - "$pkg:all_files" -test.skip '^(?U:TestC)$$')
$(rule "$pkg:daemon_unread_bench_test" go_test auto - "$pkg:all_files" -test.run '^$$' -test.bench '^(?<name>BenchmarkA)$$')
$(rule "$pkg:daemon_dead_name_test" go_test auto - "$pkg:all_files" -test.run '^(TestGoneBeside)$$')
$(rule "//$other:other_part_test" go_test auto - "//$other:all_files" -test.run '^(TestOther|TestGoneOther)$$')
"
run_check unread_filters
check "exits 1" "$(is "$status" 1)"
check "refuses a group with a flag, whose dead name it would not see, and says which targets it leaves unchecked" \
  "$(contains "$out" "^$pkg:daemon_flag_group_test: this check cannot read its -test.run '^(?i:testa|testgoneflag)\$' (a group with a flag or a name.*checks no target of $dir:")"
check "refuses a group with a name, though Python can compile it" \
  "$(contains "$out" "^$pkg:daemon_named_group_test: this check cannot read its -test.run '^(?P<name>TestA|TestGoneNamed)\$'")"
check "refuses a list with a bar in brackets, and names the piece it cannot read" \
  "$(contains "$out" "^$pkg:daemon_bracket_test: this check cannot read its -test.run .* of 'Test\[A'")"
check "refuses such a -test.skip" \
  "$(contains "$out" "^$pkg:daemon_unread_skip_test: this check cannot read its -test.skip")"
check "refuses such a -test.bench" \
  "$(contains "$out" "^$pkg:daemon_unread_bench_test: this check cannot read its -test.bench")"
check "still names a dead name in another package" \
  "$(contains "$out" "^//$other:other_part_test: its -test.run names TestGoneOther, which no _test.go file of $other")"
check "names nothing else of the package" "$(is "$(grep -c . <<<"$out")" 6)"
defaults
pack_run='^(TestPackOne)$$'
extra="$(rule "//$other:other_part_test" go_test auto - "//$other:all_files" -test.run '^(?i:testother)$$')
"
run_check unread_elsewhere
check "refuses the list of the other package" \
  "$(contains "$out" "^//$other:other_part_test: this check cannot read its -test.run")"
check "still names a test that the plugin-pack part leaves out" \
  "$(contains "$out" " declares TestPackTwo, which $pkg:daemon_plugin_pack_test does not name")"
extra=
rm -r "${root:?}/$other"

echo "case: no fault is found in the targets that rest on a refused filter"
pack_run='^(?i:TestPackOne|TestPackTwo)$$'
run_check unread_pack
check "a refused plugin-pack part gives neither a test it leaves out nor a skip that no part runs" \
  "$(is "$status:$(contains "$out" "^$pkg:daemon_plugin_pack_test: this check cannot read its -test.run"):$(grep -c . <<<"$out")" 1:true:1)"
defaults
skip='^(TestA|TestB|TestPackOne|TestPackTwo)$$'
cat > "$root/tests/models/manifest.json" <<'JSON'
{"schema":1,"models":[{"id":"fixture","kind":"quint","properties":[{"name":"modelAgrees","kind":"hold","go_test":"replay"}],"go_tests":[{"name":"replay","module":"packages/daemon","package":"./internal/daemon","run":"^(?<name>TestB)$"}],"depths":{"ci":{"legs":[{"name":"quint","stages":["typecheck"]},{"name":"go-tests","stages":["go-tests"]}]}}}]}
JSON
run_check unread_model
check "a refused run of the model manifest names the model, its test and the package it leaves unchecked, and gives no skip that nothing runs" \
  "$(is "$status:$(contains "$out" "^tests/models/manifest.json: this check cannot read the run '^(?<name>TestB)\$' of fixture go_tests replay (.*checks no target of $dir:"):$(grep -c . <<<"$out")" 1:true:1)"
printf '{"schema":1,"models":[]}\n' > "$root/tests/models/manifest.json"

echo "case: rule 1 reads each name of a test_groups.bzl list, on any line, and none of a docstring or comment"
cat > "$root/$dir/test_groups.bzl" <<'BZL'
"""Groups of the daemon tests.

["TestInDocstring"],
"""

GROUPS = [
    [
        "TestA",
        "TestGoneOne",
        "TestGoneTwo",  # moved from "TestInComment"
        "TestB", "TestGoneThree",
    ],
    ["TestGoneFour"],
]
SMALL = [["TestGoneFive"], ['TestGoneSix']]
# RETIRED = [["TestInCommentedList"]]
BZL
defaults
run_check groups
check "exits 1" "$(is "$status" 1)"
for at in 9:TestGoneOne 10:TestGoneTwo 11:TestGoneThree 13:TestGoneFour 15:TestGoneFive 15:TestGoneSix; do
  check "names ${at#*:} on line ${at%%:*}" \
    "$(contains "$out" "^$dir/test_groups.bzl:${at%%:*}: its group names ${at#*:}, which no _test.go file of $dir")"
done
check "names nothing else" "$(is "$(grep -c . <<<"$out")" 6)"
printf 'GROUPS = [\n    "TestGoneBroken",\n' > "$root/$dir/test_groups.bzl"
run_check groups_unparsed
check "fails a group file Python's parser cannot read" "$(is "$status" 1)"
check "names the statement it cannot read" \
  "$(contains "$out" "^$dir/test_groups.bzl:1: this check does not read a statement Python's parser, whose grammar holds Starlark's, cannot read")"
check "names the missing test its lines hold all the same, so the refusal hides none" \
  "$(contains "$out" "^$dir/test_groups.bzl:2: its group names TestGoneBroken, which no _test.go file of $dir")"
check "names nothing else" "$(is "$(grep -c . <<<"$out")" 2)"
rm "$root/$dir/test_groups.bzl"

echo "case: rule 1 reads a name two literals build, and refuses each statement it does not read"
cat > "$root/$dir/test_groups.bzl" <<'BZL'
"""Groups of the daemon tests."""

load("//bazel/go:defs.bzl", "anchored")

def group(*names):
    return list(names)

GROUPS = [group(
    "TestA",
    "TestGoneComputed",
)]
JOINED = [["TestGone" + "Joined"]]
APPENDED = [["TestA"]]
APPENDED.append(["TestGoneAppended"])
CONDITIONAL = [["TestGoneCond" if True == 1 else "TestA"]]
BZL
defaults
run_check groups_built
check "exits 1" "$(is "$status" 1)"
check "names the name a call's argument holds, on its own line" \
  "$(contains "$out" "^$dir/test_groups.bzl:10: its group names TestGoneComputed, which no _test.go file of $dir")"
check "refuses the call, which it does not read" \
  "$(contains "$out" "^$dir/test_groups.bzl:8: this check does not read the expression group('TestA', 'TestGoneComputed'), so a name it gives a group is unchecked")"
check "names the name two literals build, on the line that assigns it" \
  "$(contains "$out" "^$dir/test_groups.bzl:12: its group names TestGoneJoined, which no _test.go file of $dir")"
check "refuses an append, whose names no assignment holds" \
  "$(contains "$out" "^$dir/test_groups.bzl:14: this check does not read the statement APPENDED.append(\[.TestGoneAppended.\])")"
check "refuses a conditional, which Starlark and Python can answer differently" \
  "$(contains "$out" "^$dir/test_groups.bzl:15: this check does not read the expression 'TestGoneCond' if True == 1 else 'TestA'")"
check "names the name the append holds, which the line reader sees" \
  "$(contains "$out" "^$dir/test_groups.bzl:14: its group names TestGoneAppended, which no _test.go file of $dir")"
check "names the name the conditional holds" \
  "$(contains "$out" "^$dir/test_groups.bzl:15: its group names TestGoneCond, which no _test.go file of $dir")"
check "names nothing else" "$(is "$(grep -c . <<<"$out")" 8)"
printf 'GROUPS = [["TestA"], unknown_group]\n' > "$root/$dir/test_groups.bzl"
run_check groups_unrun
check "fails a group built from a name, which it does not read" "$(is "$status" 1)"
check "names the file, the line and the name" \
  "$(contains "$out" "^$dir/test_groups.bzl:1: this check does not read the expression unknown_group")"
rm "$root/$dir/test_groups.bzl"

echo "case: rule 1 refuses each statement that changes a group after it is bound"
cat > "$root/$dir/test_groups.bzl" <<'BZL'
GROUPS = [["TestA"]]
GROUPS[0][0] = "Te" + "stGoneSubscript"
GROUPS.extra = ["Te" + "stGoneAttribute"]
GROUPS += [["Te" + "stGoneAugmented"]]
BZL
defaults
run_check groups_mutated
check "exits 1" "$(is "$status" 1)"
check "refuses an assignment to a subscript of a group" \
  "$(contains "$out" "^$dir/test_groups.bzl:2: this check does not read the assignment to GROUPS\[0\]\[0\], so a name it gives a group is unchecked")"
check "refuses an assignment to an attribute" \
  "$(contains "$out" "^$dir/test_groups.bzl:3: this check does not read the assignment to GROUPS.extra")"
check "refuses an augmented assignment" \
  "$(contains "$out" "^$dir/test_groups.bzl:4: this check does not read the statement GROUPS += \[\['Te' [+] 'stGoneAugmented'\]\]")"
check "names nothing else, since each name is split across two literals" "$(is "$(grep -c . <<<"$out")" 3)"
rm "$root/$dir/test_groups.bzl"

echo "case: rule 1 refuses what a def evaluates where it stands: a default that is no literal, and a decorator"
cat > "$root/$dir/test_groups.bzl" <<'BZL'
GROUPS = [["TestA"]]

def unused(value = GROUPS.append(["Te" + "stGoneDefault"])):
    pass

def unused_keyword(*, value = GROUPS.append(["Te" + "stGoneKeyword"])):
    pass

@GROUPS.append(["Te" + "stGoneDecorator"])
def unused_decorated():
    pass

def read(name, count = 2, services = None, caps = ["a", "b"]):
    return name
BZL
defaults
run_check groups_definition
check "exits 1" "$(is "$status" 1)"
check "refuses a default that calls" \
  "$(contains "$out" "^$dir/test_groups.bzl:3: this check does not read the default GROUPS.append(\[.Te. [+] .stGoneDefault.\]) of unused, so a name it gives a group is unchecked")"
check "refuses a keyword-only default" \
  "$(contains "$out" "^$dir/test_groups.bzl:6: this check does not read the default GROUPS.append(\[.Te. [+] .stGoneKeyword.\]) of unused_keyword")"
check "refuses a decorator" \
  "$(contains "$out" "^$dir/test_groups.bzl:9: this check does not read the decorator GROUPS.append(\[.Te. [+] .stGoneDecorator.\]) of unused_decorated")"
check "takes a def whose defaults are literals" \
  "$(is "$(contains "$out" "of read")" false)"
check "names nothing else, since each name is split across two literals" "$(is "$(grep -c . <<<"$out")" 3)"
rm "$root/$dir/test_groups.bzl"

echo "case: rule 1 takes a load() of Starlark's shape and refuses each one Starlark does not"
cat > "$root/$dir/test_groups.bzl" <<'BZL'
load("//bazel/go:defs.bzl", "anchored", part = "go_test_part")
load("//bazel/go:defs.bzl", part2 = "go_test_part", "anchored")
load("defs.bzl", "anchored")
load("//a:b.bzl", anchored)
load("//a:b.bzl", "_private")
load("//a:b.bzl", name = anchored)
load("//a:b.bzl")
GROUPS = [["TestA"]]
pass
BZL
defaults
run_check groups_load
check "exits 1" "$(is "$status" 1)"
check "takes a load of a label with a symbol and an alias" \
  "$(is "$(contains "$out" "test_groups.bzl:1: ")" false)"
check "takes an alias written before a bare symbol, which Starlark takes" \
  "$(is "$(contains "$out" "test_groups.bzl:2: ")" false)"
check "refuses a first argument that is no label" \
  "$(contains "$out" "^$dir/test_groups.bzl:3: this check does not read the load() of line 3, which Starlark refuses: its first argument 'defs.bzl' is no label")"
check "refuses a symbol that is no string" \
  "$(contains "$out" "^$dir/test_groups.bzl:4: this check does not read the load() of line 4, which Starlark refuses: the argument anchored is no string and no name = string")"
check "refuses a private symbol" \
  "$(contains "$out" "^$dir/test_groups.bzl:5: this check does not read the load() of line 5, which Starlark refuses: the symbol '_private' is private")"
check "refuses an alias bound to no string" \
  "$(contains "$out" "^$dir/test_groups.bzl:6: this check does not read the load() of line 6, which Starlark refuses: the argument name = anchored is no string and no name = string")"
check "refuses a load that names no symbol" \
  "$(contains "$out" "^$dir/test_groups.bzl:7: this check does not read the load() of line 7, which Starlark refuses: it names no symbol to load")"
check "refuses a pass, which no group file of this repository writes" \
  "$(contains "$out" "^$dir/test_groups.bzl:9: this check does not read the statement pass")"
check "names nothing else" "$(is "$(grep -c . <<<"$out")" 6)"
rm "$root/$dir/test_groups.bzl"

echo "case: rule 1 refuses a load() Starlark's parser refuses, and names the missing tests of its file all the same"
cat > "$root/$dir/test_groups.bzl" <<'BZL'
load(alias = "second", ":helper.bzl", "first")
load(":helper.bzl", , "first")
load(":helper.bzl", b"first")
load(":helper.bzl", 1)
load(":helper.bzl", "first",)
GROUPS = [[
    "TestGoneLoadFile",
]]
BZL
defaults
run_check groups_load_malformed
check "exits 1" "$(is "$status" 1)"
check "refuses an alias where the module's label stands" \
  "$(contains "$out" "^$dir/test_groups.bzl:1: this check does not read the load() of line 1, which Starlark refuses: its first argument alias = 'second' is an alias, where the module's label stands")"
check "refuses an empty argument between two commas" \
  "$(contains "$out" "^$dir/test_groups.bzl:2: this check does not read the load() of line 2, which Starlark refuses: it holds an argument that is empty")"
check "refuses a bytes operand instead of failing on it" \
  "$(contains "$out" "^$dir/test_groups.bzl:3: this check does not read the load() of line 3, which Starlark refuses: the argument b\"first\" is no string")"
check "refuses a number operand" \
  "$(contains "$out" "^$dir/test_groups.bzl:4: this check does not read the load() of line 4, which Starlark refuses: the argument 1 is no string and no name = string")"
check "takes a load that ends in one comma" \
  "$(is "$(contains "$out" "test_groups.bzl:5: ")" false)"
check "names the missing test of the file, which no refusal hides" \
  "$(contains "$out" "^$dir/test_groups.bzl:7: its group names TestGoneLoadFile, which no _test.go file of $dir")"
check "names nothing else" "$(is "$(grep -c . <<<"$out")" 5)"
rm "$root/$dir/test_groups.bzl"

echo "case: rule 1 reads a long concatenation, and names a file's tests whatever else the file holds"
{
  printf 'GROUPS = [[\n    "TestGoneConcatenated",\n]]\nLETTERS = "Te" + "stA"'
  for _ in $(seq 1200); do printf ' + ""'; done
  printf '\n'
} > "$root/$dir/test_groups.bzl"
defaults
run_check groups_concatenation
check "exits 1" "$(is "$status" 1)"
check "names the missing test of the file" \
  "$(contains "$out" "^$dir/test_groups.bzl:2: its group names TestGoneConcatenated, which no _test.go file of $dir")"
check "reads the concatenation itself, which names a declared test" "$(is "$(grep -c . <<<"$out")" 1)"
printf 'GROUPS = [\n    "TestGoneUnterminated",\n    "oops\n' > "$root/$dir/test_groups.bzl"
run_check groups_unterminated
check "fails an unterminated string" "$(is "$status" 1)"
check "names the missing test its lines hold" \
  "$(contains "$out" "^$dir/test_groups.bzl:2: its group names TestGoneUnterminated, which no _test.go file of $dir")"
check "names the statement it cannot read" \
  "$(contains "$out" "^$dir/test_groups.bzl:3: this check does not read a statement Python's parser")"
check "names nothing else" "$(is "$(grep -c . <<<"$out")" 2)"
printf 'GROUPS = [\n    "TestGoneBytes",\n]\n\xff\xfe = 1\n' > "$root/$dir/test_groups.bzl"
run_check groups_bytes
check "fails bytes that are no UTF-8 text" "$(is "$status" 1)"
check "names the missing test its lines hold" \
  "$(contains "$out" "^$dir/test_groups.bzl:2: its group names TestGoneBytes, which no _test.go file of $dir")"
check "names the bytes it cannot read" \
  "$(contains "$out" "^$dir/test_groups.bzl:1: this check does not read bytes this check cannot read as UTF-8 text")"
check "names nothing else" "$(is "$(grep -c . <<<"$out")" 2)"
rm "$root/$dir/test_groups.bzl"

echo "case: rule 1 refuses a path it cannot read as a regular file, and reads every other group file of the run"
other=packages/daemon/internal/other
mkdir -p "$root/$other"
printf 'GROUPS = [\n    "TestGoneOther",\n]\n' > "$root/$other/test_groups.bzl"
for shape in directory dangling loop pipe gone; do
  rm -rf "$root/$dir/test_groups.bzl"
  case $shape in
    directory) mkdir "$root/$dir/test_groups.bzl"; refusal="a path that is no regular file" ;;
    dangling) ln -s nowhere "$root/$dir/test_groups.bzl"; refusal="a path this check cannot open" ;;
    loop) ln -s test_groups.bzl "$root/$dir/test_groups.bzl"; refusal="a path this check cannot open" ;;
    pipe) python3 -c 'import os, sys; os.mkfifo(sys.argv[1])' "$root/$dir/test_groups.bzl"
      refusal="a path that is no regular file" ;;
    gone) ln -s gone/test_groups.bzl "$root/$dir/test_groups.bzl"; refusal="a path this check cannot open" ;;
  esac
  run_check "groups_$shape"
  check "$shape: exits 1" "$(is "$status" 1)"
  check "$shape: refuses the path, naming what it is" \
    "$(contains "$out" "^$dir/test_groups.bzl:1: this check does not read $refusal")"
  check "$shape: names the missing test of the other group file of the run" \
    "$(contains "$out" "^$other/test_groups.bzl:2: its group names TestGoneOther, which no _test.go file of $other")"
  check "$shape: names nothing else" "$(is "$(grep -c . <<<"$out")" 2)"
done
rm -rf "$root/$dir/test_groups.bzl" "${root:?}/$other"

echo "case: rule 1 reports what it read before a failure, and refuses the path of each failure it meets"
other=packages/daemon/internal/other
mkdir -p "$root/$other"
printf 'GROUPS = [\n    "TestGoneOther",\n]\n' > "$root/$other/test_groups.bzl"
printf 'GROUPS = [\n    "TestGoneFaulted",\n]\n' > "$root/$dir/test_groups.bzl"
# Each fault is injected into the one call the checker makes on this path (the FAULT reader of
# check.py), so the run is ordinary but for it.
mark=$work/fault-ran
for fault in open fstat read close pipe unlink; do
  case $fault in
    open) refusal="a path this check cannot open (Permission denied)"; keeps=false ;;
    fstat|read) refusal="a path this check cannot read (Input/output error)"; keeps=false ;;
    close) refusal="a path this check cannot close (Input/output error)"; keeps=true ;;
    pipe|unlink) refusal=; keeps=true ;;
  esac
  rm -f "$mark"
  FAULT=$fault FAULT_PATH="$dir/test_groups.bzl" FAULT_MARK="$mark" run_check "groups_fault_$fault"
  check "$fault: exits 1" "$(is "$status" 1)"
  case $fault in
    pipe)
      check "$fault: the file was replaced while the checker held it, not after the run" \
        "$(is "$(cat "$mark" 2> /dev/null)" pipe)"
      check "$fault: the path is a pipe now, so the checker read no file of this path" \
        "$(is "$([ -p "$root/$dir/test_groups.bzl" ] && echo true || echo false)" true)" ;;
    unlink)
      check "$fault: the file was removed while the checker held it, not after the run" \
        "$(is "$(cat "$mark" 2> /dev/null)" unlink)"
      check "$fault: the path is gone now, so the checker read no file of this path" \
        "$(is "$([ -e "$root/$dir/test_groups.bzl" ] && echo true || echo false)" false)" ;;
  esac
  if [ -n "$refusal" ]; then
    check "$fault: refuses the path, in the system's own words" \
      "$(contains "$out" "^$dir/test_groups.bzl:1: this check does not read $refusal")"
  else
    check "$fault: refuses nothing, since the descriptor it read from holds the file" \
      "$(is "$(contains "$out" "this check does not read")" false)"
  fi
  if [ "$keeps" = true ]; then
    check "$fault: keeps the names of the bytes it read" \
      "$(contains "$out" "^$dir/test_groups.bzl:2: its group names TestGoneFaulted, which no _test.go file of $dir")"
  else
    check "$fault: names nothing of a file it never read" \
      "$(is "$(contains "$out" "its group names TestGoneFaulted")" false)"
  fi
  check "$fault: the other group file of the run still reports" \
    "$(contains "$out" "^$other/test_groups.bzl:2: its group names TestGoneOther, which no _test.go file of $other")"
  rm -f "$root/$dir/test_groups.bzl"
  printf 'GROUPS = [\n    "TestGoneFaulted",\n]\n' > "$root/$dir/test_groups.bzl"
done
closed=$root/packages/daemon/internal/closed
mkdir -p "$closed"
printf 'GROUPS = [["TestGoneClosedTarget"]]\n' > "$closed/held.bzl"
chmod 000 "$closed"
if ! cat "$closed/held.bzl" > /dev/null 2>&1; then
  rm -f "$root/$dir/test_groups.bzl"
  ln -s "$closed/held.bzl" "$root/$dir/test_groups.bzl"
  run_check groups_fault_target
  check "an inaccessible target: exits 1" "$(is "$status" 1)"
  check "an inaccessible target: refuses the path" \
    "$(contains "$out" "^$dir/test_groups.bzl:1: this check does not read a path this check cannot open (Permission denied)")"
  check "an inaccessible target: the other group file of the run still reports" \
    "$(contains "$out" "^$other/test_groups.bzl:2: its group names TestGoneOther, which no _test.go file of $other")"
else
  echo "  SKIP: this user reads a directory of mode 000, so a symlink to an inaccessible target cannot be made"
fi
chmod 755 "$closed"
rm -rf "$root/$dir/test_groups.bzl" "${root:?}/$other" "${closed:?}"

echo "case: rule 1 refuses a group whose value Starlark and Python read differently, and names what a line holds"
printf 'package daemon\n\nimport "testing"\n\nfunc TestExisting(t *testing.T) {}\n' > "$root/$dir/existing_test.go"
cat > "$root/$dir/test_groups.bzl" <<'BZL'
NAMES = """
"TestPlantedMissingName",
"""
GROUPS = [[NAMES.strip()[1:-2] if type([]) == "list" else "TestExisting"]]
BZL
defaults
run_check groups_starlark
check "exits 1" "$(is "$status" 1)"
check "names the name the group's Starlark value gives, which a Python run hides" \
  "$(contains "$out" "^$dir/test_groups.bzl:2: its group names TestPlantedMissingName, which no _test.go file of $dir")"
check "refuses the group it does not read" \
  "$(contains "$out" "^$dir/test_groups.bzl:4: this check does not read the expression NAMES.strip()\[1:-2\] if type(\[\]) == 'list' else 'TestExisting'")"
check "names nothing else" "$(is "$(grep -c . <<<"$out")" 2)"
sed -i 's/TestPlantedMissingName/TestExisting/' "$root/$dir/test_groups.bzl"
run_check groups_starlark_valid
check "the control: with a declared name, only the refusal stands" "$(is "$status" 1)"
check "names the refusal and nothing else" \
  "$(is "$(grep -c . <<<"$out")" 1)"
rm "$root/$dir/test_groups.bzl" "$root/$dir/existing_test.go"

fi

if [[ $group == all || $group == duplicate-runs ]]; then

echo "case: rule 5 fails naming a test a race part runs that the race wrapper's skip does not take"
defaults
skip='^(TestPackOne|TestPackTwo)$$'
run_check skip_dropped
check "exits 1" "$(is "$status" 1)"
check "names the wrapper, the test and the part that runs it" \
  "$(contains "$out" "^$pkg:daemon_test: its -test.skip does not take TestA, which $pkg:daemon_group1_test runs by its -test.run in the same build, so CI runs it in both")"
check "names no other test" "$(is "$(grep -c . <<<"$out")" 1)"

echo "case: rule 5 fails naming a test two race parts both run"
defaults
extra="$(part daemon_group2_test on '^(TestA)$$')
"
run_check two_parts
check "exits 1" "$(is "$status" 1)"
check "names the test and both parts" \
  "$(contains "$out" "^//$dir: TestA is in the -test.run of both $pkg:daemon_group1_test and $pkg:daemon_group2_test, which run it in the same build, so CI runs it twice")"
check "names no other test" "$(is "$(grep -c . <<<"$out")" 1)"
skip='^(TestA|TestB|TestPackOne|TestPackTwo)$$'
extra="$(part daemon_group2_test on '^(TestB)$$')
"
run_check two_parts_control
check "the control: exits 0 once the second part runs TestB, which the wrapper skips" "$(is "$status" 0)"
check "the control says nothing" "$(is "$out" "")"

echo "case: rule 5 distinguishes disjoint subtests and skip splits without overlooking overlapping selections"
defaults
skip='^(TestPackOne|TestPackTwo)$$|^TestA$$/^2[.]15[.]3$$/^release$$|^TestA$$/^2[.]15[.]3$$/^abort$$'
group1_run='^TestA$$/^2[.]15[.]3$$/^release$$'
extra="$(part daemon_group2_test on '^TestA$$/^2[.]15[.]3$$/^abort$$')"$'\n'
run_check disjoint_subtests
check "different literal subtests cover their listed skips without duplicate work" "$(is "$status:$out" '0:')"
skip='^(TestPackOne|TestPackTwo)$$|^TestA$$/^2[.]15[.]3$$/^release$$|^TestA$$/^2[.]15[.]4$$/^release$$'
extra="$(part daemon_group2_test on '^TestA$$/^2[.]15[.]4$$/^release$$')"$'\n'
run_check disjoint_subtest_versions
check "a different literal parent also separates equal leaf names" "$(is "$status:$out" '0:')"
skip="'^(TestPackOne|TestPackTwo)\$\$|^TestA\$\$/'^a#c\$\$'|^TestA\$\$/'^a#d\$\$"
group1_run="'^TestA\$\$/'^a#c\$\$"
extra="$(part daemon_group2_test on "'^TestA\$\$/'^a#d\$\$")"$'\n'
run_check hash_not_comment
check "an unquoted # inside a tokenized selector is literal, not a comment" "$(is "$status:$out" '0:')"
defaults
skip='^(TestA|TestPackOne|TestPackTwo)$$'
group1_run='^TestA$$'
group1_skip='^TestA$$/^two$$'
extra="$(part daemon_group2_test on '^TestA$$/^two$$')"$'\n'
run_check skip_partition_pass
check "whole test minus two beside two alone passes" "$(is "$status:$out" '0:')"
extra="$(part daemon_group2_test on '^TestA$$/^(one|two)$$')"$'\n'
run_check skip_partition_overlap_list
check "whole test minus two beside (one|two) fails: exits 1" "$(is "$status" 1)"
check "names both overlapping parts" \
  "$(contains "$out" "^//$dir: TestA is in the -test.run of both $pkg:daemon_group1_test and $pkg:daemon_group2_test")"
extra="$(part daemon_group2_test on '^TestA$$' -test.skip '^TestA$$/^one$$')"$'\n'
run_check skip_partition_overlap_both
check "whole test minus two beside whole test minus one fails: exits 1" "$(is "$status" 1)"
check "names both overlapping parts" \
  "$(contains "$out" "^//$dir: TestA is in the -test.run of both $pkg:daemon_group1_test and $pkg:daemon_group2_test")"
defaults
group1_run='^TestA$$/^two$$'
extra="$(part daemon_group2_test on '^TestA$$' -test.skip '^TestA$$/^two$$')"$'\n'
run_check skip_partition_second
check "two alone beside whole test minus two passes, whichever part skips" "$(is "$status:$out" '0:')"
defaults
skip='^(TestPackOne|TestPackTwo)$$|^TestA$$/^(one|two|three)$$'
group1_run='^TestA$$/^(one|two)$$'
extra="$(part daemon_group2_test on '^TestA$$/^(two|three)$$')"$'\n'
run_check overlap_subtest_lists
check "two subtest lists sharing two fail: exits 1" "$(is "$status" 1)"
check "names both overlapping parts" \
  "$(contains "$out" "^//$dir: TestA is in the -test.run of both $pkg:daemon_group1_test and $pkg:daemon_group2_test")"
defaults
skip='^(TestPackOne|TestPackTwo)$$|^TestA$$/^2[.]15[.]3$$/^release$$|^TestA$$/^2[.]15[.]3$$/^abort$$'
group1_run='^TestA$$/^2[.]15[.]3$$/^release$$'
for selection in \
  "'^TestA\$\$/^2\\.15\\.3\$\$/^release\$\$'" \
  '^TestA$$/^2[.]15[.]3$$/^(release|abort)$$' \
  '^TestA$$/^2[.]15[.]3$$/^rel' \
  '^TestA$$/^2[.]15[.]3$$' \
  '^TestA$$'; do
  extra="$(part daemon_group2_test on "$selection")"$'\n'
  run_check overlapping_subtests
  check "$selection overlaps the first part: exits 1" "$(is "$status" 1)"
  check "names both overlapping public parts" \
    "$(contains "$out" "^//$dir: TestA is in the -test.run of both $pkg:daemon_group1_test and $pkg:daemon_group2_test")"
done
extra=
defaults
skip='^(TestPackOne|TestPackTwo)$$'
group1_run='^TestA$$/^2[.]15[.]3$$/^release$$'
run_check unskipped_subtest_parent
check "a subtest part still requires the whole runner to skip its subtest" "$(is "$status" 1)"
check "names the unskipped subtest and the public part" \
  "$(contains "$out" "^$pkg:daemon_test: its -test.skip does not take TestA/2.15.3/release, which $pkg:daemon_group1_test runs")"
skip='^(TestPackOne|TestPackTwo)$$|^TestA$$/^one$$'
group1_run='^TestA$$/^one$$|^TestA$$/^two$$'
run_check partial_runner_skip
check "a runner skipping only one of a part's two subtests fails: exits 1" "$(is "$status" 1)"
check "names only the unskipped subtest" \
  "$(is "$(grep -c . <<<"$out"):$(contains "$out" "^$pkg:daemon_test: its -test.skip does not take TestA/two, which $pkg:daemon_group1_test runs")" '1:true')"
skip='^(TestPackOne|TestPackTwo)$$|^TestA$$/^one$$|^TestA$$'
group1_run='^TestA$$'
run_check skip_order_body_not_skipped
check "a subtest skip placed before a whole-test skip leaves the body running in Go: exits 1" "$(is "$status" 1)"
check "names the unskipped whole test" \
  "$(contains "$out" "^$pkg:daemon_test: its -test.skip does not take TestA, which $pkg:daemon_group1_test runs")"
defaults
group1_run='^TestA$$/^one$$'
group1_skip='^TestA$$/^one$$'
run_check skipped_subtest_part
check "a part that skips its selected subtest cannot cover the parent's skip" "$(is "$status" 1)"
check "names the parent that no remaining part runs" \
  "$(contains "$out" "^$pkg:daemon_test: its -test.skip takes TestA, which no other Go test target")"
check "the part cannot cover its own skip either" \
  "$(contains "$out" "^$pkg:daemon_group1_test: its -test.skip takes TestA/one, which no other Go test target")"
check "both orphan skips are reported" "$(is "$(grep -c . <<<"$out")" 2)"

echo "case: rule 5 reads a run by what it does, not by how its flags and gotags are written"
defaults
extra="$(part daemon_group2_test on '^(TestA)$$' -test.count=1)"$'\n'
run_check count_one
check "a part with -test.count=1, go test's default, runs as daemon_group1_test does: exits 1" "$(is "$status" 1)"
check "names both parts" \
  "$(contains "$out" "^//$dir: TestA is in the -test.run of both $pkg:daemon_group1_test and $pkg:daemon_group2_test")"
extra="$(part daemon_group2_test on '^(TestA)$$' -test.fuzz=)"$'\n'
run_check fuzz_none
check "a part whose -test.fuzz is empty fuzzes nothing: exits 1" "$(is "$status" 1)"
check "names both parts" \
  "$(contains "$out" "^//$dir: TestA is in the -test.run of both $pkg:daemon_group1_test and $pkg:daemon_group2_test")"
extra="$(part daemon_group2_test on '^(TestA)$$' -test.cpu=)"$'\n'
run_check cpu_none
check "a part whose -test.cpu is empty runs on go test's default: exits 1" "$(is "$status" 1)"
check "names both parts" \
  "$(contains "$out" "^//$dir: TestA is in the -test.run of both $pkg:daemon_group1_test and $pkg:daemon_group2_test")"
printf '//go:build alpha && beta\n\npackage daemon\n' > "$root/$dir/alpha_beta.go"
extra=$(
  RULE_GOTAGS=alpha,beta part daemon_ab_test on '^(TestA)$$'
  RULE_GOTAGS=beta,alpha part daemon_ba_test on '^(TestA)$$'
)$'\n'
run_check gotags_order
check "two parts whose gotags differ only in their order: exits 1" "$(is "$status" 1)"
check "names those two parts" \
  "$(contains "$out" "^//$dir: TestA is in the -test.run of both $pkg:daemon_ab_test and $pkg:daemon_ba_test")"
check "names no other pair" "$(is "$(grep -c . <<<"$out")" 1)"
extra=
rm "$root/$dir/alpha_beta.go"

echo "case: a flattened configured tag list and its default branch are the same build"
for tag in testhooks smoke; do printf '//go:build %s\n\npackage daemon\n' "$tag" > "$root/$dir/${tag}_only.go"; done
extra=$(
  RULE_GOTAGS=testhooks,smoke,testhooks part daemon_configured_test on '^(TestA)$$'
  RULE_GOTAGS=testhooks part daemon_default_test on '^(TestA)$$'
)$'\n'
run_check configured_default
check "the two parts both run TestA: exits 1" "$(is "$status" 1)"
check "names the configured and explicit-default parts" \
  "$(contains "$out" "^//$dir: TestA is in the -test.run of both $pkg:daemon_configured_test and $pkg:daemon_default_test")"
check "names no other pair" "$(is "$(grep -c . <<<"$out")" 1)"
extra=$(
  RULE_GOTAGS=testhooks,smoke,testhooks part daemon_configured_test on '^(TestA)$$'
  RULE_GOTAGS=testhooks,smoke part daemon_default_test on '^(TestA)$$'
)$'\n'
run_check configured_feature
check "the control: a real feature tag makes a different build: exits 0" "$(is "$status" 0)"
check "the control says nothing" "$(is "$out" "")"
extra=
rm "$root/$dir/testhooks_only.go" "$root/$dir/smoke_only.go"

echo "case: rule 5 holds a skip that hands one part its tests to every part of its build"
defaults
extra="$(part daemon_check_states_test on '^(TestB)$$')"$'\n'
run_check check_states_part
check "exits 1 while the skip takes the group's TestA and not the check-states part's TestB" "$(is "$status" 1)"
check "names TestB and the check-states part" \
  "$(contains "$out" "^$pkg:daemon_test: its -test.skip does not take TestB, which $pkg:daemon_check_states_test runs by its -test.run in the same build")"
check "names nothing of the part whose test the skip takes" "$(is "$(grep -c . <<<"$out")" 1)"
skip='^(TestA|TestB|TestPackOne|TestPackTwo)$$'
run_check check_states_part_skipped
check "exits 0 once the skip takes TestB too" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"
extra=

echo "case: rule 5 exempts only TestRegistryMoves across the three registry map targets"
reg_dir=tools/moves/registry
reg_pkg="//$reg_dir"
mkdir -p "$root/$reg_dir"
printf 'module example.com/tools\n\ngo 1.21\n' > "$root/tools/go.mod"
printf 'package registry_test\n\nimport "testing"\n\nfunc TestRegistryMoves(t *testing.T) {}\n\nfunc TestOrdinary(t *testing.T) {}\n\nfunc TestFold(t *testing.T) {}\n\nfunc TestFormat(t *testing.T) {}\n\nfunc TestFixture(t *testing.T) {}\n' \
  > "$root/$reg_dir/registry_test.go"
registry_rules() {
  rule "$reg_pkg:registry_test" sh_test - "deadline:30" "$reg_pkg:registry_test_inner" 30 '$(rootpath :registry_test_inner)' -test.skip "$1"
  rule "$reg_pkg:registry_fold_test" sh_test - "deadline:30" "$reg_pkg:registry_test_inner" 30 '$(rootpath :registry_test_inner)' -test.run "$2"
  rule "$reg_pkg:registry_format_test" sh_test - "deadline:60" "$reg_pkg:registry_test_inner" 60 '$(rootpath :registry_test_inner)' -test.run "$3"
  rule "$reg_pkg:registry_fixtures_test" sh_test - "deadline:30" "$reg_pkg:registry_test_inner" 30 '$(rootpath :registry_test_inner)' -test.run "$4"
  rule "$reg_pkg:registry_test_inner" go_test auto "ci-inner,manual" "$reg_pkg:all_files"
}
defaults
extra="$(registry_rules '^(TestFold|TestFormat|TestFixture)$$' '^(TestRegistryMoves|TestFold)$$' '^(TestRegistryMoves|TestFormat)$$' '^(TestFixture)$$')"$'\n'
run_check registry_map_targets_ok
check "three map targets sharing TestRegistryMoves with disjoint fixtures: exits 0" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"
extra="$(registry_rules '^(TestFold|TestFormat|TestFixture)$$' '^(TestRegistryMoves|TestFold)$$' '^(TestRegistryMoves|TestFormat)$$' '^(TestRegistryMoves|TestFixture)$$')"$'\n'
run_check registry_fixtures_moves_refused
check "registry_fixtures_test running TestRegistryMoves: exits 1" "$(is "$status" 1)"
check "refuses registry_test vs registry_fixtures_test" \
  "$(contains "$out" "^$reg_pkg:registry_test: its -test.skip does not take TestRegistryMoves, which $reg_pkg:registry_fixtures_test runs by its -test.run in the same build")"
check "refuses registry_fixtures_test vs registry_fold_test" \
  "$(contains "$out" "^//$reg_dir: TestRegistryMoves is in the -test.run of both $reg_pkg:registry_fixtures_test and $reg_pkg:registry_fold_test")"
check "refuses registry_fixtures_test vs registry_format_test" \
  "$(contains "$out" "^//$reg_dir: TestRegistryMoves is in the -test.run of both $reg_pkg:registry_fixtures_test and $reg_pkg:registry_format_test")"
check "names those three pairs and nothing else" "$(is "$(grep -c . <<<"$out")" 3)"
extra="$(registry_rules '^(TestFold|TestFormat|TestFixture)$$' '^(TestRegistryMoves|TestFold)$$' '^(TestRegistryMoves|TestFormat|TestFold)$$' '^(TestFixture)$$')"$'\n'
run_check registry_other_test_duplicated
check "another test duplicated across registry_fold_test and registry_format_test: exits 1" "$(is "$status" 1)"
check "names TestFold on both parts" \
  "$(contains "$out" "^//$reg_dir: TestFold is in the -test.run of both $reg_pkg:registry_fold_test and $reg_pkg:registry_format_test")"
check "names no other finding" "$(is "$(grep -c . <<<"$out")" 1)"
extra="$(registry_rules '^(TestFormat|TestFixture)$$' '^(TestRegistryMoves|TestFold)$$' '^(TestRegistryMoves|TestFormat)$$' '^(TestFixture)$$')"$'\n'
run_check registry_other_test_unskipped
check "another test missing from registry_test skip: exits 1" "$(is "$status" 1)"
check "names registry_test skip missing TestFold" \
  "$(contains "$out" "^$reg_pkg:registry_test: its -test.skip does not take TestFold, which $reg_pkg:registry_fold_test runs by its -test.run in the same build")"
check "names no other finding" "$(is "$(grep -c . <<<"$out")" 1)"
foreign_dir=tools/foreign
foreign_inner="//$foreign_dir:registry_test_inner"
mkdir -p "$root/$foreign_dir"
cp "$root/$reg_dir/registry_test.go" "$root/$foreign_dir/registry_test.go"
extra=$(
  rule "$reg_pkg:registry_test" sh_test - "deadline:30" "$foreign_inner" 30 "\$(rootpath $foreign_inner)" \
    -test.skip '^(TestFold|TestFormat|TestFixture)$$'
  rule "$reg_pkg:registry_fold_test" sh_test - "deadline:30" "$foreign_inner" 30 "\$(rootpath $foreign_inner)" \
    -test.run '^(TestRegistryMoves|TestFold)$$'
  rule "$reg_pkg:registry_format_test" sh_test - "deadline:60" "$foreign_inner" 60 "\$(rootpath $foreign_inner)" \
    -test.run '^(TestRegistryMoves|TestFormat)$$'
  rule "$reg_pkg:registry_fixtures_test" sh_test - "deadline:30" "$foreign_inner" 30 "\$(rootpath $foreign_inner)" \
    -test.run '^(TestFixture)$$'
  rule "$foreign_inner" go_test auto "ci-inner,manual" "//$foreign_dir:all_files"
)$'\n'
run_check registry_labels_foreign_inner
check "approved registry labels wrapping another package are not exempt: exits 1" "$(is "$status" 1)"
check "names registry_test skip missing the foreign fold part's TestRegistryMoves" \
  "$(contains "$out" "^$reg_pkg:registry_test: its -test.skip does not take TestRegistryMoves, which $reg_pkg:registry_fold_test runs by its -test.run in the same build")"
check "names registry_test skip missing the foreign format part's TestRegistryMoves" \
  "$(contains "$out" "^$reg_pkg:registry_test: its -test.skip does not take TestRegistryMoves, which $reg_pkg:registry_format_test runs by its -test.run in the same build")"
check "names the foreign package and both registry parts" \
  "$(contains "$out" "^//$foreign_dir: TestRegistryMoves is in the -test.run of both $reg_pkg:registry_fold_test and $reg_pkg:registry_format_test")"
check "names all three foreign-package duplicates and nothing else" "$(is "$(grep -c . <<<"$out")" 3)"

rm -rf "$root/tools"
printf 'package daemon\n\nimport "testing"\n\nfunc TestRegistryMoves(t *testing.T) {}\n' > "$root/$dir/other_pkg_moves_test.go"
defaults
extra=$(
  part daemon_group2_test on '^(TestRegistryMoves)$$'
  part daemon_group3_test on '^(TestRegistryMoves)$$'
)$'\n'
run_check other_pkg_registry_moves
check "TestRegistryMoves in another package is not exempt: exits 1" "$(is "$status" 1)"
check "names both parts in the other package" \
  "$(contains "$out" "^//$dir: TestRegistryMoves is in the -test.run of both $pkg:daemon_group2_test and $pkg:daemon_group3_test")"
check "names the wrapper skip in the other package" \
  "$(contains "$out" "^$pkg:daemon_test: its -test.skip does not take TestRegistryMoves, which $pkg:daemon_group2_test runs by its -test.run in the same build")"
rm "$root/$dir/other_pkg_moves_test.go"
extra=

echo "case: rule 5 reads a test on two servers of one package as two runs only where each part starts one the other does not"
two_servers() {
  extra="$(timed_service_part daemon_pg17_test "$1" -test.run '^(TestB)$$'; service_part daemon_pg18_test "$2" -test.run '^(TestB)$$')"$'\n'
}
both_run_it="^//$dir: TestB is in the -test.run of both $pkg:daemon_pg17_test and $pkg:daemon_pg18_test, which run it in the same build"
defaults
skip='^(TestA|TestB|TestPackOne|TestPackTwo)$$'
two_servers //bazel/postgres:server17 //bazel/postgres:server
run_check other_server
check "exits 0 while one part starts PostgreSQL 17 and the other PostgreSQL 18" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"
two_servers //bazel/postgres:server //bazel/postgres:server
run_check same_server
check "exits 1 where both parts start one server" "$(is "$status" 1)"
check "names the test and both parts" "$(contains "$out" "$both_run_it")"
two_servers //bazel/postgres:server //bazel/nats:server
run_check server_of_another_package
check "exits 1 where one part starts PostgreSQL and the other NATS" "$(is "$status" 1)"
check "names the test and both parts" "$(contains "$out" "$both_run_it")"
two_servers //bazel/postgres:server17,//bazel/nats:server //bazel/postgres:server
run_check other_server_and_nats
check "exits 0 where the part on PostgreSQL 17 starts NATS too" "$(is "$status" 0)"
two_servers //bazel/postgres:server //bazel/postgres:server,//bazel/nats:server
run_check added_server
check "exits 1 where one part only adds a server to the other's" "$(is "$status" 1)"
check "names the test and both parts" "$(contains "$out" "$both_run_it")"
check "names no other test" "$(is "$(grep -c . <<<"$out")" 1)"

echo "case: rule 5 holds a skip to a part's tests whatever server the part starts"
defaults
skip='^(TestA|TestB|TestPackOne|TestPackTwo)$$'
whole_and_part() {
  extra="$(timed_service_part daemon_pg17_test //bazel/postgres:server17 -test.run '^(TestB)$$'; service_part daemon_pg18_test //bazel/postgres:server -test.skip "$1")"$'\n'
}
whole_and_part '^(TestA|TestPackOne|TestPackTwo)$$'
run_check skip_other_server
check "exits 1 while the skip does not take the part's TestB" "$(is "$status" 1)"
check "names the target, the test and the part" \
  "$(contains "$out" "^$pkg:daemon_pg18_test: its -test.skip does not take TestB, which $pkg:daemon_pg17_test runs by its -test.run in the same build")"
check "names no other test" "$(is "$(grep -c . <<<"$out")" 1)"
whole_and_part "$skip"
run_check skip_other_server_control
check "the control: exits 0 once the skip takes TestB" "$(is "$status" 0)"
check "the control says nothing" "$(is "$out" "")"
extra=

fi

if [[ $group == all || $group == builds-and-resources ]]; then

echo "case: rule 5 reads a part of another build or run shape as a run of its own"
printf '//go:build basebuild\n\npackage daemon\n' > "$root/$dir/basebuild.go"
defaults
other_builds() {
  printf '%s\n' "$(RULE_GC_GOOPTS="$1" part daemon_noinline_test on '^(TestA)$$')" \
    "$(RULE_GOTAGS=basebuild part daemon_basebuild_test on '^(TestA)$$')" \
    "$(RULE_X_DEFS=example.com/daemon.order=stamped part daemon_stamped_test on '^(TestA)$$')" \
    "$(part daemon_ten_runs_test on '^(TestA)$$' -test.count=10)" \
    "$(part daemon_plain_a_test auto '^(TestA)$$')"
}
extra="$(other_builds -l)"$'\n'
run_check other_builds
check "exits 0 while five parts run TestA again, each in a build or run shape of its own" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"
extra="$(other_builds '')"$'\n'
run_check other_builds_control
check "the control: exits 1 once the part without inlining builds as daemon_group1_test does" "$(is "$status" 1)"
check "the control names that part and daemon_group1_test" \
  "$(contains "$out" "^//$dir: TestA is in the -test.run of both $pkg:daemon_group1_test and $pkg:daemon_noinline_test, which run it in the same build")"
check "the control names no other part" "$(is "$(grep -c . <<<"$out")" 1)"
extra=
rm "$root/$dir/basebuild.go"

echo "case: rule 5 reads the tests each build compiles"
printf '//go:build race\n\npackage daemon\n\nimport "testing"\n\nfunc TestRaceTwin(t *testing.T) {}\n' \
  > "$root/$dir/twin_race_test.go"
printf '//go:build !race\n\npackage daemon\n\nimport "testing"\n\nfunc TestRaceTwin(t *testing.T) {}\n' \
  > "$root/$dir/twin_norace_test.go"
defaults
skip='^(TestA|TestRaceTwin|TestPackOne|TestPackTwo)$$'
extra=$(
  part daemon_twin_plain_test auto '^(TestRaceTwin)$$'
  part daemon_group2_test on '^(TestRaceTwin)$$'
  part daemon_group3_test on '^(TestRaceTwin)$$'
)$'\n'
run_check race_twin
check "two race parts that name the race file's twin: exits 1" "$(is "$status" 1)"
check "names the two race parts" \
  "$(contains "$out" "^//$dir: TestRaceTwin is in the -test.run of both $pkg:daemon_group2_test and $pkg:daemon_group3_test")"
check "names nothing else" "$(is "$(grep -c . <<<"$out")" 1)"
rm "$root/$dir/twin_race_test.go" "$root/$dir/twin_norace_test.go"
defaults
smoke_parts() {
  printf '%s\n' "$(RULE_GOTAGS="$1" part daemon_group2_test on '^(TestSmoke)$$')" \
    "$(RULE_GOTAGS="$1" part daemon_group3_test on '^(TestSmoke)$$')"
}
extra="$(smoke_parts '')"$'\n'
run_check smoke_untagged
check "two untagged parts that name the smoke file's test, which neither build compiles: exits 0" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"
extra="$(smoke_parts smoke)"$'\n'
run_check smoke_tagged
check "the control: exits 1 once both parts build with the smoke tag" "$(is "$status" 1)"
check "the control names the two parts" \
  "$(contains "$out" "^//$dir: TestSmoke is in the -test.run of both $pkg:daemon_group2_test and $pkg:daemon_group3_test")"
extra=

echo "case: rule 5 compares a target with every other, whatever its tag is called, unless the tag changes the program"
mkdir -p "$root/packages/daemon/internal/held"
printf 'package held\n\nconst Name = "held"\n' > "$root/packages/daemon/internal/held/held.go"
printf 'package daemon\n\nimport "example.com/daemon/internal/held"\n\nvar Name = held.Name\n' > "$root/$dir/daemon.go"
tagged_a() {
  defaults
  extra="$(RULE_GOTAGS="$1" part daemon_other_tag_test on '^(TestA)$$')"$'\n'
  run_check "$2"
}
tagged_file() {
  printf '//go:build %s\n\npackage %s\n%s' "$1" "$2" "${4-}" > "$root/packages/daemon/internal/$3"
}
twice="^//$dir: TestA is in the -test.run of both $pkg:daemon_group1_test and $pkg:daemon_other_tag_test"
tagged_file later daemon daemon/later_test.go $'\nimport "testing"\n\nfunc TestLater(t *testing.T) {}\n'
for tag in later named_by_no_file; do
  tagged_a "$tag" "tag_$tag"
  check "a part with the tag $tag, which changes no file of the program, names an untagged part's test: exits 1" "$(is "$status" 1)"
  check "$tag: names those two parts and nothing else" "$(is "$(grep -c . <<<"$out"):$(contains "$out" "$twice")" 1:true)"
done
extra="$(RULE_GOTAGS=later part daemon_other_tag_test on '^(TestB)$$')"$'\n'
run_check tag_unskipped
check "a part with such a tag that names a test the untagged runner does not skip: exits 1" "$(is "$status" 1)"
check "names the runner and the part" \
  "$(contains "$out" "^$pkg:daemon_test: its -test.skip does not take TestB, which $pkg:daemon_other_tag_test runs by its -test.run in the same build")"
extra="$(RULE_GOTAGS=later part daemon_other_tag_test on '^(TestLater)$$')"$'\n'
run_check tag_own_test
check "a part that names a test only its tag's build compiles: exits 0" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"
while read -r change constraint package file; do
  tagged_file "$constraint" "$package" "$file"
  tagged_a later "tag_changes_$change"
  check "the tag $change: another program, so exits 0" "$(is "$status:$out" 0:)"
  rm "$root/packages/daemon/internal/$file"
done <<'CHANGES'
adds_a_file_to_the_package later daemon daemon/later.go
adds_a_file_to_an_import later held held/later.go
takes_a_file_out_of_an_import !later held held/plain.go
takes_a_test_file_out !later daemon daemon/plain_test.go
CHANGES
tagged_file '!later' held held/plain_test.go
tagged_a later tag_test_of_an_import
check "a test file of an import is in no program of this package: exits 1" "$(is "$status" 1)"
check "names the two parts" "$(contains "$out" "$twice")"
tagged_file other daemon daemon/other.go
for tags in later,other other,later; do
  tagged_a "$tags" "tags_${tags/,/_}"
  check "the tags $tags, one of which changes the program: exits 0" "$(is "$status:$out" 0:)"
done
extra="$(RULE_GOTAGS=later,other part daemon_other_tag_test on '^(TestA)$$')"$'\n'"$(RULE_GOTAGS=other part daemon_third_test on '^(TestA)$$')"$'\n'
run_check tags_same_program
check "the tag that changes nothing leaves a part with both tags in the build of the other tag: exits 1" "$(is "$status" 1)"
check "names those two parts and nothing else" \
  "$(is "$(grep -c . <<<"$out"):$(contains "$out" "^//$dir: TestA is in the -test.run of both $pkg:daemon_other_tag_test and $pkg:daemon_third_test")" 1:true)"
tagged_file 'one || two' daemon daemon/either.go
extra="$(RULE_GOTAGS=one part daemon_other_tag_test on '^(TestA)$$')"$'\n'"$(RULE_GOTAGS=two part daemon_third_test on '^(TestA)$$')"$'\n'
run_check tags_same_change
check "two tags that add one and the same file make one build: exits 1" "$(is "$status" 1)"
check "names those two parts and nothing else" \
  "$(is "$(grep -c . <<<"$out"):$(contains "$out" "^//$dir: TestA is in the -test.run of both $pkg:daemon_other_tag_test and $pkg:daemon_third_test")" 1:true)"
rm -r "$root/packages/daemon/internal/held" "$root/$dir/daemon.go" "$root/$dir/later_test.go" "$root/$dir/other.go" "$root/$dir/either.go"
extra=

echo "case: each telemetry container part reserves 1,500 MB or more on its public target"
telemetry_dir=packages/envoy/internal/dispatch/telemetry
telemetry_pkg="//$telemetry_dir"
mkdir -p "$root/$telemetry_dir"
printf 'module example.com/envoy\n\ngo 1.21\n' > "$root/packages/envoy/go.mod"
printf 'package telemetry\n\nimport "testing"\n\nfunc TestOneRecord(t *testing.T) {}\n\nfunc TestAnother(t *testing.T) {}\n\nfunc TestNoLoss(t *testing.T) {}\n' \
  > "$root/$telemetry_dir/telemetry_test.go"
telemetry_part() {
  local name=$1 tags=$2 run=$3 inner_tags=${4:-ci-inner,manual}
  RULE_SERVICE="$telemetry_pkg:${name}_service" rule "$telemetry_pkg:$name" timed_service_test - "$tags" \
    "$telemetry_pkg:${name}_service,$telemetry_pkg:${name}_inner" 900 "\$(rootpath :${name}_service)" -test.run "$run"
  RULE_TEST="$telemetry_pkg:${name}_run" rule "$telemetry_pkg:${name}_service" service_test - "manual,ci-service-inner" \
    "$telemetry_pkg:${name}_inner" -test.run "$run"
  rule "$telemetry_pkg:${name}_run" sh_test - "manual,ci-service-inner" "$telemetry_pkg:${name}_inner"
  rule "$telemetry_pkg:${name}_inner" go_test auto "$inner_tags" \
    "$telemetry_pkg:all_files" -test.run "$run"
}
defaults
extra="$(rule "$telemetry_pkg:telemetry_test" go_test auto - "$telemetry_pkg:all_files")"$'\n'
run_check telemetry_no_parts
check "an empty set of telemetry container parts exits 1" "$(is "$status" 1)"
check "the error names the missing parts" "$(contains "$out" "$telemetry_pkg: no container parts were found")"
extra=$(
  telemetry_part telemetry_containers_one_record_test 'block-network,resources:memory:1500' '^(TestOneRecord)$$'
  telemetry_part telemetry_containers_1_test 'block-network' '^(TestAnother)$$' 'ci-inner,manual,resources:memory:1500'
)$'\n'
run_check telemetry_missing_memory
check "a reservation on the inner, but not the public part, exits 1" "$(is "$status" 1)"
check "the error names the unreserved public part" \
  "$(contains "$out" "$telemetry_pkg:telemetry_containers_1_test: its public target lacks resources:memory:1500")"
check "the reserved part is not named" "$(is "$(grep -c . <<<"$out")" 1)"
extra=$(
  telemetry_part telemetry_containers_one_record_test 'block-network,resources:memory:1500' '^(TestOneRecord)$$'
  telemetry_part telemetry_containers_1_test 'block-network,resources:memory:1499' '^(TestAnother)$$'
)$'\n'
run_check telemetry_small_memory
check "a smaller reservation exits 1" "$(is "$status" 1)"
check "the error names the part with the smaller reservation" \
  "$(contains "$out" "$telemetry_pkg:telemetry_containers_1_test: its public target lacks resources:memory:1500")"
extra=$(
  telemetry_part telemetry_containers_one_record_test 'block-network,resources:memory:1500' '^(TestOneRecord)$$'
  telemetry_part telemetry_containers_1_test 'block-network,resources:memory:1500' '^(TestAnother)$$'
  telemetry_part telemetry_containers_no_loss_test 'block-network,resources:memory:3000' '^(TestNoLoss)$$'
  rule "$telemetry_pkg:telemetry_test" go_test auto - "$telemetry_pkg:all_files"
)$'\n'
run_check telemetry_reserved
check "the control: every part reserves 1,500 MB or more, a two-replica part's more, and the ordinary test needs no reservation" "$(is "$status" 0)"
check "the control says nothing" "$(is "$out" "")"
extra=

fi

if (( PASS + FAIL == 0 )); then
  printf 'No Go name lists test cases ran for %s\n' "$group" >&2
  exit 1
fi
summary "go_name_lists.py reads each wrapper as its inner and holds the name lists through it"

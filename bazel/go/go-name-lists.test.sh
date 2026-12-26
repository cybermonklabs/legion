#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

group=${1-all}
if [ "$#" -eq 1 ] && [ "$group" = --parts ]; then
  printf '%s\n' query-graph coverage wrappers names duplicate-runs builds-and-resources
  exit 0
fi
if [ "$#" -gt 1 ]; then
  echo "usage: ${0##*/} [--parts | PART]" >&2
  exit 2
fi
case $group in
  all|query-graph|coverage|wrappers|names|duplicate-runs|builds-and-resources) ;;
  *) printf 'Unknown Go name lists test part: %s\n' "$group" >&2; exit 2 ;;
esac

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

runpy.run_path("bazel/go/go_name_lists.py", run_name="__main__")
PY

check_names() {
  (cd "$root" && PYTHONPATH=bazel/go PYTHONDONTWRITEBYTECODE=1 python3 "$work/check.py" "$@")
}

rule() {
  local IFS=$'\t' field
  local -a fields=("${RULE_SRCS-}" "${RULE_ENV-}" "${RULE_TEST-}" "${RULE_SERVICE-}" "${RULE_BINARIES-}"
    "${RULE_GOTAGS-}" "${RULE_GC_GOOPTS-}" "${RULE_X_DEFS-}" "$@")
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
    sources, env, test, service, binaries, gotags, gc_goopts, x_defs, label, kind, race, tags, data, *args = (
        line.removesuffix("\n").split("\t")
    )
    attributes = [{"name": "args", "stringListValue": args}, {"name": "tags", "stringListValue": listed(tags)},
                  {"name": "data", "stringListValue": listed(data)}]
    if sources:
        attributes.append({"name": "srcs", "stringListValue": listed(sources)})
    if race != "-":
        attributes.append({"name": "race", "stringValue": race})
    if env:
        key, _, value = env.partition("=")
        attributes.append({"name": "env", "stringDictValue": [{"key": key, "value": value}]})
    for name, text in (("test", test), ("service", service)):
        if text:
            attributes.append({"name": name, "stringValue": text})
    for name, text in (("binaries", binaries), ("gotags", gotags), ("gc_goopts", gc_goopts)):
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

defaults() {
  skip='^(TestA|TestPackOne|TestPackTwo)$$'
  group1_run='^(TestA)$$'
  group1_skip=
  pack_run='^(TestPackOne|TestPackTwo)$$'
  pack_inner='$(rootpath :daemon_plugin_pack_test_inner)'
  norace_race=auto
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
    rule "$pkg:daemon_group1_test_inner" go_test on "ci-inner,manual" "$pkg:all_files" -test.run "$group1_run" \
      ${group1_skip:+-test.skip} ${group1_skip:+"$group1_skip"}
    rule "$pkg:daemon_plugin_pack_test" sh_test - "deadline:900" "$pkg:daemon_plugin_pack_test_inner,//:package.json" \
      900 "$pack_inner" -test.run "$pack_run"
    rule "$pkg:daemon_plugin_pack_test_inner" go_test auto "ci-inner,manual" "$pkg:all_files" -test.run "$pack_run"
    rule "$pkg:daemon_norace_test" go_test "$norace_race" - "$pkg:all_files" -test.run '^(TestPlainOnly)$$'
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
extra=

echo "case: the wrapped targets' lists pass, each wrapper read as its inner under its own label"
defaults
extra=
run_check pass
check "exits 0" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"
check "asks one query, of every rule" "$(is "$(cat "$work/pass.log")" '//...')"

echo "case: the package-wide compiled-test API returns names filtered by tags and race"
status=0
out=$(cd "$root" && PYTHONPATH=bazel/go PYTHONDONTWRITEBYTECODE=1 python3 - "$dir" <<'PY'
import sys

from go_name_lists import built_tests

package = sys.argv[1]
base = frozenset({"TestA", "TestB", "TestC", "TestD", "TestE", "TestPackOne", "TestPackTwo"})
expected = {
    (package, (), False): base | {"TestPlainOnly"},
    (package, (), True): base,
    (package, ("smoke",), True): base | {"TestSmoke"},
}
actual = built_tests(set(expected))
print(actual == expected, all(isinstance(names, frozenset) for names in actual.values()),
      set().union(*actual.values()) == base | {"TestPlainOnly", "TestSmoke"})
PY
) || status=$?
check "returns flat immutable names for each real compiled build and a union of names" \
  "$(is "$status:$out" '0:True True True')"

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

echo "case: rule 2 fails naming a plugin-pack test the plugin-pack wrapper does not run"
defaults
pack_run='^(TestPackOne)$$'
run_check pack
check "exits 1" "$(is "$status" 1)"
check "names the test and the wrapper's public label" \
  "$(contains "$out" "^$dir/agentmodels_omp_test.go declares TestPackTwo, which $pkg:daemon_plugin_pack_test does not name")"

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

source_dir=packages/daemon/internal/sourceparts
source_pkg="//$source_dir"
mkdir -p "$root/$source_dir"
printf 'package sourceparts\n\nconst sourceMarker = true\n' > "$root/$source_dir/helper.go"
printf 'package sourceparts\n\nimport "testing"\n\nfunc TestSourcePhase(t *testing.T) {}\n' \
  > "$root/$source_dir/phase_test.go"
printf 'package sourceparts\n\nimport "testing"\n\nfunc TestSourceOther(t *testing.T) {}\n' \
  > "$root/$source_dir/other_test.go"
printf 'package sourceparts\n\nimport "testing"\n\nfunc TestSourceShared(t *testing.T) {}\n' \
  > "$root/$source_dir/common_test.go"
printf '//go:build smoke\n\npackage sourceparts\n\nimport "testing"\n\nfunc TestSourceSmoke(t *testing.T) {}\n' \
  > "$root/$source_dir/smoke_test.go"
source_family() {
  local name=$1 sources=$2 skip=$3 run=$4
  rule "$source_pkg:${name}_base_test" sh_test - deadline:1800 "$source_pkg:${name}_inner" \
    1800 "\$(rootpath :${name}_inner)" -test.skip "$skip"
  rule "$source_pkg:${name}_part_test" sh_test - deadline:1800 "$source_pkg:${name}_inner" \
    1800 "\$(rootpath :${name}_inner)" -test.run "$run"
  RULE_SRCS="$sources" rule "$source_pkg:${name}_inner" go_test on ci-inner,manual "$source_pkg:all_files"
}
source_defaults() {
  source_phase_sources=":phase_test.go,helper.go"
  source_other_sources="$source_pkg:other_test.go,$source_pkg:helper.go"
  source_phase_skip='^(TestSourcePhase)$$'
  source_other_skip='^(TestSourceOther)$$'
  source_phase_run='^(TestSourcePhase)$$'
  source_other_run='^(TestSourceOther)$$'
}
source_graph() {
  source_family phase "$source_phase_sources" "$source_phase_skip" "$source_phase_run"
  source_family other "$source_other_sources" "$source_other_skip" "$source_other_run"
}

echo "case: explicit source-disjoint binaries need no skip for tests absent from the base"
defaults
source_defaults
extra="$(source_graph)"$'\n'
run_check source_disjoint
check "exits 0 without cross-family skips" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"

echo "case: broad run patterns select only the roots each binary compiles"
source_phase_run='^TestSource'
source_other_run='^TestSource'
extra="$(source_graph)"$'\n'
run_check source_broad_patterns
check "exits 0 for source-disjoint parts with the same broad pattern" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"

echo "case: overlapping source lists still require the base to skip the part's root"
source_defaults
source_other_sources+=",$source_pkg:phase_test.go"
extra="$(source_graph)"$'\n'
run_check source_overlap
check "exits 1 for a root compiled into both binaries" "$(is "$status" 1)"
check "names the base, the shared root and the part" \
  "$(contains "$out" "^$source_pkg:other_base_test: its -test.skip does not take TestSourcePhase, which $source_pkg:phase_part_test runs by its -test.run in the same build")"
check "names no other overlap" "$(is "$(grep -c . <<<"$out")" 1)"
source_other_skip='^(TestSourcePhase|TestSourceOther)$$'
extra="$(source_graph)"$'\n'
run_check source_overlap_skipped
check "the control passes once the base skips the shared root" "$(is "$status" 0)"
check "the control says nothing" "$(is "$out" "")"

echo "case: two parts with overlapping source lists cannot run the same root"
source_defaults
source_phase_sources+=",$source_pkg:common_test.go"
source_other_sources+=",$source_pkg:common_test.go"
source_phase_skip='^(TestSourcePhase|TestSourceShared)$$'
source_other_skip='^(TestSourceOther|TestSourceShared)$$'
source_phase_run=$source_phase_skip
source_other_run=$source_other_skip
extra="$(source_graph)"$'\n'
run_check source_parts_overlap
check "exits 1 even though the two source lists differ" "$(is "$status" 1)"
check "names both parts and their shared root" \
  "$(contains "$out" "^$source_pkg: TestSourceShared is in the -test.run of both $source_pkg:other_part_test and $source_pkg:phase_part_test")"
check "names no other overlap" "$(is "$(grep -c . <<<"$out")" 1)"

echo "case: a part cannot name a compiled package root absent from its explicit sources"
source_defaults
source_phase_run='^(TestSourcePhase|TestSourceShared)$$'
extra="$(source_graph)"$'\n'
run_check source_part_missing_root
check "exits 1 instead of dropping the missing root from coverage" "$(is "$status" 1)"
check "names the part and the root absent from its compiled sources" \
  "$(contains "$out" "^$source_pkg:phase_part_test: its -test.run names TestSourceShared, which its declared srcs do not compile in this build")"
check "reports only the missing root" "$(is "$(grep -c . <<<"$out")" 1)"

echo "case: a root excluded by build tags is not a missing explicit source"
extra="$(RULE_SRCS="$source_pkg:smoke_test.go" rule "$source_pkg:smoke_part_test" \
  go_test on - "$source_pkg:all_files" -test.run '^(TestSourceSmoke)$$')"$'\n'
run_check source_tag_excluded
check "exits 0 for a declared source excluded from this build" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"

echo "case: omitted or uncertain sources retain package-wide overlap rejection"
source_defaults
source_fallbacks=("" "$source_pkg:helper.go,$source_pkg:all_sources"
  "$source_pkg:helper.go,$source_pkg:generated_test.go"
  "$source_pkg:helper.go,@external//:source_test.go" "$source_pkg:helper.go,//unknown:source_test.go")
for source_index in "${!source_fallbacks[@]}"; do
  source_other_sources=${source_fallbacks[source_index]}
  extra="$(source_graph)"$'\n'
  run_check "source_fallback_$source_index"
  check "source fallback $source_index rejects the package-wide overlap" "$(is "$status" 1)"
  check "source fallback $source_index names the base, root and part" \
    "$(contains "$out" "^$source_pkg:other_base_test: its -test.skip does not take TestSourcePhase, which $source_pkg:phase_part_test runs by its -test.run in the same build")"
  check "source fallback $source_index reports only that overlap" "$(is "$(grep -c . <<<"$out")" 1)"
done

echo "case: partially known part sources cannot hide an overlapping root"
source_defaults
source_other_sources="$source_pkg:other_test.go,$source_pkg:generated_test.go"
source_other_skip='^(TestSourcePhase|TestSourceOther)$$'
source_other_run=$source_other_skip
extra="$(source_graph)"$'\n'
run_check source_part_fallback
check "exits 1 for a part whose unknown source may compile the root" "$(is "$status" 1)"
check "names both parts and the conservatively compiled root" \
  "$(contains "$out" "^$source_pkg: TestSourcePhase is in the -test.run of both $source_pkg:other_part_test and $source_pkg:phase_part_test")"
check "reports only that overlap" "$(is "$(grep -c . <<<"$out")" 1)"
extra=
rm "$root/$source_dir/helper.go" "$root/$source_dir/phase_test.go" "$root/$source_dir/other_test.go" \
  "$root/$source_dir/common_test.go" "$root/$source_dir/smoke_test.go"

fi

if [[ $group == all || $group == builds-and-resources ]]; then

echo "case: rule 5 reads a part of another build or run shape as a run of its own"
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

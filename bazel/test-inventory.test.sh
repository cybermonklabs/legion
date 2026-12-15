#!/usr/bin/env bash
# Harness for bazel/test-inventory.sh over a scratch checkout and a stand-in Bazel. The checkout
# holds one shell harness, one Go file and what the lock checks read: a root package.json with one
# workspace whose manifest installs a file: tarball, bun.lock, a patch, and the two bazel-diff
# answers of bazel/testdata/f1 for the lock files (each over a file the checkout tracks), beside a
# copy of bazel/bazel_patterns.py. The stand-in Bazel answers the test-file queries
# (--output=label) from the case's held labels, but the query of the Go test files from the srcs of
# every go_test of the case's rules, an inner tagged manual too, as Bazel's query does; the query
# of the wrappers' inner tests (--output=streamed_jsonproto) from the case's rules, each a line as
# Bazel prints it, cut to the attributes the script asks for; and the lock checks' and the
# listings' queries (--query_file) from the case's Bun test targets, the targets its `missing`
# file says miss a label and the tests its `walkers` file says compile a file and hold no
# all_files; it keeps each of those queries in the case's `queries`, and each test-file query in
# its `label-queries`. The pins, the ignored directories and the tree aggregates are
# .github/scripts/graph-inputs.test.sh's.
#
# The rules are a wrapper, //pkg:x_test, and its inner test, //pkg:x_test_inner, each with every
# attribute the script compares set, the wrapper's holding the inner's. Cases:
#   good                  the pair, with daily-compare on the wrapper, passes, and so do the graph
#                         checks, which ask for the file: tarball and the patch as lock inputs of
#                         the Bun test targets that install, bun-no-install left out;
#   no inner              a graph with no ci-inner test passes;
#   not manual            an inner without manual fails, naming it;
#   manual alone          an inner tagged manual but not ci-inner, which a wrapper holds, fails,
#                         naming it and the wrapper;
#   held by no test       an inner no test holds in its data fails, naming it;
#   held by an inner      an inner only another ci-inner test holds fails the same way;
#   daily-compare         daily-compare on the inner fails, naming it and its wrapper;
#   <attribute> left      for each attribute the script compares (tags, target_compatible_with,
#                         env, env_inherit, args, data, size, timeout), the wrapper without the
#                         inner's value fails, naming the inner, the attribute, the value and the
#                         wrapper;
#   file in no target     a test file no target holds still fails, naming it, while the later
#                         checks still run (an answer with no label at all is no query failure);
#   Go file in an inner   a Go test file only a wrapper's inner go_test holds passes, from the
#                         query of every go_test, which leaves out no inner; the same file in the
#                         srcs of no go_test fails, naming it;
#   excluded              two files EXCLUDED names, one through a * that crosses directories, pass
#                         and count as excluded; a file beside them that no pattern matches fails,
#                         naming it;
#   query fails           a failed query of the wrappers fails the check;
#   lock input missing    a Bun test target that installs without bun.lock fails, naming both;
#   no Bun test target    a graph with no Bun test target fails, saying so;
#   graph query fails     a failed query of the lock checks fails the check, naming it;
#   answer lost a test    a bazel-diff answer for a lock file that no longer names a test its
#                         expect line lists fails, naming the fixture and the test, and one whose
#                         changed file git tracks no more fails too;
#   own directory         a Go file that lists its test's directory (os.ReadDir(".")) or globs a
#                         pattern that can name the BUILD file ("*"), compiled into a test that
#                         holds no all_files, fails, naming the file, the line and the test; a
#                         glob of "*.go" and a comment are no listing; the same listings pass
#                         where each test holds all_files, and the pass counts them;
#   no Go file read       a checkout whose Go files the check cannot read fails as UNKNOWN.
#
# Run from anywhere: bash bazel/test-inventory.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# make_tree <dir>: a scratch checkout under <dir>, its files tracked by git.
make_tree() {
  local tree=$1
  mkdir -p "$tree/bazel/testdata/f1" "$tree/pkg" "$tree/web" "$tree/vendor" "$tree/patches"
  cp "$script_dir/test-inventory.sh" "$script_dir/bazel_patterns.py" "$tree/bazel/"
  touch "$tree/pkg/BUILD.bazel"
  printf 'package pkg\n' > "$tree/pkg/plain.go"
  printf '#!/usr/bin/env bash\n' > "$tree/pkg/a.test.sh"
  echo '{"workspaces": ["web"]}' > "$tree/package.json"
  echo '{"devDependencies": {"sdk": "file:../vendor/sdk.tgz"}}' > "$tree/web/package.json"
  echo sdk > "$tree/vendor/sdk.tgz"
  echo lock > "$tree/bun.lock"
  echo patch > "$tree/patches/one.patch"
  echo sum > "$tree/pkg/go.sum"
  echo lock > "$tree/MODULE.bazel.lock"
  local fixture changed
  for fixture in go-sum:pkg/go.sum module-bazel-lock:MODULE.bazel.lock; do
    changed=${fixture#*:}
    printf '# changed: %s\n# expect: //pkg:x_test\n//pkg:x_test\n//pkg:other_test\n' "$changed" \
      > "$tree/bazel/testdata/f1/${fixture%%:*}.txt"
  done
  git -C "$tree" init -q
  git -C "$tree" add -A
}
tree=$work/tree
make_tree "$tree"

# The stand-in Bazel: `query --output=label <expression>` prints $STUB_DIR/held, but for the query
# of the Go test files the srcs of each go_test of $STUB_DIR/rules.jsonl, a manual one too; it keeps
# each such expression in $STUB_DIR/label-queries. `query --output=streamed_jsonproto ...
# <expression>` prints $STUB_DIR/rules.jsonl, or fails when $STUB_DIR/query-fails exists, as a
# query Bazel cannot answer does. A query in a --query_file, the graph checks', is kept in
# $STUB_DIR/queries and fails where $STUB_DIR/graph-fails exists; else the query of the Bun test
# targets prints $STUB_DIR/bun, and a query of the targets that miss labels prints, of the
# `<label> <target>` lines of $STUB_DIR/missing, the target of each line whose label it names
# (only the last label, for a query of one file); a query of the Go tests that compile a file and
# hold no all_files prints, of the `<file label> <test>` lines of $STUB_DIR/walkers, the test of
# each line whose file it names.
cat > "$work/bazel" <<'SH'
#!/usr/bin/env bash
expression=""
for arg in "$@"; do
  case $arg in --query_file=*) expression=$(cat "${arg#--query_file=}") ;; esac
done
if [ -n "$expression" ]; then
  printf '%s\n' "$expression" >> "$STUB_DIR/queries"
  if [ -e "$STUB_DIR/graph-fails" ]; then
    echo "ERROR: no such package 'graph'" >&2
    exit 7
  fi
  touch "$STUB_DIR/missing"
  case $expression in
    'attr(srcs, '*) cat "$STUB_DIR/bun" ;;
    'let t = kind('*)
      touch "$STUB_DIR/walkers"
      while read -r label target; do
        [[ $expression != *"[\\[ ]${label//./\\.}[,\\]]"* ]] || echo "$target"
      done < "$STUB_DIR/walkers" ;;
    'let u = '*)
      while read -r label target; do
        [[ $expression != *"\"$label\""* ]] || echo "$target"
      done < "$STUB_DIR/missing" ;;
    *' except rdeps('*)
      label=${expression%\")}
      label=${label##*\"}
      while read -r named target; do
        [ "$named" != "$label" ] || echo "$target"
      done < "$STUB_DIR/missing" ;;
    *) echo "stand-in bazel: unexpected query $expression" >&2; exit 2 ;;
  esac
  exit 0
fi
case " $* " in
  *" --output=streamed_jsonproto "*)
    if [ -e "$STUB_DIR/query-fails" ]; then
      echo "ERROR: no such package 'broken'" >&2
      exit 7
    fi
    cat "$STUB_DIR/rules.jsonl" ;;
  *" --output=label "*)
    printf '%s\n' "${@: -1}" >> "$STUB_DIR/label-queries"
    if [ "${@: -1}" = 'labels(srcs, kind("^go_test rule$", //...))' ]; then
      jq -r 'select(.rule.ruleClass == "go_test") | .rule.attribute[]? | select(.name == "srcs") | .stringListValue[]' \
        "$STUB_DIR/rules.jsonl"
    else
      cat "$STUB_DIR/held"
    fi ;;
  *) echo "stand-in bazel: unexpected $*" >&2; exit 2 ;;
esac
SH
chmod +x "$work/bazel"

# rule <label> <rule class> <attribute JSON>...: a line of streamed_jsonproto.
rule() {
  local name=$1 class=$2
  shift 2
  local IFS=,
  printf '{"type":"RULE","rule":{"name":"%s","ruleClass":"%s","attribute":[%s]}}\n' "$name" "$class" "$*"
}
# set <attribute> <JSON of the value field>: an attribute set explicitly.
set_attr() { printf '{"name":"%s",%s,"explicitlySpecified":true}' "$1" "$2"; }

declare -A INNER WRAPPER
INNER[tags]=$(set_attr tags '"stringListValue":["ci-inner","manual","no-sandbox","x86_64"]')
INNER[target_compatible_with]=$(set_attr target_compatible_with '"stringListValue":["@platforms//os:linux"]')
INNER[env]=$(set_attr env '"stringDictValue":[{"key":"MODE","value":"ci"}]')
INNER[env_inherit]=$(set_attr env_inherit '"stringListValue":["HOME"]')
INNER[args]=$(set_attr args '"stringListValue":["-test.run","^TestA$$"]')
INNER[data]=$(set_attr data '"stringListValue":["//pkg:all_files","//:bazel_pins"]')
INNER[size]=$(set_attr size '"stringValue":"large"')
INNER[timeout]=$(set_attr timeout '"stringValue":"long"')
WRAPPER[tags]=$(set_attr tags '"stringListValue":["daily-compare","deadline:900","external","no-sandbox","x86_64"]')
WRAPPER[target_compatible_with]=${INNER[target_compatible_with]}
WRAPPER[env]=${INNER[env]}
WRAPPER[env_inherit]=${INNER[env_inherit]}
WRAPPER[args]=$(set_attr args '"stringListValue":["900","$(rootpath :x_test_inner)","-test.run","^TestA$$"]')
WRAPPER[data]=$(set_attr data '"stringListValue":["//pkg:x_test_inner","//pkg:all_files","//:bazel_pins"]')
WRAPPER[size]=${INNER[size]}
WRAPPER[timeout]=$(set_attr timeout '"stringValue":"eternal"')
ATTRS=(tags target_compatible_with env env_inherit args data size timeout)

# wrapper [<attribute>=<its JSON on the wrapper, or nothing to leave it out>]...: the wrapper, its
# attributes changed as given.
wrapper() {
  local -A own=()
  local attr change attributes=()
  for attr in "${ATTRS[@]}"; do own[$attr]=${WRAPPER[$attr]}; done
  for change in "$@"; do own[${change%%=*}]=${change#*=}; done
  for attr in "${ATTRS[@]}"; do
    [ -z "${own[$attr]}" ] || attributes+=("${own[$attr]}")
  done
  rule //pkg:x_test sh_test "${attributes[@]}"
}
# pair [<attribute>=<JSON>]...: the wrapper, its attributes changed as given, and the inner.
pair() {
  wrapper "$@"
  inner
}
# inner [<attribute>=<its JSON on the inner>]...: the inner, its attributes changed as given.
inner() {
  local -A own=()
  local attr change attributes=()
  for attr in "${ATTRS[@]}"; do own[$attr]=${INNER[$attr]}; done
  for change in "$@"; do own[${change%%=*}]=${change#*=}; done
  for attr in "${ATTRS[@]}"; do
    [ -z "${own[$attr]}" ] || attributes+=("${own[$attr]}")
  done
  rule //pkg:x_test_inner go_test "${attributes[@]}"
}

# run <name> [<tree>]: runs the script in the scratch checkout (<tree>, else the shared one) with
# the case's stand-in answers in $work/<name>/ (held, rules.jsonl, bun, missing), its output in
# $work/<name>.out and its status in $work/<name>.status. A case's Bun test targets are
# //pkg:a_bun_test unless it writes bun.
run() {
  local name=$1 checkout=${2:-$tree} status=0
  [ -e "$work/$name/held" ] || echo '//pkg:a.test.sh' > "$work/$name/held"
  [ -e "$work/$name/bun" ] || echo '//pkg:a_bun_test' > "$work/$name/bun"
  STUB_DIR=$work/$name BAZEL=$work/bazel "$checkout/bazel/test-inventory.sh" > "$work/$name.out" 2>&1 || status=$?
  echo "$status" > "$work/$name.status"
}
# case_dir <name>: the directory of a case's stand-in answers.
case_dir() { mkdir -p "$work/$1"; printf '%s' "$work/$1"; }

echo "good"
pair > "$(case_dir good)/rules.jsonl"
run good
check "it passes" "$(is "$(cat "$work/good.status")" 0)"
check "it counts the inner test" "$(contains "$(cat "$work/good.out")" "each of the 1 inner tests of wrappers")"
check "the test-file check still passes" "$(contains "$(cat "$work/good.out")" "every test file git tracks is in a Bazel test target (1 files")"
check "the graph checks pass" "$(contains "$(cat "$work/good.out")" "every Bun test target that installs holds the lock inputs")"
check "the lock inputs asked of the targets that install hold the tarball and the patch" \
  "$(is "$(grep -F 'except attr(tags, "bun-no-install", tests(//...)) in $u except' "$work/good/queries" | grep -F '"//:vendor/sdk.tgz"' | grep -F '"//:patches/one.patch"' | grep -F '"//:web/package.json"' | grep -cF '"//:bun.lock"')" 1)"

echo "timed service chain"
{
  rule //pkg:service_test timed_service_test \
    "$(set_attr service '"stringValue":"//pkg:service_test_service"')" \
    "$(set_attr data '"stringListValue":["//pkg:service_test_service","//pkg:service_test_inner"]')"
  rule //pkg:service_test_service service_test \
    "$(set_attr tags '"stringListValue":["ci-service-inner","manual"]')" \
    "$(set_attr test '"stringValue":"//pkg:service_test_run"')" \
    "$(set_attr data '"stringListValue":["//pkg:service_test_inner"]')"
  rule //pkg:service_test_run sh_test \
    "$(set_attr tags '"stringListValue":["ci-service-inner","manual"]')" \
    "$(set_attr data '"stringListValue":["//pkg:service_test_inner"]')"
  rule //pkg:service_test_inner go_test \
    "$(set_attr tags '"stringListValue":["ci-inner","manual"]')"
} > "$(case_dir service_chain)/rules.jsonl"
run service_chain
check "internal service and runner are not reported as leaked manual tests" "$(is "$(cat "$work/service_chain.status")" 0)"
check "the inner is counted" "$(contains "$(cat "$work/service_chain.out")" "each of the 1 inner tests")"


echo "timed service inherits the inner's environment from the service"
{
  rule //pkg:env_test timed_service_test \
    "$(set_attr service '"stringValue":"//pkg:env_test_service"')" \
    "$(set_attr data '"stringListValue":["//pkg:env_test_service","//pkg:env_test_inner"]')"
  rule //pkg:env_test_service service_test \
    "$(set_attr tags '"stringListValue":["ci-service-inner","manual"]')" \
    "$(set_attr test '"stringValue":"//pkg:env_test_run"')" \
    "$(set_attr data '"stringListValue":["//pkg:env_test_inner"]')" \
    "$(set_attr env '"stringDictValue":[{"key":"MODE","value":"ci"}]')"
  rule //pkg:env_test_run sh_test \
    "$(set_attr tags '"stringListValue":["ci-service-inner","manual"]')" \
    "$(set_attr data '"stringListValue":["//pkg:env_test_inner"]')"
  rule //pkg:env_test_inner go_test \
    "$(set_attr tags '"stringListValue":["ci-inner","manual"]')" \
    "$(set_attr env '"stringDictValue":[{"key":"MODE","value":"ci"}]')"
} > "$(case_dir service_env)/rules.jsonl"
run service_env
check "the service carries the environment" "$(is "$(cat "$work/service_env.status")" 0)"
{
  rule //pkg:env_test timed_service_test \
    "$(set_attr service '"stringValue":"//pkg:env_test_service"')" \
    "$(set_attr data '"stringListValue":["//pkg:env_test_service","//pkg:env_test_inner"]')"
  rule //pkg:env_test_service service_test \
    "$(set_attr tags '"stringListValue":["ci-service-inner","manual"]')" \
    "$(set_attr test '"stringValue":"//pkg:env_test_run"')" \
    "$(set_attr data '"stringListValue":["//pkg:env_test_inner"]')"
  rule //pkg:env_test_run sh_test \
    "$(set_attr tags '"stringListValue":["ci-service-inner","manual"]')" \
    "$(set_attr data '"stringListValue":["//pkg:env_test_inner"]')"
  rule //pkg:env_test_inner go_test \
    "$(set_attr tags '"stringListValue":["ci-inner","manual"]')" \
    "$(set_attr env '"stringDictValue":[{"key":"MODE","value":"ci"}]')"
} > "$(case_dir service_env_missing)/rules.jsonl"
run service_env_missing
check "a missing environment fails" "$(is "$(cat "$work/service_env_missing.status")" 1)"
check "it names the public target and missing value" \
  "$(contains "$(cat "$work/service_env_missing.out")" "//pkg:env_test_inner sets env MODE=ci and its wrapper //pkg:env_test does not")"
echo "untimed service chain"
{
  rule //pkg:service_test service_test \
    "$(set_attr test '"stringValue":"//pkg:service_test_run"')" \
    "$(set_attr data '"stringListValue":["//pkg:service_test_inner"]')"
  rule //pkg:service_test_run sh_test \
    "$(set_attr tags '"stringListValue":["ci-service-inner","manual"]')" \
    "$(set_attr data '"stringListValue":["//pkg:service_test_inner"]')"
  rule //pkg:service_test_inner go_test \
    "$(set_attr tags '"stringListValue":["ci-inner","manual"]')"
} > "$(case_dir service_untimed)/rules.jsonl"
run service_untimed
check "a service wrapper's internal runner is accepted" "$(is "$(cat "$work/service_untimed.status")" 0)"

echo "a service wrapper's runner without ci-service-inner"
# As //tools/testservices/porttaker:port_hold_check was: the test of a rules_itest service_test,
# tagged manual alone, which the legs would select and run without the environment its
# service_test gives it.
{
  rule //pkg:port_hold_test service_test \
    "$(set_attr test '"stringValue":"//pkg:port_hold_check"')"
  rule //pkg:port_hold_check sh_test \
    "$(set_attr tags '"stringListValue":["manual"]')"
} > "$(case_dir service_runner_selectable)/rules.jsonl"
run service_runner_selectable
check "it fails" "$(is "$(cat "$work/service_runner_selectable.status")" 1)"
check "it names the runner and its wrapper" \
  "$(contains "$(cat "$work/service_runner_selectable.out")" "::error:://pkg:port_hold_check is the test of the service wrapper //pkg:port_hold_test but is not tagged ci-service-inner")"
{
  rule //pkg:slow_test timed_service_test \
    "$(set_attr service '"stringValue":"//pkg:slow_test_service"')" \
    "$(set_attr data '"stringListValue":["//pkg:slow_test_service"]')"
  rule //pkg:slow_test_service service_test \
    "$(set_attr tags '"stringListValue":["manual"]')" \
    "$(set_attr test '"stringValue":"//pkg:slow_test_run"')"
  rule //pkg:slow_test_run sh_test \
    "$(set_attr tags '"stringListValue":["ci-service-inner","manual"]')"
} > "$(case_dir timed_service_selectable)/rules.jsonl"
run timed_service_selectable
check "a timed wrapper's service without ci-service-inner fails too" "$(is "$(cat "$work/timed_service_selectable.status")" 1)"
check "it names the service and its wrapper" \
  "$(contains "$(cat "$work/timed_service_selectable.out")" "::error:://pkg:slow_test_service is the service of the timed service wrapper //pkg:slow_test but is not tagged ci-service-inner")"

echo "manual target in data is not a service just by name"
{
  rule //pkg:ordinary_test sh_test "$(set_attr data '"stringListValue":["//pkg:ordinary_test_service"]')"
  rule //pkg:ordinary_test_service service_test "$(set_attr tags '"stringListValue":["manual"]')"
} > "$(case_dir service_leak)/rules.jsonl"
run service_leak
check "an unowned manual service remains a leak" "$(is "$(cat "$work/service_leak.status")" 1)"
check "the leaked service is named" \
  "$(contains "$(cat "$work/service_leak.out")" "::error:://pkg:ordinary_test_service is tagged manual but not ci-inner")"

echo "no inner"
: > "$(case_dir none)/rules.jsonl"
run none
check "it passes" "$(is "$(cat "$work/none.status")" 0)"
check "it counts no inner test" "$(contains "$(cat "$work/none.out")" "each of the 0 inner tests")"

echo "not manual"
{ wrapper; inner tags="$(set_attr tags '"stringListValue":["ci-inner","no-sandbox","x86_64"]')"; } > "$(case_dir manual)/rules.jsonl"
run manual
check "it fails" "$(is "$(cat "$work/manual.status")" 1)"
check "it names the inner without manual" "$(contains "$(cat "$work/manual.out")" "::error:://pkg:x_test_inner is tagged ci-inner but not manual")"
check "it names nothing else" "$(is "$(grep -c '^::error:://pkg:' "$work/manual.out")" 1)"

echo "manual alone"
{ wrapper; inner tags="$(set_attr tags '"stringListValue":["manual","no-sandbox","x86_64"]')"; } > "$(case_dir manual_alone)/rules.jsonl"
run manual_alone
check "it fails" "$(is "$(cat "$work/manual_alone.status")" 1)"
check "it names the inner and its wrapper" "$(contains "$(cat "$work/manual_alone.out")" "::error:://pkg:x_test_inner is tagged manual but not ci-inner, and //pkg:x_test holds it in its data")"
check "it names nothing else" "$(is "$(grep -c '^::error:://pkg:' "$work/manual_alone.out")" 1)"

echo "held by no test"
inner > "$(case_dir unheld)/rules.jsonl"
run unheld
check "it fails" "$(is "$(cat "$work/unheld.status")" 1)"
check "it names the inner nothing runs" "$(contains "$(cat "$work/unheld.out")" "::error:://pkg:x_test_inner is tagged ci-inner, and no test that is not ci-inner holds it in its data")"

echo "held by an inner"
{
  rule //pkg:other_inner go_test "$(set_attr tags '"stringListValue":["ci-inner","manual"]')" "${WRAPPER[data]}"
  rule //pkg:other_test sh_test "$(set_attr data '"stringListValue":["//pkg:other_inner"]')"
  inner
} > "$(case_dir inner_held)/rules.jsonl"
run inner_held
check "it fails" "$(is "$(cat "$work/inner_held.status")" 1)"
check "an inner's data does not count" "$(contains "$(cat "$work/inner_held.out")" "::error:://pkg:x_test_inner is tagged ci-inner, and no test that is not ci-inner holds it in its data")"

echo "daily-compare"
{
  wrapper
  inner tags="$(set_attr tags '"stringListValue":["ci-inner","daily-compare","manual","no-sandbox","x86_64"]')"
} > "$(case_dir daily)/rules.jsonl"
run daily
check "it fails" "$(is "$(cat "$work/daily.status")" 1)"
check "it names the inner and its wrapper" "$(contains "$(cat "$work/daily.out")" "::error:://pkg:x_test_inner is tagged ci-inner and daily-compare: .* (//pkg:x_test), never on its inner")"
check "it names nothing else, the wrapper carrying daily-compare too" "$(is "$(grep -c '^::error:://pkg:' "$work/daily.out")" 1)"

# For each attribute: the wrapper's value without the inner's, and the value the error names.
declare -A LEFT=(
  [tags]="$(set_attr tags '"stringListValue":["daily-compare","deadline:900","external","x86_64"]')|no-sandbox"
  [target_compatible_with]="|@platforms//os:linux"
  [env]="$(set_attr env '"stringDictValue":[{"key":"MODE","value":"local"}]')|MODE=ci"
  [env_inherit]="|HOME"
  [args]="$(set_attr args '"stringListValue":["900","$(rootpath :x_test_inner)"]')|-test.run ^TestA\\$\\$"
  [data]="$(set_attr data '"stringListValue":["//pkg:x_test_inner","//pkg:all_files"]')|//:bazel_pins"
  [size]='{"name":"size","stringValue":"medium"}|large'
  [timeout]="|long"
)
for attr in "${ATTRS[@]}"; do
  echo "$attr left on the inner"
  wrapper_value=${LEFT[$attr]%|*}
  named=${LEFT[$attr]##*|}
  pair "$attr=$wrapper_value" > "$(case_dir "left_$attr")/rules.jsonl"
  run "left_$attr"
  check "it fails" "$(is "$(cat "$work/left_$attr.status")" 1)"
  check "it names the inner, $attr, its value and the wrapper" \
    "$(contains "$(cat "$work/left_$attr.out")" "::error:://pkg:x_test_inner sets $attr $named and its wrapper //pkg:x_test does not")"
  check "it names nothing else" "$(is "$(grep -c '^::error:://pkg:' "$work/left_$attr.out")" 1)"
done

echo "file in no target"
pair > "$(case_dir file)/rules.jsonl"
: > "$work/file/held"
run file
check "it fails" "$(is "$(cat "$work/file.status")" 1)"
check "it names the test file" "$(contains "$(cat "$work/file.out")" "::error file=pkg/a.test.sh::pkg/a.test.sh is in no Bazel test target")"
check "the wrappers' check still runs and passes" "$(contains "$(cat "$work/file.out")" "each of the 1 inner tests of wrappers")"
check "the graph checks still run and pass" "$(contains "$(cat "$work/file.out")" "every Bun test target that installs holds the lock inputs")"

echo "Go file in an inner"
# A Go test file that only the inner of a wrapper holds: Gazelle's go_test is the inner (tagged
# ci-inner and manual), and the public test is an sh_test whose srcs hold no Go file.
make_tree "$work/tree-go"
printf 'package pkg\n' > "$work/tree-go/pkg/x_test.go"
git -C "$work/tree-go" add -A
inner_srcs=$(set_attr srcs '"stringListValue":["//pkg:x_test.go"]')
{ wrapper; rule //pkg:x_test_inner go_test "${INNER[tags]}" "${INNER[data]}" "$inner_srcs"; } > "$(case_dir go_inner)/rules.jsonl"
run go_inner "$work/tree-go"
check "it passes" "$(is "$(cat "$work/go_inner.status")" 0)"
check "it counts the Go file beside the harness" \
  "$(contains "$(cat "$work/go_inner.out")" "every test file git tracks is in a Bazel test target (2 files")"
check "the query of the Go test files reads every go_test, leaving out no inner" \
  "$(is "$(grep -cxF 'labels(srcs, kind("^go_test rule$", //...))' "$work/go_inner/label-queries")" 1)"
{ wrapper; rule //pkg:x_test_inner go_test "${INNER[tags]}" "${INNER[data]}"; } > "$(case_dir go_none)/rules.jsonl"
run go_none "$work/tree-go"
check "the same file in the srcs of no go_test fails" "$(is "$(cat "$work/go_none.status")" 1)"
check "it names the Go file" \
  "$(contains "$(cat "$work/go_none.out")" "::error file=pkg/x_test.go::pkg/x_test.go is in the srcs of no go_test target")"

echo "excluded"
# Two files EXCLUDED names, one under a pattern whose * crosses directories and one it names whole,
# need no target and count as excluded; a file beside them that no pattern matches still fails.
make_tree "$work/tree-excluded"
mkdir -p "$work/tree-excluded/scripts/nats-census/cmd" "$work/tree-excluded/docs/research/internet-of-cognition"
printf 'package cmd\n' > "$work/tree-excluded/scripts/nats-census/cmd/a_test.go"
printf '#!/usr/bin/env bash\n' > "$work/tree-excluded/docs/research/internet-of-cognition/check.test.sh"
git -C "$work/tree-excluded" add -A
pair > "$(case_dir excluded)/rules.jsonl"
run excluded "$work/tree-excluded"
check "it passes" "$(is "$(cat "$work/excluded.status")" 0)"
check "it counts both as excluded and checks the harness alone" \
  "$(contains "$(cat "$work/excluded.out")" "every test file git tracks is in a Bazel test target (1 files; 2 excluded with a reason)")"
mkdir -p "$work/tree-excluded/scripts/nats-census-copy"
printf 'package copy\n' > "$work/tree-excluded/scripts/nats-census-copy/a_test.go"
git -C "$work/tree-excluded" add -A
pair > "$(case_dir excluded_miss)/rules.jsonl"
run excluded_miss "$work/tree-excluded"
check "a file no pattern matches fails" "$(is "$(cat "$work/excluded_miss.status")" 1)"
check "it names that file alone" \
  "$(contains "$(cat "$work/excluded_miss.out")" "::error file=scripts/nats-census-copy/a_test.go::scripts/nats-census-copy/a_test.go is in the srcs of no go_test target")"
check "it names nothing else" "$(is "$(grep -c '^::error file=' "$work/excluded_miss.out")" 1)"

echo "query fails"
pair > "$(case_dir query)/rules.jsonl"
touch "$work/query/query-fails"
run query
check "it fails" "$(is "$(cat "$work/query.status")" 1)"
check "it says the query of the wrappers failed, with Bazel's error" \
  "$(contains "$(cat "$work/query.out")" "cannot say how the wrappers hold their inner tests")"
check "Bazel's error is shown" "$(contains "$(cat "$work/query.out")" "no such package 'broken'")"

echo "lock input missing"
pair > "$(case_dir lock)/rules.jsonl"
echo '//:bun.lock //pkg:a_bun_test' > "$work/lock/missing"
run lock
check "it fails" "$(is "$(cat "$work/lock.status")" 1)"
check "it names the target and the lock input" \
  "$(contains "$(cat "$work/lock.out")" "::error:://pkg:a_bun_test: //:bun.lock is no input of it, and every Bun test target that installs must hold it")"
check "it names nothing else" "$(is "$(grep -c '^::error::' "$work/lock.out")" 1)"

echo "no Bun test target"
pair > "$(case_dir nobun)/rules.jsonl"
: > "$work/nobun/bun"
run nobun
check "it fails" "$(is "$(cat "$work/nobun.status")" 1)"
check "it says no target runs the Bun runner" \
  "$(contains "$(cat "$work/nobun.out")" "::error::no test target runs //bazel/bun:runner.sh, so no Bun test target exists")"

echo "graph query fails"
pair > "$(case_dir graphq)/rules.jsonl"
touch "$work/graphq/graph-fails"
run graphq
check "it fails" "$(is "$(cat "$work/graphq.status")" 1)"
check "it names the query and Bazel's error" \
  "$(contains "$(cat "$work/graphq.out")" "::error::bazel query attr(srcs, .* fails: ERROR: no such package 'graph'")"

echo "answer lost a test"
make_tree "$work/tree-f1"
printf '# changed: pkg/go.sum\n# expect: //pkg:x_test\n//pkg:other_test\n' > "$work/tree-f1/bazel/testdata/f1/go-sum.txt"
printf '# changed: gone/MODULE.bazel.lock\n# expect: //pkg:x_test\n//pkg:x_test\n' > "$work/tree-f1/bazel/testdata/f1/module-bazel-lock.txt"
pair > "$(case_dir f1)/rules.jsonl"
run f1 "$work/tree-f1"
check "it fails" "$(is "$(cat "$work/f1.status")" 1)"
check "it names the fixture and the test its answer lost" \
  "$(contains "$(cat "$work/f1.out")" "::error::bazel/testdata/f1/go-sum.txt: bazel-diff's answer for the change to pkg/go.sum does not name //pkg:x_test")"
check "it names a fixture whose changed file git tracks no more" \
  "$(contains "$(cat "$work/f1.out")" "::error::bazel/testdata/f1/module-bazel-lock.txt: its change edits gone/MODULE.bazel.lock, which git tracks no more")"
check "it names nothing else" "$(is "$(grep -c '^::error::' "$work/f1.out")" 2)"

echo "a Go test lists its own directory"
# walk_test.go lists the directory its test runs in, and glob_test.go globs a pattern that names
# the BUILD file; the other listings are written as Go allows: a call over three lines, a raw
# string, an import alias, a name bound to ".", and "./*". safe_test.go globs *.go, which names no
# file a test's data leaves out, and names os.ReadDir(".") only in a line comment, a block comment,
# a string and a raw string. Every Go file is in the srcs of the inner go_test.
make_tree "$work/tree-walk"
printf 'package pkg\n\nfunc names() { entries, _ := os.ReadDir("."); _ = entries }\n' > "$work/tree-walk/pkg/walk_test.go"
printf 'package pkg\n\nfunc names() { entries, _ := filepath.Glob("*"); _ = entries }\n' > "$work/tree-walk/pkg/glob_test.go"
printf 'package pkg\n\nfunc names() {\n\tentries, _ := os.ReadDir(\n\t\t".",\n\t)\n\t_ = entries\n}\n' > "$work/tree-walk/pkg/multiline_test.go"
printf 'package pkg\n\nfunc names() { _, _ = os.ReadDir(`.`) }\n' > "$work/tree-walk/pkg/raw_test.go"
printf 'package pkg\n\nimport fp "path/filepath"\n\nfunc names() { _ = fp.WalkDir(".", nil) }\n' > "$work/tree-walk/pkg/alias_test.go"
printf 'package pkg\n\nconst here = "."\n\nfunc names() { _, _ = os.ReadDir(here) }\n' > "$work/tree-walk/pkg/bound_test.go"
printf 'package pkg\n\nfunc names() { _, _ = filepath.Glob("./*") }\n' > "$work/tree-walk/pkg/dotglob_test.go"
cat > "$work/tree-walk/pkg/safe_test.go" <<'GO'
package pkg

	// os.ReadDir(".") lists the directory.
/* os.ReadDir(".") in a block comment */
var text = "os.ReadDir(\".\") in a string"
var raw = `os.ReadDir(".") in a raw string`

func sources() { files, _ := filepath.Glob("*.go"); _ = files }
GO
git -C "$work/tree-walk" add -A
walk_files=(walk glob multiline raw alias bound dotglob safe)
walk_labels=$(printf '"//pkg:%s_test.go",' "${walk_files[@]}")
walk_srcs=$(set_attr srcs "\"stringListValue\":[${walk_labels%,}]")
{ wrapper; rule //pkg:x_test_inner go_test "${INNER[tags]}" "${INNER[data]}" "$walk_srcs"; } > "$(case_dir walk)/rules.jsonl"
for name in "${walk_files[@]}"; do echo "//pkg:${name}_test.go //pkg:x_test_inner"; done > "$work/walk/walkers"
run walk "$work/tree-walk"
check "a test that lists its directory and holds no all_files fails" "$(is "$(cat "$work/walk.status")" 1)"
check "it names the file, the line and the test" \
  "$(contains "$(cat "$work/walk.out")" "::error::pkg/walk_test.go:3: it lists the directory its Go test runs in, and //pkg:x_test_inner holds no //pkg:all_files")"
for listing in glob_test.go:3 multiline_test.go:4 raw_test.go:3 alias_test.go:5 bound_test.go:5 dotglob_test.go:3; do
  check "it names the listing at $listing" \
    "$(contains "$(cat "$work/walk.out")" "::error::pkg/$listing: it lists the directory its Go test runs in, and //pkg:x_test_inner holds no //pkg:all_files")"
done
check "it names nothing else" "$(is "$(grep -c '^::error::' "$work/walk.out")" 7)"
check "it asks which Go tests compile the file (srcs, or a library's srcs) and hold no all_files" \
  "$(is "$(grep -cF 'let t = kind("^go_test rule$", //pkg:*) in let c = attr(srcs, "[\[ ]//pkg:walk_test\.go[,\]]", $t) + rdeps($t, attr(srcs, "[\[ ]//pkg:walk_test\.go[,\]]", kind("^go_library rule$", //pkg:*)), 1) in ($t intersect $c) except rdeps($t, "//pkg:all_files")' "$work/walk/queries")" 1)"
check "a glob of *.go, comments and strings are no listing" "$(is "$(grep -cF 'safe_test.go' "$work/walk/queries")" 0)"
mkdir -p "$work/walk_held"
cp "$work/walk/rules.jsonl" "$work/walk_held/rules.jsonl"
run walk_held "$work/tree-walk"
check "the same listings pass where every test that compiles them holds all_files" "$(is "$(cat "$work/walk_held.status")" 0)"
check "it counts the listings and the Go files it read" \
  "$(contains "$(cat "$work/walk_held.out")" "each of the 7 listings of a Go test's own directory, in 9 Go files read, is in tests that hold their package's all_files")"

echo "no Go file read"
make_tree "$work/tree-nogo"
git -C "$work/tree-nogo" rm -q --cached pkg/plain.go
rm "$work/tree-nogo/pkg/plain.go"
pair > "$(case_dir nogo)/rules.jsonl"
run nogo "$work/tree-nogo"
check "a checkout whose Go files the check could not read fails" "$(is "$(cat "$work/nogo.status")" 1)"
check "it says it read no Go file" \
  "$(contains "$(cat "$work/nogo.out")" "::error::UNKNOWN: git tracks no Go file, so no Go test's listing of its own directory was checked")"
summary "test-inventory.sh holds every test file to a target, each ci-inner test to its wrapper, the lock inputs and bazel-diff's lock answers to the tests that read them, and each Go test that lists its own directory to its package's all_files"

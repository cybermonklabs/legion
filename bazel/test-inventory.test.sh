#!/usr/bin/env bash
# Harness for bazel/test-inventory.sh over a scratch checkout and a stand-in Bazel. The checkout
# holds one shell harness; the stand-in answers the test-file queries (--output=label) from the
# case's held labels, and the query of the wrappers' inner tests (--output=streamed_jsonproto)
# from the case's rules, each a line as Bazel prints it, cut to the attributes the script asks for.
#
# The rules are a wrapper, //pkg:x_test, and its inner test, //pkg:x_test_inner, each with every
# attribute the script compares set, the wrapper's holding the inner's. Cases:
#   good                  the pair, with daily-compare on the wrapper, passes;
#   no inner              a graph with no ci-inner test passes;
#   not manual            an inner without manual fails, naming it;
#   held by no test       an inner no test holds in its data fails, naming it;
#   held by an inner      an inner only another ci-inner test holds fails the same way;
#   daily-compare         daily-compare on the inner fails, naming it and its wrapper;
#   <attribute> left      for each attribute the script compares (tags, target_compatible_with,
#                         env, env_inherit, args, data, size, timeout), the wrapper without the
#                         inner's value fails, naming the inner, the attribute, the value and the
#                         wrapper;
#   file in no target     a test file no target holds still fails, naming it;
#   query fails           a failed query of the wrappers fails the check.
#
# Run from anywhere: bash bazel/test-inventory.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

tree=$work/tree
mkdir -p "$tree/bazel" "$tree/pkg"
cp "$script_dir/test-inventory.sh" "$tree/bazel/test-inventory.sh"
touch "$tree/pkg/BUILD.bazel"
printf '#!/usr/bin/env bash\n' > "$tree/pkg/a.test.sh"
git -C "$tree" init -q
git -C "$tree" add -A

# The stand-in Bazel: `query --output=label <expression>` prints $STUB_DIR/held, and
# `query --output=streamed_jsonproto ... <expression>` prints $STUB_DIR/rules.jsonl, or fails
# when $STUB_DIR/query-fails exists, as a query Bazel cannot answer does.
cat > "$work/bazel" <<'SH'
#!/usr/bin/env bash
case " $* " in
  *" --output=streamed_jsonproto "*)
    if [ -e "$STUB_DIR/query-fails" ]; then
      echo "ERROR: no such package 'broken'" >&2
      exit 7
    fi
    cat "$STUB_DIR/rules.jsonl" ;;
  *" --output=label "*) cat "$STUB_DIR/held" ;;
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
WRAPPER[args]=$(set_attr args '"stringListValue":["900","$(rootpath :x_test_inner)","-test.timeout=840s","-test.run","^TestA$$"]')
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

# run <name>: runs the script in the scratch checkout with the case's stand-in answers in
# $work/<name>/ (held, rules.jsonl), its output in $work/<name>.out and its status in
# $work/<name>.status.
run() {
  local name=$1 status=0
  [ -e "$work/$name/held" ] || echo '//pkg:a.test.sh' > "$work/$name/held"
  STUB_DIR=$work/$name BAZEL=$work/bazel "$tree/bazel/test-inventory.sh" > "$work/$name.out" 2>&1 || status=$?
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
  [args]="$(set_attr args '"stringListValue":["900","$(rootpath :x_test_inner)","-test.timeout=840s"]')|-test.run ^TestA\\$\\$"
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

echo "query fails"
pair > "$(case_dir query)/rules.jsonl"
touch "$work/query/query-fails"
run query
check "it fails" "$(is "$(cat "$work/query.status")" 1)"
check "it says the query of the wrappers failed, with Bazel's error" \
  "$(contains "$(cat "$work/query.out")" "cannot say how the wrappers hold their inner tests")"
check "Bazel's error is shown" "$(contains "$(cat "$work/query.out")" "no such package 'broken'")"

summary "test-inventory.sh holds each ci-inner test to manual, a wrapper that holds it in data, no daily-compare, and nothing its wrapper lacks"

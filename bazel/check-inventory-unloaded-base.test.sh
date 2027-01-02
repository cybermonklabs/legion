#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
unset GITHUB_EVENT_NAME GITHUB_REF LEGION_BASE_KIND LEGION_INVENTORY_BASE_SHA LEGION_INVENTORY_TIME_LIMIT \
  LEGION_TARGET_BAZEL LEGION_INVENTORY_BAZEL

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/sh/test-lib.sh"

work=$(mktemp -d)
trap 'chmod -R u+w -- "$work"; rm -rf -- "$work"' EXIT
root=$work/candidate
export TMPDIR="$work/tmp #1"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
mkdir -p "$root/bazel" "$TMPDIR"
cp "$script_dir/"{check-inventory.sh,bazel_patterns.py,size_ratchet.py,ratchet_moves.py} "$root/bazel/"

cat > "$work/bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
cache=shared command= format= query_file= events=/dev/null
for arg in "$@"; do
  case $arg in
    --build_event_json_file=*) events=${arg#*=} ;;
    --bazelrc=*)
      cache=$(python3 -c 'import shlex, sys
print(shlex.split(open(sys.argv[1]).read(), comments=True)[1].removeprefix("--repo_contents_cache="))' "${arg#*=}")
      ;;
    --repo_contents_cache=*) cache=${arg#*=} ;;
    --output=*) format=${arg#*=} ;;
    --query_file=*) query_file=${arg#*=} ;;
    -*) ;;
    *) command=${command:-$arg} ;;
  esac
done
printf '%s\t%s\t%s\n' "${PWD##*/}" "$command" "$cache" >> "$STUB_LOG"
if [[ $cache != shared && ! -d $cache ]]; then
  mkdir -p "$cache/repository/read-only"
  touch "$cache/repository/read-only/file"
  chmod a-w "$cache/repository/read-only"
fi
if [[ $command == query ]]; then
  for file in $(git ls-files -- '*BUILD.bazel'); do
    if ! python3 -c 'import sys; compile(open(sys.argv[1]).read(), *sys.argv[1:], "exec")' "$file" 2>/dev/null; then
      printf 'ERROR: package contains errors: %s\n' "${file%/*}" >&2
      {
        [[ -z ${STUB_FETCH_FAILS:-} ]] ||
          echo '{"id":{"unconfiguredLabel":{"label":"//external:gone"}},"aborted":{"reason":"LOADING_FAILURE"}}'
        echo "{\"id\":{\"buildFinished\":{}},\"finished\":{\"exitCode\":{\"name\":\"ANALYSIS_FAILURE\",\"code\":${STUB_QUERY_STATUS:-7}}}}"
        echo '{"id":{"progress":{"opaqueCount":1}},"lastMessage":true}'
      } > "$events"
      exit "${STUB_QUERY_STATUS:-7}"
    fi
  done
  [[ $format != label ]] || exit 0
  [[ $format == streamed_jsonproto && $(<"$query_file") == '//...' ]]
  if [[ -s healthy/BUILD.bazel ]]; then
    if grep -Fq '//broken:b' healthy/BUILD.bazel; then
      printf '{"type":"RULE","rule":{"name":"//healthy:steady","ruleClass":"sh_test","ruleInput":["//broken:b"],"attribute":[{"name":"size","stringValue":"small","explicitlySpecified":true},{"name":"tags","stringListValue":["deadline:61"]}]}}\n'
    else
      printf '{"type":"RULE","rule":{"name":"//healthy:steady","ruleClass":"sh_test"}}\n'
    fi
  fi
  [[ ! -e broken/BUILD.bazel || -s broken/BUILD.bazel ]] || exit 0
  read -r _ version < bazel/query-input.py
  printf '{"type":"RULE","rule":{"name":"//a:%s_test","ruleClass":"sh_test"}}\n' "$version"
  if [[ -s broken/BUILD.bazel ]]; then
    printf '{"type":"RULE","rule":{"name":"//broken:b","ruleClass":"sh_test"}}\n'
  fi
fi
STUB
chmod +x "$work/bazel"

git -C "$root" init -q
git -C "$root" config user.email test@example.com
git -C "$root" config user.name test

commit() {
  git -C "$root" add -A
  git -C "$root" commit -q -m "$2"
  git -C "$root" tag "$1"
}

repair() {
  git -C "$root" restore --source "$@"
}

printf '# base\n' > "$root/bazel/query-input.py"
mkdir -p "$root/broken" "$root/.github/scripts"
printf 'go_test(\n    name = "b",\n    tools = ["go"],\n    tools = ["go"],\n)\n' > "$root/broken/BUILD.bazel"
printf 'ci_comparison_force_stop() { return 1; }\n' > "$root/.github/scripts/ci-comparison.sh"
cat > "$root/bazel/test-inventory.sh" <<'INVENTORY'
#!/usr/bin/env bash
set -euo pipefail
base_rules=
while (( $# )); do
  case $1 in
    --rules) ;;
    --base-rules) base_rules=$2 ;;
    *) exit 2 ;;
  esac
  shift 2
done
if [[ -z $base_rules ]]; then
  result='live query'
elif grep -q '"UNLOADED".*"//broken"' "$base_rules"; then
  result=1
elif grep -q '"name":"//broken:b"' "$base_rules"; then
  result='restored rule'
else
  result='missing rule'
fi
printf '%s\t%s\n' "${PWD##*/}" "$result" >> "$RULE_LOG"
cp finding "$LEGION_INVENTORY_FINDINGS"
echo "test inventory: complete"
[[ ! -s finding ]]
INVENTORY
: > "$root/finding"
commit broken-base "base that does not load"
sed -i 4d "$root/broken/BUILD.bazel"
printf '# candidate\n' > "$root/bazel/query-input.py"
commit repaired "repair the base and change a checker"
printf '{"file":"","message":"a fault"}\n' > "$root/finding"
commit fault "add a fault"

git -C "$root" reset -q --hard broken-base
sed -i -e '/^if __name__ == "__main__":/,$d' \
  -e '/^        self.unloaded = set()$/d' \
  -e '/^            if record.get("type") == "UNLOADED":$/,+1d' \
  "$root/bazel/bazel_patterns.py"
commit older-reader "use the older graph reader"
repair repaired -- broken/BUILD.bazel bazel/bazel_patterns.py
commit older-reader-repair "repair the package and update the graph reader"

git -C "$root" reset -q --hard broken-base
mkdir -p "$root/healthy"
echo 'sh_test(name = "steady", srcs = ["run.sh"])' > "$root/healthy/BUILD.bazel"
echo '{"file":"healthy/BUILD.bazel","message":"//healthy:steady has an existing finding"}' > "$root/finding"
commit healthy-finding "plant an existing finding in a healthy package"
repair repaired -- broken/BUILD.bazel bazel/query-input.py
cat > "$root/bazel/test-inventory.sh" <<'INVENTORY'
#!/usr/bin/env bash
: > "$LEGION_INVENTORY_FINDINGS"
echo "test inventory: complete"
INVENTORY
commit healthy-repair "repair the package and update the current inventory"
echo '{"file":"broken/BUILD.bazel","message":"//broken:b has a candidate finding"}' >> "$root/finding"
commit recovered-finding "plant a finding in the recovered package"

missing='{"file":"healthy/fixture_test.py","message":"healthy/fixture_test.py is in no Bazel test target: add it to a test target"}'
wrapper='{"file":"","message":"//healthy:steady is tagged ci-inner, and no test that is not ci-inner holds it in its data, so nothing runs it"}'
git -C "$root" reset -q --hard healthy-finding
touch "$root/healthy/fixture_test.py"
printf '%s\n' "$missing" "$wrapper" > "$root/finding"
commit missing-holder "record a file whose base holder is unreadable"
repair repaired -- broken/BUILD.bazel bazel/query-input.py
commit missing-holder-repair "repair the base without restoring the holder"

git -C "$root" reset -q --hard missing-holder
echo 'sh_test(name = "steady", srcs = ["run.sh"], data = ["//broken:b"])' > "$root/healthy/BUILD.bazel"
deadline='{"file":"","message":"//healthy:steady: its deadline of 61 s is longer than its timeout short (60 s), so Bazel ends it before its deadline: give it timeout = \"moderate\" with the reason on that line, or a shorter deadline"}'
printf '%s\n' "$deadline" > "$root/finding"
mkdir -p "$root/.github/workflows"
printf 'test:ci --test_timeout=60,300,900,3600\n' > "$root/.bazelrc"
printf 'jobs:\n  ci:\n    steps:\n      - run: bazel test --config=ci --test_timeout=60,300,900,3600 //...\n' \
  > "$root/.github/workflows/ci.yaml"
commit deadline "record a deadline that the observed rule exceeds"
repair repaired -- broken/BUILD.bazel bazel/query-input.py
cat > "$root/bazel/test-inventory.sh" <<'INVENTORY'
#!/usr/bin/env bash
: > "$LEGION_INVENTORY_FINDINGS"
echo "test inventory: complete"
INVENTORY
commit deadline-repair "repair only the unloaded package and update its checker"

git -C "$root" reset -q --hard deadline
sed -i 's/61 s/62 s/g' "$root/finding"
commit claim "report a deadline different from the observed declaration"
repair deadline-repair -- broken/BUILD.bazel bazel/query-input.py bazel/test-inventory.sh
commit claim-repair "repair the base without changing the declared deadline"

git -C "$root" reset -q --hard deadline
printf '%s\n' '{"file":"","message":"//healthy:steady: the transitive inputs lack a test tool"}' >> "$root/finding"
printf '%s\n' '{"file":"healthy/BUILD.bazel","message":"//healthy:steady: its input //broken:b has a fault"}' >> "$root/finding"
printf '%s\n' '{"file":"healthy/BUILD.bazel","message":"//healthy:steady: the transitive inputs lack a test tool (attached)"}' >> "$root/finding"
commit unread "plant findings whose evidence may be incomplete"
repair deadline-repair -- broken/BUILD.bazel bazel/query-input.py bazel/test-inventory.sh
commit unread-repair "repair the base without inventing absent evidence"

git -C "$root" reset -q --hard deadline-repair
for module in bazel_patterns size_ratchet; do
  {
    printf '%s\n' 'import os' 'with open(os.environ.get("CANDIDATE_MODULE_LOG", os.devnull), "a") as read_log:' \
      '    read_log.write(__file__ + "\n")'
    cat "$root/bazel/$module.py"
  } > "$work/$module.py"
  mv "$work/$module.py" "$root/bazel/$module.py"
done
commit candidate-module "record each read of the candidate's graph modules"

sha() { git -C "$root" rev-parse --verify "$1^{commit}"; }

checks=()
start_check() {
  local name=$1 base candidate
  base=$(sha "$2")
  candidate=$(sha "$3")
  shift 3
  checks+=("$name")
  : > "$work/$name.rules"
  (
    git clone -q "$root" "$work/$name/candidate"
    git -C "$work/$name/candidate" checkout -q --detach "$candidate"
    status=0
    env "$@" BAZEL="$work/bazel" LEGION_BASE_SHA="$base" STUB_LOG="$work/$name.commands" RULE_LOG="$work/$name.rules" \
      bash "$work/$name/candidate/bazel/check-inventory.sh" > "$work/$name.log" 2>&1 || status=$?
    printf '%s\n' "$status" > "$work/$name.status"
  ) > "$work/$name.setup" 2>&1 &
}

start_check repair broken-base repaired
start_check fetch broken-base repaired STUB_FETCH_FAILS=yes
start_check other-failure broken-base repaired STUB_QUERY_STATUS=36
start_check fault broken-base fault
start_check older-reader older-reader older-reader-repair
start_check healthy healthy-finding healthy-repair
start_check recovered healthy-finding recovered-finding
start_check missing-holder missing-holder missing-holder-repair
start_check deadline deadline deadline-repair
start_check claim claim claim-repair
start_check unread unread unread-repair
: > "$work/candidate-module.modules"
start_check candidate-module deadline candidate-module CANDIDATE_MODULE_LOG="$work/candidate-module.modules"
wait

load() {
  status="none: the setup failed: $(<"$work/$1.setup")"
  [[ ! -f $work/$1.status ]] || status=$(<"$work/$1.status")
  output=
  [[ ! -f $work/$1.log ]] || output=$(<"$work/$1.log")
  rules=$(LC_ALL=C sort "$work/$1.rules")
  echo "case: $2"
}

load repair "the base does not load, and the change that repairs it changes a checker"
check "the check passes" "$(is "$status" 0)"
check "both checkers of the candidate read a base graph that names the package" \
  "$(is "$rules" $'base-tree\t1\ncandidate\t1\nhead-tree\t1')"
check "the log names what the base does not load" \
  "$(contains "$output" "^test inventory:.*$(sha broken-base).*//broken")"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

load fetch "the same base, whose query fails because Bazel could not fetch a repository"
check "the check fails" "$(is "$status" 1)"
check "it says that the graph is unread" "$(contains "$output" '^::error::.*UNKNOWN')"
check "no inventory runs" "$(is "$rules" "")"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

load other-failure "the same base, whose query fails with a status other than that of a package that does not load"
check "the check fails" "$(is "$status" 1)"
check "it says that the graph is unread" "$(contains "$output" '^::error::.*UNKNOWN')"
check "no probe of the base's packages runs" \
  "$(is "$(grep -c $'^base-tree\tquery\t' "$work/other-failure.commands" || true)" 1)"
check "no inventory runs" "$(is "$rules" "")"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

load fault "the base does not load, and the base's checker finds a fault in the candidate"
check "the trusted candidate run's finding is new" \
  "$(contains "$output" "^::error::.*$(sha broken-base).*a fault")"
check "the check fails" "$(is "$status" 1)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

load older-reader "the broken base's checker predates the recovery command"
check "the check fails" "$(is "$status" 1)"
check "it says that the graph is unread" "$(contains "$output" '^::error::.*UNKNOWN')"
check "the candidate's newer reader does not recover the base" "$(is "$rules" "")"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

load healthy "the recovered base checker still reports a healthy package's existing finding"
check "the finding on both healthy graphs is inherited" "$(is "$status" 0)"
check "both trusted runs recorded the existing finding" \
  "$(is "$(grep -c '^::group::Test inventory on .* using the base checker, exit 1,' <<< "$output" || true)" 2)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

finding='^::error::The checker of [0-9a-f]* finds in this tree, compared with [0-9a-f]*: .*'

load recovered "a passing candidate checker cannot hide a trusted finding in the recovered package"
check "the new finding fails the check" "$(is "$status" 1)"
check "only the new finding fails the comparison" \
  "$(contains "$output" "$finding//broken:b has a candidate finding")"
check "the comparison does not blame the healthy finding" \
  "$(is "$(contains "$output" '^::error::.*//healthy:steady has an existing finding')" false)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

load missing-holder "a missing holder in a partial base graph cannot establish an inherited finding"
check "a missing holder fails on the candidate even though both checkers found it" "$(is "$status" 1)"
check "the check reports the specific file" \
  "$(contains "$output" "${finding}healthy/fixture_test.py is in no Bazel test target")"
check "the check reports the inner test whose wrapper is missing" \
  "$(contains "$output" "$finding//healthy:steady is tagged ci-inner, and no test")"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

load deadline "the same rule-local deadline finding on a dependent of an unloaded package"
check "the trusted comparison retains the observed deadline finding" "$(is "$status" 0)"
check "both trusted invocations completed with the same finding" \
  "$(is "$(grep -c '^::group::Test inventory on .* using the base checker, exit 1,' <<< "$output" || true)" 2)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

load claim "a claimed deadline finding must match the observed rule"
check "the check refuses the unproved deadline finding" "$(is "$status" 1)"
check "the check reports the unproved deadline" "$(contains "$output" "${finding}its deadline of 62 s")"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

load unread "matching findings that only name rules do not establish facts about an unread dependency"
check "the check refuses the two unsupported findings" "$(is "$status" 1)"
check "the check retains the finding about transitive inputs" \
  "$(contains "$output" "${finding}the transitive inputs lack a test tool")"
check "the check retains the finding about the unloaded rule" \
  "$(contains "$output" "${finding}its input //broken:b has a fault")"
check "the check retains the graph-dependent finding attached to BUILD" \
  "$(contains "$output" "${finding}test tool (attached)")"
check "the provable deadline finding still matches" \
  "$(is "$(contains "$output" '^::error::.*its deadline of 61 s')" false)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

load candidate-module "the candidate changes the graph modules that the recovery and the comparison run"
check "the trusted comparison still retains the observed deadline finding" "$(is "$status" 0)"
check "both trusted invocations completed with the same finding" \
  "$(is "$(grep -c '^::group::Test inventory on .* using the base checker, exit 1,' <<< "$output" || true)" 2)"
check "neither replay nor the recovery reads the candidate's modules" \
  "$(is "$(<"$work/candidate-module.modules")" "")"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

summary "check-inventory.sh on a base that does not load"

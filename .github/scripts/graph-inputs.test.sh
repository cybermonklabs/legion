#!/usr/bin/env bash
# Harness for .github/scripts/graph_inputs.py over a scratch checkout and a stand-in Bazel. The
# checkout holds what the cases read: an ExecutedByCI file (a workflow, a script, a test file and a
# data file), a file in each directory a step reads whole, the three pins, a shell pin (.omp-pin)
# that the executed script names, REPO.bazel, go.work and bazel-diff's answer for its go line, and
# what runs the tests the full route leaves out, beside copies of the checker, the modules it
# imports and a stand-in bazel/tree-aggregates.sh. The stand-in Bazel answers the one query the
# checker asks, of every rule (//...), with a graph run writes from the case's
# directory: a test that holds .bazelversion and every file a step or a pin case reads but those
# its `unread` file lists; each Bun test target its `bun` file lists, holding .bun-version and
# .bazelversion; the two readers of whole directories, holding the files its `sources` file lists
# for each; the lines its `rules` file holds, as they are; and no target holds a label its `missing`
# file names for it. It keeps each query in the case's `queries`, and fails each where the case
# holds `query-fails`, or prints the graph and then fails where it holds `query-fails-after-answer`.
#
# Cases:
#   good                  every case passes, from one query of every rule;
#   step file unread      each of the workflow, the script and the data file ExecutedByCI names
#                         that no test reads fails, naming it; the test file, which is its own
#                         target's, does not;
#   no executed file      an ExecutedByCI file that names nothing fails, saying so;
#   directory file unheld a file under a directory spec-check guard reads whole that the guard
#                         does not hold fails, naming the target and the file; a reader missing
#                         from the graph fails, naming it;
#   reached through a     a directory file its reader holds through a filegroup, the output file
#     generated file      in it and the rule that writes that file from it passes, and fails,
#                         naming the target and the file, once that rule reads it no more; a
#                         generated file or a rule whose label is the file's does not hold it;
#   ignored and tracked   a file git tracks under a directory REPO.bazel ignores fails, naming the
#                         entry and the file;
#   pin missing           a test target without .bazelversion fails, naming both, and a Bun test
#                         target without .bun-version too;
#   shell pin unread      a pin the executed script names that no test target holds fails, naming
#                         the pin; a tracked pin no executed file names is not asked of the tests;
#   answer lost a test    bazel-diff's go.work answer that no longer names its expected test fails;
#   aggregate incomplete  bazel/tree-aggregates.sh --check failing fails, naming its writer;
#   placed                each test the full route leaves out, beside what runs it, passes;
#   unplaced              each planted test no CI unit runs fails, named with why, and only that
#                         case fails;
#   query fails           a failed query, asked once, fails each case that reads the graph, naming
#                         the query and Bazel's error; the two cases that read no graph still pass,
#                         and bazel-diff's go.work answer that lost its test still fails;
#   query fails after     a query that prints a whole graph that passes and then fails fails each
#     its answer          case that reads the graph, naming Bazel's error;
#   shared answer         with --rules naming a file of the graph, every case passes and the
#                         checker asks Bazel nothing;
#   unreadable execution  a missing ExecutedByCI file fails before any case.
#
# Run from anywhere: bash .github/scripts/graph-inputs.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

GUARD=//packages/envoy/cmd/spec-check:guard_repository
NOTES=//packages/envoy/cmd/architecture-check:architecture_notes

# make_tree <dir>: a scratch checkout under <dir>, its files tracked by git.
make_tree() {
  local tree=$1
  mkdir -p "$tree/bazel/testdata/f1" "$tree/.github/scripts/ci-targets" "$tree/.github/workflows" "$tree/.github/actions/a" \
    "$tree/scripts" "$tree/.dispatch/architecture" "$tree/pkg" "$tree/packages/envoy/run"
  cp "$script_dir/graph_inputs.py" "$script_dir/go_legs.py" "$script_dir/go_build_tags.py" "$script_dir/go_name_lists.py" \
    "$tree/.github/scripts/"
  cp "$script_dir/ci-targets/targets.py" "$tree/.github/scripts/ci-targets/"
  cp "$repo_root/bazel/bazel_patterns.py" "$repo_root/bazel/tree_aggregates.py" "$tree/bazel/"
  # The stand-in bazel/tree-aggregates.sh: fails where its case's directory holds aggregates-fail.
  printf '#!/usr/bin/env bash\n[ ! -e "$STUB_DIR/aggregates-fail" ] || { echo "the stand-in aggregates lack a package" >&2; exit 1; }\n' \
    > "$tree/bazel/tree-aggregates.sh"
  chmod +x "$tree/bazel/tree-aggregates.sh"
  touch "$tree/.github/scripts/BUILD.bazel" "$tree/pkg/BUILD.bazel"
  cat > "$tree/.github/workflows/ci.yaml" <<'YAML'
on: push
jobs:
  native:
    steps:
      # - run: python3 ../../.github/scripts/go_legs.py packages/envoy envoy-go-race 1 1
      - run: |
          # python3 ../../.github/scripts/go_legs.py packages/envoy envoy-go-race 1 1
          python3 ../../.github/scripts/go_legs.py packages/envoy envoy-go 1 1 | xargs -r go test --skip '^(TestElsewhere'"${skip_storm}"')$|^TestKept$/^sub$'
YAML
  printf 'jobs:\n  race:\n    steps:\n      - run: python3 ../../.github/scripts/go_legs.py packages/envoy envoy-go-race 1 1\n' \
    > "$tree/.github/workflows/uncalled.yaml"
  printf 'packages/envoy:\n  envoy-go:\n    1:\n      - run\n  envoy-go-race:\n    1:\n      - raced\n  elsewhere:\n    built: envoy-go-build\n  unlisted: envoy-go\n' \
    > "$tree/.github/go-legs.yaml"
  cat > "$tree/.github/scripts/ci-leg.sh" <<'SH'
#!/usr/bin/env bash
SMOKE_IMAGE_TARGET=//packages/envoy:smoke_image
OTHER_IMAGE_TARGET=//packages/envoy:other_image
LOST_IMAGE_TARGET=//packages/envoy:lost_image
    build_image ENVOY_SMOKE_IMAGE "legion-envoy-smoke:$GITHUB_SHA" "$readers" \
      --test_env=ENVOY_SMOKE_IMAGE "$SMOKE_IMAGE_TARGET"
    build_image ENVOY_OTHER_IMAGE "other:$GITHUB_SHA" "$readers" "$OTHER_IMAGE_TARGET"
SH
  # shellcheck disable=SC2016 # the stand-in's $rules is graph-checks.sh's
  printf '#!/usr/bin/env bash\ncheck "the test inventory" 360 bazel/test-inventory.sh --rules "$rules"\n' \
    > "$tree/.github/scripts/graph-checks.sh"
  printf '#!/usr/bin/env bash\n' > "$tree/bazel/test-inventory.sh"
  printf 'package run\n\nfunc TestElsewhere(t *testing.T) {}\n' > "$tree/packages/envoy/run/alone_test.go"
  printf 'package run\n\nfunc TestElsewhere(t *testing.T) {}\n\nfunc TestKept(t *testing.T) {}\n' \
    > "$tree/packages/envoy/run/kept_test.go"
  echo 'runs: {using: composite, steps: []}' > "$tree/.github/actions/a/action.yml"
  printf '#!/usr/bin/env bash\ncat .omp-pin\n' > "$tree/.github/scripts/s.sh"
  echo v1 > "$tree/.omp-pin"
  echo v1 > "$tree/.claude-code-pin"
  printf '#!/usr/bin/env bash\n' > "$tree/.github/scripts/s.test.sh"
  echo 'images: []' > "$tree/.github/ci-images.yaml"
  printf '#!/usr/bin/env bash\n' > "$tree/scripts/t.sh"
  echo '# A note' > "$tree/.dispatch/architecture/a.md"
  echo 8.4.2 > "$tree/.bazelversion"
  echo 'common --enable_bzlmod' > "$tree/.bazelrc"
  echo 1.3.14 > "$tree/.bun-version"
  printf 'ignore_directories([\n    ".git",\n    "**/node_modules",\n])\n' > "$tree/REPO.bazel"
  echo 'go 1.27.3' > "$tree/go.work"
  printf '# changed: go.work\n# expect: //pkg:x_test\n//pkg:x_test\n' > "$tree/bazel/testdata/f1/go-work-go-line.txt"
  git -C "$tree" init -q
  git -C "$tree" add -A
}
tree=$work/tree
make_tree "$tree"

# The stand-in Bazel: the one query comes in a --query_file, as bazel/bazel_patterns.py asks.
cat > "$work/bazel" <<'SH'
#!/usr/bin/env bash
expression=""
for arg in "$@"; do
  case $arg in --query_file=*) expression=$(cat "${arg#--query_file=}") ;; esac
done
printf '%s\n' "$expression" >> "$STUB_DIR/queries"
if [ -e "$STUB_DIR/query-fails" ]; then
  echo "ERROR: no such package 'graph'" >&2
  exit 7
fi
case $expression in
  //...) cat "$STUB_DIR/answer.jsonl" ;;
  *) echo "stand-in bazel: unexpected query $expression" >&2; exit 2 ;;
esac
if [ -e "$STUB_DIR/query-fails-after-answer" ]; then
  echo "ERROR: no such package 'late'" >&2
  exit 7
fi
SH
chmod +x "$work/bazel"

# The labels of the files the step and pin cases read: those ExecutedByCI names, and the two pins.
READ=(//:.github/workflows/ci.yaml //.github/scripts:s.sh //.github/scripts:s.test.sh //:.github/ci-images.yaml
  //:.omp-pin //:.claude-code-pin)
# json_list: each line of stdin as one JSON list of strings.
json_list() { jq -R . | jq -sc .; }
# held <target> <label>...: the labels as a JSON list, but those the case's `unread` lists when
# <target> is the plain test, and those its `missing` names for <target>.
held() {
  local target=$1 label
  shift
  for label in "$@"; do
    { [ "$target" = //pkg:x_test ] && grep -qxF "$label" "$dir/unread"; } || grep -qxF "$label $target" "$dir/missing" || echo "$label"
  done | json_list
}
# graph_rule <label> <rule class> <JSON list of its direct inputs> [<attribute JSON>]: a line of
# streamed_jsonproto.
graph_rule() {
  printf '{"type":"RULE","rule":{"name":"%s","ruleClass":"%s","attribute":[%s],"ruleInput":%s}}\n' "$1" "$2" "${4:-}" "$3"
}
# genrule <label> <JSON list of its direct inputs> <JSON list of its outputs>: a line of
# streamed_jsonproto for a rule that writes files.
genrule() {
  printf '{"type":"RULE","rule":{"name":"%s","ruleClass":"genrule","attribute":[],"ruleInput":%s,"ruleOutput":%s}}\n' "$1" "$2" "$3"
}
list_attr() { printf '{"name":"%s","stringListValue":[%s]}' "$1" "$2"; }
one_attr() { printf '{"name":"%s","stringValue":"%s"}' "$1" "$2"; }
# pinned_test <label> <rule class> <JSON strings of its other inputs> [<attribute JSON>]
pinned_test() {
  graph_rule "$1" "$2" "[\"//:.bazelversion\"${3:+,$3}]" "${4:-}"
}
placement_rules() {
  pinned_test //pkg:w_test sh_test '"//pkg:w_test_inner"' "$(list_attr data '"//pkg:w_test_inner"')"
  pinned_test //pkg:w_test_inner go_test '' "$(list_attr tags '"ci-inner","manual"')"
  pinned_test //pkg:s_test service_test '"//pkg:s_test_run","//pkg:s_test_inner"' \
    "$(one_attr test //pkg:s_test_run),$(list_attr data '"//pkg:s_test_inner"')"
  pinned_test //pkg:s_test_run sh_test '' "$(list_attr tags '"manual","ci-service-inner"')"
  pinned_test //pkg:s_test_inner go_test '' "$(list_attr tags '"ci-inner","manual"')"
  pinned_test //pkg:t_test timed_service_test '"//pkg:t_test_service","//pkg:t_test_inner"' \
    "$(one_attr service //pkg:t_test_service),$(list_attr data '"//pkg:t_test_inner"')"
  pinned_test //pkg:t_test_service service_test '"//pkg:t_test_run"' \
    "$(list_attr tags '"manual","ci-service-inner"'),$(one_attr test //pkg:t_test_run)"
  pinned_test //pkg:t_test_run sh_test '' "$(list_attr tags '"manual","ci-service-inner"')"
  pinned_test //pkg:t_test_inner go_test '' "$(list_attr tags '"ci-inner","manual"')"
  graph_rule //pkg:rig rig_binaries '["//pkg:rig_binary"]' \
    '{"name":"binaries","labelKeyedStringDictValue":[{"key":"//pkg:rig_binary","value":"rig.test"}]}'
  pinned_test //pkg:rig_binary go_test ''
  pinned_test //pkg:rig_user_test sh_test '"//pkg:rig"'
  pinned_test //packages/envoy/run:run_test go_test '' "$(list_attr tags '"native-envoy-go"')"
  pinned_test //packages/envoy/new:new_test go_test '' "$(list_attr tags '"native-envoy-go"')"
  pinned_test //packages/envoy/run:part_test go_test '' \
    "$(list_attr tags '"native-envoy-go"'),$(list_attr args '"-test.run=^(TestKept|TestElsewhere)$"')"
  pinned_test //packages/envoy/run:wrapped_test sh_test '"//packages/envoy/run:wrapped_test_inner"' \
    "$(list_attr tags '"native-envoy-go"'),$(list_attr data '"//packages/envoy/run:wrapped_test_inner"')"
  pinned_test //packages/envoy/run:wrapped_test_inner go_test '' "$(list_attr tags '"ci-inner","manual"')"
  pinned_test //packages/envoy/run:svc_test service_test '"//packages/envoy/run:svc_test_run","//packages/envoy/run:svc_test_inner"' \
    "$(list_attr tags '"native-envoy-go"'),$(one_attr test //packages/envoy/run:svc_test_run),$(list_attr data '"//packages/envoy/run:svc_test_inner"')"
  pinned_test //packages/envoy/run:svc_test_run sh_test '"//packages/envoy/run:svc_test_inner"' \
    "$(list_attr tags '"manual","ci-service-inner"'),$(list_attr data '"//packages/envoy/run:svc_test_inner"')"
  pinned_test //packages/envoy/run:svc_test_inner go_test '' "$(list_attr tags '"ci-inner","manual"')"
  pinned_test //packages/envoy:smoke_image sh_test '' "$(list_attr tags '"ci-shared-image","x86_64"')"
  pinned_test //pkg:smoke_reader_test sh_test '' "$(list_attr tags '"x86_64"'),$(list_attr env_inherit '"ENVOY_SMOKE_IMAGE"')"
  pinned_test //bazel:inventory_audit sh_test '' \
    "$(list_attr tags '"graph-audit"'),$(list_attr srcs '"//bazel:test-inventory.sh"')"
  pinned_test //bazel:checkout_audit sh_test '' \
    "$(list_attr tags '"graph-audit"'),$(list_attr srcs '"//bazel/sh:checkout.sh"'),$(list_attr args '"--in","bazel","--","bash","test-inventory.sh"')"
  pinned_test //packages/envoy/run:kept_whole_test go_test '' \
    "$(list_attr tags '"native-envoy-go"'),$(list_attr srcs '"//packages/envoy/run:kept_test.go"')"
  pinned_test //packages/envoy/run:alt_levels_test go_test '' \
    "$(list_attr tags '"native-envoy-go"'),$(list_attr srcs '"//packages/envoy/run:kept_test.go"'),$(list_attr args '"-test.run=^TestElsewhere$/^sub$|^TestKept$/^sub$"')"
  for tag in manual slow merge-group-placement merge-group-excluded; do
    pinned_test "//pkg:${tag//-/_}_test" sh_test '' "$(list_attr tags "\"$tag\"")"
  done
}

# case_dir <name>: a case's stand-in answers, with every directory file held by its reader and one
# Bun test target.
case_dir() {
  local dir=$work/$1
  mkdir -p "$dir"
  printf '%s\n' "$NOTES //.dispatch/architecture:a.md" "$GUARD //.github/workflows:ci.yaml" \
    "$GUARD //.github/workflows:uncalled.yaml" \
    "$GUARD //.github/actions:a/action.yml" "$GUARD //.github/scripts:s.sh" "$GUARD //.github/scripts:s.test.sh" \
    "$GUARD //.github/scripts:graph_inputs.py" "$GUARD //.github/scripts:BUILD.bazel" "$GUARD //scripts:t.sh" \
    "$GUARD //.github/scripts:ci-targets/targets.py" "$GUARD //.github/scripts:go_legs.py" \
    "$GUARD //.github/scripts:go_build_tags.py" "$GUARD //.github/scripts:go_name_lists.py" \
    "$GUARD //.github/scripts:ci-leg.sh" "$GUARD //.github/scripts:graph-checks.sh" > "$dir/sources"
  echo '//pkg:a_bun_test' > "$dir/bun"
  printf '%s' "$dir"
}
# execution <case>: the case's ExecutedByCI file.
execution() {
  printf '{"Files": [".github/workflows/ci.yaml", ".github/scripts/s.sh", ".github/scripts/s.test.sh"], "Data": [".github/ci-images.yaml"], "Tools": []}\n' \
    > "$work/$1/execution.json"
}
# answer <case>: the case's graph, from its files (the header says how).
answer() {
  local dir=$work/$1 target reader
  touch "$dir/unread" "$dir/missing" "$dir/sources" "$dir/bun" "$dir/rules"
  {
    graph_rule //pkg:x_test sh_test "$(held //pkg:x_test //:.bazelversion "${READ[@]}")"
    while read -r target; do
      graph_rule "$target" sh_test "$(held "$target" //:.bun-version //:.bazelversion)" \
        '{"name":"srcs","stringListValue":["//bazel/bun:runner.sh"]}'
    done < "$dir/bun"
    cut -d' ' -f1 "$dir/sources" | LC_ALL=C sort -u | while read -r reader; do
      graph_rule "$reader" filegroup "$(awk -v r="$reader" '$1 == r {print $2}' "$dir/sources" | json_list)"
    done
    cat "$dir/rules"
  } > "$dir/answer.jsonl"
}
# run <name> [<tree>]: runs the checker in the scratch checkout with the case's answers.
run() {
  local name=$1 checkout=${2:-$tree} status=0
  [ -e "$work/$name/execution.json" ] || execution "$name"
  answer "$name"
  (cd "$checkout" && STUB_DIR=$work/$name BAZEL=$work/bazel python3 .github/scripts/graph_inputs.py \
    --execution "$work/$name/execution.json") > "$work/$name.out" 2>&1 || status=$?
  echo "$status" > "$work/$name.status"
}
errors() { grep -c '^::error::' "$work/$1.out" || true; }

echo "good"
case_dir good > /dev/null
run good
check "it passes" "$(is "$(cat "$work/good.status")" 0)"
check "every case passes" "$(is "$(grep -c '^PASS: ' "$work/good.out")" 6)"
check "it asks Bazel one query, of every rule" "$(is "$(cat "$work/good/queries")" "//...")"

for read in //:.github/workflows/ci.yaml //.github/scripts:s.sh //:.github/ci-images.yaml; do
  echo "step file unread: $read"
  name=unread_${read//[^a-z]/_}
  path=${read#//}
  path=${path#:}
  path=${path/://}
  echo "$read" > "$(case_dir "$name")/unread"
  run "$name"
  check "it fails" "$(is "$(cat "$work/$name.status")" 1)"
  check "it names the file no test reads" \
    "$(contains "$(cat "$work/$name.out")" "^::error::$path: a run of ci.yaml executes or reads it (ExecutedByCI), and no test target reads it")"
  check "only that case fails" "$(is "$(grep -c '^FAIL: ' "$work/$name.out")" 1)"
done
echo "step file unread: the test file, its own target's input"
echo '//.github/scripts:s.test.sh' > "$(case_dir unread_test)/unread"
run unread_test
check "it passes" "$(is "$(cat "$work/unread_test.status")" 0)"

echo "no executed file"
case_dir empty > /dev/null
echo '{"Files": [], "Data": [], "Tools": []}' > "$work/empty/execution.json"
run empty
check "it fails" "$(is "$(cat "$work/empty.status")" 1)"
check "it says the file names nothing" "$(contains "$(cat "$work/empty.out")" 'names no file a run of ci.yaml executes, so this checks nothing')"

echo "directory file unheld"
dir=$(case_dir unheld)
grep -v '//scripts:t.sh' "$dir/sources" > "$dir/sources.kept" && mv "$dir/sources.kept" "$dir/sources"
run unheld
check "it fails" "$(is "$(cat "$work/unheld.status")" 1)"
check "it names the target and the file" \
  "$(contains "$(cat "$work/unheld.out")" "^::error::$GUARD: scripts/t.sh is no input of it, and it reads every file under scripts/")"
check "it names nothing else" "$(is "$(errors unheld)" 1)"
grep -v "^$NOTES " "$dir/sources" > "$(case_dir no_reader)/sources"
run no_reader
check "a reader missing from the graph fails, naming it" \
  "$(contains "$(cat "$work/no_reader.out")" "^::error::$NOTES: no such rule in the graph")"

echo "reached through a generated file"
# The guard holds scripts/t.sh only through //scripts:t_files, a filegroup of //scripts:t_copy.sh,
# which //scripts:copy_t writes from scripts/t.sh.
# through <inputs of //scripts:copy_t>: the case's sources and rules, for the case directory $dir.
through() {
  grep -v '//scripts:t.sh' "$dir/sources" > "$dir/sources.kept" && mv "$dir/sources.kept" "$dir/sources"
  echo "$GUARD //scripts:t_files" >> "$dir/sources"
  {
    graph_rule //scripts:t_files filegroup '["//scripts:t_copy.sh"]'
    genrule //scripts:copy_t "$1" '["//scripts:t_copy.sh"]'
  } > "$dir/rules"
}
dir=$(case_dir generated)
through '["//scripts:t.sh"]'
run generated
check "it passes" "$(is "$(cat "$work/generated.status")" 0)"
dir=$(case_dir generated_cut)
through '[]'
run generated_cut
check "once the rule reads scripts/t.sh no more, it fails, naming the target and the file" \
  "$(contains "$(cat "$work/generated_cut.out")" "^::error::$GUARD: scripts/t.sh is no input of it, and it reads every file under scripts/")"
check "it names nothing else" "$(is "$(errors generated_cut)" 1)"
dir=$(case_dir generated_label)
genrule //scripts:make_t '[]' '["//scripts:t.sh"]' > "$dir/rules"
run generated_label
check "a generated file whose label is scripts/t.sh's does not hold it" \
  "$(contains "$(cat "$work/generated_label.out")" "^::error::$GUARD: scripts/t.sh is no input of it, and it reads every file under scripts/")"
check "it names nothing else" "$(is "$(errors generated_label)" 1)"
dir=$(case_dir rule_label)
graph_rule //scripts:t.sh filegroup '[]' > "$dir/rules"
run rule_label
check "a rule whose label is scripts/t.sh's does not hold it" \
  "$(contains "$(cat "$work/rule_label.out")" "^::error::$GUARD: scripts/t.sh is no input of it, and it reads every file under scripts/")"
check "it names nothing else" "$(is "$(errors rule_label)" 1)"

echo "ignored and tracked"
make_tree "$work/tree-ignored"
mkdir -p "$work/tree-ignored/web/node_modules/left"
echo 'export {};' > "$work/tree-ignored/web/node_modules/left/index.js"
git -C "$work/tree-ignored" add -A
case_dir ignored > /dev/null
run ignored "$work/tree-ignored"
check "it fails" "$(is "$(cat "$work/ignored.status")" 1)"
check "it names the entry and the file" \
  "$(contains "$(cat "$work/ignored.out")" "::error::REPO.bazel: ignore_directories names \*\*/node_modules, and git tracks web/node_modules/left/index.js there")"

echo "pin missing"
echo '//:.bazelversion //pkg:x_test' > "$(case_dir pin)/missing"
run pin
check "it fails" "$(is "$(cat "$work/pin.status")" 1)"
check "it names the target and the pin" \
  "$(contains "$(cat "$work/pin.out")" "::error:://pkg:x_test: //:.bazelversion is no input of it, and every test target must hold it")"
check "it names nothing else" "$(is "$(errors pin)" 1)"
echo '//:.bun-version //pkg:a_bun_test' > "$(case_dir bun_pin)/missing"
run bun_pin
check "a Bun test target without .bun-version fails, naming both" \
  "$(contains "$(cat "$work/bun_pin.out")" "::error:://pkg:a_bun_test: //:.bun-version is no input of it, and every Bun test target must hold it")"
check "it names nothing else" "$(is "$(errors bun_pin)" 1)"

echo "shell pin unread"
echo '//:.omp-pin' > "$(case_dir shellpin)/unread"
run shellpin
check "it fails" "$(is "$(cat "$work/shellpin.status")" 1)"
check "it names the pin" \
  "$(contains "$(cat "$work/shellpin.out")" "^::error::.omp-pin: a file a run of ci.yaml executes reads this pin, and no test target holds it")"
check "only pin-inputs fails" "$(is "$(grep '^FAIL: ' "$work/shellpin.out")" "FAIL: pin-inputs")"
echo '//:.claude-code-pin' > "$(case_dir otherpin)/unread"
run otherpin
check "a tracked pin no executed file names is not asked of the tests" "$(is "$(cat "$work/otherpin.status")" 0)"

echo "answer lost a test"
make_tree "$work/tree-f1"
printf '# changed: go.work\n# expect: //pkg:x_test\n//pkg:other_test\n' > "$work/tree-f1/bazel/testdata/f1/go-work-go-line.txt"
case_dir f1 > /dev/null
run f1 "$work/tree-f1"
check "it fails" "$(is "$(cat "$work/f1.status")" 1)"
check "it names the fixture and the test its answer lost" \
  "$(contains "$(cat "$work/f1.out")" "::error::bazel/testdata/f1/go-work-go-line.txt: bazel-diff's answer for the change to go.work does not name //pkg:x_test")"

echo "aggregate incomplete"
touch "$(case_dir aggregates)/aggregates-fail"
run aggregates
check "it fails" "$(is "$(cat "$work/aggregates.status")" 1)"
check "it names the script that writes what they lack" \
  "$(contains "$(cat "$work/aggregates.out")" "::error::a tree aggregate does not list every package under its directory; run bazel/tree-aggregates.sh")"
check "the other cases still pass" "$(is "$(grep -c '^PASS: ' "$work/aggregates.out")" 5)"

echo "placed"
placement_rules > "$(case_dir placed)/rules"
run placed
check "it passes" "$(is "$(cat "$work/placed.status")" 0)"
check "every case passes" "$(is "$(grep -c '^PASS: ' "$work/placed.out")" 6)"

echo "unplaced"
dir=$(case_dir unplaced)
{
  placement_rules
  pinned_test //packages/envoy/raced:raced_test go_test '' "$(list_attr tags '"native-envoy-go"')"
  pinned_test //packages/envoy/built:built_test go_test '' "$(list_attr tags '"native-envoy-go"')"
  pinned_test //packages/daemon/x:x_test go_test '' "$(list_attr tags '"native-envoy-go"')"
  pinned_test //packages/envoy/run:shell_test sh_test '' "$(list_attr tags '"native-envoy-go"')"
  pinned_test //packages/envoy/run:skipped_part_test go_test '' \
    "$(list_attr tags '"native-envoy-go"'),$(list_attr args '"-test.run","^(TestElsewhere)$"')"
  pinned_test //packages/envoy:other_image sh_test '' "$(list_attr tags '"ci-shared-image","x86_64"')"
  pinned_test //packages/envoy:lost_image sh_test '' "$(list_attr tags '"ci-shared-image","x86_64"')"
  pinned_test //bazel:other_audit sh_test '"//pkg:audit_inner"' \
    "$(list_attr tags '"graph-audit"'),$(list_attr srcs '"//bazel:other.sh"'),$(list_attr data '"//pkg:audit_inner"')"
  pinned_test //pkg:audit_inner go_test '' "$(list_attr tags '"ci-inner","manual"')"
  pinned_test //bazel:incidental_audit sh_test '' \
    "$(list_attr tags '"graph-audit"'),$(list_attr srcs '"//bazel/sh:harness.sh"'),$(list_attr args '"pkg/other.sh","bazel/test-inventory.sh"')"
  pinned_test //bazel:inventory_audit2 sh_test '"//pkg:script_inner"' \
    "$(list_attr tags '"graph-audit"'),$(list_attr srcs '"//bazel:test-inventory.sh"'),$(list_attr data '"//pkg:script_inner"')"
  pinned_test //pkg:script_inner go_test '' "$(list_attr tags '"ci-inner","manual"')"
  pinned_test //pkg:lone_inner go_test '' "$(list_attr tags '"ci-inner","manual"')"
  graph_rule //pkg:lost_rig rig_binaries '["//pkg:lost_binary"]' \
    '{"name":"binaries","labelKeyedStringDictValue":[{"key":"//pkg:lost_binary","value":"lost.test"}]}'
  pinned_test //pkg:lost_binary go_test ''
  graph_rule //pkg:native_rig rig_binaries '["//pkg:native_rig_binary"]' \
    '{"name":"binaries","labelKeyedStringDictValue":[{"key":"//pkg:native_rig_binary","value":"native.test"}]}'
  pinned_test //pkg:native_rig_binary go_test ''
  pinned_test //packages/envoy/run:rig_holder_test go_test '"//pkg:native_rig"' "$(list_attr tags '"native-envoy-go"')"
  pinned_test //packages/envoy/run:alone_test go_test '' \
    "$(list_attr tags '"native-envoy-go"'),$(list_attr srcs '"//packages/envoy/run:alone_test.go"'),$(list_attr args '"-test.run=^TestElse"')"
  pinned_test //packages/envoy/run:alone_whole_test go_test '' \
    "$(list_attr tags '"native-envoy-go"'),$(list_attr srcs '"//packages/envoy/run:alone_test.go"')"
  pinned_test //packages/envoy/run:alone_sub_test go_test '' \
    "$(list_attr tags '"native-envoy-go"'),$(list_attr srcs '"//packages/envoy/run:alone_test.go"'),$(list_attr args '"-test.run=^TestElsewhere$/^sub$"')"
  pinned_test //bazel:checkout_wrong_audit sh_test '' \
    "$(list_attr tags '"graph-audit"'),$(list_attr srcs '"//bazel/sh:checkout.sh"'),$(list_attr args '"--in","bazel","--","bash","bazel/test-inventory.sh"')"
  pinned_test //packages/envoy:smoke_image sh_test '"//pkg:image_inner"' \
    "$(list_attr tags '"ci-shared-image","x86_64"'),$(list_attr data '"//pkg:image_inner"')"
  pinned_test //pkg:image_inner go_test '' "$(list_attr tags '"ci-inner","manual"')"
} > "$dir/rules"
run unplaced
out=$(cat "$work/unplaced.out")
check "it fails" "$(is "$(cat "$work/unplaced.status")" 1)"
check "only the placement case fails" "$(is "$(grep '^FAIL: ' "$work/unplaced.out")" "FAIL: every-test-target-placed")"
check "a native test whose package is in a job only a comment or an unexecuted workflow runs fails, naming the job" \
  "$(contains "$out" "^::error:://packages/envoy/raced:raced_test: tagged native-envoy-go, which every route leaves to the native Go legs, and .github/go-legs.yaml gives packages/envoy/raced to envoy-go-race leg 1, and no run: step of a workflow CI executes runs that through go_legs.py, so no CI unit runs it$")"
check "a native test whose package is elsewhere fails, naming its runner" \
  "$(contains "$out" "^::error:://packages/envoy/built:built_test: .* gives packages/envoy/built to elsewhere (envoy-go-build), and no run: step of a workflow CI executes runs that through go_legs.py, so no CI unit runs it$")"
check "a native test outside every module fails, saying so" \
  "$(contains "$out" "^::error:://packages/daemon/x:x_test: .* and its package packages/daemon/x is in no module of .github/go-legs.yaml, so no CI unit runs it$")"
check "a native test that is no Go test fails, naming its kind" \
  "$(contains "$out" "^::error:://packages/envoy/run:shell_test: .* and it is a sh_test that holds no go_test, and a native leg runs only go test, so no CI unit runs it$")"
check "a native part whose -test.run names only skipped tests fails, naming them" \
  "$(contains "$out" "^::error:://packages/envoy/run:skipped_part_test: .* and each test it selects (TestElsewhere) is in the --skip of the native step that runs packages/envoy/run, so no CI unit runs it$")"
check "a native part whose prefix -test.run selects only a skipped test fails" \
  "$(contains "$out" "^::error:://packages/envoy/run:alone_test: .* and each test it selects (TestElsewhere) is in the --skip of the native step that runs packages/envoy/run, so no CI unit runs it$")"
check "a native target with no -test.run whose only test is skipped fails" \
  "$(contains "$out" "^::error:://packages/envoy/run:alone_whole_test: .* and each test it selects (TestElsewhere) is in the --skip of the native step that runs packages/envoy/run, so no CI unit runs it$")"
check "a native part whose -test.run selects a subtest of a skipped test fails" \
  "$(contains "$out" "^::error:://packages/envoy/run:alone_sub_test: .* and each test it selects (TestElsewhere) is in the --skip of the native step that runs packages/envoy/run, so no CI unit runs it$")"
check "a checkout audit whose script is read from its --in directory fails, naming that path" \
  "$(contains "$out" "^::error:://bazel:checkout_wrong_audit: .* and its program bazel/bazel/test-inventory.sh is none that a check line there runs, so no CI unit runs it$")"
check "an inner held only by an image target fails, naming the image" \
  "$(contains "$out" "^::error:://pkg:image_inner: tagged ci-inner, .* (only //packages/envoy:smoke_image holds it), so no CI unit runs it$")"
check "an image built only for a variable no placed test inherits fails, naming the variable" \
  "$(contains "$out" "^::error:://packages/envoy:other_image: tagged ci-shared-image, which every route leaves to the image leg's prepare, and .github/scripts/ci-leg.sh builds it only for a test that inherits ENVOY_OTHER_IMAGE, and the full route places none, so no CI unit runs it$")"
check "an image no build_image call builds fails, saying so" \
  "$(contains "$out" "^::error:://packages/envoy:lost_image: .* and no build_image call of .github/scripts/ci-leg.sh builds it, so no CI unit runs it$")"
check "an audit whose program no check runs fails, naming the program" \
  "$(contains "$out" "^::error:://bazel:other_audit: tagged graph-audit, which every route leaves to .github/scripts/graph-checks.sh, and its program bazel/other.sh is none that a check line there runs, so no CI unit runs it$")"
check "an audit that only names a checked program in an argument fails, naming its own program" \
  "$(contains "$out" "^::error:://bazel:incidental_audit: .* and its program pkg/other.sh is none that a check line there runs, so no CI unit runs it$")"
check "an inner no test holds fails, saying so" \
  "$(contains "$out" "^::error:://pkg:lone_inner: tagged ci-inner, so no route selects it and only a test that holds it runs it, and no test Bazel runs in a CI leg holds it in its data, test or service, so no CI unit runs it$")"
check "an inner held only by an unplaced test fails, naming its holder" \
  "$(contains "$out" "^::error:://pkg:audit_inner: tagged ci-inner, .* holds it in its data, test or service (only //bazel:other_audit holds it), so no CI unit runs it$")"
check "an inner held only by an audit graph-checks.sh runs fails, naming the audit" \
  "$(contains "$out" "^::error:://pkg:script_inner: tagged ci-inner, .* (only //bazel:inventory_audit2 holds it), so no CI unit runs it$")"
check "a rig executable whose collector no test holds fails, naming the collector" \
  "$(contains "$out" "^::error:://pkg:lost_binary: an executable of //pkg:lost_rig, which no route selects since the skill-scenario rig runs it, and no test Bazel runs in a CI leg holds that collector, so no CI unit runs it$")"
check "a rig executable whose collector only a native test holds fails" \
  "$(contains "$out" "^::error:://pkg:native_rig_binary: an executable of //pkg:native_rig, .* holds that collector, so no CI unit runs it$")"
check "it names nothing else" "$(is "$(errors unplaced)" 19)"

echo "query fails"
touch "$(case_dir query)/query-fails"
run query
check "it fails" "$(is "$(cat "$work/query.status")" 1)"
check "it names the query and Bazel's error" \
  "$(contains "$(cat "$work/query.out")" "::error::bazel query //... fails: ERROR: no such package 'graph'")"
check "it asks Bazel once, though four cases read the graph" "$(is "$(wc -l < "$work/query/queries")" 1)"
check "each case that reads the graph fails" \
  "$(is "$(grep '^FAIL: ' "$work/query.out")" "$(printf 'FAIL: %s\n' every-step-file-declared step-directories-declared pin-inputs every-test-target-placed)")"
check "the cases that read no graph still run and pass" \
  "$(is "$(grep '^PASS: ' "$work/query.out")" "$(printf 'PASS: %s\n' ignored-directories-untracked tree-aggregates-complete)")"
touch "$(case_dir query_f1)/query-fails"
run query_f1 "$work/tree-f1"
check "bazel-diff's go.work answer is still read, and the test it lost still fails" \
  "$(contains "$(cat "$work/query_f1.out")" "::error::bazel/testdata/f1/go-work-go-line.txt: bazel-diff's answer for the change to go.work does not name //pkg:x_test")"

echo "query fails after its answer"
# Bazel prints the whole graph of the good case, and then fails: what it printed is no answer.
touch "$(case_dir query_late)/query-fails-after-answer"
run query_late
check "it fails" "$(is "$(cat "$work/query_late.status")" 1)"
check "each case that reads the graph names Bazel's error" \
  "$(is "$(grep -c "^::error::bazel query //... fails: ERROR: no such package 'late'" "$work/query_late.out" || true)" 4)"
check "each case that reads the graph fails, and only those" \
  "$(is "$(grep '^FAIL: ' "$work/query_late.out")" "$(printf 'FAIL: %s\n' every-step-file-declared step-directories-declared pin-inputs every-test-target-placed)")"

echo "shared answer"
case_dir shared > /dev/null
execution shared
answer shared
mv "$work/shared/answer.jsonl" "$work/shared/graph.jsonl"
status=0
(cd "$tree" && BAZEL=$work/bazel STUB_DIR=$work/shared \
  python3 .github/scripts/graph_inputs.py --execution "$work/shared/execution.json" --rules "$work/shared/graph.jsonl") > "$work/shared.out" 2>&1 || status=$?
check "every case passes" "$(is "$status/$(grep -c '^PASS: ' "$work/shared.out")" 0/6)"
check "it asks Bazel nothing" "$(is "$([ -e "$work/shared/queries" ] && echo asked || echo none)" none)"

echo "unreadable execution"
case_dir missing_execution > /dev/null
echo '{}' > "$work/missing_execution/execution.json"
rm "$work/missing_execution/execution.json"
status=0
(cd "$tree" && BAZEL=$work/bazel STUB_DIR=$work/missing_execution python3 .github/scripts/graph_inputs.py \
  --execution "$work/missing_execution/execution.json") > "$work/missing_execution.out" 2>&1 || status=$?
check "it fails" "$(is "$status" 1)"
check "it names the file it could not read" "$(contains "$(cat "$work/missing_execution.out")" 'cannot read the ExecutedByCI JSON')"
check "it asks Bazel nothing" "$(is "$([ -e "$work/missing_execution/queries" ] && echo asked || echo none)" none)"

summary "graph_inputs.py holds what CI executes, the directories steps read whole, the pins, the ignored directories, each test target's CI unit and the tree aggregates to the graph"

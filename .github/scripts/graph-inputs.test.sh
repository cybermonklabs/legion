#!/usr/bin/env bash
# Harness for .github/scripts/graph_inputs.py over a scratch checkout and a stand-in Bazel. The
# checkout holds what the cases read: an ExecutedByCI file (a workflow, a script, a test file and a
# data file), a file in each directory a step reads whole, the three pins, a shell pin (.omp-pin)
# that the executed script names, REPO.bazel, go.work and bazel-diff's answer for its go line, and
# what runs the tests the full route leaves out, beside copies of the checker and the modules it
# imports. The stand-in Bazel answers the one query the checker asks, of every rule (//...), with a
# graph run writes from the case's
# directory: a test that holds .bazelversion and every file a step or a pin case reads but those
# its `unread` file lists; each Bun test target its `bun` file lists, holding .bun-version and
# .bazelversion; the two readers of whole directories, holding the files its `sources` file lists
# for each; the lines its `rules` file holds, as they are; and no target holds a label its `missing`
# file names for it; and the go_library //pkg:a of pkg/a.go, the one .go file of the checkout's one
# vet module (bazel/go/vet.bzl's VET_MODULES, pkg) that a Go target must compile, but where the case
# holds `no-go`; and //pkg's tree, which holds //pkg:all_files, but where the case holds `no-tree`.
# It keeps each query in the case's `queries`, and fails each where the case holds
# `query-fails`, or prints the graph and then fails where it holds `query-fails-after-answer`.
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
#   placed                each test the full route leaves out, beside what runs it, and a test
#                         tagged ci-excluded with the inners only it holds, passes;
#   unplaced              each planted test no CI unit runs fails, named with why, and only that
#                         case fails;
#   held image            an image that a built image holds in its data passes, and fails once that
#                         image holds it no more;
#   vet twin              a vet twin a go_vet_set holds that a placed go_vet_test builds passes,
#                         and fails, naming the set, once no test builds that set;
#   go file uncompiled    a tracked .go file of the vet module no Go target compiles fails, naming
#                         it and the gazelle:build_tags line, and only that case fails; testdata and
#                         a directory go ignores are not asked; a file a Go target compiles through
#                         a filegroup of its srcs passes; a graph with no Go target there fails,
#                         saying it checks nothing;
#   aggregates            a tree written by hand that holds nothing, or leaves out the tree of the
#                         package below it, fails, naming what it lacks, and only that case fails;
#                         one that holds it passes; the planted package of #9737's review (empty
#                         tree, context_tree and go_subtree) fails on each; an all_files written by
#                         hand that holds nothing fails, naming the files; a graph with no tree
#                         aggregate fails, saying it checks nothing;
#   query fails           a failed query, asked once, fails each case that reads the graph, naming
#                         the query and Bazel's error; the case that reads no graph still passes,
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
  mkdir -p "$tree/bazel/testdata/f1" "$tree/bazel/go" "$tree/.github/scripts/ci-targets" "$tree/.github/workflows" \
    "$tree/.github/actions/a" "$tree/scripts" "$tree/.dispatch/architecture" "$tree/pkg/testdata" "$tree/pkg/_old"
  cp "$script_dir/graph_inputs.py" "$tree/.github/scripts/"
  cp "$script_dir/ci-targets/targets.py" "$script_dir/ci-targets/packing.py" "$tree/.github/scripts/ci-targets/"
  cp "$repo_root/bazel/bazel_patterns.py" "$tree/bazel/"
  touch "$tree/.github/scripts/BUILD.bazel" "$tree/pkg/BUILD.bazel"
  echo 'on: push' > "$tree/.github/workflows/ci.yaml"
  cat > "$tree/.github/scripts/ci-leg.sh" <<'SH'
#!/usr/bin/env bash
SMOKE_IMAGE_TARGET=//packages/envoy:smoke_image
HELD_PORT_IMAGE_TARGET=//packages/envoy:heldport_image
OTHER_IMAGE_TARGET=//packages/envoy:other_image
LOST_IMAGE_TARGET=//packages/envoy:lost_image
    build_image ENVOY_SMOKE_IMAGE "legion-envoy-smoke:$GITHUB_SHA" "$readers" \
      --test_env=ENVOY_SMOKE_IMAGE "$SMOKE_IMAGE_TARGET"
    build_image ENVOY_SMOKE_HELD_PORT_IMAGE "legion-envoy-smoke-heldport:$GITHUB_SHA" "$held_port" \
      --test_env=ENVOY_SMOKE_IMAGE --test_env=ENVOY_SMOKE_HELD_PORT_IMAGE \
      "$HELD_PORT_IMAGE_TARGET"
    build_image ENVOY_OTHER_IMAGE "other:$GITHUB_SHA" "$readers" "$OTHER_IMAGE_TARGET"
SH
  # shellcheck disable=SC2016 # the stand-in's $rules is graph-checks.sh's
  printf '#!/usr/bin/env bash\ncheck "the test inventory" 360 bazel/test-inventory.sh --rules "$rules"\n' \
    > "$tree/.github/scripts/graph-checks.sh"
  printf '#!/usr/bin/env bash\n' > "$tree/bazel/test-inventory.sh"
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
  printf 'VET_MODULES = ["pkg"]\n' > "$tree/bazel/go/vet.bzl"
  for file in pkg/a.go pkg/testdata/fixture.go pkg/_old/old.go; do
    printf 'package a\n' > "$tree/$file"
  done
  # A tracked link to a directory, which no glob holds.
  ln -s testdata "$tree/pkg/linked"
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
  # A test whose server no CI configuration starts: by hand only, with the inners only it holds.
  pinned_test //pkg:e_test service_test '"//pkg:e_test_run","//pkg:e_test_inner"' \
    "$(list_attr tags '"ci-excluded","manual"'),$(one_attr test //pkg:e_test_run),$(list_attr data '"//pkg:e_test_inner"')"
  pinned_test //pkg:e_test_run sh_test '' "$(list_attr tags '"manual","ci-service-inner"')"
  pinned_test //pkg:e_test_inner go_test '' "$(list_attr tags '"ci-inner","manual"')"
  graph_rule //pkg:rig rig_binaries '["//pkg:rig_binary"]' \
    '{"name":"binaries","labelKeyedStringDictValue":[{"key":"//pkg:rig_binary","value":"rig.test"}]}'
  pinned_test //pkg:rig_binary go_test ''
  pinned_test //pkg:rig_user_test sh_test '"//pkg:rig"'
  pinned_test //packages/envoy:smoke_image sh_test '' "$(list_attr tags '"ci-shared-image","x86_64"')"
  pinned_test //pkg:smoke_reader_test sh_test '' "$(list_attr tags '"x86_64"'),$(list_attr env_inherit '"ENVOY_SMOKE_IMAGE"')"
  pinned_test //bazel:inventory_audit sh_test '' \
    "$(list_attr tags '"graph-audit"'),$(list_attr srcs '"//bazel:test-inventory.sh"')"
  pinned_test //bazel:checkout_audit sh_test '' \
    "$(list_attr tags '"graph-audit"'),$(list_attr srcs '"//bazel/sh:checkout.sh"'),$(list_attr args '"--in","bazel","--","bash","test-inventory.sh"')"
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
    "$GUARD //.github/actions:a/action.yml" "$GUARD //.github/scripts:s.sh" "$GUARD //.github/scripts:s.test.sh" \
    "$GUARD //.github/scripts:graph_inputs.py" "$GUARD //.github/scripts:BUILD.bazel" "$GUARD //scripts:t.sh" \
    "$GUARD //.github/scripts:ci-targets/targets.py" "$GUARD //.github/scripts:ci-targets/packing.py" \
    "$GUARD //.github/scripts:ci-leg.sh" \
    "$GUARD //.github/scripts:graph-checks.sh" > "$dir/sources"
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
    # A Bun target carries bazel/bun/defs.bzl's bun-runner tag; one that names tools runs
    # with-tools.sh first, so the tag, not its srcs, is what marks it.
    while read -r target; do
      graph_rule "$target" sh_test "$(held "$target" //:.bun-version //:.bazelversion)" \
        '{"name":"srcs","stringListValue":["//bazel/tools:with-tools.sh"]},{"name":"tags","stringListValue":["bun-runner"]}'
    done < "$dir/bun"
    cut -d' ' -f1 "$dir/sources" | LC_ALL=C sort -u | while read -r reader; do
      graph_rule "$reader" filegroup "$(awk -v r="$reader" '$1 == r {print $2}' "$dir/sources" | json_list)"
    done
    [ -e "$dir/no-go" ] || graph_rule //pkg:a go_library '["//pkg:a.go"]' "$(list_attr srcs '"//pkg:a.go"')"
    # //pkg's tree, as all_files() declares it: its all_files, and no package lies below it.
    [ -e "$dir/no-tree" ] || graph_rule //pkg:tree filegroup '["//pkg:all_files"]' "$(list_attr srcs '"//pkg:all_files"')"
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
check "every case passes" "$(is "$(grep -c '^PASS: ' "$work/good.out")" 7)"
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

echo "placed"
placement_rules > "$(case_dir placed)/rules"
run placed
check "it passes" "$(is "$(cat "$work/placed.status")" 0)"
check "every case passes" "$(is "$(grep -c '^PASS: ' "$work/placed.out")" 7)"

echo "unplaced"
dir=$(case_dir unplaced)
{
  placement_rules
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
check "a checkout audit whose script is read from its --in directory fails, naming that path" \
  "$(contains "$out" "^::error:://bazel:checkout_wrong_audit: .* and its program bazel/bazel/test-inventory.sh is none that a check line there runs, so no CI unit runs it$")"
check "an inner held only by an image target fails, naming the image" \
  "$(contains "$out" "^::error:://pkg:image_inner: tagged ci-inner, .* (only //packages/envoy:smoke_image holds it), so no CI unit runs it$")"
check "an image built only for a variable no placed test inherits fails, naming the variable" \
  "$(contains "$out" "^::error:://packages/envoy:other_image: tagged ci-shared-image, which every route leaves to the image leg's prepare, and .github/scripts/ci-leg.sh builds it only for a test that inherits ENVOY_OTHER_IMAGE or under an image it builds that holds it, and the full route needs neither, so no CI unit runs it$")"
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
check "it names nothing else" "$(is "$(errors unplaced)" 10)"

echo "held image"
held_image_rules() {
  pinned_test //packages/envoy:smoke_image sh_test '' "$(list_attr tags '"ci-shared-image","x86_64"')"
  pinned_test //pkg:heldport_reader_test sh_test '' \
    "$(list_attr tags '"x86_64"'),$(list_attr env_inherit '"ENVOY_SMOKE_HELD_PORT_IMAGE"')"
}
{
  held_image_rules
  pinned_test //packages/envoy:heldport_image sh_test '"//packages/envoy:smoke_image"' \
    "$(list_attr tags '"ci-shared-image","x86_64"'),$(list_attr data '"//packages/envoy:smoke_image"')"
} > "$(case_dir held_image)/rules"
run held_image
check "an image that a built image holds in its data passes" "$(is "$(cat "$work/held_image.status")" 0)"
{
  held_image_rules
  pinned_test //packages/envoy:heldport_image sh_test '' "$(list_attr tags '"ci-shared-image","x86_64"')"
} > "$(case_dir held_image_cut)/rules"
run held_image_cut
check "once the built image holds it no more, it fails, naming its variable" \
  "$(contains "$(cat "$work/held_image_cut.out")" "^::error:://packages/envoy:smoke_image: .* builds it only for a test that inherits ENVOY_SMOKE_IMAGE or under an image it builds that holds it, and the full route needs neither, so no CI unit runs it$")"
check "it names nothing else" "$(is "$(errors held_image_cut)" 1)"

echo "image renamed"
{
  pinned_test //packages/envoy:smoke_image_renamed sh_test '' "$(list_attr tags '"ci-shared-image","x86_64"')"
  pinned_test //pkg:smoke_reader_test sh_test '' "$(list_attr tags '"x86_64"'),$(list_attr env_inherit '"ENVOY_SMOKE_IMAGE"')"
} > "$(case_dir image_renamed)/rules"
run image_renamed
check "a ci-leg.sh image label the graph lacks fails, naming the image no build_image call builds" \
  "$(contains "$(cat "$work/image_renamed.out")" "^::error:://packages/envoy:smoke_image_renamed: .* and no build_image call of .github/scripts/ci-leg.sh builds it, so no CI unit runs it$")"
check "it names nothing else" "$(is "$(errors image_renamed)" 1)"

echo "vet twin"
# vet_rules: the vet twin //pkg:a_test_vet, held by the go_vet_set //pkg:vet_set with the Bazel pin
# (bazel/go/vet.bzl).
vet_rules() {
  pinned_test //pkg:a_test_vet go_test '' "$(list_attr tags '"ci-inner","manual"')"
  graph_rule //pkg:vet_set go_vet_set '["//pkg:a_test_vet","//:bazel_pins"]' "$(list_attr data '"//pkg:a_test_vet","//:bazel_pins"')"
}
{
  vet_rules
  pinned_test //pkg:nogo go_vet_test '"//pkg:vet_set"'
} > "$(case_dir vet_twin)/rules"
run vet_twin
check "a twin a go_vet_set holds that a placed go_vet_test builds passes" "$(is "$(cat "$work/vet_twin.status")" 0)"
vet_rules > "$(case_dir vet_twin_cut)/rules"
run vet_twin_cut
check "once no test builds that set, it fails, naming the set" \
  "$(contains "$(cat "$work/vet_twin_cut.out")" "^::error:://pkg:a_test_vet: tagged ci-inner, .* (only //pkg:vet_set holds it), so no CI unit runs it$")"
check "it names nothing else" "$(is "$(errors vet_twin_cut)" 1)"

echo "go file uncompiled"
make_tree "$work/tree-go"
printf '//go:build newtag\n\npackage a\n' > "$work/tree-go/pkg/new.go"
git -C "$work/tree-go" add -A
case_dir go_uncompiled > /dev/null
run go_uncompiled "$work/tree-go"
out=$(cat "$work/go_uncompiled.out")
check "it fails" "$(is "$(cat "$work/go_uncompiled.status")" 1)"
check "it names the file and the gazelle:build_tags line" \
  "$(contains "$out" "^::error::pkg/new.go is in no Go target's srcs, so nogo vets nothing of it: .*gazelle:build_tags")"
check "it names nothing else, not testdata or a directory go ignores" "$(is "$(errors go_uncompiled)" 1)"
check "only that case fails" "$(is "$(grep '^FAIL: ' "$work/go_uncompiled.out")" "FAIL: go-files-compiled")"
graph_rule //pkg:b go_library '["//pkg:b_srcs"]' "$(list_attr srcs '"//pkg:b_srcs"')" > "$(case_dir go_filegroup)/rules"
graph_rule //pkg:b_srcs filegroup '["//pkg:new.go"]' "$(list_attr srcs '"//pkg:new.go"')" >> "$work/go_filegroup/rules"
run go_filegroup "$work/tree-go"
check "a file a Go target compiles through a filegroup of its srcs passes" "$(is "$(cat "$work/go_filegroup.status")" 0)"
touch "$(case_dir no_go)/no-go"
run no_go
check "a graph with no Go target in the vet module fails, saying it checks nothing" \
  "$(contains "$(cat "$work/no_go.out")" "^::error::the graph holds no Go target under pkg, so this checks nothing$")"

echo "aggregates"
# aggregate_case <name> <rules>: the case's graph with <rules> in place of //pkg's default tree.
aggregate_case() {
  touch "$(case_dir "$1")/no-tree"
  printf '%s\n' "$2" > "$work/$1/rules"
  run "$1"
}
aggregate_case tree_empty "$(graph_rule //pkg:tree filegroup '[]' "$(list_attr srcs '')")"
check "a tree written by hand that holds nothing fails, naming what it lacks" \
  "$(contains "$(cat "$work/tree_empty.out")" "^::error:://pkg:tree is not the aggregate all_files() of bazel/go/defs.bzl declares: it lacks //pkg:all_files: ")"
check "it names nothing else" "$(is "$(errors tree_empty)" 1)"
check "only that case fails" "$(is "$(grep '^FAIL: ' "$work/tree_empty.out")" "FAIL: tree-aggregates-complete")"
aggregate_case tree_sub_dropped "$(graph_rule //pkg:tree filegroup '["//pkg:all_files"]' "$(list_attr srcs '"//pkg:all_files"')"
graph_rule //pkg/sub:tree filegroup '["//pkg/sub:all_files"]' "$(list_attr srcs '"//pkg/sub:all_files"')")"
check "a tree that leaves out the package below it fails, naming that package's tree" \
  "$(contains "$(cat "$work/tree_sub_dropped.out")" "^::error:://pkg:tree is not the aggregate .*: it lacks //pkg/sub:tree: ")"
check "it names nothing else" "$(is "$(errors tree_sub_dropped)" 1)"
aggregate_case tree_sub_held "$(graph_rule //pkg:tree filegroup '["//pkg:all_files","//pkg/sub:tree"]' "$(list_attr srcs '"//pkg:all_files","//pkg/sub:tree"')"
graph_rule //pkg/sub:tree filegroup '["//pkg/sub:all_files"]' "$(list_attr srcs '"//pkg/sub:all_files"')")"
check "a tree that holds the tree of the package below it passes" "$(is "$(cat "$work/tree_sub_held.status")" 0)"
# The planted package of the review of #9737 at 41c11be4: a file, an all_files that holds it, and
# a tree, a context_tree and a go_subtree that hold nothing.
aggregate_case sentinel "$(graph_rule //pkg:tree filegroup '[]' "$(list_attr srcs '')"
graph_rule //pkg:all_files filegroup '[]' "$(list_attr srcs '"//pkg:BUILD.bazel","//pkg:a.go","//pkg:testdata/fixture.go","//pkg:_old/old.go"')"
graph_rule //pkg:context_tree filegroup '[]' "$(list_attr srcs '')"
graph_rule //pkg:go_subtree filegroup '[]' "$(list_attr srcs '')")"
out=$(cat "$work/sentinel.out")
check "an empty context_tree fails, naming its context_files" \
  "$(contains "$out" "^::error:://pkg:context_tree is not the aggregate .*: it lacks //pkg:context_files: ")"
check "an empty go_subtree of a package without a go.mod fails" \
  "$(contains "$out" "^::error:://pkg:go_subtree holds nothing, not //pkg:go_tree: ")"
check "an empty tree fails too, naming its all_files" \
  "$(contains "$out" "^::error:://pkg:tree is not the aggregate .*: it lacks //pkg:all_files: ")"
check "an all_files that holds every tracked file of its package passes, so it names only those three" \
  "$(is "$(errors sentinel)" 3)"
aggregate_case all_files_empty "$(graph_rule //pkg:tree filegroup '["//pkg:all_files"]' "$(list_attr srcs '"//pkg:all_files"')"
graph_rule //pkg:all_files filegroup '[]' "$(list_attr srcs '')")"
check "an all_files written by hand that holds nothing fails, naming the files it lacks" \
  "$(contains "$(cat "$work/all_files_empty.out")" "^::error:://pkg:all_files lacks 4 tracked files of its package, //pkg:BUILD.bazel, //pkg:_old/old.go, //pkg:a.go, //pkg:testdata/fixture.go, so //:tree lacks them too: ")"
check "it names nothing else" "$(is "$(errors all_files_empty)" 1)"
aggregate_case no_tree ""
check "a graph with no tree aggregate fails, saying it checks nothing" \
  "$(contains "$(cat "$work/no_tree.out")" "^::error::the graph holds no tree aggregate, so this checks nothing$")"

echo "query fails"
touch "$(case_dir query)/query-fails"
run query
check "it fails" "$(is "$(cat "$work/query.status")" 1)"
check "it names the query and Bazel's error" \
  "$(contains "$(cat "$work/query.out")" "::error::bazel query //... fails: ERROR: no such package 'graph'")"
check "it asks Bazel once, though six cases read the graph" "$(is "$(wc -l < "$work/query/queries")" 1)"
check "each case that reads the graph fails" \
  "$(is "$(grep '^FAIL: ' "$work/query.out")" "$(printf 'FAIL: %s\n' every-step-file-declared step-directories-declared pin-inputs every-test-target-placed go-files-compiled tree-aggregates-complete)")"
check "the case that reads no graph still runs and passes" \
  "$(is "$(grep '^PASS: ' "$work/query.out")" "PASS: ignored-directories-untracked")"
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
  "$(is "$(grep -c "^::error::bazel query //... fails: ERROR: no such package 'late'" "$work/query_late.out" || true)" 6)"
check "each case that reads the graph fails, and only those" \
  "$(is "$(grep '^FAIL: ' "$work/query_late.out")" "$(printf 'FAIL: %s\n' every-step-file-declared step-directories-declared pin-inputs every-test-target-placed go-files-compiled tree-aggregates-complete)")"

echo "shared answer"
case_dir shared > /dev/null
execution shared
answer shared
mv "$work/shared/answer.jsonl" "$work/shared/graph.jsonl"
status=0
(cd "$tree" && BAZEL=$work/bazel STUB_DIR=$work/shared \
  python3 .github/scripts/graph_inputs.py --execution "$work/shared/execution.json" --rules "$work/shared/graph.jsonl") > "$work/shared.out" 2>&1 || status=$?
check "every case passes" "$(is "$status/$(grep -c '^PASS: ' "$work/shared.out")" 0/7)"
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

summary "graph_inputs.py holds what CI executes, the directories steps read whole, the pins, the ignored directories, each test target's CI unit, the vet module's .go files and the tree aggregates to the graph"

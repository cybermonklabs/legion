#!/usr/bin/env bash
# Harness for .github/scripts/graph_inputs.py over a scratch checkout and a stand-in Bazel. The
# checkout holds what the cases read: an ExecutedByCI file (a workflow, a script, a test file and a
# data file), a file in each directory a step reads whole, the three pins, a shell pin (.omp-pin)
# that the executed script names, REPO.bazel, go.work and
# bazel-diff's answer for its go line, beside copies of the checker, bazel/bazel_patterns.py and
# bazel/tree_aggregates.py and a stand-in bazel/tree-aggregates.sh. The stand-in Bazel answers the
# one query the checker asks, of every rule (//...), with a graph run writes from the case's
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
  mkdir -p "$tree/bazel/testdata/f1" "$tree/.github/scripts" "$tree/.github/workflows" "$tree/.github/actions/a" \
    "$tree/scripts" "$tree/.dispatch/architecture" "$tree/pkg"
  cp "$script_dir/graph_inputs.py" "$tree/.github/scripts/"
  cp "$repo_root/bazel/bazel_patterns.py" "$repo_root/bazel/tree_aggregates.py" "$tree/bazel/"
  # The stand-in bazel/tree-aggregates.sh: fails where its case's directory holds aggregates-fail.
  printf '#!/usr/bin/env bash\n[ ! -e "$STUB_DIR/aggregates-fail" ] || { echo "the stand-in aggregates lack a package" >&2; exit 1; }\n' \
    > "$tree/bazel/tree-aggregates.sh"
  chmod +x "$tree/bazel/tree-aggregates.sh"
  touch "$tree/.github/scripts/BUILD.bazel" "$tree/pkg/BUILD.bazel"
  echo 'on: push' > "$tree/.github/workflows/ci.yaml"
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

# case_dir <name>: a case's stand-in answers, with every directory file held by its reader and one
# Bun test target.
case_dir() {
  local dir=$work/$1
  mkdir -p "$dir"
  printf '%s\n' "$NOTES //.dispatch/architecture:a.md" "$GUARD //.github/workflows:ci.yaml" \
    "$GUARD //.github/actions:a/action.yml" "$GUARD //.github/scripts:s.sh" "$GUARD //.github/scripts:s.test.sh" \
    "$GUARD //.github/scripts:graph_inputs.py" "$GUARD //.github/scripts:BUILD.bazel" "$GUARD //scripts:t.sh" > "$dir/sources"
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
# run <name> [<tree>]: runs the checker in the scratch checkout with the case's answers, the case's
# `plant` sed script, where it has one, applied to its graph.
run() {
  local name=$1 checkout=${2:-$tree} status=0
  [ -e "$work/$name/execution.json" ] || execution "$name"
  answer "$name"
  [ ! -e "$work/$name/plant" ] || sed -i -f "$work/$name/plant" "$work/$name/answer.jsonl"
  (cd "$checkout" && STUB_DIR=$work/$name BAZEL=$work/bazel python3 .github/scripts/graph_inputs.py \
    --execution "$work/$name/execution.json") > "$work/$name.out" 2>&1 || status=$?
  echo "$status" > "$work/$name.status"
}
errors() { grep -c '^::error::' "$work/$1.out" || true; }

echo "good"
case_dir good > /dev/null
run good
check "it passes" "$(is "$(cat "$work/good.status")" 0)"
check "every case passes" "$(is "$(grep -c '^PASS: ' "$work/good.out")" 5)"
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
check "the other cases still pass" "$(is "$(grep -c '^PASS: ' "$work/aggregates.out")" 4)"

echo "query fails"
touch "$(case_dir query)/query-fails"
run query
check "it fails" "$(is "$(cat "$work/query.status")" 1)"
check "it names the query and Bazel's error" \
  "$(contains "$(cat "$work/query.out")" "::error::bazel query //... fails: ERROR: no such package 'graph'")"
check "it asks Bazel once, though three cases read the graph" "$(is "$(wc -l < "$work/query/queries")" 1)"
check "each case that reads the graph fails" \
  "$(is "$(grep '^FAIL: ' "$work/query.out")" "$(printf 'FAIL: %s\n' every-step-file-declared step-directories-declared pin-inputs)")"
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
  "$(is "$(grep -c "^::error::bazel query //... fails: ERROR: no such package 'late'" "$work/query_late.out" || true)" 3)"
check "each case that reads the graph fails, and only those" \
  "$(is "$(grep '^FAIL: ' "$work/query_late.out")" "$(printf 'FAIL: %s\n' every-step-file-declared step-directories-declared pin-inputs)")"

echo "unread value field"
# The Bun test target's srcs in a field the rule graph does not read, as a newer Bazel might print one.
echo 's/"name":"srcs","stringListValue"/"name":"srcs","futureValue"/' > "$(case_dir unread)/plant"
run unread
check "it fails" "$(is "$(cat "$work/unread.status")" 1)"
check "each case that reads the graph says so in one line, naming the rule, the attribute and the field" \
  "$(is "$(grep -c '^::error::the answer of bazel query //\.\.\. cannot be read: //pkg:a_bun_test: attribute srcs holds futureValue, a kind of value this reader does not read$' "$work/unread.out" || true)" 3)"
check "each case that reads the graph fails, and only those" \
  "$(is "$(grep '^FAIL: ' "$work/unread.out")" "$(printf 'FAIL: %s\n' every-step-file-declared step-directories-declared pin-inputs)")"
check "with no traceback" "$(is "$(grep -c Traceback "$work/unread.out" || true)" 0)"

echo "shared answer"
case_dir shared > /dev/null
execution shared
answer shared
mv "$work/shared/answer.jsonl" "$work/shared/graph.jsonl"
status=0
(cd "$tree" && BAZEL=$work/bazel STUB_DIR=$work/shared \
  python3 .github/scripts/graph_inputs.py --execution "$work/shared/execution.json" --rules "$work/shared/graph.jsonl") > "$work/shared.out" 2>&1 || status=$?
check "every case passes" "$(is "$status/$(grep -c '^PASS: ' "$work/shared.out")" 0/5)"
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

summary "graph_inputs.py holds what CI executes, the directories steps read whole, the pins, the ignored directories and the tree aggregates to the graph"

#!/usr/bin/env bash
# Harness for .github/scripts/graph_inputs.py over a scratch checkout and a stand-in Bazel. The
# checkout holds what the cases read: an ExecutedByCI file (a workflow, a script, a test file and a
# data file), a file in each directory a step reads whole, the three pins, a shell pin (.omp-pin)
# that the executed script names, REPO.bazel, go.work and
# bazel-diff's answer for its go line, beside copies of the checker, bazel/bazel_patterns.py and
# bazel/tree_aggregates.py and a stand-in bazel/tree-aggregates.sh. The stand-in Bazel answers each
# --query_file query from the case's directory: the step files' query (`let f = set(...)`) prints
# its `unread` file, the shell pins' query (`let p = set(...)`) its `pins-unread` file, a
# `kind("source file", deps(<target>))` query the labels its `sources` file
# lists for that target, the Bun test targets' query its `bun` file, the pin queries the targets
# its `missing` file says miss a label, the query of the targets tagged image-inputs
# (`attr(tags, "\bimage-inputs\b", //...)`) its `image-inputs` file, the query of the context
# repositories untagged targets reach (`filter(`) its `contexts-reached` file, and a `somepath(`
# query its `path` file; it keeps each query in the case's `queries`, and fails each
# where the case holds `query-fails`.
#
# Cases:
#   good                  every case passes; the step files' query names the workflow, the script
#                         and the data file, and not the test file, which is its own target's; the
#                         step files', .bazelversion's and the shell pins' queries leave the tests
#                         tagged image-inputs out of their universe, and so does the context
#                         query's;
#   step file unread      a script ExecutedByCI names that no test reads fails, naming it;
#   no executed file      an ExecutedByCI file that names nothing fails, saying so;
#   directory file unheld a file under a directory spec-check guard reads whole that the guard
#                         does not hold fails, naming the target and the file;
#   ignored and tracked   a file git tracks under a directory REPO.bazel ignores fails, naming the
#                         entry and the file;
#   pin missing           a test target without .bazelversion fails, naming both;
#   shell pin unread      a pin the executed script names that no test target holds fails, naming
#                         the pin; the good case's shell pins' query names only that pin, not one
#                         git does not track or no executed file names;
#   answer lost a test    bazel-diff's go.work answer that no longer names its expected test fails;
#   aggregate incomplete  bazel/tree-aggregates.sh --check failing fails, naming its writer;
#   image-inputs untagged reader  a context repository an untagged target reaches fails, naming
#                         the context, the reader and the path;
#   image-inputs none tagged      no target tagged image-inputs fails: the case checks nothing;
#   query fails           a failed query fails the check, naming the query and Bazel's error;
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

# The stand-in Bazel: every query comes in a --query_file, as bazel/bazel_patterns.py asks.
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
touch "$STUB_DIR/missing" "$STUB_DIR/unread" "$STUB_DIR/sources" "$STUB_DIR/pins-unread" "$STUB_DIR/image-inputs" \
  "$STUB_DIR/contexts-reached" "$STUB_DIR/path"
case $expression in
  'let p = set('*) cat "$STUB_DIR/pins-unread" ;;
  'let f = set('*) cat "$STUB_DIR/unread" ;;
  'kind("source file", deps('*)
    target=${expression#kind(\"source file\", deps(}
    target=${target%))}
    while read -r owner label; do
      [ "$owner" != "$target" ] || echo "$label"
    done < "$STUB_DIR/sources" ;;
  'attr(srcs, '*) cat "$STUB_DIR/bun" ;;
  'attr(tags, "\bimage-inputs\b", //...)') cat "$STUB_DIR/image-inputs" ;;
  'filter('*) cat "$STUB_DIR/contexts-reached" ;;
  'somepath('*) cat "$STUB_DIR/path" ;;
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
SH
chmod +x "$work/bazel"

# case_dir <name>: a case's stand-in answers, with every directory file held by its reader and one
# Bun test target.
case_dir() {
  local dir=$work/$1
  mkdir -p "$dir"
  printf '%s\n' "$NOTES //.dispatch/architecture:a.md" "$GUARD //.github/workflows:ci.yaml" \
    "$GUARD //.github/actions:a/action.yml" "$GUARD //.github/scripts:s.sh" "$GUARD //.github/scripts:s.test.sh" \
    "$GUARD //.github/scripts:graph_inputs.py" "$GUARD //.github/scripts:BUILD.bazel" "$GUARD //scripts:t.sh" > "$dir/sources"
  echo '//pkg:a_bun_test' > "$dir/bun"
  echo '//pkg:image_test' > "$dir/image-inputs"
  printf '%s' "$dir"
}
# execution <case>: the case's ExecutedByCI file.
execution() {
  printf '{"Files": [".github/workflows/ci.yaml", ".github/scripts/s.sh", ".github/scripts/s.test.sh"], "Data": [".github/ci-images.yaml"], "Tools": []}\n' \
    > "$work/$1/execution.json"
}
# run <name> [<tree>]: runs the checker in the scratch checkout with the case's answers.
run() {
  local name=$1 checkout=${2:-$tree} status=0
  [ -e "$work/$name/execution.json" ] || execution "$name"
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
step_query=$(grep '^let f = set(' "$work/good/queries")
check "the step files' query names the workflow, the script and the data file" \
  "$(is "$(grep -o '"//[^"]*"' <<< "$step_query" | LC_ALL=C sort | paste -sd ' ' -)" '"//.github/scripts:s.sh" "//:.github/ci-images.yaml" "//:.github/workflows/ci.yaml"')"
check "and leaves out the test file, its own target's input" "$(is "$(contains "$step_query" 's.test.sh')" false)"
check "the shell pins' query names the pin the executed script names, and no other" \
  "$(is "$(grep '^let p = set(' "$work/good/queries" | grep -o '"//[^"]*"' | paste -sd ' ' -)" '"//:.omp-pin"')"
# The tests tagged image-inputs, left out of every universe of the step files, .bazelversion and the
# shell pins: a query over a closure loads each package in it, which fetches a context repository.
exclusion='except attr(tags, "\bimage-inputs\b", tests(//...))'
for kind in 'let f = set(' 'let p = set(' 'let u = (tests(//...)'; do
  check "the query that starts '$kind' leaves the image-inputs tests out" \
    "$(is "$(grep -F "$kind" "$work/good/queries" | grep -vcF "$exclusion" || true) $(grep -cF "$kind" "$work/good/queries")" "0 1")"
done
check "no query of tests(//...) but the Bun targets' keeps the image-inputs tests in" \
  "$(is "$(grep -F 'tests(//...)' "$work/good/queries" | grep -vF 'attr(srcs, "' | grep -vcF "$exclusion" || true)" 0)"
check "the context query reads the deps of the targets not tagged image-inputs alone" \
  "$(is "$(grep -c '^filter("worker_(base|debs|fetch|src|gomod|npm|bun|pip)_\[a-z0-9_\]\*//:context\$", deps(//\.\.\. except attr(tags, "\\bimage-inputs\\b", //\.\.\.)))$' "$work/good/queries")" 1)"
check "with no context reached, it asks for no path" "$(is "$(grep -c '^somepath(' "$work/good/queries" || true)" 0)"

echo "step file unread"
echo '//.github/scripts:s.sh' > "$(case_dir unread)/unread"
run unread
check "it fails" "$(is "$(cat "$work/unread.status")" 1)"
check "it names the file no test reads" \
  "$(contains "$(cat "$work/unread.out")" '^::error::.github/scripts/s.sh: a run of ci.yaml executes or reads it (ExecutedByCI), and no test target reads it')"
check "only that case fails" "$(is "$(grep -c '^FAIL: ' "$work/unread.out")" 1)"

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

echo "shell pin unread"
echo '//:.omp-pin' > "$(case_dir shellpin)/pins-unread"
run shellpin
check "it fails" "$(is "$(cat "$work/shellpin.status")" 1)"
check "it names the pin" \
  "$(contains "$(cat "$work/shellpin.out")" "^::error::.omp-pin: a file a run of ci.yaml executes reads this pin, and no test target holds it")"
check "only pin-inputs fails" "$(is "$(grep '^FAIL: ' "$work/shellpin.out")" "FAIL: pin-inputs")"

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

echo "image-inputs untagged reader"
dir=$(case_dir untagged)
context='@@+_repo_rules7+worker_fetch_mise//:context'
echo "$context" > "$dir/contexts-reached"
printf '%s\n' //pkg:reader //pkg:reader_lib "$context" > "$dir/path"
run untagged
check "it fails" "$(is "$(cat "$work/untagged.status")" 1)"
check "it names the context, the untagged reader and the path" \
  "$(contains "$(cat "$work/untagged.out")" "^::error::@@+_repo_rules7+worker_fetch_mise//:context: //pkg:reader reaches it (//pkg:reader -> //pkg:reader_lib -> @@+_repo_rules7+worker_fetch_mise//:context) and is not tagged image-inputs")"
check "the path query starts from the untagged targets" \
  "$(is "$(grep -cxF "somepath(//... except attr(tags, \"\\bimage-inputs\\b\", //...), $context)" "$work/untagged/queries")" 1)"
check "only image-inputs-tagged fails" "$(is "$(grep '^FAIL: ' "$work/untagged.out")" "FAIL: image-inputs-tagged")"

echo "image-inputs none tagged"
dir=$(case_dir untagged_none)
: > "$dir/image-inputs"
run untagged_none
check "it fails" "$(is "$(cat "$work/untagged_none.status")" 1)"
check "it says the case checks nothing" \
  "$(contains "$(cat "$work/untagged_none.out")" "^::error::no target is tagged image-inputs, so this case checks nothing")"
check "it asks for no context" "$(is "$(grep -c '^filter(' "$work/untagged_none/queries" || true)" 0)"

echo "query fails"
touch "$(case_dir query)/query-fails"
run query
check "it fails" "$(is "$(cat "$work/query.status")" 1)"
check "it names the query and Bazel's error" \
  "$(contains "$(cat "$work/query.out")" "::error::bazel query let f = set(.* fails: ERROR: no such package 'graph'")"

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

summary "graph_inputs.py holds what CI executes, the directories steps read whole, the pins, the ignored directories, the tree aggregates and the image-inputs tag to the graph"

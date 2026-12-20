#!/usr/bin/env bash
# Harness for .github/scripts/ci-graph.sh over scratch repositories and a stand-in Bazel. The
# stand-in answers the one query the script asks (--output=streamed_jsonproto) with
# $STUB_DIR/answer.jsonl in that file's order, keeps each call in $STUB_DIR/calls, a --query_file as
# the query it holds, and fails as Bazel does where $STUB_DIR/query-fails exists. Cases:
#   graph            the file is the tree record of HEAD's tree, then the answer's RULE lines
#                    sorted by name and no other line; Bazel is asked once, for the rule graph of
#                    //...;
#   one tree         a run over the answer in another order, and a run at another commit of the
#                    same tree, write the same bytes (cmp) and give the same digests;
#   env              --env prints the graph's path, the SHA-256 of `git ls-files -s` and that of
#                    the graph's bytes, as three NAME=value lines; a missing graph's input digest is
#                    the marker's; a commit that changes only a file's mode moves the tree digest
#                    and the record's tree;
#   GIT_DIR          a GIT_DIR of another repository changes neither the graph nor --env;
#   empty            --empty writes only the checkout's TREE record with pattern none, makes no
#                    Bazel call, and --env hashes those bytes;
#   pattern          --pattern asks for that pattern and records it; RuleGraph reads the Go import
#                    path and embedded sources from the saved graph without querying again;
#   query fails      a failed query exits non-zero, with Bazel's error, and leaves <out> as it was;
#   write fails      a missing parent, directory output or failed write exits non-zero;
#   no repository    outside a repository each form exits non-zero and writes no graph;
#   usage            missing, empty and extra arguments exit 2.
#
# Run from anywhere: bash .github/scripts/ci-graph.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
ci_graph=$script_dir/ci-graph.sh

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=ci-graph-test GIT_AUTHOR_EMAIL=ci-graph-test@example.invalid
export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL

cat > "$work/bazel" <<'SH'
#!/usr/bin/env bash
words=()
for arg in "$@"; do
  case $arg in
    --query_file=*) words+=("$(cat "${arg#--query_file=}")") ;;
    *) words+=("$arg") ;;
  esac
done
printf '%s\n' "${words[*]}" >> "$STUB_DIR/calls"
if [ -e "$STUB_DIR/query-fails" ]; then
  echo "ERROR: no such package 'broken': BUILD file not found in any of the following directories" >&2
  exit 7
fi
cat "$STUB_DIR/answer.jsonl"
SH
chmod +x "$work/bazel"
export BAZEL=$work/bazel STUB_DIR=$work/stub
mkdir "$STUB_DIR"

one='{"type":"RULE","rule":{"name":"//a:one","ruleClass":"go_library","attribute":[{"name":"importpath","type":"STRING","stringValue":"example.invalid/a"},{"name":"embedsrcs","type":"LABEL_LIST","stringListValue":["//a:asset.txt"]}],"ruleInput":["//a:one.go","//a:asset.txt"]}}'
two='{"type":"RULE","rule":{"name":"//b:two","ruleClass":"filegroup","attribute":[{"name":"srcs","type":"LABEL_LIST"}]}}'
three='{"type":"RULE","rule":{"name":"//b:two_three","ruleClass":"sh_binary","ruleOutput":["//b:two_three"]}}'
file='{"type":"SOURCE_FILE","sourceFile":{"name":"//a:one.sh"}}'
printf '%s\n' "$three" "$file" "$one" "$two" > "$STUB_DIR/answer.jsonl"

repo=$work/repo
mkdir "$repo"
git -C "$repo" init -q
printf '#!/usr/bin/env bash\n' > "$repo/run.sh"
echo 'module(name = "scratch")' > "$repo/MODULE.bazel"
git -C "$repo" add -A
git -C "$repo" commit -qm one

# graph <name> [<NAME=value>...]: ci-graph.sh <work>/<name>.jsonl in the scratch repository, under
# each NAME=value; its output in <name>.out and its status in <name>.status.
graph() {
  local name=$1 status=0
  shift
  (cd "$repo" && env "$@" "$ci_graph" "$work/$name.jsonl") > "$work/$name.out" 2>&1 || status=$?
  echo "$status" > "$work/$name.status"
}
# env_of <graph> [<NAME=value>...]: what ci-graph.sh --env prints for the graph in the scratch
# repository; a failed run prints only what it printed, which no check takes.
env_of() {
  local graph=$1
  shift
  (cd "$repo" && env "$@" "$ci_graph" --env "$graph") || true
}
digest_lines() { sed -n '2,3p' <<<"$1"; }
# same <a> <b>: true where both are the same text and it is not empty.
same() { [ -n "$1" ] && [ "$1" = "$2" ] && echo true || echo false; }

echo "graph"
graph g1
env_one=$(env_of "$work/g1.jsonl")
check "it exits 0" "$(is "$(cat "$work/g1.status")" 0)"
{
  printf '{"type":"TREE","tree":"%s","pattern":"//..."}\n' "$(git -C "$repo" rev-parse 'HEAD^{tree}')"
  printf '%s\n' "$one" "$two" "$three"
} > "$work/want.jsonl"
check "the file is the tree record, then the RULE lines sorted by name and no other line" \
  "$(cmp -s "$work/g1.jsonl" "$work/want.jsonl" && echo true || echo false)"
check "it asks Bazel once" "$(is "$(wc -l < "$STUB_DIR/calls")" 1)"
check "for the rule graph of every rule of the main repository" \
  "$(contains "$(cat "$STUB_DIR/calls")" '^query --output=streamed_jsonproto --noproto:locations --proto:rule_inputs_and_outputs --proto:flatten_selects --proto:output_rule_attrs=[a-z_,]* //\.\.\.$')"

echo "one tree"
printf '%s\n' "$two" "$one" "$file" "$three" > "$STUB_DIR/answer.jsonl"
graph g2
check "an answer in another order writes the same bytes" \
  "$(cmp -s "$work/g1.jsonl" "$work/g2.jsonl" && echo true || echo false)"
git -C "$repo" commit -q --allow-empty -m two
graph g3
check "another commit of the same tree writes the same bytes" \
  "$(cmp -s "$work/g1.jsonl" "$work/g3.jsonl" && echo true || echo false)"
check "and gives the same digests" "$(same "$(digest_lines "$(env_of "$work/g3.jsonl")")" "$(digest_lines "$env_one")")"

echo "env"
env1=$(env_of "$work/g1.jsonl")
check "--env prints the graph's path, then the digests of git ls-files -s and of the graph's bytes" \
  "$(is "$env1" "CI_SIZE_GRAPH=$work/g1.jsonl
CI_SIZE_TREE_DIGEST=$(git -C "$repo" ls-files -s | sha256sum | cut -d' ' -f1)
CI_SIZE_INPUT_DIGEST=$(sha256sum < "$work/g1.jsonl" | cut -d' ' -f1)")"
missing=$(env_of "$work/none.jsonl")
check "a missing graph's input digest is the marker's" \
  "$(is "$(sed -n 3p <<<"$missing")" "CI_SIZE_INPUT_DIGEST=$(printf missing | sha256sum | cut -d' ' -f1)")"
check "and not the graph's" "$([ "$(sed -n 3p <<<"$missing")" != "$(sed -n 3p <<<"$env1")" ] && echo true || echo false)"
before_tree=$(git -C "$repo" rev-parse 'HEAD^{tree}')
chmod +x "$repo/run.sh"
git -C "$repo" add run.sh
git -C "$repo" commit -qm mode
check "the commit changes only a mode" "$(is "$(git -C "$repo" diff --summary HEAD~1 HEAD)" " mode change 100644 => 100755 run.sh")"
mode_env=$(env_of "$work/g1.jsonl")
check "a mode change moves the tree digest" \
  "$([ "$(sed -n 2p <<<"$mode_env")" != "$(sed -n 2p <<<"$env1")" ] && echo true || echo false)"
graph g4
check "and the record's tree" \
  "$(is "$(head -n 1 "$work/g4.jsonl")" "{\"type\":\"TREE\",\"tree\":\"$(git -C "$repo" rev-parse 'HEAD^{tree}')\",\"pattern\":\"//...\"}")"
check "which is another tree" "$([ "$(git -C "$repo" rev-parse 'HEAD^{tree}')" != "$before_tree" ] && echo true || echo false)"

echo "GIT_DIR"
other=$work/other
mkdir "$other"
git -C "$other" init -q
echo other > "$other/other.txt"
git -C "$other" add -A
git -C "$other" commit -qm other
graph g5 GIT_DIR="$other/.git" GIT_WORK_TREE="$other"
check "the graph is the working directory's repository's" \
  "$(cmp -s "$work/g4.jsonl" "$work/g5.jsonl" && echo true || echo false)"
check "and so is --env" \
  "$(same "$(env_of "$work/g4.jsonl" GIT_DIR="$other/.git" GIT_WORK_TREE="$other")" "$(env_of "$work/g4.jsonl")")"

echo "empty"
calls_before=$(wc -l < "$STUB_DIR/calls")
touch "$STUB_DIR/query-fails"
status=0
(cd "$repo" && "$ci_graph" --empty "$work/empty graph.jsonl") > "$work/empty.out" 2>&1 || status=$?
rm "$STUB_DIR/query-fails"
check "--empty exits 0 even when Bazel would fail" "$(is "$status" 0)"
printf '{"type":"TREE","tree":"%s","pattern":"none"}\n' "$(git -C "$repo" rev-parse 'HEAD^{tree}')" > "$work/empty.want"
check "it writes exactly the tree record, with pattern none and no rules" \
  "$(cmp -s "$work/empty graph.jsonl" "$work/empty.want" && echo true || echo false)"
check "it makes no Bazel call" "$(is "$(wc -l < "$STUB_DIR/calls")" "$calls_before")"
check "--env hashes the empty graph's bytes" \
  "$(is "$(sed -n 3p <<<"$(env_of "$work/empty graph.jsonl")")" "CI_SIZE_INPUT_DIGEST=$(sha256sum < "$work/empty.want" | cut -d' ' -f1)")"

echo "pattern"
status=0
(cd "$repo" && "$ci_graph" --pattern //a/... "$work/partial.jsonl") > "$work/partial.out" 2>&1 || status=$?
check "--pattern exits 0" "$(is "$status" 0)"
check "it records the pattern" \
  "$(is "$(head -n 1 "$work/partial.jsonl" 2>/dev/null)" "{\"type\":\"TREE\",\"tree\":\"$(git -C "$repo" rev-parse 'HEAD^{tree}')\",\"pattern\":\"//a/...\"}")"
check "the query asks for that pattern" \
  "$(contains "$(tail -n 1 "$STUB_DIR/calls")" ' //a/\.\.\.$')"
calls_before=$(wc -l < "$STUB_DIR/calls")
status=0
python3 -B - "$script_dir/../../bazel" "$work/g1.jsonl" > "$work/attributes.out" 2>&1 <<'PY' || status=$?
import sys
sys.path.insert(0, sys.argv[1])
from bazel_patterns import RuleGraph
graph = RuleGraph.load(sys.argv[2])
print(graph.values("//a:one", "importpath"))
print(graph.values("//a:one", "embedsrcs"))
PY
check "the saved graph exposes the import path and embedded sources" \
  "$(is "$status/$(cat "$work/attributes.out")" "0/('example.invalid/a',)
('//a:asset.txt',)")"
check "reading the saved graph makes no Bazel call" "$(is "$(wc -l < "$STUB_DIR/calls")" "$calls_before")"

echo "query fails"
echo kept > "$work/g6.jsonl"
touch "$STUB_DIR/query-fails"
graph g6
rm "$STUB_DIR/query-fails"
check "a failed query exits non-zero, with Bazel's error" \
  "$([ "$(cat "$work/g6.status")" != 0 ] && contains "$(cat "$work/g6.out")" "no such package 'broken'" || echo false)"
check "and leaves <out> as it was" "$(is "$(cat "$work/g6.jsonl")" kept)"

echo "write fails"
mkdir "$work/directory-output"
for mode in graph empty; do
  args=()
  [ "$mode" != empty ] || args=(--empty)
  for out in "$work/missing/output.jsonl" "$work/directory-output"; do
    status=0
    (cd "$repo" && "$ci_graph" "${args[@]}" "$out") > "$work/write.out" 2>&1 || status=$?
    check "$mode refuses output $out" "$([ "$status" != 0 ] && echo true || echo false)"
  done
done
check "a directory output gains no graph file" \
  "$([ -e "$work/directory-output/graph.jsonl" ] && echo false || echo true)"
status=0
(cd "$repo" && "$ci_graph" --empty /dev/full) > "$work/full.out" 2>&1 || status=$?
check "--empty propagates a failed record write" \
  "$([ "$status" != 0 ] && contains "$(cat "$work/full.out")" "No space left on device" || echo false)"
status=0
(cd "$repo" && "$ci_graph" --env "$work/g1.jsonl" > /dev/full) 2> "$work/full-env.out" || status=$?
check "--env propagates a failed output write" \
  "$([ "$status" != 0 ] && contains "$(cat "$work/full-env.out")" "No space left on device" || echo false)"

echo "no repository"
norepo=$work/norepo
mkdir "$norepo"
check "the directory is in no repository" \
  "$(git -C "$norepo" rev-parse --git-dir > /dev/null 2>&1 && echo false || echo true)"
status=0
(cd "$norepo" && "$ci_graph" "$norepo/graph.jsonl") > "$work/norepo.out" 2>&1 || status=$?
check "the graph form exits non-zero, with git's error" \
  "$([ "$status" != 0 ] && contains "$(cat "$work/norepo.out")" "not a git repository" || echo false)"
check "and writes nothing" "$([ -e "$norepo/graph.jsonl" ] && echo false || echo true)"
status=0
(cd "$norepo" && "$ci_graph" --env "$work/g1.jsonl") > "$work/norepo-env.out" 2>&1 || status=$?
check "--env exits non-zero, with git's error" \
  "$([ "$status" != 0 ] && contains "$(cat "$work/norepo-env.out")" "not a git repository" || echo false)"
status=0
(cd "$norepo" && "$ci_graph" --empty "$norepo/empty.jsonl") > "$work/norepo-empty.out" 2>&1 || status=$?
check "--empty exits non-zero, with git's error" \
  "$([ "$status" != 0 ] && contains "$(cat "$work/norepo-empty.out")" "not a git repository" || echo false)"
check "and writes no empty graph" "$([ -e "$norepo/empty.jsonl" ] && echo false || echo true)"

echo "usage"
for args in "" "--env" "--env $work/a $work/b" "--empty" "--empty $work/a $work/b" "--pattern" "--pattern //a/..." "--pattern //a/... $work/a $work/b" "$work/a $work/b" "-x"; do
  status=0
  # shellcheck disable=SC2086 # each case is its words
  (cd "$repo" && "$ci_graph" $args) > /dev/null 2>&1 || status=$?
  check "ci-graph.sh ${args:-(no argument)} exits 2" "$(is "$status" 2)"
done
for option in --empty --env --pattern; do
  status=0
  (cd "$repo" && "$ci_graph" "$option" "") > /dev/null 2>&1 || status=$?
  check "$option refuses an empty argument with exit 2" "$(is "$status" 2)"
done
status=0
(cd "$repo" && "$ci_graph" --pattern "" "$work/empty-pattern.jsonl") > /dev/null 2>&1 || status=$?
check "--pattern refuses an empty pattern with an output path" "$(is "$status" 2)"

summary "ci-graph.sh"

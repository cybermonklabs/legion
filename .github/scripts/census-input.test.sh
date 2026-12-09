#!/usr/bin/env bash
# The retained census Git harness drives the real committed-facts producer.
# Policy verdicts and the unchanged twenty policy tests belong to Conftest.
# Usage: LINT_INPUTS_BIN=<built lint-inputs> bash census-input.test.sh
set -euo pipefail
while read -r name; do unset "$name"; done < <(compgen -e GIT_)
unset MISE_AFFECTED_BASE BUILD_WORKSPACE_DIRECTORY
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_ALLOW_PROTOCOL=file
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
source "$script_dir/test-lib.sh"
: "${LINT_INPUTS_BIN:?build //tools/bazelci/cmd/lint-inputs and supply LINT_INPUTS_BIN}"
case $LINT_INPUTS_BIN in /*) ;; *) LINT_INPUTS_BIN="$PWD/$LINT_INPUTS_BIN" ;; esac
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export GIT_CEILING_DIRECTORIES=$work
real_git=$(command -v git)
git_fixture() { git -c user.name='CI test' -c user.email=ci-test@example.com "$@"; }
BASE_ATTRIBUTES=$'* quality-class=config\n*.txt quality-class=text\n*.old quality-class=old\n'
HEAD_ATTRIBUTES=$'* quality-class=config\n*.txt quality-class=text\n*.md quality-class=markdown\n'
NESTED_ATTRIBUTES=$'guide.md quality-class=nested\n'
NEWLINE_NAME=$'with\nnewline.txt'
TAB_NAME=$'with\ttab.txt'
root="$work/repository"
mkdir -p "$root/docs" "$root/.github"
git_fixture init -q -b main "$root"
printf '%s' "$BASE_ATTRIBUTES" > "$root/.gitattributes"
printf 'plain\n' > "$root/plain.txt"
printf 'pins:\n  - name: shellcheck\n    version: 0.11.0\n    url: https://example.com/shellcheck-0.11.0.tar.xz\n    digest: %064d\n' 0 > "$root/.github/ci-tools.yaml"
git_fixture -C "$root" add -A
git_fixture -C "$root" commit -q -m base
base=$(git -C "$root" rev-parse HEAD)
printf '%s' "$HEAD_ATTRIBUTES" > "$root/.gitattributes"
printf '%s' "$NESTED_ATTRIBUTES" > "$root/docs/.gitattributes"
printf '# guide\n' > "$root/docs/guide.md"
printf 'space\n' > "$root/with space.txt"
printf 'newline\n' > "$root/$NEWLINE_NAME"
printf 'tab\n' > "$root/$TAB_NAME"
printf 'glob\n' > "$root/with[*]?.txt"
ln -s plain.txt "$root/link.txt"
chmod +x "$root/plain.txt"
git_fixture -C "$root" add -A
git_fixture -C "$root" commit -q -m head
head=$(git -C "$root" rev-parse HEAD)
runs=0
run_collector() {
  runs=$((runs + 1))
  facts="$work/facts-$runs"
  capture="$facts/census.json"
  set +e
  out=$(cd "${collector_cwd:-$root}" && "$LINT_INPUTS_BIN" collect --head "$head" --event local --mode-helper "$script_dir/dispatch-modules-mode.sh" --out "$facts" "$@" 2>&1)
  status=$?
  set -e
}
document() {
  local filter=$1
  shift
  [ -f "$capture" ] || { echo false; return; }
  jq -e --args "$filter" "$@" < "$capture" > /dev/null && echo true || echo false
}
RECORDS='def records(key): if (.[key] | endswith("\u0000")) then (.[key] | rtrimstr("\u0000") | split("\u0000")) else null end;'
echo 'case: complete committed names, effective values, nested and base attributes'
run_collector --base "$base"
check 'exits 0' "$(is "$status" 0)"
check 'writes one census object' "$(document 'type == "object"')"
check 'lists every committed name including delimiters and globs' \
  "$(document "$RECORDS"'(records("paths") | sort) == ($ARGS.positional | sort)' .gitattributes .github/ci-tools.yaml docs/.gitattributes docs/guide.md plain.txt 'with space.txt' "$NEWLINE_NAME" "$TAB_NAME" 'with[*]?.txt' link.txt)"
check 'answers each committed path with its effective quality-class' \
  "$(document "$RECORDS"'([records("attrs") | range(0; length; 3) as $i | .[$i:$i+3]] | sort) == ([$ARGS.positional | range(0; length; 2) as $i | [.[$i], "quality-class", .[$i+1]]] | sort)' .gitattributes config .github/ci-tools.yaml config docs/.gitattributes config docs/guide.md nested plain.txt text 'with space.txt' text "$NEWLINE_NAME" text "$TAB_NAME" text 'with[*]?.txt' text link.txt text)"
check 'lists tracked nested attributes' "$(document '.nested == "docs/.gitattributes\u0000"')"
check 'holds H root bytes' "$(document '.gitattributes == $ARGS.positional[0]' "$HEAD_ATTRIBUTES")"
check 'holds B root bytes and identity' "$(document '.base_gitattributes == $ARGS.positional[0] and .base_ref == $ARGS.positional[1] and .comparison.commit == .base_ref' "$BASE_ATTRIBUTES" "$base")"
check 'keeps executable mode' "$(document 'any(.identities[]; .path == "plain.txt" and .mode == "100755")')"
check 'keeps symlink identity' "$(document 'any(.identities[]; .path == "link.txt" and .mode == "120000" and .symlink == "plain.txt")')"
check 'source snapshot contains committed bytes' "$(is "$(cat "$facts/$(jq -r '.files[] | select(.path == "plain.txt") | .file' "$facts/sources.json")")" plain)"
first="$facts"
echo 'case: bazel run locates source objects and symbolic refs outside the checkout'
BUILD_WORKSPACE_DIRECTORY="$root" collector_cwd="$work" run_collector --head main --base "$base"
check 'Bazel workspace collection exits 0' "$(is "$status" 0)"
check 'Bazel workspace yields the same committed census' "$(cmp -s "$first/census.json" "$facts/census.json" && echo true || echo false)"
echo 'case: caller index, attributes, event and source bytes do not change committed input'
printf '* quality-class=hostile\n' > "$root/.gitattributes"
printf 'dirty\n' > "$root/plain.txt"
printf 'untracked\n' > "$root/ambient.txt"
git_fixture -C "$root" add -A
printf '* quality-class=info\n' > "$root/.git/info/attributes"
printf '* quality-class=global\n' > "$work/global-attributes"
mkdir -p "$work/xdg/git"
printf '* quality-class=xdg\n' > "$work/xdg/git/attributes"
git_fixture -C "$root" config core.attributesFile "$work/global-attributes"
GIT_INDEX_FILE="$work/no-index" GIT_ATTR_SOURCE="$base" GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.attributesFile GIT_CONFIG_VALUE_0="$work/global-attributes" XDG_CONFIG_HOME="$work/xdg" GITHUB_EVENT_NAME=pull_request CI=true run_collector --base "$base"
check 'collects despite injected Git settings' "$(is "$status" 0)"
check 'raw census bytes are unchanged' "$(cmp -s "$first/census.json" "$facts/census.json" && echo true || echo false)"
check 'shell projection bytes are DIR-independent' "$(cmp -s "$first/shellcheck.json" "$facts/shellcheck.json" && echo true || echo false)"
check 'source manifest bytes are unchanged' "$(cmp -s "$first/sources.json" "$facts/sources.json" && echo true || echo false)"
check 'local boundary never adopts ambient pull_request' "$(jq -e '.event == "local" and .mode == "check" and .comparison == {kind:"none",commit:null}' "$facts/boundary.json" > /dev/null && echo true || echo false)"
echo 'case: explicit local no-base keeps absence and H fallback class-list bytes'
run_collector --no-base
check 'explicit no-base collects' "$(is "$status" 0)"
check 'fallback identifies H without inventing comparison' "$(document '.comparison == {kind:"none",commit:null} and .base_ref == $ARGS.positional[0] and .base_gitattributes == $ARGS.positional[1]' "$head" "$HEAD_ATTRIBUTES")"
check 'ShellCheck keeps changed scope and absent S' "$(jq -e '.scope == "changed" and .comparison == {kind:"none",commit:null} and .selected == []' "$facts/shellcheck.json" > /dev/null && echo true || echo false)"
echo 'case: missing and empty comparison flags are not implicit HEAD'
run_collector
check 'missing comparison choice is refused' "$(is "$status" 2)"
run_collector --base ''
check 'empty base is refused' "$(is "$status" 2)"
echo 'case: unknown base stops preparation and publishes no document'
run_collector --base no-such-base
check 'missing base exits 2' "$(is "$status" 2)"
check 'names the missing object' "$(contains "$out" 'no-such-base')"
check 'publishes no successful facts' "$(is "$([ -e "$capture" ] && echo present || echo absent)" absent)"
echo 'case: failed recollection invalidates owned output but not a human directory'
set +e
out=$(cd "$root" && "$LINT_INPUTS_BIN" collect --head "$head" --base no-such-base --event local --out "$first" 2>&1)
status=$?
set -e
check 'failed recollection exits 2' "$(is "$status" 2)"
check 'old owned success is absent' "$(is "$([ -e "$first" ] && echo present || echo absent)" absent)"
mkdir "$work/human"
printf 'keep\n' > "$work/human/notes"
set +e
(cd "$root" && "$LINT_INPUTS_BIN" collect --head "$head" --no-base --event local --out "$work/human") > "$work/unowned.log" 2>&1
status=$?
set -e
check 'unowned directory is refused' "$(is "$status" 2)"
check 'human bytes are unchanged' "$(is "$(cat "$work/human/notes")" keep)"
echo 'case: failing and incomplete check-attr answers stop before publication'
mkdir "$work/failing-check-attr"
cat > "$work/failing-check-attr/git" << STANDIN
#!/bin/sh
case "\$1" in
  check-attr) echo 'fatal: planted check-attr failure' >&2; exit 128 ;;
esac
exec "$real_git" "\$@"
STANDIN
chmod +x "$work/failing-check-attr/git"
PATH="$work/failing-check-attr:$PATH" run_collector --base "$base"
check 'check-attr failure exits 2' "$(is "$status" 2)"
check 'names check-attr' "$(contains "$out" 'check-attr')"
check 'publishes no census document' "$(is "$([ -e "$capture" ] && echo present || echo absent)" absent)"
cat > "$work/failing-check-attr/git" << STANDIN
#!/bin/sh
case "\$1" in
  check-attr) printf 'plain.txt\\0quality-class\\0'; exit 0 ;;
esac
exec "$real_git" "\$@"
STANDIN
PATH="$work/failing-check-attr:$PATH" run_collector --base "$base"
check 'incomplete successful tuples are refused' "$(is "$status" 2)"
echo 'case: comparison transitions use each committed base, not caller attributes'
run_collector --base "$head"
check 'H as an explicit real comparison is accepted' "$(is "$status" 0)"
check 'explicit H comparison reads H declarations' "$(document '.comparison.commit == $ARGS.positional[0] and .base_gitattributes == $ARGS.positional[1]' "$head" "$HEAD_ATTRIBUTES")"
echo 'case: missing committed blob is a preparation error without fetching'
oid=$(git -C "$root" rev-parse "$head:plain.txt")
rm "$root/.git/objects/${oid:0:2}/${oid:2}"
run_collector --no-base
check 'missing blob exits 2' "$(is "$status" 2)"
check 'missing blob diagnostic names the object' "$(contains "$out" "$oid")"
check 'missing blob publishes no facts' "$(is "$([ -e "$facts" ] && echo present || echo absent)" absent)"

echo 'case: PR ShellCheck S and boundary P are independent prepared comparisons'
old_root=$root
old_head=$head
root="$work/pr"
mkdir -p "$root/.github" "$root/packages/envoy"
git_fixture init -q -b main "$root"
git -C "$old_root" show "$old_head:.github/ci-tools.yaml" > "$root/.github/ci-tools.yaml"
printf '* quality-class=config\n*.sh quality-class=shell\n' > "$root/.gitattributes"
printf 'echo a0\n' > "$root/a.sh"
printf 'echo b0\n' > "$root/b.sh"
printf 'version: old\n' > "$root/packages/envoy/.golangci-boundaries.yml"
git_fixture -C "$root" add -A
git_fixture -C "$root" commit -q -m B
base=$(git -C "$root" rev-parse HEAD)
printf 'echo a1\n' > "$root/a.sh"
git_fixture -C "$root" add -A
git_fixture -C "$root" commit -q -m S
shell_base=$(git -C "$root" rev-parse HEAD)
printf 'echo b1\n' > "$root/b.sh"
printf 'version: new\n' > "$root/packages/envoy/.golangci-boundaries.yml"
git_fixture -C "$root" add -A
git_fixture -C "$root" commit -q -m P
parent=$(git -C "$root" rev-parse HEAD)
printf 'echo a2\n' > "$root/a.sh"
git_fixture -C "$root" add -A
git_fixture -C "$root" commit -q -m H
head=$(git -C "$root" rev-parse HEAD)
run_collector --base "$base" --event pull_request --shellcheck-base "$shell_base"
check 'prepared private context needs no origin' "$(is "$status" 0)"
check 'ShellCheck compares S and includes both surviving changes' "$(jq -e --arg s "$shell_base" '.comparison.commit == $s and [.selected[].path] == ["a.sh","b.sh"]' "$facts/shellcheck.json" > /dev/null && echo true || echo false)"
check 'boundary compares P and ignores an earlier output change' "$(jq -e --arg p "$parent" '.parent == $p and .comparison.commit == $p and .mode == "check" and .changed_outputs == []' "$facts/boundary.json" > /dev/null && echo true || echo false)"
run_collector --base "$base" --event pull_request --shellcheck-base "$parent"
check 'changing only S changes shell selection' "$(jq -e --arg s "$parent" '.comparison.commit == $s and [.selected[].path] == ["a.sh"]' "$facts/shellcheck.json" > /dev/null && echo true || echo false)"
check 'changing S does not change P or mode' "$(jq -e --arg p "$parent" '.parent == $p and .mode == "check"' "$facts/boundary.json" > /dev/null && echo true || echo false)"
tree=$(git -C "$root" rev-parse "$head^{tree}")
head=$(git_fixture -C "$root" commit-tree "$tree" -p "$shell_base" -m 'same tree with independently changed P')
run_collector --base "$base" --event pull_request --shellcheck-base "$shell_base"
check 'new prepared parent collects' "$(is "$status" 0)"
check 'changed P selects exact generated-output mode' "$(jq -e --arg p "$shell_base" '.parent == $p and .mode == "check_exact" and .changed_outputs == ["packages/envoy/.golangci-boundaries.yml"]' "$facts/boundary.json" > /dev/null && echo true || echo false)"
check 'independent P change preserves S selection' "$(jq -e --arg s "$shell_base" '.comparison.commit == $s and [.selected[].path] == ["a.sh","b.sh"]' "$facts/shellcheck.json" > /dev/null && echo true || echo false)"
run_collector --no-base --event pull_request --shellcheck-base "$shell_base"
check 'PR absent B is preparation failure' "$(is "$status" 2)"
run_collector --base "$base" --event merge_group
check 'merge-group absent S is preparation failure' "$(is "$status" 2)"
run_collector --no-base --event workflow_call
check 'workflow-call explicit absence collects' "$(is "$status" 0)"
check 'workflow-call never becomes a scheduled scan' "$(jq -e '.scope == "changed" and .comparison.kind == "none"' "$facts/shellcheck.json" > /dev/null && echo true || echo false)"

echo 'case: committed root class table is optional input, not a second class list'
printf '# Architecture\n\n## File classes\n\n| Class | Use |\n| --- | --- |\n| `config` | Configuration |\n| `shell` | Shell |\n' > "$root/ARCHITECTURE.md"
git_fixture -C "$root" add -A
git_fixture -C "$root" commit -q -m table
head=$(git -C "$root" rev-parse HEAD)
run_collector --no-base
check 'table input collects without B' "$(is "$status" 0)"
check 'records committed table and explicit absence' "$(document '.comparison.kind == "none" and (.class_table | contains("## File classes"))')"
check 'preserves nonempty fallback source identity' "$(document '.base_ref == $ARGS.positional[0]' "$head")"

echo 'case: private Git pins case and Unicode interpretation despite host and caller defaults'
previous_root=$root
root="$work/host-defaults"
mkdir -p "$root/.github" "$work/host-git"
git_fixture init -q -b main "$root"
git_fixture -C "$root" config core.precomposeunicode false
cp "$previous_root/.github/ci-tools.yaml" "$root/.github/ci-tools.yaml"
printf '* quality-class=config\n*.md quality-class=markdown\n' > "$root/.gitattributes"
unicode_name=$'cafe\314\201.md'
printf 'uppercase\n' > "$root/X.MD"
printf 'decomposed\n' > "$root/$unicode_name"
git_fixture -C "$root" add -A
git_fixture -C "$root" commit -q -m 'committed case and Unicode names'
head=$(git -C "$root" rev-parse HEAD)
git_fixture -C "$root" config core.ignorecase true
git_fixture -C "$root" config core.precomposeunicode true
cat > "$work/host-git/git" << STANDIN
#!/bin/sh
# Simulate filesystem-derived private init defaults using real Git.
if [ "\$1" = init ]; then
  "$real_git" "\$@" || exit
  for directory do :; done
  "$real_git" -C "\$directory" config core.ignorecase true || exit
  exec "$real_git" -C "\$directory" config core.precomposeunicode true
fi
if [ "\$1" = check-attr ]; then
  "$real_git" config --get core.precomposeunicode > "$work/private-precomposeunicode" || exit
fi
exec "$real_git" "\$@"
STANDIN
chmod +x "$work/host-git/git"
PATH="$work/host-git:$PATH" run_collector --no-base
check 'host defaults do not prevent collection' "$(is "$status" 0)"
check 'uppercase name does not match a lowercase attribute pattern' "$(document "$RECORDS"'records("attrs") | index(["X.MD", "quality-class", "config"]) != null')"
check 'decomposed Unicode name and attributes retain committed bytes' "$(document "$RECORDS"'records("attrs") | index([$ARGS.positional[0], "quality-class", "markdown"]) != null' "$unicode_name")"
check 'private Unicode interpretation is disabled' "$(is "$(cat "$work/private-precomposeunicode")" false)"

echo 'case: a blob destination write error exits without stale successful facts'
# Recollect into the preceding owned output after adding a blob larger than the
# file-size limit. A timeout, signal or absent tool is not the expected IO error.
dd if=/dev/zero of="$root/large.bin" bs=1048576 count=3 2> /dev/null
git_fixture -C "$root" add -A
git_fixture -C "$root" commit -q -m 'large committed blob'
head=$(git -C "$root" rev-parse HEAD)
large_oid=$(git -C "$root" rev-parse "$head:large.bin")
set +e
out=$(cd "$root" && (ulimit -f 128; trap '' XFSZ; timeout 8 "$LINT_INPUTS_BIN" collect --head "$head" --no-base --event local --mode-helper "$script_dir/dispatch-modules-mode.sh" --out "$facts") 2>&1)
status=$?
set -e
printf 'collector exit: %s\n%s\n' "$status" "$out"
check 'blob write failure exits 2 rather than timing out or being signalled' "$(is "$status" 2)"
check 'preserves the underlying file-size IO error' "$(contains "$out" 'file too large')"
check 'names the failing committed blob' "$(contains "$out" "$large_oid")"
check 'blob write failure invalidates old owned success' "$(is "$([ -e "$facts" ] && echo present || echo absent)" absent)"
summary 'committed census input preparation'

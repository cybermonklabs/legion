#!/usr/bin/env bash
# Tests for check-private-names.sh's audited exception: the six compound-engineering files the
# Pi Legion plugin bundles, copied from the installed package bun.lock pins, pass only as audited,
# while a changed byte, a copy elsewhere, another match, a term, another rule and a path are
# refused. The fixtures, the name pieces and the placeholder terms are
# check-private-names-test-lib.sh's.
#
# The terms are placeholders, never a real term, and every case is named by a neutral label, since
# this script's own output is the CI log; the last case runs the guard over that captured log.
#
# Run from anywhere, after `bun install`: .github/scripts/check-private-names-audited.test.sh
# CI runs it as the Bazel test //:check_private_names_audited_test, whose Bun runner installs the
# packages bun.lock pins.
set -euo pipefail
shopt -s inherit_errexit
# No tracing: a traced run would print every term the cases below expand.
set +x

# shellcheck source=.github/scripts/check-private-names-test-lib.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/check-private-names-test-lib.sh"

# run_tree <tree> <path>...: this checkout's script, run from <tree> with PRIVATE_NAME_SCAN_ROOT
# naming it, over the <path>s, on a merge group with the planted terms.
run_tree() {
  local tree=$1
  shift
  set +e
  out=$(
    export GITHUB_EVENT_NAME=merge_group PRIVATE_NAME_TERMS=$planted_terms PRIVATE_NAME_SCAN_ROOT=$tree
    cd "$tree" && "$check_script" "$@" 2>&1
  )
  status=$?
  set -e
}
# run_tree_as <terms> <tree> <path>...: run_tree under that term list in place of the planted one.
run_tree_as() {
  local list=$1 tree=$2
  shift 2
  set +e
  out=$(
    export GITHUB_EVENT_NAME=merge_group PRIVATE_NAME_TERMS=$list PRIVATE_NAME_SCAN_ROOT=$tree
    cd "$tree" && "$check_script" "$@" 2>&1
  )
  status=$?
  set -e
}
# names_text <text> <spelling>: true when the text holds that spelling, in any case.
names_text() { grep -q -i -F -- "$2" <<< "$1" && echo true || echo false; }
sha256_of() {
  local sum
  sum=$(sha256sum < "$1")
  printf '%s' "${sum%% *}"
}
noun=$company_proper
caps=${company_proper^^}

echo "case: the packed Pi Legion plugin's audited compound-engineering files pass only as listed"
# check-private-names.sh lets the listed matches of the proper-noun rule pass in six files of the
# compound-engineering package that the Pi Legion plugin bundles, only while each file's whole
# bytes are the audited ones. Each file is copied from the install bun.lock pins (the target runs
# with the Bun runner's node_modules) and held to its audited SHA-256 before a case uses it. The
# action lays the pi-legion tarball's whole package/ tree out at packages/pi-legion below a
# directory of its own and scans that path from there, as run_tree does.
repo_dir=$(cd "$script_dir/../.." && pwd)
audited_installed=
for candidate in "$repo_dir/packages/pi-legion/node_modules/compound-engineering" \
  "$repo_dir/node_modules/compound-engineering"; do
  if [ -d "$candidate" ]; then
    audited_installed=$candidate
    break
  fi
done
if [ -z "$audited_installed" ]; then
  echo "  FAIL: no compound-engineering package is installed for packages/pi-legion; run bun install first" >&2
  exit 1
fi
audited_files=(docs/guides/ce-babysit-pr.md skills/ce-babysit-pr/scripts/pr-snapshot
  skills/ce-doc-review/references/personas/product-lens-reviewer.md
  tests/ce-babysit-pr-contract.test.ts tests/skill-eval-cell/catalog.ts tests/skill-eval-cell/hosts.ts)
declare -A audited_sha256=(
  [docs/guides/ce-babysit-pr.md]=7417cab9fab235a624ff5aef6eeca73bc71f6f32c9047fe7e08e59a010df12cd
  [skills/ce-babysit-pr/scripts/pr-snapshot]=d792430505be14dd0a515c3a1e8400fb5a33ddcea11be24fc8b1d49a9bf04abb
  [skills/ce-doc-review/references/personas/product-lens-reviewer.md]=ca0348a7e35c0ba563c1fc202fd937346c27bdf065e7111d7b7b2c11cd4bde13
  [tests/ce-babysit-pr-contract.test.ts]=e6f2dd4332975166a0c3e92bd2b5565519f0fd95bbd4a9dccef714afff481772
  [tests/skill-eval-cell/catalog.ts]=bcee99661a0f8a0681711844f56c33b6e657e89115cb9d3aae9ed6d5a6b56874
  [tests/skill-eval-cell/hosts.ts]=9ddbd929cef8c1e9219b3884ba0c9dca723764ee5866175c264dd1de0c32343f
)
declare -A audited_lines=(
  [docs/guides/ce-babysit-pr.md]="159"
  [skills/ce-babysit-pr/scripts/pr-snapshot]="105 109"
  [skills/ce-doc-review/references/personas/product-lens-reviewer.md]="53"
  [tests/ce-babysit-pr-contract.test.ts]="82 93 102 171 195 199"
  [tests/skill-eval-cell/catalog.ts]="483 485"
  [tests/skill-eval-cell/hosts.ts]="41 133"
)
legion_tree="$work/term-pi-legion-tree"
legion_package="$legion_tree/packages/pi-legion"
audited_root="$legion_package/node_modules/compound-engineering"
audited_saved="$work/audited-files"
mismatched=()
for file in "${audited_files[@]}"; do
  mkdir -p "$audited_saved/$(dirname "$file")" "$audited_root/$(dirname "$file")"
  # The install's files may be read-only; each case writes its copies.
  cp "$audited_installed/$file" "$audited_saved/$file"
  chmod u+w "$audited_saved/$file"
  [ "$(sha256_of "$audited_saved/$file")" = "${audited_sha256[$file]}" ] || mismatched+=("$file")
done
check "the six files copied from the installed package hold their audited SHA-256" \
  "$(is "${mismatched[*]}" "")"
if [ ${#mismatched[@]} -gt 0 ]; then
  echo "  FAIL: the installed compound-engineering package is not the one bun.lock pins: ${mismatched[*]}" >&2
  exit 1
fi
# restore_audited: the six files back as audited, and the package's own file clean.
restore_audited() {
  local file
  for file in "${audited_files[@]}"; do cp "$audited_saved/$file" "$audited_root/$file"; done
  printf 'export {};\n' > "$legion_package/dist/index.js"
}
mkdir -p "$legion_package/dist"
printf '{}\n' > "$legion_package/package.json"
restore_audited
run_tree "$legion_tree" packages/pi-legion
check "the six unchanged files pass on a merge group" "$(is "$status" 0)"

image_tree="$work/term-image-tree"
image_pi=opt/legion/pi-legion/node_modules/compound-engineering
image_claude=opt/legion/claude-envoy/legion/roles
mkdir -p "$image_tree/$(dirname "$image_pi")"
cp -R "$audited_root" "$image_tree/$image_pi"
persona=skills/ce-doc-review/references/personas/product-lens-reviewer.md
for role in architect planner; do
  target="$image_tree/$image_claude/$role/compound-engineering/$persona"
  mkdir -p "$(dirname "$target")"
  cp "$audited_saved/$persona" "$target"
done
PRIVATE_NAME_INCLUDE_BINARY=yes run_tree "$image_tree" .
check "the image's byte-identical copies pass, including two copies of the same persona" "$(is "$status" 0)"
PRIVATE_NAME_INCLUDE_BINARY=yes run_tree_as "$noun" "$image_tree" .
check "any copy still fails if the audited name is a deployment term" "$(is "$status" 1)"
check "the deployment term is named" "$(contains "$out" 'names a term of the deployment')"
printf '\n# local change\n' >> "$target"
PRIVATE_NAME_INCLUDE_BINARY=yes run_tree "$image_tree" .
check "a copy of the persona with changed bytes fails" "$(is "$status" 1)"
check "the other copies are still audited" "$(contains "$out" '^check-private-names: 1 finding(s)')"
noun_rule="(^|[^[:alnum:]])($noun|$caps)([^[:alnum:]]|\$)"
expected=$(printf '%s\n' \
  "docs/guides/ce-babysit-pr.md:159: $noun " \
  "skills/ce-babysit-pr/scripts/pr-snapshot:105: $noun " \
  "skills/ce-babysit-pr/scripts/pr-snapshot:109: $noun " \
  "skills/ce-doc-review/references/personas/product-lens-reviewer.md:53:*$noun*" \
  "tests/ce-babysit-pr-contract.test.ts:82: ${caps}_" \
  "tests/ce-babysit-pr-contract.test.ts:93:_${caps}_" \
  "tests/ce-babysit-pr-contract.test.ts:102:_${caps}_" \
  "tests/ce-babysit-pr-contract.test.ts:171:.${caps}_" \
  "tests/ce-babysit-pr-contract.test.ts:195:_${caps}_" \
  "tests/ce-babysit-pr-contract.test.ts:199:_${caps}_" \
  "tests/skill-eval-cell/catalog.ts:483:\`$caps:" \
  "tests/skill-eval-cell/catalog.ts:483:\`$caps:" \
  "tests/skill-eval-cell/catalog.ts:485: $caps:" \
  "tests/skill-eval-cell/hosts.ts:41:_${caps}_" \
  "tests/skill-eval-cell/hosts.ts:133:_${caps}_")
found=$(
  for file in "${audited_files[@]}"; do
    grep -n -o -E -e "$noun_rule" -- "$audited_root/$file" | while IFS= read -r match; do
      printf '%s:%s\n' "$file" "$match"
    done || true
  done
)
check "the six files hold the inventory's 15 matches on 14 lines, in grep's order" \
  "$(is "$found" "$expected")"
check "two of them are on line 483 of catalog.ts, so both must pass" \
  "$(is "$(grep -c -F 'tests/skill-eval-cell/catalog.ts:483:' <<< "$found")" 2)"

cp -R "$audited_root" "$legion_package/node_modules/compound-engineering-copy"
run_tree "$legion_tree" packages/pi-legion
check "a copy of the six files below another package's path fails" "$(is "$status" 1)"
check "with one finding for each of the 14 listed lines" \
  "$(contains "$out" '^check-private-names: 14 finding(s)')"
named=true
for file in "${audited_files[@]}"; do
  read -r -a listed <<< "${audited_lines[$file]}"
  for line in "${listed[@]}"; do
    [ "$(contains "$out" "compound-engineering-copy/$file:$line: names the company\$")" = true ] || named=false
  done
done
check "each of those lines named under the company's label" "$named"
check "and no line of the six at their audited path" \
  "$(is "$(contains "$out" 'compound-engineering/[^:]*:[0-9]*: names')" false)"
rm -rf "$legion_package/node_modules/compound-engineering-copy"
mkdir -p "$legion_package/node_modules/superpowers/docs/guides"
cp "$audited_saved/docs/guides/ce-babysit-pr.md" "$legion_package/node_modules/superpowers/docs/guides/"
run_tree "$legion_tree" packages/pi-legion
check "the first file below another dependency's directory fails" "$(is "$status" 1)"
check "named at its listed line there" \
  "$(contains "$out" 'node_modules/superpowers/docs/guides/ce-babysit-pr\.md:159: names the company')"
rm -rf "$legion_package/node_modules/superpowers"

for file in "${audited_files[@]}"; do
  read -r -a listed <<< "${audited_lines[$file]}"
  printf '\n' >> "$audited_root/$file"
  run_tree "$legion_tree" packages/pi-legion
  check "$file with one more byte at its end fails" "$(is "$status" 1)"
  check "each listed line of $file is refused, and no other file's" \
    "$(contains "$out" "^check-private-names: ${#listed[@]} finding(s)")"
  check "named at its first listed line under the company's label" \
    "$(contains "$out" "compound-engineering/$file:${listed[0]}: names the company\$")"
  restore_audited
done
contract=tests/ce-babysit-pr-contract.test.ts
guide=docs/guides/ce-babysit-pr.md
{ printf '\n'; cat "$audited_saved/$contract"; } > "$audited_root/$contract"
run_tree "$legion_tree" packages/pi-legion
check "a line put before the listed findings fails" "$(is "$status" 1)"
check "names the first of them on the line it moved to" \
  "$(contains "$out" "compound-engineering/tests/ce-babysit-pr-contract\.test\.ts:83: names the company\$")"
restore_audited
sed -i "159s/\$/ $noun again./" "$audited_root/$guide"
run_tree "$legion_tree" packages/pi-legion
check "another match on a listed line fails" "$(is "$status" 1)"
check "names that line" "$(contains "$out" "compound-engineering/docs/guides/ce-babysit-pr\.md:159: names the company\$")"
restore_audited

for file in "${audited_files[@]}"; do
  read -r -a listed <<< "${audited_lines[$file]}"
  term=$(grep -m 1 -F -- "$file:${listed[0]}:" <<< "$found" || true)
  term=${term#"$file:${listed[0]}:"}
  run_tree_as "$term" "$legion_tree" packages/pi-legion
  check "the listed text of $file, as a term, fails over the unchanged files" "$(is "$status" 1)"
  check "names $file at that line as a term" \
    "$(contains "$out" "compound-engineering/$file:${listed[0]}: names a term")"
  check "prints no spelling of the word" "$(is "$(names_text "$out" "$noun")" false)"
done
for file in "${audited_files[@]}"; do
  printf 'Ask the %s team.\n' "${planted^}" >> "$audited_root/$file"
  at=$(grep -n -i -F -- "$planted" "$audited_root/$file" | cut -d : -f 1)
  run_tree "$legion_tree" packages/pi-legion
  check "a term planted in $file fails" "$(is "$status" 1)"
  check "names its line as a term" "$(contains "$out" "compound-engineering/$file:$at: names a term")"
  check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"
  restore_audited
done

printf 'Ask %s-%s.\n' "$company" "$labs" > "$legion_package/dist/index.js"
run_tree "$legion_tree" packages/pi-legion
check "the company's full name in another file of the package fails beside the six unchanged files" \
  "$(is "$status" 1)"
check "as the one finding" "$(contains "$out" '^check-private-names: 1 finding(s)')"
check "under the company's label" "$(contains "$out" 'packages/pi-legion/dist/index\.js:1: names the company$')"
printf 'See %s.\n' "$repo" > "$legion_package/dist/index.js"
run_tree "$legion_tree" packages/pi-legion
check "the deployment repository's name there fails" "$(is "$status" 1)"
check "as the one finding" "$(contains "$out" '^check-private-names: 1 finding(s)')"
check "under its own label" \
  "$(contains "$out" 'packages/pi-legion/dist/index\.js:1: names the private deployment repository')"
printf 'var url = "https://listener.%s.%s";\n' "$internal" "$private_host_suffix" > "$legion_package/dist/index.js"
run_tree "$legion_tree" packages/pi-legion
check "an internal host there fails" "$(is "$status" 1)"
check "as the one finding" "$(contains "$out" '^check-private-names: 1 finding(s)')"
check "under the host rule's label" \
  "$(contains "$out" 'packages/pi-legion/dist/index\.js:1: names a private internal host$')"
restore_audited
sed -i "159s/\$/ $company.$labs/" "$audited_root/$guide"
run_tree "$legion_tree" packages/pi-legion
check "the company's full name on a listed line fails" "$(is "$status" 1)"
check "names that line" "$(contains "$out" "compound-engineering/docs/guides/ce-babysit-pr\.md:159: names the company\$")"
restore_audited

mkdir -p "$audited_root/docs/$noun"
printf 'Nothing private here.\n' > "$audited_root/docs/$noun/notes.md"
run_tree "$legion_tree" packages/pi-legion
check "a directory of the package named for the company fails" "$(is "$status" 1)"
check "its path is masked in the report" \
  "$(contains "$out" 'compound-engineering/docs/<name>/notes\.md: names the company in its path')"
check "prints no spelling of the word" "$(is "$(names_text "$out" "$noun")" false)"
rm -rf "${audited_root:?}/docs/$noun"
mkdir -p "$audited_root/$repo"
printf 'Nothing private here.\n' > "$audited_root/$repo/notes.md"
run_tree "$legion_tree" packages/pi-legion
check "a directory of the package named for the deployment repository fails" "$(is "$status" 1)"
check "its path is masked in the report" \
  "$(contains "$out" 'compound-engineering/<name>/notes\.md: names the private deployment repository or its Dispatch project key in its path')"
rm -rf "${audited_root:?}/$repo"
printf 'Nothing private here.\n' > "$audited_root/docs/$planted-notes.md"
run_tree "$legion_tree" packages/pi-legion
check "a file of the package whose name holds a term fails" "$(is "$status" 1)"
check "its path is masked in the report" "$(contains "$out" 'compound-engineering/docs/<name>: names a term')"
check "prints no spelling of the term" "$(is "$(names_planted "$out")" false)"
rm "$audited_root/docs/$planted-notes.md"

finish_self_log
summary "check-private-names.sh's audited files"

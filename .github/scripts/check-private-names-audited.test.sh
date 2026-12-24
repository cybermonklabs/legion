#!/usr/bin/env bash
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
audited_files=(
  skills/ce-babysit-pr/scripts/pr-snapshot
  skills/ce-doc-review/references/personas/product-lens-reviewer.md
)
declare -A audited_sha256=(
  [skills/ce-babysit-pr/scripts/pr-snapshot]=d792430505be14dd0a515c3a1e8400fb5a33ddcea11be24fc8b1d49a9bf04abb
  [skills/ce-doc-review/references/personas/product-lens-reviewer.md]=ca0348a7e35c0ba563c1fc202fd937346c27bdf065e7111d7b7b2c11cd4bde13
)
declare -A audited_lines=(
  [skills/ce-babysit-pr/scripts/pr-snapshot]="105 109"
  [skills/ce-doc-review/references/personas/product-lens-reviewer.md]="53"
)
legion_tree="$work/term-pi-legion-tree"
legion_package="$legion_tree/packages/pi-legion"
audited_root="$legion_package/node_modules/compound-engineering"
audited_saved="$work/audited-files"
mismatched=()
for file in "${audited_files[@]}"; do
  if [ ! -f "$audited_installed/$file" ]; then
    echo "  FAIL: the installed compound-engineering package lacks audited file $file" >&2
    exit 1
  fi
  mkdir -p "$audited_saved/$(dirname "$file")" "$audited_root/$(dirname "$file")"
  # The install's files may be read-only; each case writes its copies.
  cp "$audited_installed/$file" "$audited_saved/$file"
  chmod u+w "$audited_saved/$file"
  [ "$(sha256_of "$audited_saved/$file")" = "${audited_sha256[$file]}" ] || mismatched+=("$file")
done
check "both files copied from the installed package hold their audited SHA-256" \
  "$(is "${mismatched[*]}" "")"
if [ ${#mismatched[@]} -gt 0 ]; then
  echo "  FAIL: installed compound-engineering files differ from the audit: ${mismatched[*]}" >&2
  exit 1
fi
restore_audited() {
  local file
  for file in "${audited_files[@]}"; do cp "$audited_saved/$file" "$audited_root/$file"; done
  printf 'export {};\n' > "$legion_package/dist/index.js"
}
mkdir -p "$legion_package/dist"
printf '{}\n' > "$legion_package/package.json"
restore_audited
noun_rule="(^|[^[:alnum:]])($noun|$caps)([^[:alnum:]]|\$)"
expected=$(printf '%s\n' \
  "skills/ce-babysit-pr/scripts/pr-snapshot:105: $noun " \
  "skills/ce-babysit-pr/scripts/pr-snapshot:109: $noun " \
  "skills/ce-doc-review/references/personas/product-lens-reviewer.md:53:*$noun*")
found=$(
  for file in "${audited_files[@]}"; do
    grep -n -o -E -e "$noun_rule" -- "$audited_root/$file" | while IFS= read -r match; do
      printf '%s:%s\n' "$file" "$match"
    done || true
  done
)
check "the two files hold the inventory's three exact matches, in grep's order" \
  "$(is "$found" "$expected")"

for dependency in compound-engineering-copy superpowers; do
  copied_root="$legion_package/node_modules/$dependency"
  cp -R "$audited_root" "$copied_root"
  run_tree "$legion_tree" packages/pi-legion
  check "a byte-identical copy under $dependency fails" "$(is "$status" 1)"
  check "with one finding for each of the three listed lines" \
    "$(contains "$out" '^check-private-names: 3 finding(s)')"
  named=true
  for file in "${audited_files[@]}"; do
    read -r -a listed <<< "${audited_lines[$file]}"
    for line in "${listed[@]}"; do
      [ "$(contains "$out" "node_modules/$dependency/$file:$line: names the company\$")" = true ] || named=false
    done
  done
  check "each copied line is named under the company's label" "$named"
  check "neither file at its audited path is named" \
    "$(is "$(contains "$out" 'compound-engineering/[^:]*:[0-9]*: names')" false)"
  mv "$copied_root" "$work/audited-$dependency"
done

for file in "${audited_files[@]}"; do
  read -r -a listed <<< "${audited_lines[$file]}"
  renamed="$file-renamed"
  mv "$audited_root/$file" "$audited_root/$renamed"
  run_tree "$legion_tree" packages/pi-legion
  check "$file with the same bytes under a new name fails" "$(is "$status" 1)"
  check "names its first listed line at the new path" \
    "$(contains "$out" "compound-engineering/$renamed:${listed[0]}: names the company\$")"
  mv "$audited_root/$renamed" "$audited_root/$file"

  printf '\n' >> "$audited_root/$file"
  run_tree "$legion_tree" packages/pi-legion
  check "$file with one more byte at its end fails" "$(is "$status" 1)"
  check "each listed line of $file is refused, and no other file's" \
    "$(contains "$out" "^check-private-names: ${#listed[@]} finding(s)")"
  check "named at its first listed line under the company's label" \
    "$(contains "$out" "compound-engineering/$file:${listed[0]}: names the company\$")"
  restore_audited
  line=${listed[0]}
  { printf '\n'; cat "$audited_saved/$file"; } > "$audited_root/$file"
  run_tree "$legion_tree" packages/pi-legion
  check "$file with a line put before its listed findings fails" "$(is "$status" 1)"
  check "names the first finding on the line it moved to" \
    "$(contains "$out" "compound-engineering/$file:$((line + 1)): names the company\$")"
  restore_audited

  sed -i "${line}s/\$/ $noun again./" "$audited_root/$file"
  check "the mutation puts two matches on $file:$line" \
    "$(is "$(sed -n "${line}p" "$audited_root/$file" | grep -o -E -- "$noun_rule" | wc -l)" 2)"
  run_tree "$legion_tree" packages/pi-legion
  check "another match on $file:$line fails" "$(is "$status" 1)"
  check "names that line" "$(contains "$out" "compound-engineering/$file:$line: names the company\$")"
  restore_audited
done
run_tree "$legion_tree" packages/pi-legion
check "both unchanged files pass on a merge group" "$(is "$status" 0)"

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
check "the company's full name in another file of the package fails beside both unchanged files" \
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
for file in "${audited_files[@]}"; do
  read -r -a listed <<< "${audited_lines[$file]}"
  line=${listed[0]}
  sed -i "${line}s/\$/ $company.$labs/" "$audited_root/$file"
  run_tree "$legion_tree" packages/pi-legion
  check "the company's full name on $file:$line fails" "$(is "$status" 1)"
  check "names that line" "$(contains "$out" "compound-engineering/$file:$line: names the company\$")"
  restore_audited
done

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

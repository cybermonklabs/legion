#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
change_base=$script_dir/change-base.sh

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/sh/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

git_fixture() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c user.name='CI test' \
    -c user.email=ci-test@example.com "$@"
}

source_repo=$work/source
git_fixture init -q "$source_repo"
mkdir -p "$source_repo/dir/sub"
for i in $(seq 1 20); do
  printf 'file %s\n' "$i" >"$source_repo/dir/sub/$i.txt"
done
git_fixture -C "$source_repo" add -A
git_fixture -C "$source_repo" commit -q -m files
git_fixture -C "$source_repo" config uploadpack.allowFilter true
commit=$(git_fixture -C "$source_repo" rev-parse HEAD)

clone=$work/clone
git_fixture clone -q --no-checkout --filter=blob:none "file://$source_repo" "$clone"
missing_before=$(git_fixture -C "$clone" rev-list --objects --missing=print "$commit" | grep -c '^?' || true)
packs() { find "$clone/.git/objects/pack" -name '*.promisor' | wc -l; }
packs_before=$(packs)

config=$work/gitconfig
git_fixture config --file "$config" diff.orderFile "$work/no-such-order-file"

out=$work/out
status=0
output=$(GIT_CONFIG_GLOBAL=$config GIT_CONFIG_NOSYSTEM=1 bash "$change_base" "$clone" "$commit" "$out" dir/ 2>&1) ||
  status=$?

check "the clone lacks the directory's blobs before the run" "$(is "$missing_before" 20)"
check "an unreadable diff.orderFile does not fail the run (exit $status: $output)" "$(is "$status" 0)"
check "every file of the directory is written" \
  "$(is "$(find "$out/files/dir" -type f | wc -l)" 20)"
check "a written file holds the commit's text" "$(is "$(cat "$out/files/dir/sub/7.txt" 2>/dev/null)" 'file 7')"
check "the run fetches the missing blobs in one fetch" "$(is "$(($(packs) - packs_before))" 1)"

git_fixture -C "$source_repo" checkout -q -b replacement
printf 'replaced 7\n' >"$source_repo/dir/sub/7.txt"
git_fixture -C "$source_repo" commit -q -am replacement
replacement=$(git_fixture -C "$source_repo" rev-parse HEAD)
git_fixture -C "$clone" fetch -q origin replacement
git_fixture -C "$clone" replace "$commit" "$replacement"
replaced_out=$work/replaced-out
status=0
output=$(GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 bash "$change_base" "$clone" "$commit" "$replaced_out" dir/ 2>&1) ||
  status=$?
check "a run beside a replacement of the commit exits 0 (exit $status: $output)" "$(is "$status" 0)"
check "a run beside a replacement of the commit writes the commit's text, not the replacement's" \
  "$(is "$(cat "$replaced_out/files/dir/sub/7.txt" 2>/dev/null)" 'file 7')"

links_repo=$work/links
git_fixture init -q "$links_repo"
mkdir -p "$links_repo/skills/query" "$links_repo/packages/plugin/skills" "$links_repo/tools"
printf 'select id from entries;\n' > "$links_repo/skills/query/read.sql"
printf '#!/bin/sh\nprintf producer\n' > "$links_repo/tools/producer"
chmod 755 "$links_repo/tools/producer"
ln -s ../../../skills/query "$links_repo/packages/plugin/skills/query"
ln -s skills/query/read.sql "$links_repo/a-forward.sql"
git_fixture -C "$links_repo" add -A
git_fixture -C "$links_repo" commit -q -m links
links_commit=$(git_fixture -C "$links_repo" rev-parse HEAD)
printf 'current tree substitution\n' > "$links_repo/skills/query/read.sql"

status=0
output=$(bash "$change_base" --local-commit --preserve-symlinks "$links_repo" "$links_commit" "$work/links-out" . 2>&1) ||
  status=$?
check "opted-in root selection retains historical links (exit $status: $output)" "$(is "$status" 0)"
check "directory alias keeps original link text" \
  "$(is "$(readlink "$work/links-out/files/packages/plugin/skills/query" 2>/dev/null || true)" ../../../skills/query)"
check "forward file alias keeps original link text" \
  "$(is "$(readlink "$work/links-out/files/a-forward.sql" 2>/dev/null || true)" skills/query/read.sql)"
check "canonical source uses committed bytes rather than current bytes" \
  "$(is "$(cat "$work/links-out/files/skills/query/read.sql" 2>/dev/null || true)" 'select id from entries;')"
check "producer executable mode is retained" \
  "$(is "$(stat -c %a "$work/links-out/files/tools/producer" 2>/dev/null || true)" 755)"

status=0
output=$(bash "$change_base" --local-commit "$links_repo" "$links_commit" "$work/default-links" a-forward.sql 2>&1) ||
  status=$?
check "default selection still refuses symbolic links" "$(is "$status" 1)"
status=0
output=$(bash "$change_base" --local-commit --preserve-symlinks "$links_repo" "$links_commit" "$work/omitted-target" a-forward.sql 2>&1) ||
  status=$?
check "opted-in selection refuses an omitted canonical target" "$(is "$status" 1)"

ln -s ../outside.sql "$links_repo/escape.sql"
git_fixture -C "$links_repo" add escape.sql
git_fixture -C "$links_repo" commit -q -m escape
escape_commit=$(git_fixture -C "$links_repo" rev-parse HEAD)
status=0
output=$(bash "$change_base" --local-commit --preserve-symlinks "$links_repo" "$escape_commit" "$work/escape" . 2>&1) ||
  status=$?
check "opted-in root selection refuses escaping links" "$(is "$status" 1)"

archive=$script_dir/change-base-archive.sh
for kind in fifo hardlink; do
  payload=$work/archive-preserved-$kind
  mkdir -p "$payload/files"
  printf 'canonical\n' > "$payload/files/canonical"
  case $kind in
    fifo) mkfifo "$payload/files/special" ;;
    hardlink) ln "$payload/files/canonical" "$payload/files/alias" ;;
  esac
  status=0
  output=$(bash "$archive" --preserve-symlinks "$payload" 2>&1) || status=$?
  check "opted-in archive refuses $kind entries" "$(is "$status" 1)"
done

status=0
output=$(bash "$archive" --preserve-symlinks "$work/links-out" 2>&1) || status=$?
check "opted-in archive packs preserved links (exit $status: $output)" "$(is "$status" 0)"

summary "change-base snapshots preserve default and historical source contracts"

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
mkdir -p "$links_repo/skills"
printf 'select id from entries;\n' > "$links_repo/skills/read.sql"
ln -s skills/read.sql "$links_repo/alias.sql"
git_fixture -C "$links_repo" add -A
git_fixture -C "$links_repo" commit -q -m links
links_commit=$(git_fixture -C "$links_repo" rev-parse HEAD)

refused() { # name, wanted exit, wanted words, options and paths...
  local name=$1 want=$2 words=$3 status=0 output; shift 3
  output=$(bash "$change_base" --local-commit "${options[@]}" "$links_repo" "$links_commit" "$work/refused" "$@" 2>&1) || status=$?
  check "$name (exit $status: $output)" "$([ "$status" = "$want" ] && [[ $output == *"$words"* ]] && echo true || echo false)"
}
options=(--list-blobs)
refused "a selected link is refused without --preserve-symlinks" 1 "not as a file" alias.sql
options=(--preserve-symlinks)
refused "--preserve-symlinks is refused without --list-blobs" 2 "--list-blobs" .
options=(--oids-only)
refused "--oids-only is refused without --list-blobs" 2 "--list-blobs" skills/
options=(--list-blobs --exclude-path skills)
refused "an excluded directory without its slash is refused" 1 "skills" skills/
options=(--list-blobs --exclude-path skills/read.sql/)
refused "an excluded file with a slash is refused" 1 "skills/read.sql/" skills/

summary "change-base snapshots preserve default and historical source contracts"

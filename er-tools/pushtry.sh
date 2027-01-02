#!/bin/bash
# usage: pushtry.sh <commit> <scratch branch> <commits that origin holds as branch heads>...
# replaces a scratch branch of tries, from a small repository
set -uo pipefail
unset GIT_DIR GIT_INDEX_FILE GIT_WORK_TREE
G=$(git -C "${CHECKOUT:-/legion/scratch/tmp/er-wt}" rev-parse --path-format=absolute --git-common-dir); c=$1 b=$2 old=$(git ls-remote https://github.com/cybermonklabs/legion "refs/heads/$2" | cut -f1); shift 2
case $b in infra-8402/edits-*-try) ;; *) echo "no try branch: $b"; exit 1;; esac
url=https://github.com/cybermonklabs/legion
raw() { git --git-dir=$G "$@"; }
bases=("$@")
S=$(mktemp -d /legion/scratch/tmp/er-push.XXXX); trap 'rm -rf "$S"' EXIT
git init -q --bare "$S"
: > "$S/oids"
for k in $(raw rev-list "$c" "${bases[@]/#/^}"); do
  echo "$k" >> "$S/oids"; raw rev-parse "$k^{tree}" >> "$S/oids"
  for p in $(raw rev-parse "$k^@"); do
    echo "$p" >> "$S/oids"; raw rev-parse "$p^{tree}" >> "$S/oids"
    for i in 1 2 3 4; do raw diff-tree -r -t --raw --no-renames --no-abbrev "$p" "$k" > "$S/raw" && break; done
    awk '{ if ($4 !~ /^0+$/) print $4; if ($1 == ":040000" && $3 !~ /^0+$/) print $3 }' "$S/raw" >> "$S/oids"
  done
done
sort -u -o "$S/oids" "$S/oids"
for i in 1 2 3 4; do raw pack-objects --threads=1 --window=0 --stdout -q < "$S/oids" > "$S/p.pack" && [ -s "$S/p.pack" ] && break; done
for i in 1 2 3 4; do git --git-dir="$S" index-pack --stdin < "$S/p.pack" > /dev/null && break; done
printf '%s\n' "${bases[@]}" > "$S/shallow"
lease=(--force-with-lease="refs/heads/$b:$old")
for i in 1 2 3 4 5 6; do
  git --git-dir="$S" push -q "${lease[@]}" "$url" "$c:refs/heads/$b" && break
  [ "$(git ls-remote $url "refs/heads/$b" | cut -f1)" = "$c" ] && break
done 2>&1 | tail -8
[ "$(git ls-remote $url "refs/heads/$b" | cut -f1)" = "$c" ] && echo "pushed $c"

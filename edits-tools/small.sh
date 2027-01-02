# usage: small.sh <tip> <branch> <head the branch has on origin, or "new"> <base>...   each base is a head on origin
set -uo pipefail
unset GIT_DIR GIT_INDEX_FILE GIT_WORK_TREE
G=/legion/scratch/tmp/edits/repo/.git; tip=$1 b=$2 old=$3; shift 3
U=https://github.com/cybermonklabs/legion
S=$(mktemp -d "$TMPDIR/edits/small.XXXX"); git init -q --bare "$S"
raw() { git --git-dir="$G" "$@"; }
for i in 1 2 3 4; do raw rev-list "$tip" $(printf '^%s ' "$@") > "$S/commits" && [ -s "$S/commits" ] && break; done
echo "$(wc -l < "$S/commits") commits"
: > "$S/oids"
while read -r c; do
  echo "$c" >> "$S/oids"; raw rev-parse "$c^{tree}" >> "$S/oids"
  for p in $(raw rev-parse "$c^@"); do
    for i in 1 2 3 4; do raw diff-tree -r -t --raw --no-renames --no-abbrev "$p" "$c" > "$S/raw" && break; done
    awk '{ if ($4 !~ /^0+$/) print $4; if ($1 == ":040000" && $3 !~ /^0+$/) print $3 }' "$S/raw" >> "$S/oids"
  done
done < "$S/commits"
printf '%s\n' "$@" > "$S/shallow.new"
for base in "$@"; do echo "$base" >> "$S/oids"; raw rev-parse "$base^{tree}" >> "$S/oids"; done
sort -u -o "$S/oids" "$S/oids"
for i in 1 2 3 4; do raw pack-objects --threads=1 --window=0 --stdout -q < "$S/oids" > "$S/p.pack" && [ -s "$S/p.pack" ] && break; done
echo "$(wc -c < "$S/p.pack") bytes"
for i in 1 2 3 4; do git --git-dir="$S" index-pack --stdin < "$S/p.pack" > /dev/null && break; done
mv "$S/shallow.new" "$S/shallow"
for i in 1 2 3 4 5 6; do
  if [ "$old" = new ]; then git --git-dir="$S" -c pack.threads=1 -c pack.window=0 push --no-thin "$U" "$tip:refs/heads/$b"; else git --git-dir="$S" -c pack.threads=1 -c pack.window=0 push --no-thin --force-with-lease="refs/heads/$b:$old" "$U" "$tip:refs/heads/$b"; fi && break
done 2>&1 | tail -6
git ls-remote "$U" "refs/heads/$b"
rm -rf "$S"

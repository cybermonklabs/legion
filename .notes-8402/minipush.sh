set -euo pipefail
new=$1 branch=$2 base=$3 force=${4--f}
R=/legion/workspaces/cybermonklabs/legion/infra-8402; G=$TMPDIR/engine-probe/mini.git
again() { for i in 1 2 3 4 5 6; do "$@" && return 0; sleep 4; done; return 1; }
[ -d "$G" ] || git init -q --bare "$G"
git -C "$G" remote get-url origin >/dev/null 2>&1 || git -C "$G" remote add origin "$(git -C $R remote get-url origin)"
git -C "$G" cat-file -e "$base^{tree}" 2>/dev/null || again git -C "$G" -c pack.threads=1 fetch -q --no-tags --depth=1 --filter=blob:none origin "$base"
chain=(); at=$new; while [ "$at" != "$base" ]; do chain=("$at" "${chain[@]}"); at=$(again git -C $R rev-parse "$at^"); done
copy() { again git -C $R cat-file "$1" "$2" > "$G/x"; [ "$(git -C "$G" hash-object -w -t "$1" "$G/x")" = "$2" ]; }
for c in "${chain[@]}"; do
  again git -C $R diff-tree -r -t --raw --no-renames --no-commit-id "$c^" "$c" > "$G/list"
  while read -r _ mode _ sha _; do case $mode in 000000) ;; 040000) copy tree "$sha";; *) copy blob "$sha";; esac; done < "$G/list"
  copy tree "$(git -C $R rev-parse "$c^{tree}")"; copy commit "$c"
done
again git -C "$G" -c pack.threads=1 -c pack.window=0 push -q $force origin "$new:refs/heads/$branch" && echo "pushed $branch $new"

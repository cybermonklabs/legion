set -euo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-8402 P=$TMPDIR/engine-probe
parent=$(git -C $R rev-parse origin/infra-8402/engine-wip)
export GIT_INDEX_FILE=$(mktemp -u "$P/index.XXXX")
git -C "$R" read-tree "$parent"
git -C "$R" rm -r -q --cached --ignore-unmatch engine-probe >/dev/null 2>&1 || true
(cd $P && find s g g.delete w pr msg.txt *.sh base-main base-full small.ids full.ids -type f) | while read -r p; do
  printf '100644 %s\tengine-probe/%s\n' "$(git -C "$R" hash-object -w --no-filters "$P/$p")" "$p"
done | git -C "$R" update-index --add --index-info
c=$(git -C "$R" commit-tree "$(git -C "$R" write-tree)" -p "$parent" -m "scratch: the engine's work in progress, as overlays")
rm -f "$GIT_INDEX_FILE"
git -C "$R" push -q origin "$c:refs/heads/infra-8402/engine-wip"
git -C "$R" update-ref refs/remotes/origin/infra-8402/engine-wip "$c"
echo "$c"

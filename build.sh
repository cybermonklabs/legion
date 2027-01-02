set -e; M=${1:?commit} OUT=${2:?dist}; cd $TMPDIR/base
git cat-file -e $M^{commit} 2>/dev/null || git fetch -q $(git -C $LEGION_WORKSPACE rev-parse --path-format=absolute --git-common-dir) $M 2>/dev/null || git fetch -q $(git -C $LEGION_WORKSPACE rev-parse --path-format=absolute --git-common-dir) '+refs/remotes/origin/*:refs/remotes/ws/*'
git checkout -q --detach $M; git log -1 --format='%H %cI'
bun install --frozen-lockfile 2>&1 | tail -2
cd packages/dispatch; bun run build:contracts > $TMPDIR/t2/prod/build-contracts.log 2>&1; rm -rf web/dist; bun run build:web > $TMPDIR/t2/prod/build-web.log 2>&1
rm -rf $OUT; cp -r web/dist $OUT; echo "$M" > $OUT/COMMIT; grep -oE 'assets/index-[^"]+\.js' $OUT/index.html | head -1; cd $TMPDIR/base; git status --short | head -5

# dropnow.sh <old base>: move drop-tables onto origin/main; stops at a conflict
set -u
OLD=$1; G=$(git -C "$LEGION_WORKSPACE" rev-parse --path-format=absolute --git-common-dir); cd $TMPDIR/drop/legion || exit 9
timeout 110 git fetch -q --no-tags https://github.com/cybermonklabs/legion main || exit 8
M=$(git rev-parse FETCH_HEAD); echo "main $M"; git tag -f drop-before-main HEAD > /dev/null
git rebase --onto $M $OLD 2>&1 | grep -E "CONFLICT|Could not|Successfully|error" | tail; U=$(git diff --name-only --diff-filter=U)
[ -n "$U" ] && { echo "CONFLICTS:"; echo "$U"; exit 2; }
git rev-parse HEAD | tee $TMPDIR/drop/head.txt; echo $M > $TMPDIR/drop/base.txt; git diff --shortstat $M HEAD; gofmt -l $(git diff --name-only --diff-filter=d $M HEAD -- '*.go')

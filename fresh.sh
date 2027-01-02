G=$(git -C "$LEGION_WORKSPACE" rev-parse --path-format=absolute --git-common-dir)
(cd ${G%/*}; jj --ignore-working-copy git fetch --remote origin --branch main 2>&1 | tail -1 | cut -c1-60)
N=$(git --git-dir=$G rev-parse refs/remotes/origin/main); echo "main $N"
git --git-dir=$G merge-tree --write-tree --name-only $N $1 > $TMPDIR/rec/mtf.txt; echo "merge exit $?"; sed -n '2,/^$/p' $TMPDIR/rec/mtf.txt | head
git --git-dir=$G log --oneline $2..$N | cut -c1-120
git --git-dir=$G diff -U0 $2 $N -- . | awk '/^\+\+\+ /{f=substr($0,7);next} /^\+/{print f": "$0}' | grep -iE 'delivery_(settings|runs|run_|pull_requests|reconcile_|session_group|changes)|settings/delivery|pull_request_deploys|DeliverySettings|DeliveryChangeLog|issue\.deployed' | cut -c1-230 | head

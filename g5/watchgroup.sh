# watchgroup.sh <main's commit at the start>: ends when main lacks mergewindow/cancel, which the group g0102-5 deletes, or when main holds #21562
set -u
last=$1; G=$(git -C "$LEGION_WORKSPACE" rev-parse --path-format=absolute --git-common-dir)
while :; do
  M=$(timeout 40 git --git-dir=$G ls-remote origin refs/heads/main 2>/dev/null | cut -f1)
  if [ -n "$M" ] && [ "$M" != "$last" ]; then
    git --git-dir=$G cat-file -e $M 2>/dev/null || timeout 110 git --git-dir=$G fetch -q --no-tags origin main 2>/dev/null
    if git --git-dir=$G cat-file -e $M 2>/dev/null; then
      L=$(git --git-dir=$G log --format='%H %cI %s' $last..$M | grep -F '(#21562)')
      [ -n "$L" ] && { echo "LANDED $(date -u +%T) main $M: $L"; exit 0; }
      git --git-dir=$G cat-file -e $M:packages/envoy/internal/dispatch/mergewindow/cancel 2>/dev/null || { echo "GROUP $(date -u +%T) main $M has no mergewindow/cancel"; git --git-dir=$G log --format='%h %cI %s' $last..$M | wc -l; exit 0; }
      echo "$(date -u +%T) main $M: the group is not in"; last=$M
    fi
  fi
  sleep 45
done

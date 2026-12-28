# prints the tree of the lean #15053 on main $1; base and result of the tested form are fixed commits
set -euo pipefail; M=$1; B=15d364c4d77f15aa276b3d6786e445871b44853c; L=0fc6c828c2835d0a365810a84576b9a11a362425
set +e; O=$(git merge-tree --write-tree --name-only --merge-base=$B $M $L); R=$?; set -e
T=$(echo "$O" | head -1); [ $R = 0 ] || { echo "CONFLICTS:" >&2; echo "$O" | sed -n '2,/^$/p' >&2; echo "$O" | grep CONFLICT | cut -c1-200 >&2; }
echo $T

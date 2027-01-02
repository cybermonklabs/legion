# join_tree.sh <head> <other head> <message>: a merge commit of both from trees alone; prints its SHA, or the files in conflict
cd /legion/scratch/tmp/clones/pr1-merge || exit 1
N='legion-implementer[bot]' A='343353655+legion-implementer[bot]@users.noreply.github.com'
T=$(git merge-tree --write-tree --name-only "$1" "$2") || { echo "conflict"; echo "$T" | sed -n 2,30p; exit 1; }
printf '%s\n\nOmp-Session: 01a2ca0f-7bde-76e7-9caa-5bbb6b734205\nLegion-Role: implementer\n' "$3" | GIT_AUTHOR_NAME="$N" GIT_AUTHOR_EMAIL="$A" GIT_COMMITTER_NAME="$N" GIT_COMMITTER_EMAIL="$A" git commit-tree "$(echo "$T" | sed -n 1p)" -p "$1" -p "$2"

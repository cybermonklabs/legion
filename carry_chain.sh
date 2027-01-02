# carry_chain.sh <old base> <new base> <commit ...>: each commit of a chain on the new base, by one temporary index and no diff.
# Prints one line "<old> <new>" per commit; stops at the first conflict.
cd /legion/scratch/tmp/clones/pr1-merge || exit 1
O=$1 P=$2; shift 2
N='legion-implementer[bot]' A='343353655+legion-implementer[bot]@users.noreply.github.com'
for C in "$@"; do
  T=$(git merge-tree --write-tree --merge-base=$O $P $C) || { echo "conflict at $C"; echo "$T" | sed -n 1,12p; exit 1; }
  M=$(git log -1 --format=%B $C)
  P=$(echo "$M" | GIT_AUTHOR_NAME="$N" GIT_AUTHOR_EMAIL="$A" GIT_COMMITTER_NAME="$N" GIT_COMMITTER_EMAIL="$A" git commit-tree "$T" -p $P) || exit 1
  echo "$C $P"; O=$C
done

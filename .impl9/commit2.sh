# usage: commit.sh <subject> <path>...  ; commits the named paths of the clone with no scan of the other files
set -eu
cd $TMPDIR/impl9/w2
subject=$1; shift
git add --sparse -A -- "$@"
[ -z "$(git ls-files -u)" ] || { git ls-files -u | cut -f2 | sort -u; echo unmerged; exit 1; }
T=$(git write-tree)
P="-p $(git rev-parse HEAD)"; [ -f $(git rev-parse --git-dir)/MERGE_HEAD ] && P="$P -p $(cat $(git rev-parse --git-dir)/MERGE_HEAD)"
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
C=$(git commit-tree $T $P -m "$subject" -m "Omp-Session: 01a2d44f-e458-78f8-a9c4-a94457b8a542
Legion-Role: implementer")
git update-ref HEAD $C
rm -f $(git rev-parse --git-dir)/MERGE_HEAD $(git rev-parse --git-dir)/MERGE_MSG $(git rev-parse --git-dir)/MERGE_MODE $(git rev-parse --git-dir)/AUTO_MERGE
echo $C

#!/bin/bash
# usage: mini.sh <commit> <its parent, which origin holds> <branch> [old head of the branch]
# replaces a head only where it is the given old one; without it the branch is new or stands at the parent
# pushes one commit from a small repository that holds just what differs from the parent
set -uo pipefail
unset GIT_DIR GIT_INDEX_FILE GIT_WORK_TREE
G=/legion/repos/github.com/cybermonklabs/legion/.git; c=$1 p=$2 b=$3 old=${4:-}
S=$(mktemp -d $TMPDIR/rs/mini.XXXX); git init -q --bare $S
raw() { git --git-dir=$G "$@"; }
for i in 1 2 3 4; do raw diff-tree -r -t --raw --no-renames --no-abbrev $p $c > $S/raw && break; done
{ echo $c; echo $p; raw rev-parse $c^{tree} $p^{tree}; awk '{ if ($4 !~ /^0+$/) print $4; if ($1 == ":040000" && $3 !~ /^0+$/) print $3 }' $S/raw; } | sort -u > $S/oids
wc -l < $S/oids
for i in 1 2 3 4; do raw pack-objects --threads=1 --window=0 --stdout -q < $S/oids > $S/p.pack && [ -s $S/p.pack ] && break; done
ls -la $S/p.pack | awk '{print $5}'
for i in 1 2 3 4; do git --git-dir=$S index-pack --stdin < $S/p.pack > /dev/null && break; done
echo $p > $S/shallow
for i in 1 2 3 4 5 6; do
  if [ -n "$old" ]; then git --git-dir=$S push --force-with-lease=refs/heads/$b:$old https://github.com/cybermonklabs/legion $c:refs/heads/$b; else git --git-dir=$S push https://github.com/cybermonklabs/legion $c:refs/heads/$b; fi && break
done 2>&1 | tail -8
git ls-remote https://github.com/cybermonklabs/legion refs/heads/$b
rm -rf "$S"

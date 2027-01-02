# lists the files of the tree that differ from commit $1
cd $TMPDIR/c; G=/legion/repos/github.com/cybermonklabs/legion/.git
find packages .github .dispatch docs -type f 2>/dev/null | sort > $TMPDIR/c/.names
git --git-dir=$G hash-object --no-filters --stdin-paths < $TMPDIR/c/.names | paste - $TMPDIR/c/.names > $TMPDIR/c/.mine
xargs -n 400 git --git-dir=$G ls-tree "$1" -- < $TMPDIR/c/.names | awk '{print $3"\t"$4}' | sort > $TMPDIR/c/.theirs
sort $TMPDIR/c/.mine | comm -23 - $TMPDIR/c/.theirs | cut -f2 | sort

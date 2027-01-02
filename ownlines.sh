# lines of the joined file that are in neither parent
f=$1
a=$(mktemp -p $TMPDIR/rec); git show b2a591334771:$f > $a.o 2>/dev/null; git show cface2437812:$f > $a.t 2>/dev/null
grep -vxFf $a.o $f | grep -vxFf $a.t | sed 's/^/   neither: /' | cut -c1-200
rm -f $a $a.o $a.t

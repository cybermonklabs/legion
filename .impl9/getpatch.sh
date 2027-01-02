# usage: getpatch.sh <log> <commit> ; applies the last patch that the loop printed for this commit
sed 's/^[0-9TZ:.-]* //' "$1" | sed -n "/^BEGIN $2/,/^END $2/p" | sed -n 's/^P@TCH //p' | base64 -d | gunzip > $TMPDIR/impl9/gen.patch
cd $TMPDIR/impl9/clone && git apply --stat $TMPDIR/impl9/gen.patch && git apply $TMPDIR/impl9/gen.patch && echo applied

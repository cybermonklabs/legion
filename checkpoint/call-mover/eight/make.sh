# make.sh: writes remote/mover30-make.full.sh, which makes all pieces from the main that it runs on
. "$(dirname "$0")/names.sh"; cd $E
held() { echo "base64 -d <<'END_OF_FILE' | xz -d > \$TMPDIR/$1"; xz -9e -c $2 | base64 -w 4000; echo END_OF_FILE; }
out=$TMPDIR/remote/mover30-make.full.sh
{ cat $E/../run/head.sh; held tool.patch tool.patch; held helpers.patch helpers.patch; held split.py split.py; held cut.txt cut.txt; cat make-body.sh; } > $out; bash -n $out && echo "make: $(wc -c < $out) bytes"

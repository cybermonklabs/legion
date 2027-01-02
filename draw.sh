# draw.sh <label> <dist>
export LABEL=$1 DIST=$2 DATA=$TMPDIR/t2/prod/data OUT=$TMPDIR/t2/prod/pictures PW_ROOT=$TMPDIR/base/packages/dispatch CLOCK=$(cat $TMPDIR/t2/prod/clock 2>/dev/null)
S=$(mktemp -d /tmp/pxXXXX); timeout ${3:-280} dispatch proxy --socket $S/s -- node $TMPDIR/t2/prod/${SCRIPT:-draw.mjs} 2>&1; echo "exit $?"; rm -rf $S

. $TMPDIR/pg/env.sh
run() { # name check head
  W=$(mktemp -d); python3 -I $TMPDIR/cf/follow-check.py --check $2 --compare $TMPDIR/cf/compare-follows.sql --before $TMPDIR/oldbin/dispatch --head $3 --natsd $TMPDIR/stackbin/natsd --pg "$DISPATCH_TEST_DATABASE_URL" --work $W > $TMPDIR/cf/$1.out 2>&1; echo "== $1: exit $?"; rm -rf "$W"
  grep -E "DIFFERS|fault|exited|followers/.*: [45][0-9][0-9]" $TMPDIR/cf/$1.out | sed 's/s\{200,\}/<long>/g' | cut -c1-420 | head -8; }
run follow follow $TMPDIR/stackbin/dispatch
for c in standing txnow nosetconstraints; do run follow-$c follow $TMPDIR/ctl/dispatch-$c; done

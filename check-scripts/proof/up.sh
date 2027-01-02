#!/usr/bin/env bash
# up.sh <before|after|control1|control2> <database>: start one harness in the background and print its ports
set -euo pipefail
S=$TMPDIR/impl10588.n5Bp; name=$1; db=$2
bin=$S/bin/dispatch-after; dist=
case $name in
  before) tree=$TMPDIR/parent10588; bin=$S/bin/dispatch-before ;;
  after) tree=/legion/workspaces/cybermonklabs/legion/infra-10588 ;;
  control*) tree=$TMPDIR/control10588; dist=$S/dist-$name ;;
  *) echo "unknown $name" >&2; exit 2 ;;
esac
url=$(printf '%s' "$LEGION_TEST_PG_DSN" | sed -E "s#/[^/?]*(\?|\$)#/$db\1#")
: > $S/proof/$name.env; chmod 600 $S/proof/$name.env
setsid bash $S/proof/stack.sh "$tree" "$bin" "$url" "$S/proof/$name.env" "$dist" > $S/proof/$name.out 2> $S/proof/$name.err < /dev/null &
echo $! > $S/proof/$name.pid
for _ in $(seq 1 240); do grep -q REUSE_SERVERS $S/proof/$name.env && break; kill -0 "$(cat $S/proof/$name.pid)" 2>/dev/null || { tail -20 $S/proof/$name.err; exit 1; }; sleep 1; done
sed -n 's/^export \([A-Z_]*\(PORT\|URL\|ORIGIN\)[A-Z_]*\)=\(.*\)/\1=\3/p' $S/proof/$name.env | grep -viE 'token|secret|postgres|DATABASE' 

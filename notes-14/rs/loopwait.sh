#!/bin/bash
# usage: loopwait.sh <sha prefix>   ends when the loop has ended that commit, and prints its output
while :; do
  bash $TMPDIR/rs/loopread.sh $1 400 600 > $TMPDIR/rs/lw.$1 2>/dev/null
  grep -q "^== end $1" $TMPDIR/rs/lw.$1 && break
  sleep 45
done
grep -v 'go: down' $TMPDIR/rs/lw.$1 | sed "/^== end $1/q" | tail -${2:-90}

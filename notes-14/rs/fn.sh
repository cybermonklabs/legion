#!/bin/bash
# usage: fn.sh <file> <func name>...   prints the functions from $TMPDIR/c, else from the seam copy at 408379b0b3
f=$1; shift
p=$TMPDIR/c/packages/envoy/internal/dispatch/$f
if [ ! -f $p ]; then mkdir -p $(dirname $TMPDIR/base/$f); [ -f $TMPDIR/base/$f ] || git -C /legion/repos/github.com/cybermonklabs/legion show 408379b0b3:packages/envoy/internal/dispatch/$f > $TMPDIR/base/$f; p=$TMPDIR/base/$f; fi
for n in "$@"; do awk -v n="$n" '$0 ~ "^func (\\([^)]*\\) )?" n "[\\[(]" {on=1} on{print} on&&/^}/{on=0; print ""}' $p; done

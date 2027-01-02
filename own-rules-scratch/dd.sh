#!/bin/bash
# dd.sh <file>... : changes against main of the named test files
P=$TMPDIR/own-rules/an/packages/envoy/internal/dispatch/pmdoc
for f in "$@"; do cmp -s $TMPDIR/own-rules/orig/$f $P/$f || { echo "=== $f"; diff -U${C:-0} $TMPDIR/own-rules/orig/$f $P/$f | tail -n +3; }; done

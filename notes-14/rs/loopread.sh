#!/bin/bash
# usage: loopread.sh <sha prefix> [lines]
P=$(cat $TMPDIR/rs/looppod)
kubectl --context theorem-us-central1 -n builds logs $P -c test --request-timeout=40s > $TMPDIR/rs/loop.full 2>&1
sed -n "/== begin $1/,\$p" $TMPDIR/rs/loop.full | grep -vE '^20[0-9/]+ [0-9:]+ (INFO|WARN|ERROR)' | cut -c1-${3:-400} | tail -${2:-60}; date -u +%T

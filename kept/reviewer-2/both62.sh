#!/bin/bash
# usage: both62.sh <name> <tests> <letter control>...   runs the rows on 3dbf24e6af25 with 10181a958c0b applied on top
cd /legion/scratch/tmp/rv2/n17989/probe
n=$1 t=$2; shift 2
export PRE="(cd ../.. && echo $(gzip -9c ../../n62/own-1018.diff | base64 -w0) | base64 -d | gunzip | git apply -v && echo applied) || exit 4"
./go5.sh 3dbf24e6af255eafef840a8da41c8d090ca8ae98 "$t" "$n" rv2_all62.go.txt > "go-$n.txt" 2>&1; cat "go-$n.txt"
grep -hE '^(applied|error:|Applied patch)' $(grep -oE '/legion/scratch/tmp/legion-remote-test-[^ ]+\.log' "run-$n.log" | head -1)
for p in "$@"; do set -- $p; grep "^$1 " "r-$n.txt" > "r-$n-$1.txt"; echo "== $1 against $2"; python3 -I diffrows.py "r-$n-$1.txt" "$2" | tail -n 12 | cut -c1-260; done

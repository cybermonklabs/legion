#!/bin/bash
# usage: retro62.sh <commit> <name> [<patch>]   test R on a commit, with a patch applied first where one is named
cd /legion/scratch/tmp/rv2/n17989/probe
if [ -n "${3:-}" ]; then export PRE="(cd ../.. && echo $(gzip -9c "$3" | base64 -w0) | base64 -d | gunzip | git apply -v && echo applied) || exit 4"; fi
./go5.sh "$1" '^TestRV2R' "$2" rv2_eleventh.go.txt > "go-$2.txt" 2>&1; cat "go-$2.txt"

#!/bin/bash
# usage: push62.sh <commit> <name> [<patch>]   all rows of number 62 on a commit, in two jobs side by side, with a patch applied first where one is named
cd /legion/scratch/tmp/rv2/n17989/probe
c=$1 n=$2 patch=${3:-}
if [ -n "$patch" ]; then export PRE="(cd ../.. && echo $(gzip -9c "$patch" | base64 -w0) | base64 -d | gunzip | git apply -v && echo applied) || exit 4"; fi
./go5.sh "$c" '^TestRV2Y ^TestAPersonsTodo ^TestAnEditAfterTheResume ^TestAListing ^TestANativeListing' "${n}a" rv2_all62.go.txt > "go-${n}a.txt" 2>&1 &
./go5.sh "$c" '^TestRV2W ^TestRV2X ^TestRV2Z' "${n}b" rv2_all62.go.txt > "go-${n}b.txt" 2>&1 &
wait
cat "go-${n}a.txt" "go-${n}b.txt"
for p in "Y a r-f7-ab87.txt" "W b r-f9-try.txt" "X b r-f6-ab87.txt" "Z b r-f8-ab87.txt"; do set -- $p; grep "^$1 " "r-$n$2.txt" > "r-$n-$1.txt"; echo "== $1 against $3"; python3 -I diffrows.py "r-$n-$1.txt" "$3" | tail -n 12 | cut -c1-260; done

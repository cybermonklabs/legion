#!/bin/bash
# usage: after62.sh <commit> <name>   runs W, X, Y and Z and compares each with the rows kept of ab87639348fe and of the tried repair
cd /legion/scratch/tmp/rv2/n17989/probe
./go4.sh "$1" '^TestRV2W ^TestRV2X ^TestRV2Y ^TestRV2Z ^TestAPersonsTodo ^TestAnEditAfterTheResume' "$2" rv2_all62.go.txt > "go-$2.txt" 2>&1; cat "go-$2.txt"
for t in "X r-f6-ab87.txt" "Y r-f7-ab87.txt" "Z r-f8-ab87.txt" "W r-f9-try.txt"; do set -- $t "$2"; grep "^$1 " "r-$3.txt" > "r-$3-$1.txt"; echo "== $1 against $2"; python3 -I diffrows.py "r-$3-$1.txt" "$2" | tail -n 12 | cut -c1-260; done

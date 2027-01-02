#!/usr/bin/env bash
# usage: watch.sh <name>   ends when the run has ended, and prints its verdict lines; waits with builtins alone
cd /legion/scratch/tmp/fd-tester7; exec 6<>w/tick4
ended() { local l; [ -f "$1.out" ] || return 1; while IFS= read -r l; do [[ $l == "$1 exit "* ]] && return 0; done < "$1.out"; return 1; }
until ended "$1"; do read -r -t 15 -u 6; done
printf '%(%H:%M:%SZ)T %s ended\n' -1 "$1"; while IFS= read -r l; do case $l in *"job builds/"*|*"placed the Job"*|*"job ended"*|"$1 exit"*) echo "${l:0:260}";; esac; done < "$1.out"

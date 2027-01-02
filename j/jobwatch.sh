#!/usr/bin/env bash
# usage: jobwatch.sh <job> <name>   ends when the Job has completed or failed, then prints its conditions
k=(kubectl --context theorem-multikueue -n builds); j=$1
"${k[@]}" wait --for=condition=complete --timeout=55m "job/$j" >/dev/null 2>&1 & a=$!
"${k[@]}" wait --for=condition=failed --timeout=55m "job/$j" >/dev/null 2>&1 & b=$!
wait -n $a $b; kill $a $b 2>/dev/null
printf '%(%H:%M:%SZ)T %s %s: ' -1 "$2" "$j"; "${k[@]}" get job "$j" -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}; {end}succeeded={.status.succeeded} failed={.status.failed}{"\n"}' 2>&1 | cut -c1-400

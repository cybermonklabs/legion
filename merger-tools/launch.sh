#!/usr/bin/env bash
# Launches INFRA-7125's seven build-route v16 runs at commit $1, writing runner logs to $2.
set -u
S=$1
R=$2
SCR=$TMPDIR/recover/scripts
mkdir -p "$R"
launch() {
  n=$1
  shift
  ("$TMPDIR/legion-remote-test.sh" --ref "$S" "$@" --out "$R/$n.log" >"$R/$n.runner.txt" 2>&1
    echo "exit=$?" >>"$R/$n.runner.txt") &
}
A="--artifacts /work/results"
launch labels --class build-nosandbox --cpus 16 --mem 48Gi $A --sh "$(cat "$SCR/labels.sh")"
launch ctlA --class build-nosandbox --cpus 16 --mem 48Gi $A --sh "$(cat "$SCR/ctlA.sh")"
launch ctlB --class build-nosandbox --cpus 16 --mem 48Gi $A --sh "$(cat "$SCR/ctlB.sh")"
launch ctlM2 --class build-nosandbox --cpus 16 --mem 32Gi $A --sh "$(cat "$SCR/ctlM2.sh")"
launch tokens --class build-nosandbox --cpus 16 --mem 32Gi $A --one-shot --sh "$(cat "$SCR/tokens.sh")"
launch airlock --class build-nosandbox --cpus 16 --mem 32Gi $A --one-shot --sh "$(cat "$SCR/airlock.sh")"
launch tenfold --class build-nosandbox --cpus 16 --mem 32Gi $A --one-shot --sh "$(cat "$SCR/tenfold.sh")"
wait
for f in "$R"/*.runner.txt; do
  printf '%s: ' "$(basename "$f" .runner.txt)"
  grep -o -E 'run [0-9]{8}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}|job builds/legion-rt-[a-z0-9]+|^exit=[0-9]+' "$f" | sort -u | tr '\n' ' '
  echo
done

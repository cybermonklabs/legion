#!/usr/bin/env bash
# Launches the four package-check runs (labels, ctlA, ctlB, ctlM2) of INFRA-7125's v16 set at commit $1 into $2.
set -u
S=$1; R=$2; SCR=$TMPDIR/recover/scripts; mkdir -p "$R"
launch() { n=$1; shift; ("$TMPDIR/legion-remote-test.sh" --ref "$S" "$@" --out "$R/$n.log" >"$R/$n.runner.txt" 2>&1; echo "exit=$?" >>"$R/$n.runner.txt") & }
A="--artifacts /work/results"
launch labels --class build-nosandbox --cpus 16 --mem 48Gi $A --sh "$(cat "$SCR/labels.sh")"
launch ctlA --class build-nosandbox --cpus 16 --mem 48Gi $A --sh "$(cat "$SCR/ctlA.sh")"
launch ctlB --class build-nosandbox --cpus 16 --mem 48Gi $A --sh "$(cat "$SCR/ctlB.sh")"
launch ctlM2 --class build-nosandbox --cpus 16 --mem 32Gi $A --sh "$(cat "$SCR/ctlM2.sh")"
wait

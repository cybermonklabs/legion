#!/usr/bin/env bash
# Launches the c-open runs of record at one head: six gate Jobs and six profile Jobs (three layouts,
# each kind set in two halves), and the eligibility-removal control at its control commit. Each
# runner starts in its own session, so the end of this shell neither stops it nor deletes its Job.
# Usage: launch.sh <40-hex head> <40-hex control commit>
set -u
J=/legion/scratch/tmp/jobs/copen-record3
H=${1:?head}
C=${2:?control commit}
[[ "$H" =~ ^[0-9a-f]{40}$ && "$C" =~ ^[0-9a-f]{40}$ ]] || { echo "full commits required" >&2; exit 2; }
R=/legion/scratch/tmp/agent-infra-main/legion/remote-test/legion-remote-test.sh
H1=issue-comment,spec-comment,document-comment,unanchored-document-comment,answered-ask,issue-message
H2=agent,open-ask,approval,decision,retired-decision,decision-reply
run() { # <name> <ref> <command>
  setsid nohup bash "$R" --ref "$2" --browser --namespace builds-linux --project linux \
    --class build-nosandbox-spot --cpus 6 --mem 12Gi --deadline 5400 --artifacts /work/out \
    --title "linux-3826-copen-$1" --out "$J/$1.log" --sh "$3" >"$J/$1.runner" 2>&1 </dev/null &
}
press() { # <mode> <layout> <kinds> <samples>
  echo "bun install --frozen-lockfile >/dev/null && cd packages/dispatch && OUT=/work/out/press MODE=$1 LAYOUTS=$2 KINDS=$3 SAMPLES=$4 SEED=production RUNNER_CLASS=build-nosandbox-spot bash e2e/acceptance/inbox-open-press.sh"
}
for mode in gate profile; do
  for L in desktop intermediate phone; do
    run "$mode-$L-1" "$H" "$(press "$mode" "$L" "$H1" 20)"
    run "$mode-$L-2" "$H" "$(press "$mode" "$L" "$H2" 20)"
  done
done
run control "$C" "$(press profile intermediate issue-comment,answered-ask,decision 5)"
echo "launched at $H, control $C"

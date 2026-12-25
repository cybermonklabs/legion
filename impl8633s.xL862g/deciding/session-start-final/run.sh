#!/bin/bash
# run.sh <control name>: renders, dry-runs and launches runs/native/controls/<name>.yaml at the harness
# commit, as ../deciding.sh renders and launches a deciding run, then saves the last attempt's Job
# record and deletes the Job.
set -u
name=$1
R=/legion/scratch/tmp/impl8633s.xL862g/deciding/session-start-final
ENVOY=/legion/scratch/tmp/gw-bench/packages/envoy
LG=$R/loadgen
HARNESS=$(git -C "$ENVOY" rev-parse 50e002067a)
BENCH=1c65ef184c05e63a325161820d31fe97ef47e8ae
IMAGE='us-west1-docker.pkg.dev/theorem-agent-infra/ghcr/cybermonklabs/legion-worker@sha256:31eb1fffc31d04ce3c711ecb7dba98e114d83d27688ae848ea625680a55fab9d'
PROFILES=loadtest/envoyload/profiles-measured-2026-12-24.yaml
SESSION=01a26884-78ad-7225-8b77-bff61d9050e7
TITLE='Legion implementer · INFRA-8633'
mkdir -p "$R/logs"
[ "$(git -C "$ENVOY" rev-parse HEAD)" = "$HARNESS" ] || { echo "abort: the worktree is not at $HARNESS"; exit 2; }
(cd "$ENVOY" && timeout 600 "$LG" envoy-job render -run "loadtest/envoyload/runs/native/controls/$name.yaml" \
	-results-folder infra-8633 -bucket theorem-build-io -label-domain theorem.dev \
	-harness-commit "$HARNESS" -session "$SESSION" -title "$TITLE" \
	-owner engineering -project infra-8633 -image "$IMAGE" \
	-repo https://github.com/cybermonklabs/legion \
	-profiles "$PROFILES" -benchmark-commit "$BENCH" -worker dispatch \
	-out "$R/$name.yaml") >"$R/logs/$name.render.log" 2>&1 || { echo "render failed"; tail -5 "$R/logs/$name.render.log"; exit 3; }
cat "$R/logs/$name.render.log"
kubectl -n builds create --dry-run=server -f "$R/$name.yaml" >"$R/logs/$name.dryrun.log" 2>&1 || { echo "dry run failed"; tail -5 "$R/logs/$name.dryrun.log"; exit 4; }
echo "dry run: $(tail -1 "$R/logs/$name.dryrun.log")"
(cd "$ENVOY" && "$LG" envoy-job launch -manifest "$R/$name.yaml") >"$R/logs/$name.launch.log" 2>&1
status=$?
echo "launch exit $status"
tail -5 "$R/logs/$name.launch.log"
job=$(grep -oE '(^| )envoy-harness-[a-z0-9-]+ created ' "$R/logs/$name.launch.log" | tail -1 | awk '{print $1}')
if [ -n "$job" ]; then
	kubectl -n builds get "job/$job" -o json >"$R/$job.json" && kubectl -n builds delete "job/$job" --wait=false
	echo "job $job saved to $R/$job.json"
fi
exit $status

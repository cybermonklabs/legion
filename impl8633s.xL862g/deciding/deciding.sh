#!/bin/bash
# deciding.sh <queue file>: submits the deciding benchmark's runs of one step, as the harness
# README's "Running a run" says, with at most CAP launchers at once. Each queue line is
# "<arm>/<run file> <repeat>". For each it renders the run file into a Job, dry-runs it on the
# manager, launches it with envoy-job launch, and once the launch ends saves the last attempt's Job
# record and deletes the Job. The ledger (ledger.tsv) holds one line per event; state/ marks each
# line's progress, so the script can be started again and skips each line launched before.
set -u
D=/legion/scratch/tmp/impl8633s.xL862g/deciding
ENVOY=/legion/scratch/tmp/gw-bench/packages/envoy
LG=$D/loadgen
CAP=${CAP:-24}
HARNESS=6a2e1dd2d4c12cc3f2e370186683937ec5a1eb2d
BENCH=1c65ef184c05e63a325161820d31fe97ef47e8ae
IMAGE='us-west1-docker.pkg.dev/theorem-agent-infra/ghcr/cybermonklabs/legion-worker@sha256:31eb1fffc31d04ce3c711ecb7dba98e114d83d27688ae848ea625680a55fab9d'
PROFILES=loadtest/envoyload/profiles-measured-2026-12-24.yaml
SESSION=01a26884-78ad-7225-8b77-bff61d9050e7
TITLE='Legion implementer · INFRA-8633'
queue=$1
echo $$ >"$D/main.pid"

ledger() { printf '%s\t%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*" >>"$D/ledger.tsv"; }
running() { ls "$D"/state/*.launching 2>/dev/null | wc -l; }

[ "$(git -C "$ENVOY" rev-parse HEAD)" = "$HARNESS" ] || { ledger "abort the worktree is not at $HARNESS"; exit 2; }
[ -x "$LG" ] || { ledger "abort no loadgen binary at $LG"; exit 2; }

finish() { # name status: save the launch's last Job and delete it; requeue a run that never ran
	local name=$1 status=$2 job log=$D/logs/$1.launch.log
	job=$(grep -oE '(^| )envoy-harness-[a-z0-9-]+ created ' "$log" | tail -1 | awk '{print $1}')
	if [ -n "$job" ]; then
		kubectl -n builds get "job/$job" -o json >"$D/jobs/$job.json" 2>"$D/logs/$name.save.err" &&
			kubectl -n builds delete "job/$job" --wait=false >/dev/null 2>>"$D/logs/$name.save.err"
	fi
	# A run that ended refused, or that failed before any attempt ran, measured nothing: it runs
	# again under a new run id. A run whose Job ran and failed is a result and stays.
	if [ "$status" != 0 ] && { grep -q 'the run ends refused' "$log" || ! grep -q ' Ready ' "$log"; }; then
		mv "$log" "$D/logs/$name.launch.$(date -u +%H%M%S).requeued.log"
		rm -f "$D/state/$name.launched"
		ledger "requeue $name job=${job:-none} status=$status"
		return
	fi
	ledger "ended $name job=${job:-none} status=$status $(grep -E 'the launch ended|the watch of' "$log" | tail -1 | cut -c1-160)"
}

for pass in 1 2 3 4 5; do
while read -r file k; do
	[ -n "$file" ] || continue
	name="$(echo "$file" | tr '/' '_' | sed 's/\.yaml$//').$k"
	[ -e "$D/state/$name.launched" ] && continue
	while [ "$(running)" -ge "$CAP" ]; do wait -n 2>/dev/null || sleep 20; done
	if ! (cd "$ENVOY" && timeout 600 "$LG" envoy-job render -run "loadtest/envoyload/runs/native/$file" \
		-results-folder infra-8633 -bucket theorem-build-io -label-domain theorem.dev \
		-harness-commit "$HARNESS" -session "$SESSION" -title "$TITLE" \
		-owner engineering -project infra-8633 -image "$IMAGE" \
		-repo https://github.com/cybermonklabs/legion \
		-profiles "$PROFILES" -benchmark-commit "$BENCH" -worker dispatch \
		-out "$D/manifests/$name.yaml") >"$D/logs/$name.render.log" 2>&1; then
		ledger "render-failed $name $(tail -1 "$D/logs/$name.render.log")"
		continue
	fi
	run=$(grep -oE 'run [a-z0-9-]+' "$D/logs/$name.render.log" | head -1 | cut -d' ' -f2)
	if ! kubectl -n builds create --dry-run=server -f "$D/manifests/$name.yaml" >"$D/logs/$name.dryrun.log" 2>&1; then
		ledger "dryrun-failed $name run=$run $(tail -1 "$D/logs/$name.dryrun.log")"
		continue
	fi
	touch "$D/state/$name.launched" "$D/state/$name.launching"
	ledger "launch $name run=$run"
	(
		(cd "$ENVOY" && "$LG" envoy-job launch -manifest "$D/manifests/$name.yaml") >"$D/logs/$name.launch.log" 2>&1
		status=$?
		echo "exit $status" >>"$D/logs/$name.launch.log"
		finish "$name" "$status"
		rm -f "$D/state/$name.launching"
	) &
done <"$queue"
while [ "$(running)" -gt 0 ]; do wait -n 2>/dev/null || sleep 30; done
left=0
while read -r file k; do
	[ -n "$file" ] || continue
	[ -e "$D/state/$(echo "$file" | tr '/' '_' | sed 's/\.yaml$//').$k.launched" ] || left=$((left + 1))
done <"$queue"
ledger "pass $pass of $queue ended, $left runs not launched"
[ "$left" -eq 0 ] && break
sleep 120
done

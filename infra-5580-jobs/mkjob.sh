#!/usr/bin/env bash
# mkjob.sh <label> <runner args...>: build a Job manifest with the committed runner's --dry-run
# (no --pr-base: no token, nothing submitted by the runner), then create it on the MultiKueue
# manager. Prints "<job> <run> <label>". The pod copies its log to
# gs://theorem-build-io/out/legion/<run>/pod.log at its end.
set -u
S=/legion/scratch/tmp/infra5580-r40.oU6sw6
label=$1
shift
for a in "$@"; do
	[[ $a == --pr-base ]] && { echo "mkjob.sh: --pr-base is refused" >&2; exit 64; }
done
out="$S/jobs/$label.log"
mkdir -p "$S/jobs"
env -u KUBECONFIG bash "$S/runner.sh" --dry-run --out "$out" "$@" >"$S/jobs/$label.dry" 2>&1 ||
	{ tail -5 "$S/jobs/$label.dry" >&2; exit 70; }
manifest="${out%.log}.job.json"
jq -e '[.. | objects | select(has("secretName") or has("secretKeyRef"))] | length == 0' "$manifest" >/dev/null ||
	{ echo "mkjob.sh: the manifest names a Secret" >&2; exit 70; }
run=$(jq -r '.metadata.labels["legion-remote-test/run"]' "$manifest")
job=$(KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create -f "$manifest" -o jsonpath='{.metadata.name}' 2>"$S/jobs/$label.create") ||
	{ cat "$S/jobs/$label.create" >&2; exit 70; }
echo "$job $run $label" | tee -a "$S/jobs/index.tsv"

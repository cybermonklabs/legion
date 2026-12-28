#!/usr/bin/env bash
# Scratch only, never part of #12276: plants one fault in the launch's eviction of the pod a round
# marked, commits it in the runner alone, runs the due case, and passes only when the proof fails
# at the replacement for the planted reason, after an accepted round mark and with no accepted
# eviction.
set -euo pipefail

[ $# -eq 2 ] || { echo "usage: $0 <plant> <evidence dir>" >&2; exit 2; }
name=$1 evidence=$2
file=packages/daemon/internal/runtime/sandbox/evict.go
evict='err := r.kube.CoreV1().Pods(r.namespace).EvictV1(ctx, eviction)'
case "$name" in
  plant-delete-in-place-of-evict)
    planted='err := r.kube.CoreV1().Pods(r.namespace).Delete(ctx, name, *eviction.DeleteOptions)'
    want='^FAIL replace-the-due-pod: no eviction of pod '
    ;;
  plant-skip-the-eviction)
    planted='err := apierrors.NewNotFound(corev1.Resource("pods"), eviction.Name)'
    want='^FAIL replace-the-due-pod: (a replacement pod on the new image did not happen|no eviction of pod )'
    ;;
  *)
    echo "unknown plant $name" >&2
    exit 2
    ;;
esac

mkdir -p "$evidence"
[ "$(grep -cF -- "$evict" "$file")" = 1 ] || { echo "the eviction line is not in $file exactly once" >&2; exit 1; }
EVICT=$evict PLANTED=$planted perl -0pi -e 's/\Q$ENV{EVICT}\E/$ENV{PLANTED}/' "$file"
git diff -- "$file" | tee "$evidence/plant.diff"
tab=$'\t'
[ "$(git diff --numstat -- "$file")" = "1${tab}1${tab}$file" ] || { echo "the plant did not change exactly one line" >&2; exit 1; }
git -c user.name=plant -c user.email=plant@invalid commit -qam "plant: $name (in this runner only)"

set +e
bash scripts/e2e/automatic-upgrade-kind.sh --case due >"$evidence/output.log" 2>&1
status=$?
set -e
echo "script exit $status" | tee "$evidence/verdict.txt"
[ "$status" -ne 0 ] || { echo "the plant $name was not caught: the due case passed" | tee -a "$evidence/verdict.txt" >&2; exit 1; }
first=$(grep -m 1 '^FAIL ' "$evidence/due/proof.log" || true)
echo "first failure: ${first:-none}" | tee -a "$evidence/verdict.txt"
report=$evidence/due/report.json
marks=$(jq '[.kubernetes[]? | select(.action == "mark" and .status >= 200 and .status < 300)] | length' "$report")
evictions=$(jq '[.kubernetes[]? | select(.action == "evict" and .status >= 200 and .status < 300)] | length' "$report")
echo "accepted round marks: $marks; accepted evictions: $evictions" | tee -a "$evidence/verdict.txt"
[ "$marks" -ge 1 ] || { echo "no accepted round mark: this run does not test the check after a mark" >&2; exit 1; }
[ "$evictions" -eq 0 ] || { echo "an eviction was accepted: the plant did not take" >&2; exit 1; }
[[ $first =~ $want ]] || { echo "the plant $name failed first elsewhere; wanted: $want" >&2; exit 1; }
echo "the plant $name was caught for its reason" | tee -a "$evidence/verdict.txt"

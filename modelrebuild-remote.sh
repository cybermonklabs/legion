#!/bin/bash
# modelrebuild-remote.sh <workspace> <out-prefix> <model id>...
# In a builds Job on BASE with the workspace's changes applied: `models validate`,
# TestEachOutcomeTraceDecodes, then, in that tree only, an invariant that no restart or takeover
# can come while a rebuild is open and the extra faults whose misses the README claims, and
# `models run <id> --depth ci` for each id (the delivery-promise row's quint leg).
set -u
base=${BASE:-8c00512bca2482b0201cdf0df181e83fe36c10b3}
ws=$1
out=$2
shift 2
ids="$*"
jj -R "$ws" diff --git --from "$base" >"$out.diff" 2>"$out.jjerr" || { echo "jj diff failed" >&2; exit 2; }
runner=$(mktemp "$TMPDIR/mrr.XXXXXX.sh")
cat >"$runner" <<'EOF'
#!/bin/bash
set -u
git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "modelrebuild: the change does not apply"; exit 3; }
echo "modelrebuild: applied $(git diff --stat | tail -1)"
W=$(mktemp -d)
mkdir -p $W/mtools $W/out
bash .github/actions/install-model-tools/install.sh --java $W/mtools >$W/mtools.env || { echo "modelrebuild: tool install failed"; exit 4; }
set -a; . $W/mtools.env; set +a
export PATH="$(dirname "$QUINT"):$JAVA_HOME/bin:$PATH"
printf 'quint %s pinned\n' "$QUINT_VERSION" >$W/quint.row
printf 'quint-evaluator %s pinned\n' "$QUINT_EVALUATOR_VERSION" >$W/evaluator.row
printf 'apalache %s pinned\n' "$APALACHE_VERSION" >$W/apalache.row
export QUINT_ROW=$W/quint.row QUINT_EVALUATOR_ROW=$W/evaluator.row APALACHE_ROW=$W/apalache.row
echo "modelrebuild: nproc $(nproc)"
go -C tools build -o $W/models ./models/cmd/models || exit 5
echo "=== validate"; $W/models validate; echo "=== exit validate $?"
s=$(date +%s)
echo "=== traces"
go -C packages/envoy test -count=1 -run '^TestEachOutcomeTraceDecodes$' -v ./modelreplay/deliverypromise >$W/out/traces.log 2>&1
rc=$?
grep -E '^(=== RUN|\s*--- |ok |FAIL|panic)|settled with|stopped at' $W/out/traces.log
echo "=== exit traces $rc $(( $(date +%s) - s ))s"
m=tests/models/delivery-promise/delivery_promise.qnt
sed -i 's/^  def ackAfterDurableHolds: bool =$/  def noRestartInRebuildHolds: bool = fanout.rebuildTo > 0 implies not(fencedOut or allowed("restart") or allowed("takeover"))\n\n&/' $m
sed -i 's/^  invariant rolledBackOwnerStoresNothing = rolledBackOwnerStoresNothingHolds$/&\n  invariant noRestartInRebuild = noRestartInRebuildHolds/' $m
echo "modelrebuild: extra invariant in $(grep -c 'invariant noRestartInRebuild' $m) modules"
f=tests/models/delivery-promise/faults
jq --arg f "$f" '
  def fault($n; $p): {name: $n, patch: ($f + "/" + $n + ".patch"), violates: $p};
  def extra($id): ({
    "delivery-promise-restart-restore-direct-kept": [fault("forced-restart-keeps-pre-stop-position"; "deliveredOrGap")],
    "delivery-promise-restart-restore-topic-kept": [fault("forced-restart-keeps-pre-stop-position"; "deliveredOrGap")],
    "delivery-promise-restart-restore-direct-older-registered-copy-lost": [fault("forced-restart-keeps-pre-stop-position"; "deliveredOrGap")],
    "delivery-promise-restart-restore-topic-older-copy-lost": [fault("forced-restart-keeps-pre-stop-position"; "deliveredOrGap")],
    "delivery-promise-restart-restore-direct-older-registered-copy-kept-k0": [fault("rebuild-stores-held-copy"; "copiesOnce")],
    "delivery-promise-restart-restore-topic-older-copy-kept-k0": [fault("rebuild-stores-held-copy"; "copiesOnce")],
    "delivery-promise-restore-streams-direct-registered": [fault("floor-under-old-stream-id"; "deliveredOrGap")],
    "delivery-promise-restore-streams-direct-unregistered": [fault("activation-at-kept-marker"; "deliveredOrGap")],
    "delivery-promise-restore-streams-topic": [fault("floor-under-old-stream-id"; "deliveredOrGap"), fault("activation-at-kept-marker"; "deliveredOrGap")],
    "delivery-promise-notifications-restore-direct": [fault("marks-only-applied-contexts"; "deliveredOrGap"), fault("affected-by-landing-position"; "deliveredOrGap"), fault("registration-not-landed-again"; "deliveredOrGap"), fault("affected-by-replacing-registration"; "deliveredOrGap")]
  } | .[$id]) // [];
  .models |= map(if (.id | startswith("delivery-promise")) then
    .properties |= (.[:9] + [{name: "noRestartInRebuild", kind: "hold"}] + .[9:]) | .faults += extra(.id)
  else . end)' tests/models/manifest.json >$W/manifest.json && cp $W/manifest.json tests/models/manifest.json
echo "=== validate extras"; $W/models validate; echo "=== exit validate extras $?"
for id in $IDS; do
  leg=""
  [ "$id" = delivery-promise ] && leg="--leg quint"
  s=$(date +%s)
  echo "=== run $id"
  MODELS_JAVA=1 LEGION_TEST_PG_DSN= DISPATCH_TEST_DATABASE_URL= $W/models run "$id" $leg --depth ci --jobs $($W/models cpus) --summary $W/out/$id.md
  echo "=== exit $id $? $(( $(date +%s) - s ))s"
done
EOF
sed -i "s|\$IDS|$ids|" "$runner"
stage() {
	local f=$1 name=$2 sha obj gen
	sha=$(sha256sum "$f" | cut -c1-64)
	obj="legion/INFRA-8633/mrr-$name-${sha:0:16}"
	gen=$(timeout 300 gcloud storage objects describe "gs://theorem-build-io/in/$obj" --format='value(generation)' 2>/dev/null)
	if [ -z "$gen" ]; then
		timeout 900 gcloud storage cp -q "$f" "gs://theorem-build-io/in/$obj" >/dev/null 2>&1 || return 1
		gen=$(timeout 300 gcloud storage objects describe "gs://theorem-build-io/in/$obj" --format='value(generation)') || return 1
	fi
	echo "$obj#$gen@$sha"
}
diffpin=$(stage "$out.diff" diff) || { echo "staging the diff failed" >&2; exit 2; }
runpin=$(stage "$runner" run) || { echo "staging the runner failed" >&2; exit 2; }
cp "$runner" "$out.runner"
rm -f "$runner"
bash "$LEGION_REMOTE_TEST" --ref "$base" --owner engineering --project infra-8633 \
	--arch arm64 --cpus "${CPUS:-4}" --mem 12Gi --deadline "${DEADLINE:-14400}" \
	--out "$out.log" --input "change.diff=$diffpin" --input "run.sh=$runpin" \
	--sh 'bash "$RT_INPUTS/run.sh"' >"$out.launcher" 2>&1
echo $? >"$out.exit"
grep -E '^(=== |modelrebuild:)|\b(PASS|FAIL|NORESULT|NOTRUN)\b' "$out.log" | tail -300

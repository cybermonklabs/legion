#!/bin/bash
set -u
git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "modelrebuild: the change does not apply"; exit 3; }
echo "modelrebuild: applied $(git diff --stat | tail -1)"
mkdir -p /work/mtools /work/out
bash .github/actions/install-model-tools/install.sh --java /work/mtools >/work/mtools.env || { echo "modelrebuild: tool install failed"; exit 4; }
set -a; . /work/mtools.env; set +a
export PATH="$(dirname "$QUINT"):$JAVA_HOME/bin:$PATH"
echo "modelrebuild: nproc $(nproc)"
go -C tools build -o /work/models ./models/cmd/models || exit 5
echo "=== validate"; /work/models validate; echo "=== exit validate $?"
s=$(date +%s)
echo "=== traces"
go -C packages/envoy test -count=1 -run '^TestEachOutcomeTraceDecodes$' -v ./modelreplay/deliverypromise >/work/out/traces.log 2>&1
rc=$?
grep -E '^(=== RUN|\s*--- |ok |FAIL|panic)|settled with|stopped at' /work/out/traces.log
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
  else . end)' tests/models/manifest.json >/work/manifest.json && cp /work/manifest.json tests/models/manifest.json
echo "=== validate extras"; /work/models validate; echo "=== exit validate extras $?"
for id in delivery-promise delivery-promise-restore-streams-direct-unregistered delivery-promise-restore-streams-direct-registered delivery-promise-restore-streams-topic delivery-promise-restore-fanout delivery-promise-notifications-restore-direct delivery-promise-notifications-restore-topic delivery-promise-notifications-restore-authority delivery-promise-restart-restore-direct-kept delivery-promise-restart-restore-direct-older-unregistered delivery-promise-restart-restore-direct-older-registered-copy-lost delivery-promise-restart-restore-direct-older-registered-copy-kept-k0 delivery-promise-restart-restore-direct-older-registered-copy-kept-k1 delivery-promise-restart-restore-direct-older-registered-copy-kept-k2-up delivery-promise-restart-restore-topic-kept delivery-promise-restart-restore-topic-older-copy-lost delivery-promise-restart-restore-topic-older-copy-kept-k0 delivery-promise-restart-restore-topic-older-copy-kept-k1-up delivery-promise-restart-fanout-restore-direct delivery-promise-restart-fanout-restore-topic; do
  leg=""
  [ "$id" = delivery-promise ] && leg="--leg quint"
  s=$(date +%s)
  echo "=== run $id"
  MODELS_JAVA=1 LEGION_TEST_PG_DSN= DISPATCH_TEST_DATABASE_URL= /work/models run "$id" $leg --depth ci --jobs $(/work/models cpus) --report /work/out/$id.jsonl --summary /work/out/$id.md
  echo "=== exit $id $? $(( $(date +%s) - s ))s"
done

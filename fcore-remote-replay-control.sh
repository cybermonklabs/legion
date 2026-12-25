#!/bin/bash
# fcore-remote-replay-control.sh <workspace> <out-prefix>
# One builds Job on BASE with the workspace's changes applied: the model tools installed, the
# replay arm tests, then the applied-revision-before-every-partition control applied and the
# confirmation test run under it.
set -u
base=${BASE:-e0f6bc98337d2aff35f6c8770adf30e2af44cae9}
ws=$1
out=$2
jj -R "$ws" diff --git --from "$base" --to "${TO:-@}" >"$out.diff" 2>"$out.jjerr" || { echo "fcore-remote: jj diff failed: $(cat "$out.jjerr")" >&2; exit 2; }
if [ "${BASE_ONLY:-}" = 1 ]; then
	: >"$out.diff"
fi
runner=$(mktemp "$TMPDIR/fcrr.XXXXXX.sh")
cat >"$runner" <<'EOF'
#!/bin/bash
set -u
if [ -s "$RT_INPUTS/change.diff" ]; then
	git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "fcore-remote: the change does not apply"; exit 3; }
fi
echo "fcore-remote: applied $(git diff --stat | tail -1)"
W=$(mktemp -d)
mkdir -p $W/mtools
bash .github/actions/install-model-tools/install.sh --java $W/mtools >$W/mtools.env || { echo "fcore-remote: tool install failed"; exit 4; }
set -a; . $W/mtools.env; set +a
export PATH="$(dirname "$QUINT"):$JAVA_HOME/bin:$PATH"
echo "=== replay"
go -C packages/envoy test -tags natslive -count=1 -timeout 3000s -v -run '^(TestEveryModelActionHasAReplayRow|TestTheScanArmAgreesWithTheDeliveryPromiseModel|TestTheRouterArmAgreesWithTheDeliveryPromiseModel)$' ./internal/fanout/replay/
echo "=== exit replay $?"
if [ ! -s "$RT_INPUTS/change.diff" ]; then
	echo "fcore-remote: base alone, no control run"
	exit 0
fi
git apply --whitespace=nowarn packages/envoy/internal/fanout/controls/applied-revision-before-every-partition.patch || { echo "fcore-remote: the control does not apply"; exit 5; }
echo "=== control applied-revision-before-every-partition"
go -C packages/envoy test -tags natslive -count=1 -timeout 600s -v -run '^(TestAConfirmationNamesARevisionOnlyAfterEveryPartitionDecidedASourceByALineAtOrAboveIt|TestTheAppliedRevisionWaitsForEveryPartitionAndNeverFalls)$' ./internal/fanout/store/
echo "=== exit control $?"
EOF
stage() {
	local f=$1 name=$2 sha obj gen
	sha=$(sha256sum "$f" | cut -c1-64)
	obj="legion/INFRA-8633/fcrr-$name-${sha:0:16}"
	timeout 1200 gcloud storage cp -q "$f" "gs://theorem-build-io/in/$obj" >/dev/null 2>&1 || return 1
	gen=$(timeout 600 gcloud storage objects describe "gs://theorem-build-io/in/$obj" --format='value(generation)') || return 1
	echo "$obj#$gen@$sha"
}
diffpin=$(stage "$out.diff" diff) || { echo "fcore-remote: staging the diff failed" >&2; exit 2; }
runpin=$(stage "$runner" run) || { echo "fcore-remote: staging the runner failed" >&2; exit 2; }
cp "$runner" "$out.runner"
rm -f "$runner"
bash "$LEGION_REMOTE_TEST" --ref "$base" --owner engineering --project infra-8633 \
	--class build-nosandbox-spot --cpus 7 --mem 12Gi --deadline 5400 \
	--out "$out.log" --input "change.diff=$diffpin" --input "run.sh=$runpin" \
	--sh 'bash "$RT_INPUTS/run.sh"' >"$out.launcher" 2>&1
echo $? >"$out.exit"
grep -E '^(=== |--- (FAIL|PASS)|ok |FAIL|panic:|fcore-remote:)|visibility_live_test' "$out.log" | tail -80

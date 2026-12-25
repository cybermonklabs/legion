#!/bin/bash
# remote-go-test.sh <workspace> <out-prefix> <go test arguments...>
# Runs `go -C packages/envoy test <go test arguments...>` in a builds Job on the pushed commit BASE
# with the workspace's own changes applied. <workspace> is a jj workspace whose working copy
# descends from BASE. Writes <out-prefix>.diff, <out-prefix>.log, <out-prefix>.launcher and
# <out-prefix>.exit, and prints the test lines of the log. Blocks until the Job ends.
set -u
base=${BASE:-e0f6bc98337d2aff35f6c8770adf30e2af44cae9}
ws=$1
out=$2
shift 2
[ -d "$ws/.jj" ] || { echo "remote-go-test: $ws is no jj workspace" >&2; exit 2; }
[ $# -gt 0 ] || { echo "remote-go-test: name the go test arguments" >&2; exit 2; }
jj -R "$ws" diff --git --from "$base" >"$out.diff" 2>"$out.jjerr" || { echo "remote-go-test: jj diff failed: $(cat "$out.jjerr")" >&2; exit 2; }
args=$(printf '%q ' "$@")
runner=$(mktemp "$TMPDIR/rgt.XXXXXX.sh")
cat >"$runner" <<EOF
#!/bin/bash
set -u
if [ -s "\$RT_INPUTS/change.diff" ]; then
	git apply --whitespace=nowarn "\$RT_INPUTS/change.diff" || { echo "remote-go-test: the change does not apply at \$(git rev-parse HEAD)"; exit 3; }
fi
echo "remote-go-test: applied \$(git diff --stat | tail -1)"
cd packages/envoy && go test $args
EOF
stage() {
	local f=$1 name=$2 sha obj gen
	sha=$(sha256sum "$f" | cut -c1-64)
	obj="legion/INFRA-8633/rgt-$name-${sha:0:16}"
	timeout 1200 gcloud storage cp -q "$f" "gs://theorem-build-io/in/$obj" >/dev/null 2>&1 || return 1
	gen=$(timeout 600 gcloud storage objects describe "gs://theorem-build-io/in/$obj" --format='value(generation)') || return 1
	echo "$obj#$gen@$sha"
}
diffpin=$(stage "$out.diff" diff) || { echo "remote-go-test: staging the diff failed" >&2; exit 2; }
runpin=$(stage "$runner" run) || { echo "remote-go-test: staging the runner failed" >&2; exit 2; }
rm -f "$runner"
bash "$LEGION_REMOTE_TEST" --ref "$base" --owner engineering --project infra-8633 \
	--class build-nosandbox-spot --cpus 7 --mem 12Gi --deadline 5400 \
	--out "$out.log" --input "change.diff=$diffpin" --input "run.sh=$runpin" \
	--sh 'bash "$RT_INPUTS/run.sh"' >"$out.launcher" 2>&1
echo $? >"$out.exit"
grep -E '^(--- (FAIL|PASS)|ok |FAIL|panic:|remote-go-test:)' "$out.log" | tail -40

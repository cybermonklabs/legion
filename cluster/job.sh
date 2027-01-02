#!/usr/bin/env bash
# usage: job.sh <name> <base commit> <patch file> [<setting>=<value> ...]: one cluster job that proves base + patch. Answer: runs/<name>/job.log
set -euo pipefail; cd "$(dirname "$0")"; name=$1 base=$2 patch=$3; shift 3; out=$PWD/runs/$name; mkdir -p "$out" tmp; export TMPDIR=$PWD/tmp
cp "$patch" "$out/patch"; : >"$out/settings"; for s; do printf '%s=%q\n' "${s%%=*}" "${s#*=}" >>"$out/settings"; done
inputs=()
token=$(timeout 200 gcloud auth print-access-token 2>/dev/null)
for f in patch settings; do
  sum=$(sha256sum "$out/$f" | cut -d' ' -f1); object=legion/infra-10582/project-calls/$(date -u +%Y%m%dT%H%M%SZ)-$$-$f-${sum:0:12}
  answer=$(printf 'header = "Authorization: Bearer %s"\n' "$token" | curl -sS --fail --retry 3 --max-time 120 -K - -X POST -H 'Content-Type: application/octet-stream' --data-binary @"$out/$f" "https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&name=in%2F${object//\//%2F}")
  generation=$(python3 -I -c 'import json,sys; print(json.load(sys.stdin)["generation"])' <<<"$answer"); inputs+=(--input "$f=$object#$generation@$sum")
  echo "uploaded $f"
done
unset token
export LEGION_REMOTE_TEST_SRC_BUNDLE=off
code=0; "$LEGION_REMOTE_TEST" --ref "$base" --class "${CLASS:-build-nosandbox}" --cpus "${CPUS:-24}" --cpu-request "${CPU_REQUEST:-12}" --mem "${MEM:-48Gi}" --work-disk "${DISK:-200Gi}" "${inputs[@]}" --artifacts /work/out \
  --title "${TITLE:-INFRA-10582 project calls: $name}" --out "$out/job.log" --sh "$(cat "${BODY:-body-check.sh}")" >"$out/runner.log" 2>&1 || code=$?
echo "exit $code, $out/job.log"; grep -a '^== ' "$out/job.log" | tail -25

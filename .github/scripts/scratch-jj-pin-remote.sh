#!/usr/bin/env bash
# Scratch only, never merged: stage @jj_pin_base at <base> as ci.yaml's ci job does, with the
# LEGION_BASE_KIND it passes (pull-request or merged-range), and run //:jj_pin_attestation and a
# block-network probe with --config=ci, each test's processes in a network namespace of their own
# with no interface up (--run_under "unshare -rn"), since the pod registers no linux-sandbox. That
# --run_under takes the place of CI's //bazel/sh:test_path_ci.
set -uo pipefail
base=${1:?usage: scratch-jj-pin-remote.sh <base commit> <pull-request|merged-range>}
kind=${2?usage: scratch-jj-pin-remote.sh <base commit> <pull-request|merged-range>}

unshare=$(command -v unshare) || { echo "scratch: no unshare here"; exit 3; }
if "$unshare" -rn true; then
  echo "scratch: $unshare -rn works here"
else
  echo "scratch: $unshare -rn does not work here, so no test can be run offline"
  exit 3
fi

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
bin=$(mktemp -d)
ci_tools_fetch bazel "$bin/bazel" || exit 3
chmod 755 "$bin/bazel"
export PATH=$bin:$PATH

if ! git cat-file -e "$base^{commit}" 2>/dev/null; then
  git fetch -q --filter=blob:none --depth=1 origin "$base" || exit 3
fi
echo "scratch: base $base, LEGION_BASE_KIND '$kind': jj rows and trusted root as staged:"
snapshots=$(mktemp -d)/change-base
python3 bazel/stage-change-base.py --fetch-missing-blobs --repository jj_pin_base "$base" "$snapshots" || exit 3
tar -tvf "$snapshots/jj_pin_base.tar"
tar -xOf "$snapshots/jj_pin_base.tar" files/.github/ci-tools.yaml | grep -A2 -- '^  - name: jj'
echo "scratch: head jj rows:"
grep -A2 -- '^  - name: jj' .github/ci-tools.yaml
ls -la .github/ci-tools-attestations/

log=$(mktemp -d)
status=0
bazel test --config=ci --nocache_test_results --test_output=all \
  --spawn_strategy=worker,processwrapper-sandbox,local \
  "--run_under=$unshare -rn" \
  "--repo_env=LEGION_BASE_SHA=$base" "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots" \
  "--repo_env=LEGION_BASE_KIND=$kind" \
  "--execution_log_json_file=$log/exec.json" \
  //:jj_pin_attestation //:scratch_network_probe || status=$?
echo "scratch: bazel test exited $status"
python3 - "$log/exec.json" <<'PY'
import json
import sys

text = open(sys.argv[1]).read()
decoder = json.JSONDecoder()
i = 0
while i < len(text):
    while i < len(text) and text[i].isspace():
        i += 1
    if i >= len(text):
        break
    spawn, i = decoder.raw_decode(text, i)
    if spawn.get("mnemonic") == "TestRunner":
        print("scratch: TestRunner spawn", spawn.get("targetLabel"), "runner", spawn.get("runner"),
              "cacheHit", spawn.get("cacheHit"), "exitCode", spawn.get("exitCode"),
              "args", " ".join(spawn.get("commandArgs") or [])[:400])
PY
echo "scratch: control: the probe again, without the network namespace"
control=0
bazel test --config=ci --nocache_test_results --test_output=all \
  --spawn_strategy=worker,processwrapper-sandbox,local //:scratch_network_probe || control=$?
echo "scratch: control bazel test exited $control"
bazel shutdown
exit "$status"

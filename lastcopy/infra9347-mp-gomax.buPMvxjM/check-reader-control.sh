#!/usr/bin/env bash
set -euo pipefail
root=/work/.tmp/infra9347-mp-gomax.buPMvxjM
source=/work/infra9347/phase3/arm-runs/multiprocess-cut/head-25042bf0-2/dispatch-mp-25042bf0-2
scratch=$(mktemp -d "$root/control.XXXXXXXX")
mkdir "$scratch/default"
ln -s "$source/bep.json" "$scratch/default/bep.json"
ln -s "$source/bazel-test.exit" "$scratch/default/bazel-test.exit"
ln -s "$source/testlogs/packages/envoy/cmd/dispatch/dispatch_multiprocess_test/shard_6_of_16" "$scratch/default/shard_6_of_16"
python3 -B - "$root/read-gomax-pair.py" "$scratch" <<'PY'
import runpy
from pathlib import Path
import sys
reader = runpy.run_path(sys.argv[1])
try:
    reader['read_arm'](Path(sys.argv[2]), 'default')
except ValueError as error:
    assert 'missing or added stale body phases' in str(error), str(error)
    print(f'Rejected a completed real arm without the required phase instrumentation: {error}')
else:
    raise SystemExit('accepted a real arm without phase instrumentation')
PY

#!/usr/bin/env bash
root=${1:?usage: bash parent-regressions.sh WORKSPACE}
evidence=$(dirname "$(realpath "$0")")
parent=/legion/scratch/tmp/m-hold-parent-red.3w1hZM
export QUINT_HOME=/legion/scratch/tmp/legion-models-tools/quint-home
quint=/legion/scratch/tmp/legion-models-tools/quint-0.35.0/quint
cd "$root" || exit 1
sha256sum "$parent/late-end.qnt" "$parent/refill.qnt" | tee "$evidence/parent-tests-before.sha256"
cp "$root/packages/daemon/internal/wakepace/holdmodel/protocol.qnt" "$parent/protocol.qnt" || exit 1
"$quint" test "$parent/late-end.qnt" --main=late_end --backend=rust --seed=0x626605 --max-samples=1 --verbosity=3 2>&1 | tee "$evidence/parent-late-end.log"
status=${PIPESTATUS[0]}
if [ "$status" -ne 0 ]; then exit "$status"; fi
"$quint" test "$parent/refill.qnt" --main=refill --backend=rust --seed=0x626605 --max-samples=1 --verbosity=3 2>&1 | tee "$evidence/parent-refill.log"
status=${PIPESTATUS[0]}
if [ "$status" -ne 0 ]; then exit "$status"; fi
sha256sum "$parent/late-end.qnt" "$parent/refill.qnt" | tee "$evidence/parent-tests-after.sha256"
diff "$evidence/parent-tests-before.sha256" "$evidence/parent-tests-after.sha256"

#!/usr/bin/env bash
# run.sh N SHA [--test-arg=X ...] [--sh=COMMAND] LABEL...: one remote run; log in runs/run-N.log, its last lines on stdout
n=$1 sha=$2; shift 2; args=()
for a; do case $a in --test-arg=*) args+=(--test-arg "${a#--test-arg=}") ;; --sh=*) args+=(--sh "${a#--sh=}") ;; *) args+=(--bazel "$a") ;; esac; done
cd /legion/scratch/tmp/impl/judge-prog/runs || exit 2
LEGION_REMOTE_TEST_OWN_ACCOUNT=1 "$LEGION_REMOTE_TEST" --ref "$sha" --class build-nosandbox-spot --cpus 16 --mem 64Gi \
  --work-disk 80Gi --test-disk 12Gi --sandbox-mem 12Gi --title "INFRA-9351 part 6: ${TITLE:-envoy-login as the judge}" \
  --out "$PWD/run-$n.log" "${args[@]}" >"run-$n.console" 2>&1
echo "run $n exit $?"; grep -ho '2027[0-9]*T[0-9]*Z-[0-9a-f]*-[0-9a-f]*' "run-$n.console" "run-$n.log" | sort -u | head -3
grep -E '(PASSED|FAILED|TIMEOUT|FLAKY|NO STATUS|Executed) ?|^--- FAIL|^    --- FAIL|\.go:[0-9]+:[0-9]+: |LEGION_REMOTE_TEST_EXIT' "run-$n.log" | sort -u | cut -c1-260 | head -${LINES_MAX:-60}

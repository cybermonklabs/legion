#!/usr/bin/env bash
# run.sh N SHA [--test-arg=X ...] LABEL...
n=$1 sha=$2
shift 2
args=()
for a; do
  case $a in
  --test-arg=*) args+=(--test-arg "${a#--test-arg=}") ;;
  *) args+=(--bazel "$a") ;;
  esac
done
cd /legion/scratch/tmp/impl/login-answer || exit 2
LEGION_REMOTE_TEST_OWN_ACCOUNT=1 "$LEGION_REMOTE_TEST" --ref "$sha" --class build-nosandbox-spot --cpus 16 --mem 64Gi \
  --work-disk 80Gi --test-disk 12Gi --sandbox-mem 12Gi --title "INFRA-9351: ${TITLE:-what both programs need at their start}" \
  --out "$PWD/run-$n.log" "${args[@]}" >"$PWD/run-$n.console" 2>&1
echo "run $n exit $?"

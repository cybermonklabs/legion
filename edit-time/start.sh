#!/usr/bin/env bash
# start.sh <full commit> quiet|typing <log>: the timed rows of c-edit-time. Exit 4 is the wrong processor, and then the Job starts again.
# RUNNER is the remote-test runner and PROJECT its project. --request-limits with --artifacts keeps the Job on one cluster in some runners; no option asks for the processor.
set -u
here=$(cd "$(dirname "$0")" && pwd) commit=$1 half=$2 log=$3
pack=$(tar -cz -C "$here" typing.py run.sh | base64 -w0)
case $half in
quiet) work='bash packages/envoy/scripts/edit-time.sh 8481C table,blocks 3 change' ;;
typing) work="d=\$(mktemp -d) && echo $pack | base64 -d | tar -xz -C \$d && bash \$d/run.sh \$d" ;;
*) echo "quiet or typing" >&2; exit 64 ;;
esac
for n in 1 2 3 4 5 6 7 8 9 10; do
  "${RUNNER:?}" --ref "$commit" --project "${PROJECT:?}" --class build-nosandbox --request-limits --cpus 9 --mem 24Gi \
    --postgres-cpus 4 --postgres-mem 10Gi --postgres-data-disk 20Gi --postgres-setting fsync=on --postgres-setting synchronous_commit=on \
    --deadline 5400 --artifacts /work/out --out "$log-$n.log" \
    --sh "grep -q 8481C /proc/cpuinfo || { grep -m1 'model name' /proc/cpuinfo; exit 4; }; mkdir -p /work/out; $work"
  code=$?; echo "TRY $n ended $code"; [[ $code == 4 ]] || exit $code
done
exit 4

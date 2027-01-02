#!/bin/bash
"$LEGION_REMOTE_TEST" --ref "$1" --omp --cpus 8 --cpu-request 4 --mem 24Gi --work-disk 64Gi --class build-nosandbox-spot --artifacts /work/out/live --deadline 5400 --sh "$(cat $TMPDIR/bin/one.sh)" --out "$TMPDIR/$2.log" > "$TMPDIR/$2.out" 2>&1
echo "exit $?"; grep -oE "gs://[^ ,]*artifacts.tar.gz" "$TMPDIR/$2.out" | head -1; sed -n '/^RESULT/,$p' "$TMPDIR/$2.log" | cut -c1-500 | head -70

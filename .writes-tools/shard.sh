# shard.sh <name> <sha> <title> <label>...
n=$1; s=$2; t=$3; shift 3; L=""; for l in "$@"; do L="$L --bazel //packages/dispatch:e2e_full_shard_$l"; done
"$LEGION_REMOTE_TEST" --ref $s $L --work-disk 160Gi --tail 400 --out $TMPDIR/remote/$n.log --title "INFRA-10574 writes: $t" > $TMPDIR/remote/$n.out 2>&1; echo "$n exit $?"
A=$(grep -oE "gs://[^ ,]+artifacts.tar.gz" $TMPDIR/remote/$n.log | tail -1); mkdir -p $TMPDIR/remote/$n && cd $TMPDIR/remote/$n && gcloud storage cp -q "$A" . >/dev/null 2>&1 && tar -xzf artifacts.tar.gz --no-same-owner
for f in $(find . -name test.log | sort); do g=$(basename $(dirname $f)); sed 's/\x1b\[[0-9;]*m//g' $f | grep -E "^\s+[0-9]+ (passed|failed|flaky|skipped|did not run)|^\s+[0-9]+\) \[" | sort -u | sed "s/^ */$g: /" | cut -c1-280; done

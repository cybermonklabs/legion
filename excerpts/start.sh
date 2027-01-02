#!/usr/bin/env bash
S=/legion/scratch/tmp/bc; H=$(cat $S/$1); T=$(gzip -9c $S/excerpts/excerpts_timed_test.go | base64 -w0); R=$(gzip -9c $S/excerpts/job.sh | base64 -w0)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: the excerpts' write at ${H:0:8}" --out $S/jobs/$2.log \
	--request-limits --cpus 8 --mem 32Gi --work-disk 60Gi --postgres-cpus 6 --postgres-mem 8Gi --postgres-data-disk 40Gi --deadline 7200 \
	--sh "export TEST=$T; echo $R | base64 -d | gzip -d > /tmp/q.sh; bash /tmp/q.sh" > $S/jobs/$2.err 2>&1

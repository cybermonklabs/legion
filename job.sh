#!/usr/bin/env bash
# job.sh <name> <packages, space separated> [go test arguments...]: tests the newest scratch head in a Job.
set -u
name=$1 pkgs=$2; shift 2
args=''; for a in "$@"; do args+=" $(printf %q "$a")"; done
f=$(base64 -w0 /legion/scratch/tmp/bc/jobfilter.py)
ref=${REF:-$(cat /legion/scratch/tmp/bc/base)}
get="git fetch -q --depth 1 https://github.com/cybermonklabs/legion refs/heads/scratch/infra-7364-bc-1 && git checkout -q FETCH_HEAD"
[[ -z ${REF-} ]] || get=true
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref "$ref" --out "/legion/scratch/tmp/bc/jobs/$name.log" "${EXTRA[@]+"${EXTRA[@]}"}" --sh "$get; echo HEAD \$(git rev-parse HEAD); echo $f | base64 -d > /tmp/filter.py; cd packages/envoy; rc=0; for p in $pkgs; do go vet -tags testhooks ./internal/dispatch/\$p || rc=1; go test -json -count=1 -tags testhooks -timeout 90m$args ./internal/dispatch/\$p > /tmp/\${p//\\//-}.json 2>&1 || rc=1; python3 /tmp/filter.py /tmp/\${p//\\//-}.json; done; exit \$rc"

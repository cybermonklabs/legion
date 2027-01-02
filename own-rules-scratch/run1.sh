#!/usr/bin/env bash
set -uo pipefail
root=$PWD
mkdir -p /work/res
export GOFLAGS=-buildvcs=false
(cd own-rules-scratch/callers && GOWORK=off go get golang.org/x/tools/go/packages@v0.54.0 && GOWORK=off go mod tidy && GOWORK=off go build -o /work/res/callersbin .) || exit 1

cd "$root"
git grep -lE '"github.com/sjawhar/envoy/internal/dispatch/pmdoc"' -- '*.go' | xargs -n1 dirname | sort -u > /work/res/dirs.txt
wc -l /work/res/dirs.txt
mapfile -t dirs < <(sed 's#^#./#' /work/res/dirs.txt)
/work/res/callersbin testhooks "${dirs[@]}" > /work/res/callers-hooks.json 2> /work/res/callers-hooks.err
/work/res/callersbin none "${dirs[@]}" > /work/res/callers-plain.json 2> /work/res/callers-plain.err
tail -3 /work/res/callers-*.err
ls -la /work/res

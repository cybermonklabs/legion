#!/usr/bin/env bash
set -uo pipefail
root=$PWD
mkdir -p /work/res
export GOFLAGS=-buildvcs=false
(cd own-rules-scratch/tool && GOWORK=off go build -o /work/antool .) || exit 1
(cd own-rules-scratch/callers && GOWORK=off go get golang.org/x/tools/go/packages@v0.54.0 && GOWORK=off go mod tidy && GOWORK=off go build -o /work/callers .) || exit 1
cd packages/envoy
go list -export -e -deps -test -tags testhooks,capped20000,corpus,drawn40 -f '{{if .Export}}{{.ImportPath}} {{.Export}}{{end}}' ./internal/dispatch/pmdoc > /work/exp.txt
wc -l /work/exp.txt
/work/antool uses internal/dispatch/pmdoc /work/exp.txt testhooks,capped20000,corpus,drawn40 > /work/res/uses.json 2> /work/res/uses.err
tail -5 /work/res/uses.err
cd "$root"
git grep -lE '"github.com/sjawhar/envoy/internal/dispatch/pmdoc"' -- '*.go' | xargs -n1 dirname | sort -u > /work/res/dirs.txt
wc -l /work/res/dirs.txt
mapfile -t dirs < <(sed 's#^#./#' /work/res/dirs.txt)
/work/callers testhooks "${dirs[@]}" > /work/res/callers-hooks.json 2> /work/res/callers-hooks.err
/work/callers none "${dirs[@]}" > /work/res/callers-plain.json 2> /work/res/callers-plain.err
tail -3 /work/res/callers-*.err
ls -la /work/res

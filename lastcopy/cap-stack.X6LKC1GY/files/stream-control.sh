#!/usr/bin/env bash
set -euo pipefail
worktree=$1
variant=$2
kind=$3
root=/work/.tmp/cap-stack.X6LKC1GY
out=$(mktemp -d "$root/native.XXXXXXXX")
export GOTOOLCHAIN=local GOWORK=off GOTMPDIR=$root/gotmp
printf 'run inputs: legion=%s converter=%s artifact=%s scenario=%s\n' "$(git -C "$worktree" rev-parse HEAD)" "$variant" "$out" "$kind"
mkdir -p "$out/envoy" "$out/runfiles" "$out/records"
git -C "$worktree" archive HEAD packages/envoy/testwait | tar -x -C "$out/envoy" --strip-components=2
(cd "$out/envoy" && go mod init github.com/sjawhar/envoy)
(cd "$worktree/bazel/casecap" && env GO111MODULE=off go build -o "$out/runfiles/check" .)
wrapper=$worktree/bazel/go/wrapper.sh
run_wrapper() {
  local label=$1 expected=$2 message=$3 actual=0
  shift 3
  env TEST_TMPDIR="$out" TEST_UNDECLARED_OUTPUTS_DIR="$out/records" XML_OUTPUT_FILE="$out/records/test.xml" \
    LEGION_CASE_CAP_TARGET="$label" LEGION_CASE_CAPS="${caps:-default}" LEGION_CASE_CAP_CHECK=check \
    LEGION_GO_CASE_RUNFILES="$out/runfiles" LEGION_GO_CASE_ADAPTER="${adapter:-}" \
    bash "$wrapper" "$@" > "$out/wrapper.log" 2>&1 || actual=$?
  printf 'wrapper expected exit %s, got %s\n' "$expected" "$actual"
  if [[ -n $message ]]; then grep -F -- "$message" "$out/wrapper.log"; fi
  if [[ $actual != "$expected" ]]; then cat "$out/wrapper.log"; return 1; fi
  shopt -s nullglob
  local records=("$out"/records/casecap/go-*.jsonl)
  if [[ ${#records[@]} != 1 ]]; then printf 'UNKNOWN: expected one record, found %s\n' "${#records[@]}"; return 1; fi
  jq -c . "${records[0]}"
  if [[ $expected != 2 ]]; then jq -es 'last == {complete:true} and any(.[]; .status == "pass")' "${records[0]}"; fi
}
if [[ $kind == reexec ]]; then
  expected=$4
  message=${5:-}
  (cd "$variant/go/tools/builders" &&
    go build -ldflags '-X main.rulesGoStdlibPrefix=@io_bazel_rules_go//stdlib:' -o "$out/builder" {ar,asm,baseline_coverage,builder,buildid,buildinfo,cc,cgo2,codesign,compilepkg,constants,cover,edit,embedcfg,env,filter,filter_buildid,flags,generate_nogo_main,generate_test_main,importcfg,link,nogo,nogo_validation,preprofile,read,replicate,stdlib,stdliblist,path}.go)
  mkdir -p "$out/fx/reexec"
  cp "$worktree/bazel/go/testdata/wrapped/case_cap_test.go" "$out/fx/reexec/reexec.go"
  (
    cd "$out/fx"
    go mod init fx
    go mod edit -require=github.com/bazelbuild/rules_go@v0.65.0 -replace=github.com/bazelbuild/rules_go="$variant" \
      -require=github.com/sjawhar/envoy@v0.0.0 -replace=github.com/sjawhar/envoy="$out/envoy"
    "$out/builder" gentestmain -sdk "$(go env GOROOT)" -output "$out/fx/main.go" -pkgname fx/reexec -import l=fx/reexec -src l="$out/fx/reexec/reexec.go"
    imports=$(go list -mod=mod -e -f '{{join .Imports " "}}' main.go)
    go list -mod=mod -export -deps -f '{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}' ./reexec $imports > "$out/fx/importcfg"
    go tool compile -p main -importcfg "$out/fx/importcfg" -o main.a main.go
    go tool link -importcfg "$out/fx/importcfg" -o "$out/reexec.test" main.a
  )
  run_wrapper //bazel/go/testdata/wrapped:case_cap_stream_test "$expected" "$message" "$out/reexec.test"
  if [[ $expected == 0 ]]; then
    env TEST_UNDECLARED_OUTPUTS_DIR="$out/records" XML_OUTPUT_FILE="$out/records/test.xml" bash "$worktree/bazel/go/testdata/wrapped/case-cap-check.sh"
    printf 'Stock stream names, skip, footer and XML all checked.\n'
  fi
fi

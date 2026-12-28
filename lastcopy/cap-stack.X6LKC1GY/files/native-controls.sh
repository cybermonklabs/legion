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
  cp "$worktree/bazel/go/testdata/case_cap_reexec_test.go" "$out/fx/reexec/reexec.go"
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
  run_wrapper //bazel/go:case_cap_reexec_test "$expected" "$message" "$out/reexec.test"
  if [[ $expected == 0 ]]; then
    jq -es '[.[] | select(has("case")) | {case, status}] | sort_by(.case) == [{case:"TestHelperBody",status:"skip"},{case:"TestHelperSharesTheRunsOutput",status:"pass"},{case:"TestRunsInTheReexecutedCopy",status:"pass"}]' "$out"/records/casecap/go-*.jsonl
  fi
elif [[ $kind == clock ]]; then
  expected=$4
  (cd "$variant" && go build -o "$out/runfiles/caprunner" ./go/tools/bzltestutil/caprunner)
  mkdir -p "$out/fx" "$out/src/_main/bazel/go"
  cp "$worktree/bazel/go/testdata/wrapped/case_cap_clock_test.go" "$out/fx/"
  (cd "$out/fx" && go mod init fx && go mod edit -require=github.com/sjawhar/envoy@v0.0.0 -replace=github.com/sjawhar/envoy="$out/envoy" && go test -c -tags casecap_clock -o "$out/src/inner" .)
  ln -s "$wrapper" "$out/src/_main/bazel/go/wrapper.sh"
  ln -s "$out/runfiles/check" "$out/src/check"
  mkdir -p "$out/testtmp"
  actual=0
  env TEST_SRCDIR="$out/src" TEST_TARGET=//bazel/go/testdata/wrapped:case_cap_clock_test TEST_TMPDIR="$out/testtmp" \
    LEGION_GO_CASE_ADAPTER=../../runfiles/caprunner \
    bash "$worktree/bazel/go/testdata/wrapped/case-cap-clock.test.sh" inner check > "$out/clock.log" 2>&1 || actual=$?
  cat "$out/clock.log"
  printf 'clock harness expected exit %s, got %s\n' "$expected" "$actual"
  [[ "$actual" == "$expected" ]]
  shopt -s nullglob
  records=("$out"/testtmp/go-clock.*/2/casecap/go-*.jsonl)
  [[ ${#records[@]} == 1 ]] || { echo 'UNKNOWN: no unique completed case record'; exit 1; }
  jq -c . "${records[0]}"
  jq -es 'last == {complete:true} and any(.[]; .case == "TestCaseCapLiveClock" and .status == "pass")' "${records[0]}"
  if [[ $expected != 0 ]]; then grep -F '["TestCaseCapSlotWait"] took ' "$out/clock.log"; fi
elif [[ $kind == union || $kind == gap ]]; then
  expected=$4
  scenario=$5
  (cd "$variant" && go build -o "$out/runfiles/caprunner" ./go/tools/bzltestutil/caprunner)
  adapter=caprunner
  mkdir -p "$out/fx"
  case $kind in
    union)
      cp /work/infra9347/reviews/rev13417-3d98dc47/q/queue_test.go "$out/fx/"
      (cd "$out/fx" && env GO111MODULE=off go test -c -o "$out/probe.test" .)
      case "$scenario" in
        busy) caps=caps.tsv; printf '["TestCase"]\t1\n' > "$out/runfiles/$caps"; export BUSY=1s; args=(-test.parallel 2);;
        idle) caps=caps.tsv; printf '["TestCase"]\t1\n' > "$out/runfiles/$caps"; args=(-test.parallel 2);;
        own62) export LEAF=31s LEAVES=2; args=(-test.parallel 1 -test.run '^TestCase$');;
      esac
      label=//q:q_test; case_name=TestCase;;
    gap)
      cp /work/infra9347/reviews/rev13379-31010bc9/gap-probe/gap_test.go "$out/fx/"
      (cd "$out/fx" && go mod init fx && go mod edit -require=github.com/sjawhar/envoy@v0.0.0 -replace=github.com/sjawhar/envoy="$out/envoy" && go test -c -o "$out/probe.test" .)
      case "$scenario" in
        nested) case_name=TestWaitThenParallelChild; caps=caps.tsv; printf '["TestWaitThenParallelChild"]\t1\n' > "$out/runfiles/$caps";;
        own61) case_name=TestOwnWorkAfterAWait; export WAIT_MS=5000 OWN_MS=61000;;
        wait65) case_name=TestOwnWorkAfterAWait; export WAIT_MS=10000 OWN_MS=55000;;
      esac
      args=(-test.parallel 8 -test.run "^$case_name$"); label=//fx:probe;;
  esac
  message=''
  if [[ $expected == 1 ]]; then message="[\"$case_name\"] took "; fi
  run_wrapper "$label" "$expected" "$message" "$out/probe.test" "${args[@]}"
  jq -es --arg case_name "$case_name" 'any(.[]; .case == $case_name and .status == "pass")' "$out"/records/casecap/go-*.jsonl
  if [[ $kind == gap && $scenario == nested && $expected == 0 ]]; then
    jq -es 'any(.[]; .case == "TestWaitThenParallelChild" and .wait > 1 and .seconds - .wait < 1)' "$out"/records/casecap/go-*.jsonl
  fi
else
  exit 2
fi

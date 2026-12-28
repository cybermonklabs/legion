#!/usr/bin/env bash
set -euo pipefail
root=/work/.tmp/tester-13417.6eBC1NYI
prior=/work/infra9347/reviews/rev13417-3d98dc47
src="$root/src"
export GOTOOLCHAIN=local GOWORK=off GOTMPDIR="$root/gotmp"
mode=$1
if [[ $mode == framing ]]; then
    run="$root/framing.onLpq4D8"
    test -d "$run/runfiles" && test -x "$run/runfiles/check"
else
    run=$(mktemp -d "$root/$mode.XXXXXXXX")
    mkdir "$run/runfiles"
    (cd "$src/bazel/casecap" && env GO111MODULE=off go build -o "$run/runfiles/check" check.go)
fi
printf '%s evidence: %s\n' "$mode" "$run"

wrapper() {
    local scenario=$1 expected=$2 signature=$3 target=$4 caps=$5 adapter=$6
    shift 6
    local out="$run/$scenario" actual=0
    mkdir "$out"
    env -u LEGION_DEADLINE_END -u TEST_TIMEOUT -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX \
        TEST_TMPDIR="$out" TEST_UNDECLARED_OUTPUTS_DIR="$out" XML_OUTPUT_FILE="$out/test.xml" \
        LEGION_CASE_CAP_TARGET="$target" LEGION_CASE_CAPS="$caps" LEGION_CASE_CAP_CHECK=check \
        LEGION_GO_CASE_RUNFILES="$run/runfiles" LEGION_GO_CASE_ADAPTER="$adapter" \
        bash "$src/bazel/go/wrapper.sh" "$@" > "$out/wrapper.log" 2>&1 || actual=$?
    printf '%s: expected exit %s; actual %s\n' "$scenario" "$expected" "$actual"
    if [[ $actual != "$expected" ]]; then cat "$out/wrapper.log"; return 1; fi
    if [[ -n $signature ]]; then
        local text
        text=$(< "$out/wrapper.log")
        [[ $text == *"$signature"* ]] || { cat "$out/wrapper.log"; return 1; }
        printf 'Required diagnostic: %s\n' "$signature"
    fi
    shopt -s nullglob
    records=("$out"/casecap/go-*.jsonl)
    if [[ ${#records[@]} != 1 || ! -f ${records[0]} ]]; then
        printf 'UNKNOWN: expected one case report, found %s (%s)\n' "${#records[@]}" "$out"
        return 1
    fi
    if [[ $expected == 2 ]]; then
        if test -s "${records[0]}"; then
            jq -cs '. as $rows | {cases: ($rows | map(select(has("case"))) | length), complete: ($rows | any(.complete == true))}' "${records[0]}"
            jq -es 'all(.[]; .complete != true)' "${records[0]}"
        else
            printf 'UNKNOWN for case enumeration: no case rows; expected framing refusal observed separately\n'
        fi
    else
        if ! test -s "${records[0]}"; then printf 'UNKNOWN: report is empty (%s)\n' "$out"; return 1; fi
        jq -c . "${records[0]}"
        jq -es 'last == {complete:true} and length > 1' "${records[0]}"
    fi
}

if [[ $mode == overlap ]]; then
    previous="$root/union.9yCCa0qM"
    cp "$previous/runfiles/"{exact,caps.tsv} "$run/runfiles/"
    cp "$previous/queue.test" "$run/"
    export BUSY=0 LEAF=650ms LEAVES=2
    wrapper serialized-negative 1 'cap 1 s (' //q:q_test caps.tsv exact "$run/queue.test" -test.parallel 1 -test.run '^TestCase$'
    jq -es 'length == 2 and any(.[]; .case == "TestCase" and .status == "pass" and .seconds > 1.2)' "${records[0]}"
    wrapper overlapping-positive 0 '' //q:q_test caps.tsv exact "$run/queue.test" -test.parallel 2 -test.run '^TestCase$'
    jq -es 'length == 2 and any(.[]; .case == "TestCase" and .status == "pass" and .seconds > 0.55 and .seconds < 1)' "${records[0]}"
    exit
fi

if [[ $mode == union || $mode == own ]]; then
    cp "$prior/q/queue_test.go" "$run/queue_test.go"
    (cd "$run" && env GO111MODULE=off go test -c -o "$run/queue.test" .)
    printf '["TestCase"]\t1\n' > "$run/runfiles/caps.tsv"
    label=//q:q_test
    if [[ $mode == union ]]; then
        cp -a "$root/exact" "$run/plant"
        (cd "$run/plant" && git apply --check "$prior/plant-13417.diff" && git apply "$prior/plant-13417.diff" && go build -o "$run/runfiles/plant" ./go/tools/bzltestutil/caprunner)
        export BUSY=1s LEAF=50ms LEAVES=4
        wrapper union-negative 1 'cap 1 s (' "$label" caps.tsv plant "$run/queue.test" -test.parallel 2
        jq -es 'length == 6 and any(.[]; .case == "TestCase" and .status == "pass" and .seconds > 1)' "${records[0]}"
        (cd "$root/exact" && go build -o "$run/runfiles/exact" ./go/tools/bzltestutil/caprunner)
        wrapper union-positive 0 '' "$label" caps.tsv exact "$run/queue.test" -test.parallel 2
        jq -es 'length == 6 and any(.[]; .case == "TestCase" and .status == "pass" and .seconds < 1) and ([.[] | select((.case // "") | startswith("TestBusy")) | select(.status == "pass" and .seconds >= 0.8)] | length == 4)' "${records[0]}"
    else
        (cd "$root/exact" && go build -o "$run/runfiles/exact" ./go/tools/bzltestutil/caprunner)
        export BUSY=0 LEAF=31s LEAVES=2
        wrapper own-default-negative 1 'cap 60 s (default)' "$label" default exact "$run/queue.test" -test.parallel 1 -test.run '^TestCase$'
        jq -es 'length == 2 and any(.[]; .case == "TestCase" and .status == "pass" and .seconds > 60)' "${records[0]}"
    fi
    exit
fi

if [[ $mode != framing ]]; then exit 2; fi
make_binary() {
    local variant=$1 fixture=$2 build="$run/build-$1-$2" input pkg
    local rules="$root/$variant" builder="$run/$variant-builder/builder"
    if [[ $variant == framing-unset || $variant == framing-end ]]; then rules="$run/$variant"; fi
    if [[ $fixture == reexec ]]; then
        input="$src/bazel/go/testdata/case_cap_reexec_test.go"
    else
        input="$src/bazel/go/testdata/wrapped/case_cap_test.go"
    fi
    pkg="fx/$fixture"
    mkdir -p "$build/$fixture" "$run/$variant-builder"
    cp "$input" "$build/$fixture/fixture.go"
    if [[ ! -x $builder ]]; then
        cp "$run/builder-$variant" "$builder"
    fi
    (
        cd "$build"
        if [[ ! -f go.mod ]]; then go mod init fx; fi
        go mod edit -require=github.com/bazelbuild/rules_go@v0.65.0 -replace=github.com/bazelbuild/rules_go="$rules" -require=github.com/sjawhar/envoy@v0.0.0 -replace=github.com/sjawhar/envoy="$run/envoy"
        "$builder" gentestmain -sdk "$(go env GOROOT)" -output "$build/main.go" -pkgname "$pkg" -import "l=$pkg" -src "l=$build/$fixture/fixture.go"
        imports=$(go list -mod=mod -e -f '{{join .Imports " "}}' main.go)
        go list -mod=mod -export -deps -f '{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}' "./$fixture" $imports > "$build/importcfg"
        go tool compile -p main -importcfg "$build/importcfg" -o main.a main.go
        go tool link -importcfg "$build/importcfg" -o "$run/$variant-$fixture.test" main.a
    )
}

shopt -s nullglob
unset_records=("$run"/reexec-unset/casecap/go-*.jsonl)
test "${#unset_records[@]}" -eq 1
test -f "${unset_records[0]}" && ! test -s "${unset_records[0]}"
unset_log=$(< "$run/reexec-unset/wrapper.log")
[[ $unset_log == *'no framed package PASS'* ]]
printf 'Earlier reexec-unset invocation exited 2, with an empty report and no framed package PASS; case enumeration UNKNOWN (no rows).\n'
label=//bazel/go:case_cap_reexec_test
end_records=("$run"/reexec-end/casecap/go-*.jsonl)
test "${#end_records[@]}" -eq 1 && test -s "${end_records[0]}"
end_log=$(< "$run/reexec-end/wrapper.log")
[[ $end_log == *'unfinished Go cases: TestHelperSharesTheRunsOutput'* ]]
jq -es 'length == 2 and all(.[]; has("case") and .complete != true)' "${end_records[0]}"
printf 'Earlier reexec-end invocation exited 2, with 2 rows and no completion marker.\n'
make_binary exact reexec
wrapper reexec-positive 0 '' "$label" default '' "$run/exact-reexec.test"
jq -es '[.[] | select(has("case")) | {case,status}] | sort_by(.case) == [{case:"TestHelperBody",status:"skip"},{case:"TestHelperSharesTheRunsOutput",status:"pass"},{case:"TestRunsInTheReexecutedCopy",status:"pass"}]' "${records[0]}"
make_binary exact wrapped
wrapper wrapped-positive 0 '' //bazel/go/testdata/wrapped:case_cap_stream_test default '' --check "$src/bazel/go/testdata/wrapped/case-cap-check.sh" "$run/exact-wrapped.test" -test.v=false
jq -es 'last == {complete:true} and length == 6 and any(.[]; .case == "TestCaseCapParallel" and .status == "pass")' "${records[0]}"

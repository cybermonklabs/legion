#!/usr/bin/env bash
set -euo pipefail
repo=/work/src/legion-wt/case-cap-slot-wait
template=${BASH_SOURCE[0]%/*}/rules_go
scratch=$(mktemp -d "${BASH_SOURCE[0]%/*}/native.XXXXXX")
export GOWORK=off
head=$(git -C "$repo" rev-parse HEAD)
base=$(git -C "$repo" rev-parse HEAD^)
printf 'Testing %s on %s\n' "$head" "$base"
apply_chain() {
    local rev=$1 tree=$2 label path paths after=0
    while IFS= read -r label; do
        path=${label//:/\/}
        path=${path#//}
        if (( after )); then
            paths=$(git -C "$repo" show "$rev:$path" | git apply --numstat -p1)
            case "$paths" in
                *$'\t'go/tools/bzltestutil/*|*$'\t'go/tools/builders/generate_test_main.go*)
                    echo "later patch overlaps the converter: $path" >&2
                    return 1 ;;
            esac
        else
            git -C "$repo" show "$rev:$path" | git -C "$tree" apply -p1
            printf 'Applied %s\n' "$path"
            if [[ $path == patches/rules_go-case-cap.patch ]]; then after=1; fi
        fi
    done < "$scratch/chain"
    (( after )) && printf 'No later patch touches the converter or generated test main\n'
}
git -C "$repo" show "$head:MODULE.bazel" | python3 -c '
import re, sys
match = re.search(r"""single_version_override\(\s*module_name = "rules_go",(.*?)\n\)""", sys.stdin.read(), re.S)
if not match:
    sys.exit("missing rules_go override")
block = match[1]
if "patch_strip = 1" not in block or "version = \"0.65.0\"" not in block:
    sys.exit("unexpected rules_go version or strip")
patches = re.findall(r"""\"(//[^"\n]+\.patch)\"""", block)
if "//patches:rules_go-case-cap.patch" not in patches:
    sys.exit("missing case-cap patch")
print(*patches, sep="\n")
' > "$scratch/chain"
mkdir -p "$scratch/fixture" "$scratch/checker-control" "$scratch/runfiles/_main/bazel/go" "$scratch/base-tmp" "$scratch/head-tmp"
for name in case_cap_test.go case_cap_clock_test.go; do
    cp "$repo/bazel/go/testdata/wrapped/$name" "$scratch/fixture/$name"
done
printf 'module wrapped\ngo 1.27.3\nrequire github.com/sjawhar/envoy v0.0.0-00010101000000-000000000000\nreplace github.com/sjawhar/envoy => %s/packages/envoy\n' "$repo" > "$scratch/fixture/go.mod"
(cd "$scratch/fixture" && go test -c -tags=casecap_clock -o "$scratch/runfiles/inner")
(cd "$repo/bazel/casecap" && go build -o "$scratch/runfiles/check" check.go)
ln -s "$repo/bazel/go/wrapper.sh" "$scratch/runfiles/_main/bazel/go/wrapper.sh"
clock() {
    TEST_SRCDIR="$scratch/runfiles" TEST_TMPDIR="$scratch/$1-tmp" TEST_TARGET=//local:clock LEGION_GO_CASE_ADAPTER=../caprunner \
        "$repo/bazel/go/testdata/wrapped/case-cap-clock.test.sh" inner check
}
git -C "$repo" show "$base:bazel/casecap/check.go" > "$scratch/checker-control/check.go"
cp "$repo/bazel/casecap/check_test.go" "$scratch/checker-control/check_test.go"
if (cd "$scratch/checker-control" && go test -count=1 -run '^TestGoCaseCap/slot_wait$' check.go check_test.go) > "$scratch/checker-control.log" 2>&1; then
    echo 'checker control unexpectedly passed' >&2; exit 1
fi
cat "$scratch/checker-control.log"
grep -F 'exit 2, want 0; diagnostics' "$scratch/checker-control.log" | grep -F 'malformed Go record'
git clone --shared --no-checkout "$template" "$scratch/rules_go_control"
git -C "$scratch/rules_go_control" checkout --detach v0.65.0
apply_chain "$base" "$scratch/rules_go_control"
(cd "$scratch/rules_go_control" && go build -o "$scratch/base-tmp/caprunner" ./go/tools/bzltestutil/caprunner)
if clock base > "$scratch/clock-control.log" 2>&1; then
    echo 'clock control unexpectedly passed' >&2; exit 1
fi
cat "$scratch/clock-control.log"
grep -F '["TestCaseCapSlotWait"] took ' "$scratch/clock-control.log"
git clone --shared --no-checkout "$template" "$scratch/rules_go"
git -C "$scratch/rules_go" checkout --detach v0.65.0
apply_chain "$head" "$scratch/rules_go"
(cd "$scratch/rules_go" && go test -count=1 ./go/tools/bzltestutil/... && go build -o "$scratch/head-tmp/caprunner" ./go/tools/bzltestutil/caprunner)
(cd "$repo/bazel/casecap" && go test -count=1 check.go check_test.go)
clock head

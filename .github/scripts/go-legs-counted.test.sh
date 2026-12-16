#!/usr/bin/env bash
# The native legs against a counted test. A fixture module holds a package with three tests:
# TestPlain, and TestCounted and TestOtherCounted, which, as each counted test of the module does,
# ask countedtest.Declared (a copy of packages/envoy/internal/countedtest) for the binary their
# target declares. Its counted.bzl names the tests a Bazel part would run from a counted binary.
# Each case runs the leg as the workflow steps do: skip_counted from `go_legs.py --counted`, then
# go_legs.py's packages through `go test -json -skip '^(${skip_counted})$'`, with GITHUB_ACTIONS
# set as in a CI job. With counted.bzl naming both counted tests the leg passes and starts neither;
# a counted.bzl where `go list ./...` finds no package (under _, ., testdata or vendor, in a nested
# module, beside only build-excluded Go files, or with no Go file) adds nothing to the skip; with
# TestCounted left out of the list, as a name a part kept and the list lost, the leg fails and
# TestCounted fails by countedtest's refusal; the same leg outside a CI job passes, so the refusal
# is the CI job's; and a counted.bzl whose COUNTED is not test names fails `go_legs.py --counted`.
#
# Run from anywhere: .github/scripts/go-legs-counted.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
# One removal, of this harness's own root by its exact path.
trap 'rm -rf "$work"' EXIT

root="$work/root"
module="$root/packages/fx"
mkdir -p "$root/.github/scripts" "$module/internal/countedtest" "$module/counted"
cp "$script_dir/go_legs.py" "$script_dir/go_build_tags.py" "$root/.github/scripts/"
countedtest=${COUNTEDTEST_GO:-$script_dir/../../packages/envoy/internal/countedtest/countedtest.go}
cp "$countedtest" "$module/internal/countedtest/countedtest.go"
printf 'module example.com/fx\n\ngo 1.21\n' > "$module/go.mod"
printf 'packages/fx:\n  fx-go:\n    1:\n      - counted\n  unlisted: fx-go\n' > "$root/.github/go-legs.yaml"
cat > "$module/counted/counted_test.go" <<'GO'
package counted

import (
	"testing"

	"example.com/fx/internal/countedtest"
)

func TestPlain(t *testing.T) {}

func counted(t *testing.T) {
	if _, declared, err := countedtest.Declared("FX_COUNTED_TEST_BINARY"); err != nil {
		t.Fatal(err)
	} else if !declared {
		t.Log("built its own counted binary")
	}
}

func TestCounted(t *testing.T) { counted(t) }

func TestOtherCounted(t *testing.T) { counted(t) }
GO

# leg <name> <counted list> [<variable>=<value>...]: the native leg of job fx-go with counted.bzl
# holding <counted list>, in an environment of <variable>=<value>s and caches of the harness's own;
# sets status and out (skip_counted, the leg's go test events and its stderr).
leg() {
  local name=$1 list=$2
  shift 2
  printf '"""The counted tests."""\n\nCOUNTED = [%s]\n' "$list" > "$module/counted/counted.bzl"
  status=0
  out=$(cd "$module" && env -u GITHUB_ACTIONS -u TEST_SRCDIR GOCACHE="$work/gocache" GOPATH="$work/gopath" \
    GOFLAGS= GOTOOLCHAIN=local GOPROXY=off "$@" bash -eo pipefail -c '
    skip_counted=$(python3 ../../.github/scripts/go_legs.py --counted packages/fx fx-go)
    printf "skip_counted=%s\n" "$skip_counted"
    python3 ../../.github/scripts/go_legs.py packages/fx fx-go 1 1 |
      xargs -r go test -json -count=1 -skip "^(${skip_counted})\$"' 2>&1) || status=$?
  printf '%s\n' "$out" > "$work/$name.out"
}

started() { grep -c "\"Action\":\"run\",\"Package\":\"example.com/fx/counted\",\"Test\":\"$1\"" <<<"$out" || true; }
ended() { grep -c "\"Action\":\"$2\",\"Package\":\"example.com/fx/counted\",\"Test\":\"$1\"" <<<"$out" || true; }

echo "case: the leg leaves out the tests counted.bzl names"
leg named '"TestCounted", "TestOtherCounted"' GITHUB_ACTIONS=true
check "exits 0" "$(is "$status" 0)"
check "skips the two counted tests" "$(contains "$out" '^skip_counted=TestCounted|TestOtherCounted$')"
check "runs TestPlain" "$(is "$(ended TestPlain pass)" 1)"
check "starts no counted test" "$(is "$(started TestCounted)$(started TestOtherCounted)" 00)"

echo "case: a counted.bzl where go list ./... finds no package of the module adds nothing to the skip"
for place in _scratch .hidden testdata nested vendor/example.com/x ignored nogo; do
  mkdir -p "$module/$place"
  printf 'COUNTED = ["TestPlain"]\n' > "$module/$place/counted.bzl"
  [ "$place" = nogo ] || printf 'package x\n' > "$module/$place/x.go"
done
printf 'module example.com/nested\n\ngo 1.21\n' > "$module/nested/go.mod"
printf '//go:build ignore\n\npackage x\n' > "$module/ignored/x.go"
leg ignored '"TestCounted", "TestOtherCounted"' GITHUB_ACTIONS=true
rm -r "$module/_scratch" "$module/.hidden" "$module/testdata" "$module/nested" "$module/vendor" "$module/ignored" \
  "$module/nogo"
check "exits 0" "$(is "$status" 0)"
check "skips only the package's two counted tests" "$(contains "$out" '^skip_counted=TestCounted|TestOtherCounted$')"
check "runs TestPlain" "$(is "$(ended TestPlain pass)" 1)"

echo "case: a counted test counted.bzl does not name fails the leg by countedtest's refusal"
leg missing '"TestOtherCounted"' GITHUB_ACTIONS=true
check "exits non-zero" "$(is "$([ "$status" -ne 0 ] && echo yes)" yes)"
check "fails TestCounted" "$(is "$(ended TestCounted fail)" 1)"
check "with the refusal" "$(contains "$out" 'a CI job builds no counted test binary with the host go')"
check "still leaves out the counted test it names" "$(is "$(started TestOtherCounted)" 0)"

echo "case: the same leg outside a CI job runs the unnamed counted test, which builds its own binary"
leg outside '"TestOtherCounted"'
check "exits 0" "$(is "$status" 0)"
check "passes TestCounted" "$(is "$(ended TestCounted pass)" 1)"

echo "case: a counted.bzl whose COUNTED is not test names fails go_legs.py --counted"
leg pattern '"TestCounted.*"' GITHUB_ACTIONS=true
check "exits non-zero" "$(is "$([ "$status" -ne 0 ] && echo yes)" yes)"
check "names the list" "$(contains "$out" "counted.bzl's COUNTED names \['TestCounted.\*'\], not test names")"
check "runs no test" "$(is "$(started TestPlain)" 0)"

summary "the native legs leave out the counted tests counted.bzl names, and fail by name on one it lacks"

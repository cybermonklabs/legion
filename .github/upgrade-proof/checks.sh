#!/usr/bin/env bash
set -uo pipefail
base=$1
out=$2
mkdir -p "$out"
status=0
verdict() {
  printf '%s %s\n' "$1" "$2" | tee -a "$out/verdicts.txt"
  [ "$1" = PASS ] || status=1
}
daemon=packages/daemon
lint=$(go env GOPATH)/bin/golangci-lint

if (cd "$daemon" && go vet -tags e2e ./internal/daemon/) >"$out/vet.log" 2>&1; then
  verdict PASS "go vet -tags e2e ./internal/daemon/ (see vet.log)"
else
  verdict FAIL "go vet -tags e2e ./internal/daemon/ (see vet.log)"
fi

echo "planting: a Printf with a wrong argument type in an e2e-tagged test file of internal/daemon"
plant=$daemon/internal/daemon/zz_planted_vet_e2e_test.go
cat >"$plant" <<'EOF'
//go:build e2e

package daemon

import (
	"fmt"
	"testing"
)

func TestPlantedVetFault(t *testing.T) {
	t.Parallel()
	fmt.Printf("%d\n", "planted")
}
EOF
if (cd "$daemon" && go vet -tags e2e ./internal/daemon/) >"$out/vet-planted.log" 2>&1; then
  verdict FAIL "planted vet fault: go vet passed"
elif grep -q 'zz_planted_vet_e2e_test.go:12:.*wrong type' "$out/vet-planted.log"; then
  verdict PASS "planted vet fault: go vet failed at zz_planted_vet_e2e_test.go:12 (see vet-planted.log)"
else
  verdict FAIL "planted vet fault: go vet failed, but not at the plant (see vet-planted.log)"
fi
if (cd "$daemon" && go vet ./internal/daemon/) >"$out/vet-planted-untagged.log" 2>&1; then
  verdict PASS "planted vet fault without -tags e2e: go vet passes, so the tag selects the file"
else
  verdict FAIL "planted vet fault without -tags e2e: go vet failed (see vet-planted-untagged.log)"
fi
rm -f "$plant"

GOBIN=$(go env GOPATH)/bin go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 >"$out/lint-install.log" 2>&1 ||
  verdict FAIL "golangci-lint v2.15.0 did not install (see lint-install.log)"
"$lint" version >>"$out/lint-install.log" 2>&1
if (cd "$daemon" && "$lint" run --config ../../.golangci.yml --build-tags e2e --new-from-rev "$base" ./internal/daemon/) >"$out/lint.log" 2>&1; then
  verdict PASS "golangci-lint --build-tags e2e --new-from-rev $base ./internal/daemon/ (see lint.log)"
else
  verdict FAIL "golangci-lint --build-tags e2e --new-from-rev $base ./internal/daemon/ (see lint.log)"
fi

echo "planting: an unused function appended to the e2e-tagged automatic_upgrade_live_test.go"
printf '\nfunc plantedUnusedForLint() {}\n' >>"$daemon/internal/daemon/automatic_upgrade_live_test.go"
if (cd "$daemon" && "$lint" run --config ../../.golangci.yml --build-tags e2e --new-from-rev "$base" ./internal/daemon/) >"$out/lint-planted.log" 2>&1; then
  verdict FAIL "planted lint fault: golangci-lint passed"
elif grep -q 'plantedUnusedForLint is unused' "$out/lint-planted.log"; then
  verdict PASS "planted lint fault: golangci-lint reported plantedUnusedForLint (see lint-planted.log)"
else
  verdict FAIL "planted lint fault: golangci-lint failed, but not at the plant (see lint-planted.log)"
fi
git checkout -q -- "$daemon/internal/daemon/automatic_upgrade_live_test.go"

build_control() {
  local patch=$1 name=$2 dirs
  mapfile -t dirs < <(git apply --numstat "$patch" | awk '{print $3}' | xargs -n1 dirname | sort -u | sed 's#^packages/daemon/#./#')
  if git apply "$patch" 2>"$out/control-$name.log" &&
    (cd "$daemon" && CGO_ENABLED=0 go build "${dirs[@]}") >>"$out/control-$name.log" 2>&1; then
    git checkout -q -- packages && git clean -qfd packages
    return 0
  fi
  git checkout -q -- packages && git clean -qfd packages
  return 1
}
for patch in scripts/e2e/automatic-upgrade-kind/controls/*.patch; do
  name=$(basename "$patch" .patch)
  if build_control "$patch" "$name"; then
    verdict PASS "control $name applies and its packages build"
  else
    verdict FAIL "control $name does not apply or build (see control-$name.log)"
  fi
done
echo "planting: a control patch that calls an undefined function"
sed 's/ownedBy(v.pod, s.UID)/ownedByPlanted(v.pod, s.UID)/' scripts/e2e/automatic-upgrade-kind/controls/replacement-stale-uid.patch >"$RUNNER_TEMP/planted.patch"
if build_control "$RUNNER_TEMP/planted.patch" planted; then
  verdict FAIL "planted control fault: the broken patch built"
elif grep -q 'undefined: ownedByPlanted' "$out/control-planted.log"; then
  verdict PASS "planted control fault: the build failed at ownedByPlanted (see control-planted.log)"
else
  verdict FAIL "planted control fault: failed, but not at the plant (see control-planted.log)"
fi

main=$RUNNER_TEMP/main
mkdir -p "$main"
git archive origin/main tools go.work go.work.sum | tar -xf - -C "$main"
git rev-parse origin/main >"$out/uncomment-main.txt"
(cd "$main/tools" && GOWORK=off go build -o "$RUNNER_TEMP/uncomment" ./uncomment) >"$out/uncomment-build.log" 2>&1 ||
  verdict FAIL "main's uncomment did not build (see uncomment-build.log)"
mapfile -t files < <(git diff --name-only "$base" HEAD -- '*.go' '*.sh' ':!.github')
printf '%s\n' "${files[@]}" >"$out/uncomment-files.txt"
"$RUNNER_TEMP/uncomment" "${files[@]}" >"$out/uncomment-wrote.txt" 2>&1
echo "exit $?" >>"$out/uncomment-wrote.txt"
git diff -U0 -- "${files[@]}" >"$out/uncomment-removals.diff"
git diff -U0 "$base" HEAD -- "${files[@]}" >"$out/added.diff"
git checkout -q -- "${files[@]}"
if python3 - "$out/uncomment-removals.diff" "$out/added.diff" >"$out/uncomment-ours.txt" <<'EOF'; then
import sys


def lines(path, sign):
    found, name = set(), None
    for line in open(path, encoding="utf-8"):
        if line.startswith("+++ ") or line.startswith("--- "):
            if line.startswith("+++ b/"):
                name = line[6:].rstrip("\n")
            continue
        if line.startswith(sign):
            found.add((name, line[1:].rstrip("\n")))
    return found


ours = lines(sys.argv[1], "-") & lines(sys.argv[2], "+")
for name, text in sorted(ours):
    print(f"{name}: {text}")
sys.exit(1 if ours else 0)
EOF
  verdict PASS "main's uncomment removes no line that the rig commits add (see uncomment-removals.diff, uncomment-ours.txt)"
else
  verdict FAIL "main's uncomment removes lines that the rig commits add (see uncomment-ours.txt)"
fi

echo "planting: a hand-written comment line in automatic-upgrade-kind.sh"
sed -i 's/^set -euo pipefail$/set -euo pipefail\n# planted hand-written comment/' scripts/e2e/automatic-upgrade-kind.sh
grep -qx '# planted hand-written comment' scripts/e2e/automatic-upgrade-kind.sh ||
  verdict FAIL "planted comment: the plant is not in the script"
"$RUNNER_TEMP/uncomment" scripts/e2e/automatic-upgrade-kind.sh >"$out/uncomment-planted.txt" 2>&1
if grep -qx '# planted hand-written comment' scripts/e2e/automatic-upgrade-kind.sh; then
  verdict FAIL "planted comment: main's uncomment left it"
else
  verdict PASS "planted comment: main's uncomment removes it"
fi
git checkout -q -- scripts/e2e/automatic-upgrade-kind.sh

exit "$status"

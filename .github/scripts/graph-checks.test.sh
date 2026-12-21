#!/usr/bin/env bash
# Harness for .github/scripts/graph-checks.sh over a scratch checkout whose five checked programs
# are stand-ins: each records that it ran and its arguments, and exits with the status its case
# gives it (a file named for it in the case's directory). A stand-in that exits 124 stands for a
# check that `timeout` stopped at its ceiling, since that is the status timeout gives. A stand-in
# Bazel answers `bazel run //tools/bazelci/cmd/ci-executed` with an ExecutedByCI JSON. The Go name
# lists' stand-in runs `go env GOROOT`, as the real program's first go does, and two stand-in gos
# record each call: the runner image's, first on PATH in every case unless the case puts another
# before it, and the Go SDK's, which the case reaches through a link, as a GOROOT that a repository
# contents cache resolves. Each case runs with GITHUB_ACTIONS, GOTOOLCHAIN and GOROOT unset unless
# it sets them, whatever the harness's own environment holds. Cases:
#   all pass          exits 0, runs the four checks in order with their ceilings, hands the
#                     graph-input checker the --execution file, and hands every check that reads
#                     the graph (the inventory and the audit's two programs) one rule-graph file in
#                     --rules, a new one for each run;
#   one fails         a failed inventory fails the command, naming it, and the other checks run;
#   past a ceiling    an image check stopped at its ceiling fails as incomplete, naming the bound;
#   audit fails       a failed graph-input checker fails the audit, and the Go name lists do not run
#                     after it in the same ceiling;
#   no host go        in GitHub Actions with no GOTOOLCHAIN and no GOROOT, as after a host Go step
#                     that failed or did not run, the audit fails naming setup-bazel's host Go
#                     step, the other checks and graph_inputs.py run, and no go runs;
#   another go        in GitHub Actions with GOTOOLCHAIN=local and GOROOT set, but another go first
#                     on PATH, the same;
#   the SDK's go      in GitHub Actions with GOTOOLCHAIN=local, GOROOT a link to the SDK and the
#                     SDK's resolved bin first on PATH, the Go name lists run on the SDK's go;
#   outside Actions   the Go name lists run on whichever go is first on PATH;
#   planted modes fail  a failed planted-mode check, the last, fails the command, naming it;
#   no execution      with no --execution, the command asks Bazel for ExecutedByCI over the checkout
#                     and hands the checker what it printed;
#   usage             an unknown argument exits 2 and runs no check.
#
# Run from anywhere: bash .github/scripts/graph-checks.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

tree=$work/tree
mkdir -p "$tree/.github/scripts" "$tree/bazel"
cp "$script_dir/graph-checks.sh" "$tree/.github/scripts/"
# stand_in <path> [command]: a program at <path> of the scratch checkout that records its run and
# arguments in $CASE_DIR/ran and the file its --rules names (else "none") in $CASE_DIR/rules, runs
# [command], and exits with the status in $CASE_DIR/<its name>, else 0.
stand_in() {
  local name
  name=$(basename "$1")
  cat > "$tree/$1" <<SH
#!/usr/bin/env bash
echo "$name \$*" >> "\$CASE_DIR/ran"
rules=none
while [ \$# -gt 0 ]; do [ "\$1" != --rules ] || rules=\$2; shift; done
echo "$name \$rules" >> "\$CASE_DIR/rules"
${2:-}
exit "\$(cat "\$CASE_DIR/$name" 2>/dev/null || echo 0)"
SH
  chmod +x "$tree/$1"
}
stand_in .github/scripts/check-image-trigger-paths.sh
stand_in bazel/test-inventory.sh
stand_in .github/scripts/check-planted-modes.sh
stand_in .github/scripts/graph_inputs.py.sh
stand_in .github/scripts/go_name_lists.py.sh 'go env GOROOT > /dev/null'
# The two Python programs run as `python3 <path>`, so the stand-ins are Python that exec a stand-in shell.
for program in graph_inputs.py go_name_lists.py; do
  printf 'import os, sys\nos.execv("%s", ["%s"] + sys.argv[1:])\n' \
    "$tree/.github/scripts/$program.sh" "$tree/.github/scripts/$program.sh" > "$tree/.github/scripts/$program"
done
cat > "$work/bazel" <<'SH'
#!/usr/bin/env bash
echo "bazel $*" >> "$CASE_DIR/ran"
echo '{"Files": ["x"], "Data": [], "Tools": []}'
SH
chmod +x "$work/bazel"
# go_stand_in <path> <record>: a go at <path> that records each call in $CASE_DIR/<record>.
go_stand_in() {
  mkdir -p "${1%/*}"
  printf '#!/usr/bin/env bash\necho "go $*" >> "$CASE_DIR/%s"\necho "%s"\n' "$2" "${1%/bin/go}" > "$1"
  chmod +x "$1"
}
go_stand_in "$work/image/bin/go" image-go
go_stand_in "$work/sdk/bin/go" sdk-go
ln -s "$work/sdk" "$work/sdk-link"

# run <name> [args...]: runs the command in the scratch checkout with the case's statuses, the
# runner image's go first on PATH, and on top each VAR=value of the array case_env.
case_env=()
run() {
  local name=$1 status=0
  shift
  mkdir -p "$work/$name"
  : > "$work/$name/ran"
  : > "$work/$name/rules"
  : > "$work/$name/image-go"
  : > "$work/$name/sdk-go"
  (cd "$work" && env -u GITHUB_ACTIONS -u GOTOOLCHAIN -u GOROOT CASE_DIR="$work/$name" BAZEL="$work/bazel" \
    PATH="$work/image/bin:$PATH" "${case_env[@]}" "$tree/.github/scripts/graph-checks.sh" "$@") \
    > "$work/$name.out" 2>&1 || status=$?
  echo "$status" > "$work/$name.status"
}
case_dir() { mkdir -p "$work/$1"; printf '%s' "$work/$1"; }
echo '{}' > "$work/execution.json"

echo "all pass"
run pass --execution "$work/execution.json"
check "it exits 0" "$(is "$(cat "$work/pass.status")" 0)"
check "it runs the image check, the inventory, the audit's two programs, then the planted modes" \
  "$(is "$(cut -d' ' -f1 "$work/pass/ran" | paste -sd ' ' -)" "check-image-trigger-paths.sh test-inventory.sh graph_inputs.py.sh go_name_lists.py.sh check-planted-modes.sh")"
check "it hands the checker the --execution file" \
  "$(contains "$(grep '^graph_inputs.py.sh' "$work/pass/ran")" "^graph_inputs.py.sh --execution $work/execution.json --rules ")"
check "it prints each check's ceiling" \
  "$(is "$(grep -o 'ceiling [0-9]* s' "$work/pass.out" | paste -sd ' ' -)" "ceiling 600 s ceiling 360 s ceiling 600 s ceiling 60 s")"
check "neither the image check nor the planted modes gets a rule-graph file" \
  "$(is "$(grep -E '^check-(image|planted)' "$work/pass/rules" | cut -d' ' -f2 | paste -sd ' ' -)" "none none")"
rules_file=$(grep -Ev '^check-(image|planted)' "$work/pass/rules" | awk '{print $2}' | sort -u)
check "every other check gets the same one" \
  "$(is "$(grep -cEv '^check-(image|planted)' "$work/pass/rules") $(wc -l <<< "$rules_file") $(grep -c '^none$' <<< "$rules_file" || true)" "3 1 0")"
run pass_again --execution "$work/execution.json"
check "and the next run a new one" "$(is "$(grep -Ev '^check-(image|planted)' "$work/pass_again/rules" | awk '{print $2}' | sort -u | grep -cxF "$rules_file" || true)" 0)"

echo "one fails"
echo 1 > "$(case_dir inventory)/test-inventory.sh"
run inventory --execution "$work/execution.json"
check "it exits 1" "$(is "$(cat "$work/inventory.status")" 1)"
check "it names the failed check" "$(contains "$(cat "$work/inventory.out")" '^::error::the test inventory failed (exit 1)')"
check "the other checks still run" "$(is "$(wc -l < "$work/inventory/ran")" 5)"

echo "past a ceiling"
echo 124 > "$(case_dir ceiling)/check-image-trigger-paths.sh"
run ceiling --execution "$work/execution.json"
check "it exits 1" "$(is "$(cat "$work/ceiling.status")" 1)"
check "it names the check and its bound" \
  "$(contains "$(cat "$work/ceiling.out")" '^::error::the image trigger check ran past its 600 s ceiling .* so it is incomplete, not passed')"

echo "audit fails"
echo 1 > "$(case_dir audit)/graph_inputs.py.sh"
run audit --execution "$work/execution.json"
check "it exits 1" "$(is "$(cat "$work/audit.status")" 1)"
check "it names the audit" "$(contains "$(cat "$work/audit.out")" '^::error::the graph-input audit failed')"
check "the Go name lists do not run after it" "$(is "$(grep -c '^go_name_lists' "$work/audit/ran" || true)" 0)"

# refused <name>: the checks of a case whose audit refuses to run the Go name lists on its go.
refused() {
  check "it exits 1" "$(is "$(cat "$work/$1.status")" 1)"
  check "it names setup-bazel's host Go step" \
    "$(contains "$(cat "$work/$1.out")" "^::error::graph-checks: .*host Go step of setup-bazel")"
  check "it fails the audit" "$(contains "$(cat "$work/$1.out")" '^::error::the graph-input audit failed')"
  check "the image check, the inventory, the graph-input checker and the planted modes run, and the Go name lists do not" \
    "$(is "$(cut -d' ' -f1 "$work/$1/ran" | paste -sd ' ' -)" "check-image-trigger-paths.sh test-inventory.sh graph_inputs.py.sh check-planted-modes.sh")"
  check "no go runs" "$(is "$(cat "$work/$1/image-go" "$work/$1/sdk-go")" '')"
}

echo "no host go"
case_env=(GITHUB_ACTIONS=true)
run nohostgo --execution "$work/execution.json"
refused nohostgo

echo "another go"
case_env=(GITHUB_ACTIONS=true GOTOOLCHAIN=local GOROOT="$work/sdk-link")
run anothergo --execution "$work/execution.json"
refused anothergo

echo "the SDK's go"
case_env=(GITHUB_ACTIONS=true GOTOOLCHAIN=local GOROOT="$work/sdk-link" PATH="$work/sdk/bin:$work/image/bin:$PATH")
run sdkgo --execution "$work/execution.json"
check "it exits 0" "$(is "$(cat "$work/sdkgo.status")" 0)"
check "the Go name lists run" "$(is "$(grep -c '^go_name_lists' "$work/sdkgo/ran")" 1)"
check "on the SDK's go alone" "$(is "$(cat "$work/sdkgo/sdk-go") $(wc -l < "$work/sdkgo/image-go")" "go env GOROOT 0")"
case_env=()

echo "outside Actions"
run outside --execution "$work/execution.json"
check "it exits 0" "$(is "$(cat "$work/outside.status")" 0)"
check "the Go name lists run on the go first on PATH" "$(is "$(cat "$work/outside/image-go")" "go env GOROOT")"

echo "planted modes fail"
echo 1 > "$(case_dir modes)/check-planted-modes.sh"
run modes --execution "$work/execution.json"
check "it exits 1" "$(is "$(cat "$work/modes.status")" 1)"
check "it names the planted file modes" "$(contains "$(cat "$work/modes.out")" '^::error::the planted file modes failed (exit 1)')"

echo "no execution"
run noexec
check "it exits 0" "$(is "$(cat "$work/noexec.status")" 0)"
check "it asks Bazel for ExecutedByCI over the checkout" \
  "$(is "$(grep '^bazel ' "$work/noexec/ran")" "bazel run //tools/bazelci/cmd/ci-executed -- --workspace $tree")"
check "it hands the checker a file of what Bazel printed" \
  "$(is "$(grep -c '^graph_inputs.py.sh --execution /' "$work/noexec/ran")" 1)"

echo "usage"
run usage --bogus
check "it exits 2" "$(is "$(cat "$work/usage.status")" 2)"
check "it runs no check" "$(is "$(wc -l < "$work/usage/ran")" 0)"

summary "graph-checks.sh runs the image check, the inventory, the graph-input audit and the planted modes, each under its ceiling, and fails when any fails or runs past its bound"

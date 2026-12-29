#!/usr/bin/env bash
# INFRA-7307 tester: the served drives of c-check, c-role-holders and c-transaction's served clause.
#   zz_tester_served.sh <positive|controls> <product head>
# It runs at the repository root of a scratch commit whose only parent is the product head and which
# adds this script, the two drive files beside it and tester/served8e/served-controls.patch.
#   positive: the drives that the change since 345940f5 reaches; exits with the test binary's exit.
#   controls: applies the env-gated control patch (each control off unless TESTER_CTL names it), then
#             runs the binary once for each control and once with none; exits 0 once built, since each
#             control is judged on its named assertion.
# One test binary is built (go test -c). Each run uses it from packages/envoy/cmd/dispatch with
# -test.count=1 -test.v -test.timeout 30m.
set -uo pipefail
mode=${1:-} product=${2:-}
if [[ ! $mode =~ ^(positive|controls|controls-join|controls-notice|roles|notice)$ || ! $product =~ ^[0-9a-f]{40}$ ]]; then
	echo "usage: $0 positive|controls|controls-notice|roles|notice <product head, 40 hex>" >&2
	exit 64
fi
root=$PWD
head=$(git rev-parse HEAD) || exit 3
echo "TESTER mode $mode tree $root scratch commit $head product head $product"
parents=$(git cat-file commit "$head" | sed -n 's/^parent //p' | tr '\n' ' ')
echo "TESTER scratch commit's parents: $parents"
if [[ $parents != "$product " ]]; then
	echo "TESTER WRONG PARENT: want $product alone"
	exit 3
fi
echo "TESTER changes over the product head:"
git diff-tree -r --name-status "$product" "$head" 2>&1 | sed 's/^/TESTER   /'
for file in packages/envoy/cmd/dispatch/zz_tester_{client_routes_test.go,task_life_test.go,task_cuts_test.go,notice_test.go,drive_test.go,takeover_test.go,unmounted_test.go,roles_test.go,served.sh} tester/served8e/served-controls.patch; do
	echo "TESTER sha256 $(sha256sum "$file")"
done
if [[ $mode == controls* ]]; then
	if ! git apply -v tester/served8e/served-controls.patch; then
		echo "TESTER CONTROL PATCH DOES NOT APPLY"
		exit 3
	fi
fi
echo "TESTER the tree's changes over the scratch commit:"
git status --short --untracked-files=all | sed 's/^/TESTER   /'

if [[ -z ${DISPATCH_TEST_DATABASE_URL:-} ]]; then
	echo "TESTER NO POSTGRES: DISPATCH_TEST_DATABASE_URL is unset"
	exit 3
fi
server=$(psql "$DISPATCH_TEST_DATABASE_URL" -Atc 'select version()' 2>&1 | head -1)
echo "TESTER postgres (select version()): $server"
pins=$root/bazel/postgres/extensions.bzl
pinned=$(awk '/name = "postgresql_" \+ cpu/{f=1} f && /version = "/{match($0,/version = "[^"]+"/); print substr($0,RSTART+11,RLENGTH-12); exit}' "$pins" 2>/dev/null)
echo "TESTER postgres the tree pins ($pins, postgresql_<cpu>): ${pinned:-unreadable}"
server_major=$(sed -nE 's/^PostgreSQL ([0-9]+)\..*/\1/p' <<<"$server")
pinned_major=${pinned%%.*}
echo "TESTER postgres majors: server ${server_major:-unreadable}, tree pin ${pinned_major:-unreadable}"
if [[ -z $server_major || -z $pinned_major || $server_major != "$pinned_major" ]]; then
	echo "TESTER POSTGRES MAJOR MISMATCH or unreadable: no test runs"
	exit 3
fi
echo "TESTER go: $(go version); GOVERSION $(go env GOVERSION) GOTOOLCHAIN $(go env GOTOOLCHAIN)"
echo "TESTER tree's go lines: $(grep -HE '^(go|toolchain) ' packages/envoy/go.mod go.work 2>/dev/null | tr '\n' ' ')"

binary="${TMPDIR:-/tmp}/served-$mode.test"
cd packages/envoy || exit 3
echo "TESTER build: (cd $PWD && go test -c -o $binary ./cmd/dispatch)"
if ! go test -c -o "$binary" ./cmd/dispatch; then
	echo "TESTER BUILD FAILED"
	exit 3
fi
echo "TESTER binary sha256 $(sha256sum "$binary")"
cd cmd/dispatch || exit 3

# run <label> <setting|none> <pattern>: one run of the binary, with only <setting> of the tester's
# variables in its environment, after a header that names the commits, the binary, the environment
# and the command.
status=0
run() {
	local label=$1 setting=$2 pattern=$3
	local -a assign=()
	[[ $setting == none ]] || read -ra assign <<<"$setting"
	local -a command=(env -u TESTER_ROLES -u TESTER_CTL -u TESTER_DROP_TRIGGER -u TESTER_DROP_CI_TRIGGERS "${assign[@]}" "$binary" -test.count=1 -test.v -test.timeout 30m -test.run "$pattern")
	echo "=== TESTER RUN $label"
	echo "=== TESTER RUN $label product head $product scratch commit $head"
	echo "=== TESTER RUN $label binary sha256 $(sha256sum "$binary")"
	echo "=== TESTER RUN $label env sets: ${assign[*]:-nothing}; cwd $PWD"
	printf '=== TESTER RUN %s command:' "$label"
	printf ' %q' "${command[@]}"
	echo
	"${command[@]}"
	status=$?
	echo "=== TESTER RUN $label EXIT $status"
}

# The split runs each drive with the server's roles apart (TESTER_ROLES=split).
if [[ $mode == roles ]]; then
	run roles none '^TestZZTesterRolesFence$'
	exit "$status"
fi
if [[ $mode == notice ]]; then
	run notice none '^TestZZTesterNoticeRoute$'
	one=$status
	run notice-split TESTER_ROLES=split '^TestZZTesterNoticeRoute$'
	exit $((one > status ? one : status))
fi
if [[ $mode == positive ]]; then
	run positive none '^(TestZZTester.*|TestTheServedFenceRefusesADeposedDaemonsWrites|TestTheServedRoleHolderSetIsRevised)$'
	one=$status
	run positive-split TESTER_ROLES=split '^TestZZTester.*$'
	exit $((one > status ? one : status))
fi

exited0=0
control() {
	run "$@"
	[[ $status -ne 0 ]] || exited0=$((exited0 + 1))
}
# After the join with main's server roles: the control whose file main changed, and the two of the split.
if [[ $mode == controls-join ]]; then
	control going-source-unfenced TESTER_CTL=going-source-unfenced '^TestZZTesterGoingRunAfterRaise$'
	control store-below-roles TESTER_CTL=store-below '^TestZZTesterRolesFence$'
	control close-settles-split 'TESTER_CTL=close-settles TESTER_ROLES=split' '^TestZZTesterCloseRefusedAtCommit$'
	control none none '^(TestZZTesterGoingRunAfterRaise|TestZZTesterRolesFence|TestZZTesterCloseRefusedAtCommit)$'
	echo "TESTER runs that exited 0: $exited0 (want 1, the no-control run)"
	exit 0
fi
if [[ $mode == controls-notice ]]; then
	control store-below-notice TESTER_CTL=store-below '^TestZZTesterNoticeRoute$'
	control none none '^TestZZTesterNoticeRoute$'
	echo "TESTER runs that exited 0: $exited0 (want 1, the no-control run)"
	exit $((exited0 == 1 ? 0 : 1))
fi
control store-below TESTER_CTL=store-below '^TestZZTesterCCheck$'
control store-below TESTER_CTL=store-below '^TestZZTesterRoleHolderCITriggers$'
control close-settles TESTER_CTL=close-settles '^TestZZTesterCCheck$'
control close-settles TESTER_CTL=close-settles '^TestZZTesterCloseRefusedAtCommit$'
control rh-nocompare TESTER_CTL=rh-nocompare '^TestZZTesterCRoleHolders$'
control rh-skipsame TESTER_CTL=rh-skipsame '^TestZZTesterCRoleHolders$'
control rh-delins TESTER_CTL=rh-delins '^TestZZTesterCRoleHolders$'
control rh-delins TESTER_CTL=rh-delins '^TestZZTesterRoleHolderDriftRepair$'
control trigger-dropped TESTER_DROP_TRIGGER=1 '^TestZZTesterCRoleHolders$'
control ci-triggers-dropped TESTER_DROP_CI_TRIGGERS=1 '^TestZZTesterRoleHolderCITriggers$'
control going-source-unfenced TESTER_CTL=going-source-unfenced '^TestZZTesterGoingRunAfterRaise$'
control store-below-roles TESTER_CTL=store-below '^TestZZTesterRolesFence$'
control close-settles-split 'TESTER_CTL=close-settles TESTER_ROLES=split' '^TestZZTesterCloseRefusedAtCommit$'
control store-below-notice TESTER_CTL=store-below '^TestZZTesterNoticeRoute$'
control store-below-routes TESTER_CTL=store-below '^TestZZTesterClientRoutes$'
control store-below-life TESTER_CTL=store-below '^TestZZTesterTaskLife$'
control no-commit-check TESTER_CTL=no-commit-check '^TestZZTesterTaskLife$'
control no-commit-check TESTER_CTL=no-commit-check '^TestZZTesterAdmissionCut$'
control no-commit-check TESTER_CTL=no-commit-check '^TestZZTesterTaskCuts$'
control none none '^(TestZZTesterClientRoutes|TestZZTesterTaskLife|TestZZTesterAdmissionCut|TestZZTesterTaskCuts|TestZZTesterNoticeRoute|TestZZTesterRolesFence|TestZZTesterCCheck|TestZZTesterCRoleHolders|TestZZTesterRoleHolderCITriggers|TestZZTesterRoleHolderDriftRepair|TestZZTesterCloseRefusedAtCommit|TestZZTesterGoingRunAfterRaise)$'
echo "TESTER runs that exited 0: $exited0 (want 1, the no-control run)"
exit $((exited0 == 1 ? 0 : 1))

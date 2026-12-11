#!/usr/bin/env bash
# packages/envoy/infra/scripts/heldport-socket-control.sh
#
# Temporary control, never merged. It runs host/heldportwrapper's
# TestATargetThatCannotRunLeavesTheSocketTheTestsAlone three times, one fresh go test after
# another, each beside a holder of its own (heldport-socket-control.py) that this script starts
# before go test, so the holder is no descendant of the test process. HELDPORT_SOCKET_CONTROL, set
# for go test alone, turns on the test's hook (host/heldportwrapper/socketcontrol_test.go), which
# hands the holder a copy of the held socket by SCM_RIGHTS before the test's own assertions. The
# holder keeps only an O_PATH descriptor of it, which /proc/<pid>/fd reads as socket:[<inode>],
# and no live socket: a walk of every process's descriptors finds the holder, a walk of the test's
# descendants does not, and no TCP row of the socket stays once the test closes its copy.
#
# The tree it tests is the commit HELDPORT_CONTROL_HEAD names (in CI the pull request's head,
# github.event.pull_request.head.sha), never the merge commit a pull request's run checks out,
# whose base moves as main does. It fetches that commit into the checkout this script is in when
# the checkout lacks it (anonymously, as the checkout keeps no credentials), adds a detached
# worktree of it, and requires the worktree to stand on exactly that commit, clean, before any
# sample runs. Every go command of the samples runs in the worktree's packages/envoy/infra with
# GOWORK naming the worktree's go.work, and with Bazel's TEST_SRCDIR, TEST_WORKSPACE and TEST_TARGET,
# GOFLAGS and ENVOY_TEST_GO_OVERLAY unset, so testcheckout.Find is the test's working directory and
# the wrapper the test builds (cmdtest.Build) is built from the worktree too; before the samples
# the script requires go to read the workspace and the packages the test builds from the worktree.
# The holder that runs is the worktree's copy.
#
# Readiness is an event: the holder's one line on its stdout, written once it listens. Once go
# test has exited the script releases the holder with a line on its stdin, so the O_PATH
# descriptor outlasts the test's verdict, and waits for that exact process. Nothing sleeps,
# polls with a timeout or retries. Every sample runs, whatever an earlier one did.
#
# Usage: HELDPORT_CONTROL_HEAD=<commit sha> scripts/heldport-socket-control.sh, from any directory,
# with no argument. It needs go, python3, jq and git.
#
# Exits 0 when all three samples passed the named test beside a holder in the forcing state, 1
# when any did not (samples.tsv says what each observed), and 2 when it could not run, the
# commit it was to test not standing in a clean worktree among the reasons.
#
# The record is $RUNNER_TEMP/go-test-events/heldport-socket-control/ in CI, which the job's step
# "Upload the go test events" uploads with the job's other events, on failure too; elsewhere it is
# a new directory under TMPDIR, named at the end. It holds manifest.tsv (the outer checkout's
# commit, tree and parents; the commit expected; the worktree's commit, tree and parents and what
# go reads there; the blobs of the control's files in each; the tools; and the exact native
# command), fetch.log and worktree.log, samples.tsv (one line of facts per sample), seconds and
# verdict, and under sample-<n>/: command (the exact command run), events.jsonl (go test -json's
# stdout), stderr, exit, target.output (the named test's output), ready (the holder's ready line),
# holder.jsonl (each step the holder took, with its pid, ancestors, descriptors and inode),
# holder.stderr and holder.exit.
set -uo pipefail
SECONDS=0

test_name=TestATargetThatCannotRunLeavesTheSocketTheTestsAlone
variable=HELDPORT_SOCKET_CONTROL
samples=(1 2 3)
native=(go test -json -count=1 -run "^$test_name\$" ./host/heldportwrapper)
passing=target-passed-beside-the-o-path-holder
record=

say() { printf 'heldport-socket-control.sh: %s\n' "$*"; }
cannot() {
	say "$*" >&2
	[ -z "$record" ] || printf 'CANNOT RUN: %s\n' "$*" >>"$record/verdict"
	exit 2
}

[ "$#" -eq 0 ] || cannot "takes no argument; usage: HELDPORT_CONTROL_HEAD=<commit sha> scripts/heldport-socket-control.sh"
for tool in go python3 jq git; do
	command -v "$tool" >/dev/null || cannot "$tool is not on PATH"
done

here=$(cd -P "$(dirname "$0")" && pwd) || cannot "cannot resolve the script's directory"
outer=$(git -C "$here" rev-parse --show-toplevel) || cannot "$here is in no git checkout"

if [ -n "${RUNNER_TEMP:-}" ]; then
	fresh="$RUNNER_TEMP/go-test-events/heldport-socket-control"
	mkdir -p "$fresh" || cannot "cannot make $fresh"
	[ -z "$(ls -A "$fresh")" ] || cannot "$fresh is not empty: one run per job"
	worktree="$RUNNER_TEMP/heldport-socket-control-head"
	[ ! -e "$worktree" ] || cannot "$worktree already exists: one run per job"
	record=$fresh
else
	record=$(mktemp -d -t heldport-socket-control-record.XXXXXX) || cannot "cannot make a record directory"
	worktree=$(mktemp -d -t heldport-socket-control-head.XXXXXX) || cannot "cannot make a worktree directory"
fi

# A holder still running when the script ends early is stopped, and that exact process waited for;
# then the worktree goes.
holder_pid=
worktree_added=
cleanup() {
	if [ -n "$holder_pid" ]; then
		kill "$holder_pid" 2>/dev/null
		wait "$holder_pid" 2>/dev/null
	fi
	if [ -n "$worktree_added" ]; then
		git -C "$outer" worktree remove --force "$worktree" >/dev/null 2>&1
	fi
}
trap cleanup EXIT

expected=${HELDPORT_CONTROL_HEAD:-}
[[ $expected =~ ^[0-9a-f]{40}$ ]] ||
	cannot "HELDPORT_CONTROL_HEAD='$expected' names no full commit sha; in CI it is github.event.pull_request.head.sha"

# The control's files, whose blobs each tree's lines name: two runs' records show which differ.
control_files=(
	.github/workflows/ci-job-envoy-infra-go.yaml
	.github/ci/jobs/BUILD.bazel
	packages/envoy/infra/scripts/BUILD.bazel
	packages/envoy/infra/scripts/heldport-socket-control.sh
	packages/envoy/infra/scripts/heldport-socket-control.py
	packages/envoy/infra/host/heldportwrapper/BUILD.bazel
	packages/envoy/infra/host/heldportwrapper/socketcontrol_test.go
	packages/envoy/infra/host/heldportwrapper/main_test.go
)

# describe <prefix> <checkout>: the checkout's commit, tree and parents, the blob of each control
# file and its status. The parents come from the commit object itself, since a shallow checkout
# shows its one commit with none.
describe() {
	local prefix=$1 tree=$2 path
	printf '%s_checkout\t%s\n' "$prefix" "$(git -C "$tree" rev-parse HEAD 2>&1)"
	printf '%s_tree\t%s\n' "$prefix" "$(git -C "$tree" rev-parse 'HEAD^{tree}' 2>&1)"
	printf '%s_parents\t%s\n' "$prefix" \
		"$(git -C "$tree" cat-file commit HEAD 2>&1 | awk '/^$/ { exit } /^parent / { print $2 }' | paste -sd' ' -)"
	for path in "${control_files[@]}"; do
		printf '%s_blob\t%s\t%s\n' "$prefix" "$(git -C "$tree" rev-parse "HEAD:$path" 2>&1)" "$path"
	done
	git -C "$tree" status --porcelain=v1 2>&1 | sed "s/^/${prefix}_status\t/"
}

# The outer checkout, the job's own: on a pull request, the merge commit GitHub made.
{
	printf 'expected_head\t%s\n' "$expected"
	printf 'github\tevent=%s sha=%s ref=%s run=%s attempt=%s job=%s\n' "${GITHUB_EVENT_NAME:-}" \
		"${GITHUB_SHA:-}" "${GITHUB_REF:-}" "${GITHUB_RUN_ID:-}" "${GITHUB_RUN_ATTEMPT:-}" "${GITHUB_JOB:-}"
	describe outer "$outer"
	printf 'outer_running_script\t%s\t%s\n' "$(git hash-object "$here/heldport-socket-control.sh" 2>&1)" "$here/heldport-socket-control.sh"
} >"$record/manifest.tsv"

# The tree the samples test: a detached worktree of exactly the expected commit.
if git -C "$outer" cat-file -e "$expected^{commit}" 2>/dev/null; then
	printf 'the checkout already holds %s, so nothing was fetched\n' "$expected" >"$record/fetch.log"
else
	git -C "$outer" fetch --no-tags --depth=1 origin "$expected" >"$record/fetch.log" 2>&1 ||
		cannot "could not fetch $expected from origin: $(tail -n 5 "$record/fetch.log")"
fi
git -C "$outer" worktree add --detach "$worktree" "$expected" >"$record/worktree.log" 2>&1 ||
	cannot "could not add a worktree of $expected at $worktree: $(tail -n 5 "$record/worktree.log")"
worktree_added=yes
native_head=$(git -C "$worktree" rev-parse HEAD 2>&1)
[ "$native_head" = "$expected" ] || cannot "the worktree $worktree stands on $native_head, not on the expected $expected"
native_status=$(git -C "$worktree" status --porcelain=v1 2>&1)
[ -z "$native_status" ] || cannot "the worktree $worktree of $expected is not clean: $native_status"

native_module="$worktree/packages/envoy/infra"
helper="$native_module/scripts/heldport-socket-control.py"
# Every go command of the samples: the worktree's workspace, none of Bazel's test variables, so
# testcheckout.Find reads the working directory, the worktree's package directory under go test,
# and no GOFLAGS or ENVOY_TEST_GO_OVERLAY, either of which could hand go build sources from elsewhere.
native_env=(env -u TEST_SRCDIR -u TEST_WORKSPACE -u TEST_TARGET -u GOFLAGS -u ENVOY_TEST_GO_OVERLAY
	"GOWORK=$worktree/go.work")
read_packages=(./host/heldportwrapper github.com/sjawhar/envoy/internal/cmdtest
	github.com/sjawhar/envoy/testcheckout github.com/sjawhar/envoy/infra/internal/pulumitest)
native_gowork=$(cd "$native_module" && "${native_env[@]}" go env GOWORK 2>&1)
native_list_status=0
native_dirs=$(cd "$native_module" && "${native_env[@]}" go list -find -f '{{.ImportPath}} {{.Dir}}' "${read_packages[@]}" 2>&1) ||
	native_list_status=$?
{
	printf 'native_worktree\t%s\n' "$worktree"
	describe native "$worktree"
	printf 'native_gowork\t%s\n' "$native_gowork"
	printf 'native_go_list_exit\t%s\n' "$native_list_status"
	sed 's/^/native_package\t/' <<<"$native_dirs"
	printf 'native_go\t%s\n' "$(cd "$native_module" && "${native_env[@]}" go version 2>&1)"
	printf 'python3\t%s\n' "$(python3 --version 2>&1)"
	printf 'kernel\t%s\n' "$(uname -srvm)"
	printf 'native_command\tcd %q &&' "$native_module"
	printf ' %q' "${native_env[@]}"
	printf ' %s=@<sample socket>' "$variable"
	printf ' %q' "${native[@]}"
	printf '\n'
} >>"$record/manifest.tsv"
say "manifest:"
sed 's/^/  /' "$record/manifest.tsv"
[ "$native_gowork" = "$worktree/go.work" ] ||
	cannot "go in $native_module reads the workspace '$native_gowork', not $worktree/go.work"
[ "$native_list_status" = 0 ] && [ "$(wc -l <<<"$native_dirs")" -eq "${#read_packages[@]}" ] ||
	cannot "go list exited $native_list_status and did not name one directory for each of ${read_packages[*]}: $native_dirs"
while read -r package dir; do
	case "$dir" in
	"$worktree"/*) ;;
	*) cannot "go in $native_module reads $package from '$dir', outside the worktree $worktree" ;;
	esac
done <<<"$native_dirs"

printf '# sample\tsocket\tholder pid\tO_PATH fd\tinode\tgo test exit\ttarget\tpackage\thandshake\tholder named\tother holders named\tholder exit\trelease\tpin at release\tTCP rows at release\tobservation\n' \
	>"$record/samples.tsv"

# events <sample directory> <jq filter> <separator>: the filter's outputs over each JSON object of
# the sample's go test -json stdout, joined by the separator; a line that is no object is skipped.
# The filter reads the named test as $test.
events() {
	jq -rRn --arg test "$test_name" --arg separator "$3" \
		"[inputs | fromjson? | objects | $2] | join(\$separator)" "$1/events.jsonl"
}

# holder_fact <sample directory> <event> <jq filter>: the filter's output over the holder's last
# step of that event, as text, or nothing when the holder recorded no such step.
holder_fact() {
	jq -rn --arg event "$2" \
		"[inputs | select(.event == \$event)] | last | if . == null then \"\" else ($3 | tostring) end" \
		"$1/holder.jsonl" 2>/dev/null
}

# run_sample <n>: one holder, one go test beside it, the holder's release, and the facts read from
# go test's events and the holder's record. It sets observation.
run_sample() {
	local n=$1
	local dir="$record/sample-$n"
	local name pid from_holder to_holder ready=
	local go_status=not-run holder_status release=sent
	mkdir -p "$dir"
	: >"$dir/events.jsonl"
	: >"$dir/stderr"
	name="envoy-infra-heldport-control-${GITHUB_RUN_ID:-local}-${GITHUB_RUN_ATTEMPT:-0}-$n-$(cat /proc/sys/kernel/random/uuid)"
	{
		printf 'cd %q &&' "$native_module"
		printf ' %q' "${native_env[@]}" "$variable=@$name" "${native[@]}"
		printf '\n'
	} >"$dir/command"

	coproc HOLDER { exec python3 "$helper" --socket "$name" --record "$dir/holder.jsonl" 2>"$dir/holder.stderr"; }
	pid=${HOLDER_PID:-}
	from_holder=${HOLDER[0]:-}
	to_holder=${HOLDER[1]:-}
	holder_pid=$pid
	# The holder's ready line, or the end of its stdout when it exits first.
	if [ -n "$from_holder" ]; then
		IFS= read -r ready <&"$from_holder" || ready=${ready:-}
	fi
	printf '%s\n' "$ready" >"$dir/ready"

	if [ -n "$pid" ] && [ "$ready" = "ready pid=$pid socket=@$name" ]; then
		say "sample $n: holder $pid serves @$name; running: $(cat "$dir/command")"
		go_status=0
		(cd "$native_module" && exec "${native_env[@]}" "$variable=@$name" "${native[@]}") >"$dir/events.jsonl" 2>"$dir/stderr" ||
			go_status=$?
	else
		say "sample $n: the holder ${pid:-that did not start} did not say it was ready (it said '$ready'); go test was not run"
	fi
	printf '%s\n' "$go_status" >"$dir/exit"

	# Release the holder, now that go test has exited, and wait for that exact process.
	if [ -n "$to_holder" ]; then
		trap '' PIPE
		printf 'release\n' >&"$to_holder" || release=failed
		trap - PIPE
	else
		release=no-pipe
	fi
	if [ -n "$pid" ]; then
		[ "$release" = sent ] || kill "$pid" 2>/dev/null
		holder_status=0
		wait "$pid" || holder_status=$?
	else
		holder_status=not-started
	fi
	holder_pid=
	printf '%s\n' "$holder_status" >"$dir/holder.exit"

	local target package output pin_fd inode handshake=no named=no others pin_link rows
	target=$(events "$dir" 'select(.Test == $test and (.Action == "pass" or .Action == "fail" or .Action == "skip")) | .Action' , 2>&1 | tr '\n' ' ')
	target=${target% }
	package=$(events "$dir" 'select(.Test == null and .Package != null and (.Action == "pass" or .Action == "fail" or .Action == "skip")) | .Action + (if .FailedBuild then "(build)" else "" end)' , 2>&1 | tr '\n' ' ')
	package=${package% }
	output="$dir/target.output"
	events "$dir" 'select(.Test == $test and .Action == "output") | .Output' '' >"$output" 2>&1
	pin_fd=$(holder_fact "$dir" acknowledged .ack.pin_fd)
	inode=$(holder_fact "$dir" acknowledged .ack.inode)
	pin_link=$(holder_fact "$dir" released '.pin_link // ""')
	rows=$(holder_fact "$dir" released '(.tcp_rows // []) | length')
	if [ -n "$pid" ] && grep -qF "socket control: handshake complete: process $pid," "$output"; then
		handshake=yes
	fi
	if [ -n "$pid" ] && [ -n "$pin_fd" ] &&
		grep -qE "process $pid holds the socket on 127\.0\.0\.1:[0-9]+ on descriptors \[$pin_fd\]" "$output"; then
		named=yes
	fi
	others=$(awk -v holder="${pid:-none}" '
		match($0, /process [0-9]+ holds the socket on/) {
			split(substr($0, RSTART, RLENGTH), word, " ")
			if (word[2] != holder) print word[2]
		}' "$output" | sort -u | paste -sd, -)

	if [ -z "$pid" ] || [ "$ready" != "ready pid=$pid socket=@$name" ]; then
		observation=setup:holder-not-ready
	elif [ "$handshake" != yes ]; then
		observation=setup:handshake-incomplete
	elif [ "$holder_status" != 0 ]; then
		observation=setup:holder-refused
	elif [ -n "$others" ]; then
		observation=other:other-holders-named
	elif [ "$target" = pass ] && [ "$package" = pass ] && [ "$go_status" = 0 ] && [ "$named" = no ]; then
		observation=$passing
	elif [ "$target" = fail ] && [ "$named" = yes ]; then
		observation=target-failed-naming-the-o-path-holder
	else
		observation=other
	fi
	printf '%s\t@%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' \
		"$n" "$name" "${pid:-}" "$pin_fd" "$inode" "$go_status" "${target:-none}" "${package:-none}" \
		"$handshake" "$named" "${others:-none}" "$holder_status" "$release" "$pin_link" "$rows" "$observation" \
		>>"$record/samples.tsv"
	say "sample $n: go test exited $go_status; $test_name: ${target:-no result}; package: ${package:-no result}; handshake: $handshake; holder $pid named: $named; other holders named: ${others:-none}; holder exited $holder_status; observation: $observation"
	say "sample $n: $test_name's output:"
	sed 's/^/  /' "$output"
	if [ -z "$target" ] && [ -s "$dir/stderr" ]; then
		say "sample $n: go test's stderr, its last 40 lines:"
		tail -n 40 "$dir/stderr" | sed 's/^/  /'
	fi
	if [ "$holder_status" != 0 ]; then
		say "sample $n: the holder's record and stderr:"
		sed 's/^/  /' "$dir/holder.jsonl" "$dir/holder.stderr" 2>/dev/null
	fi
}

passed=0
for n in "${samples[@]}"; do
	observation=
	run_sample "$n"
	[ "$observation" = "$passing" ] && passed=$((passed + 1))
done

printf '%s\n' "$SECONDS" >"$record/seconds"
say "samples:"
sed 's/^/  /' "$record/samples.tsv"
if [ "$passed" -eq "${#samples[@]}" ]; then
	printf 'PASS: all %d samples passed %s beside an O_PATH holder outside the test process tree, at %s\n' \
		"${#samples[@]}" "$test_name" "$expected" | tee "$record/verdict"
	say "the record is in $record"
	exit 0
fi
printf 'FAIL: %d of %d samples passed %s beside an O_PATH holder outside the test process tree, at %s; samples.tsv says what each observed\n' \
	"$passed" "${#samples[@]}" "$test_name" "$expected" | tee "$record/verdict"
say "the record is in $record"
exit 1

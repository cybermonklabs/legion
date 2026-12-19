#!/usr/bin/env bash
# INFRA-8446 step 7's Go Job, round 2. Run it from the repository root of the control commit, the
# final head plus this directory alone, with RT_STORE naming the store command and TMPDIR a scratch
# directory.
#
# manifest.tsv holds one control arm a line: id, arm, tree (the commit it runs on), ref (what to
# fetch for that commit: a tag, or the commit for one the final head reaches), package, test,
# timeout, guard (guard | no-guard), env (- or NAME=VALUE words), goflags (FORCED_RUN_GOFLAGS),
# want (the forced-run.sh exit the arm expects) and the recorded text. inputs.tsv holds one overlay
# file a line: id, arm, its path in the tree, the tree file's sha256 (absent for a file the overlay
# adds), its copy here and the copy's sha256. Each arm runs forced-run.sh three times from its
# tree's root, with an overlay JSON written here at run time from that tree's absolute paths.
#
# Each command's log is stored as the command ends, so a Job cut off keeps every result it reached.
# summary.tsv holds a line per command: what ran, its exit, its seconds and its counts.
set -u
src=$PWD
here=$src/i8446-controls
head=eb2934face438fd4278c9b31be7a6079e57b8089
art=/work/art
work=$TMPDIR/i8446
summary=$art/summary.tsv
misses=0
mkdir -p "$art/logs/controls" "$art/overlays" "$work/trees"

store() { "$RT_STORE" put "$1" "go/${1#"$art"/}" || echo "i8446: the store of $1 failed"; }
record() { # <what> <exit> <seconds> <detail>
	printf '%s\texit=%s\tseconds=%s\t%s\n' "$@" | tee -a "$summary"
	store "$summary"
}
counts() { # <log>: top-level passes and fails, skips at any depth, data races
	printf 'pass=%s fail=%s skip=%s races=%s' "$(grep -c '^--- PASS: ' "$1")" "$(grep -c '^--- FAIL: ' "$1")" \
		"$(grep -c -- '--- SKIP: ' "$1")" "$(grep -c '^WARNING: DATA RACE' "$1")"
}
tree_dir() { printf '%s/trees/%s' "$work" "${1:0:12}"; }

# fetch_tree <commit> <ref>: a worktree of <commit>, fetched as <ref> from origin.
fetch_tree() {
	local dir got n
	dir=$(tree_dir "$1")
	for n in 1 2 3; do
		git -C "$src" fetch -q --depth 1 origin "$2" && break
		[ "$n" = 3 ] && return 1
		sleep 15
	done
	got=$(git -C "$src" rev-parse 'FETCH_HEAD^{commit}') || return 1
	[ "$got" = "$1" ] || { echo "i8446: $2 is $got, not $1"; return 1; }
	[ -d "$dir" ] || git -C "$src" worktree add -q --detach "$dir" "$1" || return 1
	[ "$(git -C "$dir" rev-parse HEAD)" = "$1" ]
}

# overlay <id> <arm> <tree dir>: checks each input of the arm against the tree and its copy here,
# and writes the arm's overlay JSON; prints its path. Exit 1 when an input does not match.
overlay() {
	local json=$art/overlays/$1/$2/$1.json bad=0 sep='' i a path want copy copysum got
	mkdir -p "${json%/*}"
	{
		printf '{\n  "Replace": {'
		while IFS=$'\t' read -r i a path want copy copysum; do
			[ "$i" = "$1" ] && [ "$a" = "$2" ] || continue
			if [ "$want" = absent ]; then
				[ ! -e "$3/$path" ] || { echo "i8446: $1 $2: the tree holds $path, which the overlay adds" >&2; bad=1; }
			else
				got=$(sha256sum <"$3/$path" | cut -d' ' -f1)
				[ "$got" = "$want" ] || { echo "i8446: $1 $2: $path has sha256 $got, want $want" >&2; bad=1; }
			fi
			got=$(sha256sum <"$here/$copy" | cut -d' ' -f1)
			[ "$got" = "$copysum" ] || { echo "i8446: $1 $2: $copy has sha256 $got, want $copysum" >&2; bad=1; }
			printf '%s\n    "%s": "%s"' "$sep" "$3/$path" "$here/$copy"
			sep=','
		done < <(tail -n +2 "$here/inputs.tsv")
		printf '\n  }\n}\n'
	} >"$json"
	echo "$json"
	return "$bad"
}

# control <manifest fields>: the arm's three runs.
control() {
	local id=$1 arm=$2 tree=$3 pkg=$5 test=$6 timeout=$7 guard=$8 env=$9 goflags=${10} want=${11} text=${12}
	local dir json flags envs n log start code line
	dir=$(tree_dir "$tree")
	if ! json=$(overlay "$id" "$arm" "$dir" 2>>"$art/logs/controls/inputs.txt"); then
		record "control $id $arm" input "0" "an overlay input does not match its tree (logs/controls/inputs.txt); the arm did not run"
		misses=$((misses + 3))
		return
	fi
	store "$json"
	flags=(--timeout "$timeout")
	[ "$guard" = no-guard ] && flags=(--no-guard "${flags[@]}")
	envs=()
	[ "$env" = - ] || read -r -a envs <<<"$env"
	for n in 1 2 3; do
		log=$art/logs/controls/$id.$arm.$n.log
		start=$SECONDS
		{
			printf 'FORCED_CMD, from %s (%s): ' "$dir" "$tree"
			printf '%q ' env "${envs[@]}" FORCED_RUN_GOFLAGS="$goflags" bash "$here/forced-run.sh" "${flags[@]}" packages/envoy "$pkg" "$test" "$text" "$json"
			printf '\n'
			(cd "$dir" && env "${envs[@]}" FORCED_RUN_GOFLAGS="$goflags" bash "$here/forced-run.sh" "${flags[@]}" packages/envoy "$pkg" "$test" "$text" "$json")
		} >"$log" 2>&1
		code=$?
		line=$(grep '^forced-run: exit ' "$log" | tail -n 1)
		[ "$code" = "$want" ] || misses=$((misses + 1))
		store "$log"
		record "control $id $arm run $n" "$code" "$((SECONDS - start))" "want=$want; $line"
	done
}

# step <what> <log name> <dir> <command...>: one command, its log stored as it ends.
step() {
	local what=$1 log=$art/logs/$2.log dir=$3 start code
	shift 3
	start=$SECONDS
	{
		printf 'i8446: in %s: %s\n' "$dir" "${*@Q}"
		(cd "$dir" && "$@")
	} >"$log" 2>&1
	code=$?
	[ "$code" = 0 ] || misses=$((misses + 1))
	store "$log"
	record "$what" "$code" "$((SECONDS - start))" "$(counts "$log")"
}

parent=$(git -C "$src" cat-file -p HEAD | sed -n 's/^parent //p')
if git -C "$src" fetch -q --depth 1 origin "$head"; then
	outside=$(git -C "$src" diff --name-only "$head" HEAD | grep -v '^i8446-controls/')
else
	outside="(the fetch of $head failed)"
fi
{
	echo "head $(git -C "$src" rev-parse HEAD), start $(date -u +%FT%TZ), $(go version)"
	echo "the control commit's parent: $parent"
	echo "its files outside i8446-controls/: ${outside:-none}"
	echo "forced-run.sh sha256 $(sha256sum <"$here/forced-run.sh" | cut -d' ' -f1)"
	echo "DISPATCH_TEST_DATABASE_URL is $([ -n "${DISPATCH_TEST_DATABASE_URL:-}" ] && echo set || echo unset)"
} | tee "$art/head.txt"
store "$art/head.txt"
[ "$parent" = "$head" ] && [ -z "$outside" ] || { echo "i8446: the control commit is not $head plus i8446-controls/ alone"; exit 2; }

step "go build ./... (packages/envoy)" go-build "$src/packages/envoy" go build ./...

trees_ok=1
while IFS=$'\t' read -r tree ref; do
	if fetch_tree "$tree" "$ref" >>"$art/logs/trees.txt" 2>&1; then
		echo "tree $tree ($ref): $(tree_dir "$tree")" | tee -a "$art/logs/trees.txt"
	else
		echo "tree $tree ($ref): NOT FETCHED" | tee -a "$art/logs/trees.txt"
		trees_ok=0
	fi
done < <(tail -n +2 "$here/manifest.tsv" | cut -f 3,4 | sort -u)
store "$art/logs/trees.txt"
[ "$trees_ok" = 1 ] || misses=$((misses + 1))

while IFS=$'\t' read -r -a row; do
	control "${row[@]}"
done < <(tail -n +2 "$here/manifest.tsv")

for t in TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace \
	TestAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt \
	TestAnotherSessionsDoneStillDeliversAfterALateFrameFromThePreviousEpoch \
	TestASessionOnItsOwnGrantAnswersItsFramesAndTheConnectionProbe \
	TestTheListenerOpensV1AndPicksUpTheBucketItMayNotOpenYet \
	TestAPublishOnALaneNoConsumerFiltersOnCountsNoRecipient \
	TestANakReMarkWhoseWriteFailsStillOwesAFreshMark \
	TestARepositoryGapSentForgetsOnlyTheMarkTheFrameCarried; do
	step "race count=20 $t" "race-$t" "$src/packages/envoy" \
		env CGO_ENABLED=1 go test -race -count=20 -timeout 60m -v -run "^$t\$" ./cmd/listener/
done

callers=$(cat "$here/row132-callers-group1.txt" "$here/row132-callers-listener.txt" | paste -sd '|')
step "race count=20 row 132 callers ($(grep -c . "$here/row132-callers-group1.txt") listener_group1_test, $(grep -c . "$here/row132-callers-listener.txt") listener_test)" \
	race-row132-callers "$src/packages/envoy" \
	env CGO_ENABLED=1 go test -race -count=20 -timeout 240m -v -run "^($callers)\$" ./cmd/listener/

# The whole-package runs take no -skip: no test of these packages starts a container at this head.
step "race ./cmd/listener/ whole" race-listener-whole "$src/packages/envoy" \
	env CGO_ENABLED=1 go test -race -count=1 -timeout 60m -v ./cmd/listener/

step "serverchange TestServerChange" serverchange "$src/packages/envoy" \
	go test -count=1 -timeout 60m -v -tags serverchange -run '^TestServerChange$' ./cmd/listener/

step "race ./internal/bus/ whole" race-bus-whole "$src/packages/envoy" \
	env CGO_ENABLED=1 go test -race -count=1 -timeout 60m -v ./internal/bus/

# The outbox runs as its BUILD.bazel splits it: the ALONE tests, whose bounds are on time, run on
# their own with -parallel=1 after the rest of the package.
alone=$(awk '/^ALONE = \[/ { on = 1; next } on && /^\]/ { exit } on' "$src/packages/envoy/internal/dispatch/outbox/BUILD.bazel" |
	grep -oE '"Test[A-Za-z0-9_]+"' | tr -d '"' | paste -sd '|')
echo "outbox ALONE ($(tr '|' '\n' <<<"$alone" | grep -c .)): $alone" | tee "$art/logs/outbox-alone.txt"
store "$art/logs/outbox-alone.txt"
step "race ./internal/dispatch/outbox/ whole but ALONE" race-outbox-rest "$src/packages/envoy" \
	env CGO_ENABLED=1 go test -race -count=1 -timeout 60m -v -skip "^($alone)\$" ./internal/dispatch/outbox/
step "race ./internal/dispatch/outbox/ ALONE -parallel=1" race-outbox-alone "$src/packages/envoy" \
	env CGO_ENABLED=1 go test -race -count=1 -timeout 60m -v -parallel=1 -run "^($alone)\$" ./internal/dispatch/outbox/

step "daemon 413 contract tests" daemon-413 "$src/packages/daemon" \
	go test -count=1 -timeout 60m -v -run '^(TestOutboxRoleMessageTheListenerRefusesForItsSizeEnds|TestHTTPPublisherTellsARefusalOfTheMessageItselfApart)$' ./internal/daemon/ ./internal/notify/

record "end $(date -u +%FT%TZ)" "$misses" "$SECONDS" "results other than wanted: $misses"
[ "$misses" = 0 ]

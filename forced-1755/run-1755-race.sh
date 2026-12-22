#!/usr/bin/env bash
# run-1755-race.sh <base commit> <head commit> <out dir>: run-1755.sh with the run in its target's race
# setting (-race, as CI's envoy-go-race legs run listener_test under --config=race) and, before each
# run, the prints that Verification v39's forced-record rule requires.
#
# The forced control of found-rows-md line 1755 in one builds Job: three forced runs at the base and
# three at the head. It runs from the root of a checkout that holds this script's directory
# (forced-1755/), which a control commit adds on top of the head and which no branch carries.
#
# The build image has no GNU patch, so make-overlay.sh cannot run here. Its output was made before
# the Job, from control-1755-restart-mark.patch and each side's own files at its commit, and is held
# under overlay/<side>/ with overlay/<side>.inputs.sha256, the sha256 of each file it was made from.
# Each side gets a worktree of its own commit; this script refuses a side whose files are not those
# inputs, copies overlay/<side>/ to <tree>/forced/1755-restart-mark/ and writes
# <tree>/forced/1755-restart-mark.json, the JSON make-overlay.sh writes. Each forced run is one go
# test process (forced-run.sh, -timeout 3m). Every result line starts "run-1755: ", and each run's
# whole output is under <out dir>.
set -uo pipefail
export CGO_ENABLED=1
unset GOFLAGS ENVOY_TEST_BINARIES ENVOY_TEST_GO_OVERLAY
[ "$#" -eq 3 ] || { echo "usage: run-1755.sh <base> <head> <out dir>"; exit 64; }
base=$1 head=$2 out=$3
ctl=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd) || exit 70
work=/work/f1755
mkdir -p "$work" "$out" || exit 70
say() { printf 'run-1755: %s\n' "$*" | tee -a "$out/summary.txt"; }

say "base $base head $head $(go version)"
git fetch --quiet --depth 1 origin "$base" "$head" || { say "fetch failed"; exit 70; }
for side in base head; do
	commit=$base
	[ "$side" = head ] && commit=$head
	git worktree add --quiet --detach "$work/$side" "$commit" || { say "$side worktree failed"; exit 70; }
	say "$side tree $(git -C "$work/$side" rev-parse HEAD)"
done

recorded="gave up waiting for 2 callers to hold or wait for the consumer lock of ses_lost_lane_never_claimed"
for side in base head; do
	tree=$work/$side
	if ! (cd "$tree" && sha256sum --check --strict "$ctl/overlay/$side.inputs.sha256") >"$out/$side-inputs.txt" 2>&1; then
		say "$side overlay: its inputs are not this tree's files; no run"
		continue
	fi
	mkdir -p "$tree/forced" && cp -r "$ctl/overlay/$side" "$tree/forced/1755-restart-mark" || { say "$side overlay: copy failed"; continue; }
	{
		printf '{"Replace": {\n'
		first=1
		while IFS= read -r path; do
			[ "$first" = 1 ] || printf ',\n'
			first=0
			printf '  "%s/%s": "%s/forced/1755-restart-mark/%s"' "$tree" "$path" "$tree" "$path"
		done < <(cd "$tree/forced/1755-restart-mark" && find . -type f -printf '%P\n' | LC_ALL=C sort)
		printf '\n}}\n'
	} >"$tree/forced/1755-restart-mark.json"
	cp "$tree/forced/1755-restart-mark.json" "$out/$side-overlay.json"
	say "$side overlay: inputs match; $(cd "$tree/forced/1755-restart-mark" && find . -type f -printf '%P\n' | LC_ALL=C sort | xargs sha256sum | tr '\n' ';')"
	for i in 1 2 3; do
		start=$(date -u +%FT%TZ)
		(
			echo "start $start, tree $(git -C "$tree" rev-parse HEAD)"
			echo 'target //packages/envoy/cmd/listener:listener_test (packages/envoy/cmd/listener/BUILD.bazel:112-113, the same rule at both trees): race attribute none (auto); CI'"'"'s envoy-go-race listener legs run it under --config=race (.bazelrc:87 build:race --@rules_go//go/config:race), so this run uses -race; gotags none; env_inherit none; env none (no declared child binary: a child cmdtest builds is built by the host go with the test'"'"'s flags)'
			echo "ci test_env lines the test reads: none (of .bazelrc's test:ci --test_env names, the listener tests and internal/testnats read only GITHUB_ACTIONS, in testnats.RequireSocketQueues, which newLostLaneRig and startUnownedRelayRig do not call)"
			echo "FORCED_RUN_GOFLAGS=-race -p=1"
			echo "GOFLAGS=${GOFLAGS-<unset>}"
			echo "go env GOFLAGS=$(cd "$tree/packages/envoy" && go env GOFLAGS)"
			echo "ENVOY_TEST_BINARIES=${ENVOY_TEST_BINARIES-<unset>}"
			echo "ENVOY_TEST_GO_OVERLAY=${ENVOY_TEST_GO_OVERLAY-<unset>}"
			echo "CGO_ENABLED=${CGO_ENABLED-<unset>}; go env CGO_ENABLED=$(cd "$tree/packages/envoy" && go env CGO_ENABLED)"
			cd "$tree" && FORCED_RUN_GOFLAGS='-race -p=1' bash "$ctl/forced-run.sh" --timeout 3m packages/envoy cmd/listener \
				TestAPublishOnALaneNoConsumerFiltersOnCountsNoRecipient "$recorded" forced/1755-restart-mark.json
		) >"$out/$side-forced-$i.log" 2>&1
		code=$?
		say "$side forced run $i: exit $code, started $start, $(grep '^forced-run: exit' "$out/$side-forced-$i.log" | tail -n 1)"
	done
done
say "done"

#!/usr/bin/env bash
# Runs in the pod. usage: lanes.sh <file of lanes>; each line: <lane> <tree> <host> <base> <case[/schedule]>...
set -uo pipefail
export HOST_RECORDS_PI_UNCONFIRMED=1
[ -e /work/in/replay-workload.json ] && export HOST_RECORDS_WORKLOAD_FILE=/work/in/replay-workload.json
out=/work/out/hr; mkdir -p $out /work/out/bins
lane() {
  local lane=$1 tree=$2 host=$3 base=$4 b c d s status=0; shift 4
  for c in "$@"; do
    d=$out/$lane-${c//\//-}; s=${c#*/}; [ "$s" = "$c" ] && s=; b=; [ "${c%%/*}" = upgrade ] && b=$base
    ( cd "$tree" && HOST_RECORDS_PREBUILT_DIR=${PREBUILT:-} bash scripts/e2e/host-records-relay.sh --host "$host" --case "${c%%/*}" ${s:+--schedule "$s"} ${b:+--base "$b"} --evidence-dir "$d" > "$d.log" 2>&1 ) || status=1
    grep -E '^(PASS|FAIL|REFUSED|LIST) ' "$d.log" | cut -c1-1500 | sed "s#^#[$lane $(date -u +%T)] #" || { echo "[$lane] no verdict:"; tail -n 30 "$d.log"; }
    [ -f "$d/report.json" ] && jq -r '"['$lane'] '$c' tested=" + .testedCommit + " verdict=" + .verdict + " complete=" + (.complete|tostring)' "$d/report.json"
    rm -rf -- "$d"/stack/bin "$d"/stack/base-source "$d"/stack/head-source "$d"/stack/*-install "$d"/stack/node_modules "$d"/stack/nats-store "$d"/stack/*/stage "$d"/stack/pi/omp "$d"/stack/pi/omp.tar.gz "$d"/stack/pi/natives
  done
  return $status
}
prebuild() { # <tree> <dir>
  mkdir -p "$2"
  ( cd "$1" && go -C packages/envoy build -o "$2/natsd" ./internal/testnats/cmd/natsd &&
  go -C packages/envoy build -o "$2/fixturebuckets" ./internal/testnats/cmd/fixturebuckets &&
  go -C packages/envoy build -ldflags '-X main.presenceIntervalBuild=2s' -o "$2/envoy-listener" ./cmd/listener &&
  go -C packages/envoy build -tags testhooks -o "$2/envoy-dispatch" ./cmd/dispatch &&
  go -C packages/envoy build -o "$2/dev-oidc-issuer" ./cmd/dev-oidc-issuer &&
  go -C packages/envoy build -o "$2/calloutd" ./internal/testnats/cmd/calloutd &&
  go -C packages/daemon build -o "$2/legion" ./cmd/legion ) || return 1
  sha256sum "$2"/*
}

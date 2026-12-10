#!/usr/bin/env bash
# Fixtures of the INFRA-8352 proof carrier's corrected observers: disposable development proof of
# lib.sh's judgments over synthetic and retained observations. It is never a permanent suite, and
# no result of it substitutes for the carrier's CI run. It needs bash, jq, python3, grep, sed and
# od, and for the retained fixtures unzip; it uses no network, sudo, Bazel, namespace or build.
#   proxy_observe    a running stand-in proxy is observed; one that ended before its observation,
#                    a live sudo whose proxy ended, an empty log and a log naming no pid are not.
#   fetch_judgment   fetch_judgment_controls, the platform job's own controls (https success
#                    refused, file: copy accounted, failed build judged and refused, no lastMessage
#                    never judged); another Bazel version is never judged. Given the retained run,
#                    each lane's complete failed outage-lint stream keeps its judgment and is
#                    refused, and each of its complete successful streams passes.
#   scan_invocation  secret_scan_control, the isolation job's own control (a value in a complete
#                    failed stream and in a cut stream counted); inspect_secrets absent over a
#                    complete failed stream that holds a canary value counts it and refuses. Given
#                    the retained run, its complete failed population-lint stream with a synthetic
#                    value added counts that value.
#   kernel_judgment  calibration alone passes and an attributed flow is recorded; an unattributed
#                    TCP, UDP or ICMP flow, an API destination, a counter mismatch, a missing
#                    calibration, a logged outside control, a missing rule family and an
#                    unparseable record are each refused. Given the retained run, its 13 direct
#                    flows of the runner's uid are unattributed, so it is refused.
# Usage: bash .github/proof/observer-fixtures.sh [<directory of the retained proof-*.zip artifacts>]
# Each fixture is one results.jsonl row, printed as it is judged. Exit 0 when every fixture holds.

# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

RETAINED=${1:-}
FIXTURES=$(mktemp -d)
STAND_INS=()
cleanup() {
  if [ "${#STAND_INS[@]}" -gt 0 ]; then kill "${STAND_INS[@]}" 2> /dev/null; fi
  rm -rf "$FIXTURES"
}
trap cleanup EXIT
# PROOF_JOB is lib.sh's, which proof_init sets for a CI job and proof_finish reads.
# shellcheck disable=SC2034
PROOF_JOB=observer-fixtures
RESULTS=$FIXTURES/results
RESULTS_FILE=$RESULTS/results.jsonl
WORK=$FIXTURES/work
mkdir -p "$RESULTS/cases" "$WORK" "$FIXTURES/ws" "$FIXTURES/other-bazel" || exit 1
: > "$RESULTS_FILE"
printf '8.9.0\n' > "$FIXTURES/ws/.bazelversion"
printf '9.0.0\n' > "$FIXTURES/other-bazel/.bazelversion"
cd "$FIXTURES/ws" || exit 1

# No sudo here: this stand-in runs its command as this user, so proxy_observe's privileged
# kill -0 meets this shell's own stand-in processes.
sudo() {
  if [ "$1" = -n ]; then shift; fi
  "$@"
}
# No Bazel here: an inspected root has no output base.
output_base() { :; }

# expect <case> <ok> <expected> [<detail>]
expect() { emit_check "$1" "$2" "$3" "${4:-null}" observer-fixture "$1"; }

# retained_zip <name-prefix>: the first retained <name-prefix>*.zip.
retained_zip() {
  local zip
  for zip in "$RETAINED/$1"*.zip; do
    if [ -f "$zip" ]; then
      printf '%s\n' "$zip"
      return 0
    fi
  done
  return 1
}

# 1. proxy_observe.
proxy_fixture() {
  local ok=false
  proxy_observe "$3" "$4"
  if [ "$PROXY_OBSERVED" = "$2" ]; then ok=true; fi
  expect "$1" "$ok" "proxy_observe: observed $2" "$PROXY_OBSERVATION"
}
dir=$(case_dir proxy-fixtures)
sleep 600 &
sudo_stand_in=$!
sleep 600 &
proxy_stand_in=$!
STAND_INS=("$sudo_stand_in" "$proxy_stand_in")
printf 'ci-fault-proxy: mode=recover bind=127.0.0.1 port=1 hosts=every host pid=%s\nci-fault-proxy: pass CONNECT bcr.bazel.build:443\n' \
  "$proxy_stand_in" > "$dir/running.log"
: > "$dir/empty.log"
printf 'ci-fault-proxy: pass CONNECT bcr.bazel.build:443\n' > "$dir/no-pid.log"
proxy_fixture proxy:running true "$sudo_stand_in" "$dir/running.log"
proxy_fixture proxy:empty-log false "$sudo_stand_in" "$dir/empty.log"
proxy_fixture proxy:log-names-no-pid false "$sudo_stand_in" "$dir/no-pid.log"
kill "$proxy_stand_in"
wait "$proxy_stand_in" 2> /dev/null
proxy_fixture proxy:proxy-ended-sudo-alive false "$sudo_stand_in" "$dir/running.log"
kill "$sudo_stand_in"
wait "$sudo_stand_in" 2> /dev/null
STAND_INS=()
proxy_fixture proxy:ended-before-observation false "$sudo_stand_in" "$dir/running.log"

# 2. fetch_judgment.
fetch_judgment_controls fixture
(cd "$FIXTURES/other-bazel" &&
  fetch_control fetch:other-bazel-version "$(case_dir fixture-fetch-controls)/file-copy.json" false false null)
if [ -n "$RETAINED" ]; then
  for zip in "$RETAINED"/proof-platform-*.zip; do
    [ -f "$zip" ] || continue
    lane=$(basename "$zip" .zip)
    for stream in outage-lint/bep.json outage-lint/aquery.bep.json outage-lint-base/bep.json \
      outage-lint-base/aquery.bep.json outage-resolution-build/bep.json; do
      name=retained-fetch:$lane:$stream
      dir=$(case_dir "$name")
      ok=false
      want=true
      predicate='.stream.stream_complete and .stream.succeeded'
      if [ "$stream" = outage-lint/bep.json ]; then
        want=false
        predicate='.stream.stream_complete and (.stream.succeeded | not) and .stream.exit_code == "BUILD_FAILURE"'
      fi
      FETCH_DETAIL=null
      if unzip -p "$zip" "cases/$stream" > "$dir/bep.json"; then
        fetch_judgment "$dir/bep.json" "$dir"
        if [ "$FETCH_OK" = "$want" ] && [ -s "$dir/unaccounted-successes.json" ] && printf '%s' "$FETCH_DETAIL" |
          jq -e ".judged and .unaccounted_successes == 0 and $predicate" > /dev/null; then ok=true; fi
      fi
      expect "$name" "$ok" "the retained complete stream keeps its judgment, 0 unaccounted successes, passes $want" "$FETCH_DETAIL"
    done
  done
fi

# 3. scan_invocation and inspect_secrets.
secret_scan_control fixture-scan-control
SECRET_VALUES=$WORK/synthetic-values
LEGION_PROOF_CANARY=legion-proof-canary-$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
printf '%s\n' "$LEGION_PROOF_CANARY" > "$SECRET_VALUES"
invocation=$(case_dir fixture-population-lint)
{
  printf '%s\n' '{"id":{"started":{"uuid":"legion-proof-fixture"}},"started":{"command":"test"}}'
  printf '{"id":{"progress":{"opaqueCount":1}},"progress":{"stderr":"%s\\n"}}\n' "$LEGION_PROOF_CANARY"
  printf '%s\n' '{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}'
  printf '%s\n' '{"id":{"buildMetrics":{}},"lastMessage":true}'
} > "$invocation/bep.json"
printf '%s\n' '[{"label":"//.github/scripts:biome_tree_check","mnemonic":"NativeLint","outputs":["bazel-out/fixture/biome.result.json"]}]' \
  > "$invocation/expected-actions.json"
inner=$FIXTURES/inner-results.jsonl
: > "$inner"
(
  RESULTS_FILE=$inner
  inspect_secrets fixture-canary-absent absent "$FIXTURES/no-root" "$invocation"
) > "$FIXTURES/inspect.log" 2>&1
inspection=$(jq -c -s '[.[] | select(.case == "fixture-canary-absent")] | .[0] // null' "$inner")
ok=false
if printf '%s' "$inspection" | jq -e '.ok == false and .detail.evidence_complete == false
  and .detail.build_event_lines_with_a_value == 1 and .detail.command_line_event_lines_with_a_value == 0
  and .detail.invocations[0].stream.stream_complete and (.detail.invocations[0].stream.succeeded | not)
  and .detail.invocations[0].labels["//.github/scripts:biome_tree_check"] == false' > /dev/null; then ok=true; fi
expect scan:inspect-absent-failed-stream "$ok" \
  "inspect_secrets absent counts the canary value of a complete failed stream and refuses" \
  "$(printf '%s' "$inspection" | jq -c '.detail // null')"
if [ -n "$RETAINED" ] && zip=$(retained_zip proof-isolation-); then
  invocation=$(case_dir retained-population-lint)
  value=legion-proof-fixture-$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
  printf '%s\n' "$value" > "$WORK/retained-values"
  : > "$WORK/retained-keys"
  : > "$WORK/retained-files"
  ok=false
  facts=null
  if unzip -p "$zip" cases/population-lint/bep.json > "$WORK/population-lint.bep.json"; then
    # The value as one progress event before the stream's last line, its lastMessage event.
    {
      sed '$d' "$WORK/population-lint.bep.json"
      printf '{"id":{"progress":{"opaqueCount":9999}},"progress":{"stderr":"%s\\n"}}\n' "$value"
      tail -n 1 "$WORK/population-lint.bep.json"
    } > "$invocation/bep.json"
    facts=$(scan_invocation "$invocation" "$WORK/retained-values" "" "$WORK/retained-keys" "$WORK/retained-files")
    if printf '%s' "${facts:-null}" | jq -e '.stream.stream_complete and (.stream.succeeded | not)
      and .event_lines_with_a_value == 1 and .command_line_event_lines_with_a_value == 0
      and .scan_complete and (.complete | not)' > /dev/null; then ok=true; fi
  fi
  expect scan:retained-failed-population-lint "$ok" \
    "a value added to the retained complete failed population-lint stream is counted" "${facts:-null}"
fi

# 4. kernel_judgment.
PREFIX='legion-pf-1 '
API_SAMPLE='4	20.29.134.17'
kernel_record() {
  case $1 in
    ICMP)
      printf '[    1.000000] %sIN= OUT=eth0 SRC=10.1.0.178 DST=%s LEN=84 TOS=0x00 PREC=0x00 TTL=64 ID=1 DF PROTO=ICMP TYPE=8 CODE=0 ID=1 SEQ=1 UID=1001 GID=1001 \n' \
        "$PREFIX" "$2"
      ;;
    *)
      printf '[    1.000000] %sIN= OUT=eth0 SRC=10.1.0.178 DST=%s LEN=60 TOS=0x00 PREC=0x00 TTL=64 ID=1 DF PROTO=%s SPT=40000 DPT=%s WINDOW=64240 RES=0x00 SYN URGP=0 UID=1001 GID=1001 \n' \
        "$PREFIX" "$2" "$1" "$3"
      ;;
  esac
}
kernel_counters() {
  printf 'Chain OUTPUT (policy ACCEPT 10 packets, 1000 bytes)\n    pkts      bytes target     prot opt in     out     source               destination\n %7s      900 LOG        0    --  *      !lo     0.0.0.0/0            0.0.0.0/0            cgroup legion-proof-fill-1 ctstate NEW LOG flags 8 level 4 prefix "%s"\n' \
    "$3" "$PREFIX" > "$1/iptables$2-counters.txt"
}
# kernel_base <dir> <v4-packets> <v6-packets> <record...>: a contacts directory as the isolation
# job keeps it. Each record is "PROTOCOL DESTINATION [PORT]".
kernel_base() {
  local dir=$1 v4=$2 v6=$3 record protocol destination port
  shift 3
  printf '%s\n' "$API_SAMPLE" > "$dir/api-addresses-before.tsv"
  printf '%s\n' "$API_SAMPLE" > "$dir/api-addresses-after.tsv"
  printf '20.29.134.17\tapi.github.com\n20.29.134.23\tgithub.com\n142.251.45.145\tproxy.golang.org\n' \
    > "$dir/denied-host-addresses.tsv"
  : > "$dir/kernel-connections.log"
  for record in "$@"; do
    read -r protocol destination port <<< "$record"
    kernel_record "$protocol" "$destination" "$port" >> "$dir/kernel-connections.log"
  done
  kernel_counters "$dir" 4 "$v4"
  kernel_counters "$dir" 6 "$v6"
}
# kernel_fixture <case> <families> <v4-packets> <v6-packets> <direct-ok> <jq predicate> <record...>
kernel_fixture() {
  local name=$1 families=$2 v4=$3 v6=$4 want=$5 predicate=$6 dir direct=false ok=false judgment=null
  shift 6
  dir=$(case_dir "$name")
  kernel_base "$dir" "$v4" "$v6" "$@"
  if kernel_judgment "$dir" "$PREFIX" "$families" 2> "$dir/judgment-error.log"; then
    judgment=$(cat "$dir/kernel-judgment.json")
    if printf '%s' "$judgment" | direct_traffic_ok; then direct=true; fi
    if [ "$direct" = "$want" ] && printf '%s' "$judgment" | jq -e "$predicate" > /dev/null; then ok=true; fi
  fi
  expect "$name" "$ok" "kernel_judgment: direct traffic ok $want, $predicate" "$judgment"
}
CALIBRATION=("TCP 1.1.1.1 443" "TCP 1.0.0.1 443")
kernel_fixture kernel:calibration-only "4 6" 2 0 true \
  '.complete and .attributed_direct == [] and .unattributed_direct == [] and .outside_control_packets == 0' \
  "${CALIBRATION[@]}"
kernel_fixture kernel:attributed-direct "4 6" 3 0 true \
  '.complete and (.attributed_direct | map(.hosts)) == [["proxy.golang.org"]] and .unattributed_direct == []' \
  "${CALIBRATION[@]}" "TCP 142.251.45.145 443"
kernel_fixture kernel:unattributed-direct "4 6" 3 0 false \
  '.complete and (.unattributed_direct | map(.destination)) == ["140.82.113.24"]' \
  "${CALIBRATION[@]}" "TCP 140.82.113.24 443"
kernel_fixture kernel:api-destination "4 6" 3 0 false \
  '.complete and .api_destinations == ["20.29.134.17"]' \
  "${CALIBRATION[@]}" "TCP 20.29.134.17 443"
kernel_fixture kernel:udp-dns-unattributed "4 6" 3 0 false \
  '.complete and (.unattributed_direct | map([.protocol, .destination, .port])) == [["UDP", "8.8.8.8", 53]]' \
  "${CALIBRATION[@]}" "UDP 8.8.8.8 53"
kernel_fixture kernel:icmp-unattributed "4 6" 3 0 false \
  '.complete and (.unattributed_direct | map([.protocol, .destination, .port])) == [["ICMP", "9.9.9.9", null]]' \
  "${CALIBRATION[@]}" "ICMP 9.9.9.9"
kernel_fixture kernel:counter-mismatch "4 6" 3 0 false '.complete == false' "${CALIBRATION[@]}"
kernel_fixture kernel:no-after-calibration "4 6" 1 0 false \
  '.complete == false and .calibration_packets["1.0.0.1"] == 0' "TCP 1.1.1.1 443"
kernel_fixture kernel:outside-control-logged "4 6" 3 0 false \
  '.complete == false and .outside_control_packets == 1' "${CALIBRATION[@]}" "TCP 1.1.1.1 80"
kernel_fixture kernel:no-rule-installed "" 2 0 false '.complete == false' "${CALIBRATION[@]}"
API_SAMPLE=$(printf '4\t20.29.134.17\n6\t2606:50c0:8000::64')
kernel_fixture kernel:ipv6-api-address-without-ipv6-rule "4" 2 0 false '.complete == false' "${CALIBRATION[@]}"
API_SAMPLE='4	20.29.134.17'
dir=$(case_dir kernel:unparseable-record)
kernel_base "$dir" 1 0 "TCP 1.1.1.1 443"
printf '[    1.000000] %sIN= OUT=eth0 no destination field\n' "$PREFIX" > "$dir/kernel-connections.log"
ok=false
if ! kernel_judgment "$dir" "$PREFIX" "4 6" 2> "$dir/judgment-error.log"; then ok=true; fi
expect kernel:unparseable-record "$ok" "kernel_judgment fails on a record without a destination" null
if [ -n "$RETAINED" ] && zip=$(retained_zip proof-isolation-); then
  dir=$(case_dir retained-kernel)
  for member in api-addresses-before.tsv api-addresses-after.tsv denied-host-addresses.tsv kernel-connections.log \
    iptables4-counters.txt iptables6-counters.txt kernel-log-families.txt; do
    unzip -p "$zip" "cases/fill-contacts/$member" > "$dir/$member"
  done
  prefix=$(sed -n 's/.*prefix "\(legion-pf-[0-9]*\) ".*/\1 /p' "$dir/iptables4-counters.txt" | head -n 1)
  families=$(sed -n 's/^kernel connection logging for IP versions://p' "$dir/kernel-log-families.txt")
  ok=false
  judgment=null
  if kernel_judgment "$dir" "$prefix" "$families" 2> "$dir/judgment-error.log"; then
    judgment=$(cat "$dir/kernel-judgment.json")
    if ! printf '%s' "$judgment" | direct_traffic_ok && printf '%s' "$judgment" | jq -e '
      .complete and .api_destinations == [] and .attributed_direct == [] and (.unattributed_direct | length) == 13
    ' > /dev/null; then ok=true; fi
  fi
  expect kernel:retained-runner-uid-flows "$ok" \
    "the retained run's 13 direct flows are unattributed, so its observation is refused" "$judgment"
fi

jq -c 'select(.ok != true)' "$RESULTS_FILE"
proof_finish
exit "$?"

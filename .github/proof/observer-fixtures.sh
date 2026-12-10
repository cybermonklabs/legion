#!/usr/bin/env bash
# Fixtures of the INFRA-8352 proof carrier's corrected observers: disposable development proof of
# lib.sh's judgments over synthetic and retained observations. It is never a permanent suite, and
# no result of it substitutes for the carrier's CI run. It needs bash, jq, python3, grep, sed and
# od, and for the retained fixtures unzip; it uses no network, sudo, Bazel, namespace or build.
#   proxy_observe    a running stand-in proxy is observed; one that ended before its observation,
#                    a live sudo whose proxy ended, an empty log and a log naming no pid are not.
#   fetch_judgment   fetch_judgment_controls, the platform job's own controls (https success
#                    refused, file: copy accounted, failed build judged and refused, no lastMessage
#                    never judged); another Bazel version is never judged. Given run 48416414161,
#                    each of its four lanes' complete failed outage-lint stream keeps its judgment
#                    and is refused, and each of its complete successful streams passes.
#   scan_invocation  secret_scan_control, the isolation job's own control (a value in a complete
#                    failed stream and in a cut stream counted); inspect_secrets absent over a
#                    complete failed stream that holds a canary value counts it and refuses. Given
#                    run 48416414161, its complete failed population-lint stream with a synthetic
#                    value added counts that value.
#   kernel_judgment  calibration alone passes and an attributed flow is recorded; an unattributed
#                    TCP, UDP or ICMP flow, an API destination, a counter mismatch, a missing
#                    calibration, a logged outside control, a missing rule family and an
#                    unparseable record are each refused. The resolver capture: a captured answer
#                    to a lookup of a declared host, or to the origin of its CNAME chain,
#                    attributes the flow; an answer only for an undeclared name, or one before the
#                    begin marker or after the end marker, leaves it unattributed; an answer for
#                    api.github.com makes an API destination, also where a declared host had the
#                    same answer; a missing, empty or never started capture, a missing marker, a
#                    missing control lookup, one only before its control marker, one outside the
#                    fill's cgroup or of an undeclared host, and a capture ended early are each
#                    incomplete; an unparseable record inside the window fails the judgment. Given
#                    the retained runs: run 48416414161's 13 direct flows of the runner's uid are
#                    unattributed, and run 48460626064's one flow to 192.178.218.207 is, and
#                    neither run holds a resolver capture, so each is refused.
# Usage: bash .github/proof/observer-fixtures.sh [<directory of retained proof-*.zip artifacts>...]
# The retained fixtures find each run's artifacts by the run_id of the identity.json they hold, at
# the zip's root or under its one top directory; given any directory, a run's missing artifact is
# a failed fixture. Each fixture is one results.jsonl row, printed as it is judged. Exit 0 when
# every fixture holds.

# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

RETAINED_DIRS=("$@")
# The carrier runs whose retained artifacts the fixtures read.
OLD_RUN=48416414161
NEW_RUN=48460626064
TAB=$(printf '\t')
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

# retained_zips <name-prefix> <run-id>: each retained <name-prefix>*.zip of that run, as
# "<zip><TAB><member root>" lines; the member root is empty, or the zip's top directory and a slash.
retained_zips() {
  local dir zip found root
  for dir in "${RETAINED_DIRS[@]}"; do
    for zip in "$dir/$1"*.zip; do
      [ -f "$zip" ] || continue
      found=$(unzip -Z1 "$zip" 2> /dev/null | sed -n -E 's#^(([^/]+/)?)identity\.json$#root=\1#p' | head -n 1)
      [ -n "$found" ] || continue
      root=${found#root=}
      if [ "$(unzip -p "$zip" "${root}identity.json" 2> /dev/null | jq -r '.run_id // empty' 2> /dev/null)" = "$2" ]; then
        printf '%s\t%s\n' "$zip" "$root"
      fi
    done
  done
}

# retained_artifact <case> <name-prefix> <run-id> <count>: given any retained directory, that run
# must have exactly <count> such artifacts; RETAINED_LINES holds them.
retained_artifact() {
  local ok=false found
  RETAINED_LINES=$(retained_zips "$2" "$3")
  found=$(printf '%s' "$RETAINED_LINES" | grep -c .)
  if [ "$found" -eq "$4" ]; then ok=true; fi
  expect "$1" "$ok" "exactly $4 retained $2*.zip of run $3 among the given directories" \
    "$(jq -cn --argjson found "$found" --arg zips "$RETAINED_LINES" '{found: $found, zips: ($zips | split("\n") | map(select(. != "")))}')"
  [ "$ok" = true ]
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
if [ "${#RETAINED_DIRS[@]}" -gt 0 ] && retained_artifact "retained-artifacts:$OLD_RUN:platform" proof-platform- "$OLD_RUN" 4; then
  while IFS="$TAB" read -r zip root; do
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
      if unzip -p "$zip" "${root}cases/$stream" > "$dir/bep.json"; then
        fetch_judgment "$dir/bep.json" "$dir"
        if [ "$FETCH_OK" = "$want" ] && [ -s "$dir/unaccounted-successes.json" ] && printf '%s' "$FETCH_DETAIL" |
          jq -e ".judged and .unaccounted_successes == 0 and $predicate" > /dev/null; then ok=true; fi
      fi
      expect "$name" "$ok" "the retained complete stream keeps its judgment, 0 unaccounted successes, passes $want" "$FETCH_DETAIL"
    done
  done <<< "$RETAINED_LINES"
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
if [ "${#RETAINED_DIRS[@]}" -gt 0 ] && retained_artifact "retained-artifacts:$OLD_RUN:isolation" proof-isolation- "$OLD_RUN" 1; then
  zip=${RETAINED_LINES%%"$TAB"*}
  root=${RETAINED_LINES#*"$TAB"}
  invocation=$(case_dir retained-population-lint)
  value=legion-proof-fixture-$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
  printf '%s\n' "$value" > "$WORK/retained-values"
  : > "$WORK/retained-keys"
  : > "$WORK/retained-files"
  ok=false
  facts=null
  if unzip -p "$zip" "${root}cases/population-lint/bep.json" > "$WORK/population-lint.bep.json"; then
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

# 4. kernel_judgment and the resolver capture it reads.
PREFIX='legion-pf-1 '
API_SAMPLE='4	20.29.134.17'
# dns_record <state> <question>[><question>...] [<answer>...]: one record as
# `resolvectl monitor --json=short` prints it. Several questions are a CNAME chain's collected
# questions, its origin first, and the last is the record's question. Each answer is
# "A|AAAA|CNAME <owner> <address|target>", in its typed rr form and its raw wire form, or in its
# raw wire form alone after "raw:".
dns_record() {
  python3 - "$@" << 'PY'
import base64
import ipaddress
import json
import struct
import sys


def wire_name(name):
    return b"".join(bytes([len(label)]) + label.encode() for label in name.split(".")) + b"\0"


state, chain, *answers = sys.argv[1:]
names = chain.split(">")
record = {"state": state, "question": [{"class": 1, "type": 1, "name": names[-1]}]}
if len(names) > 1:
    record["collectedQuestions"] = [{"class": 1, "type": 1, "name": name} for name in names]
if state == "rcode-failure":
    record["rcode"] = 3
for spec in answers:
    raw_only = spec.startswith("raw:")
    kind, owner, value = (spec[4:] if raw_only else spec).split()
    rtype = {"A": 1, "AAAA": 28, "CNAME": 5}[kind]
    key = {"class": 1, "type": rtype, "name": owner}
    if kind == "CNAME":
        rdata, rr = wire_name(value), {"key": key, "name": value}
    else:
        rdata = ipaddress.ip_address(value).packed
        rr = {"key": key, "address": list(rdata)}
    raw = base64.b64encode(wire_name(owner) + struct.pack("!HHIH", rtype, 1, 60, len(rdata)) + rdata).decode()
    record.setdefault("answer", []).append({"raw": raw, "ifindex": 2} if raw_only else {"rr": rr, "raw": raw, "ifindex": 2})
print(json.dumps(record, separators=(",", ":")))
PY
}
DNS_TAG=legion-proof-dns-1-fixture
DNS_CGROUP=/legion-proof-fill-1
DNS_BEGIN=$(dns_record rcode-failure "$DNS_TAG-begin.example.com")
DNS_CONTROL_MARK=$(dns_record rcode-failure "$DNS_TAG-control.example.com")
DNS_CONTROL=$(dns_record success bcr.bazel.build 'A bcr.bazel.build 185.199.108.153')
DNS_END=$(dns_record rcode-failure "$DNS_TAG-end.example.com")
# The records a fixture adds before the begin marker, inside the window before the control
# marker, and after the end marker; DNS_PLANT names one fault of the capture, or none.
DNS_BEFORE=()
DNS_WINDOW=()
DNS_AFTER=()
DNS_PLANT=none
# dns_base <dir>: the resolver capture and its facts, as the isolation job keeps them.
dns_base() {
  local dir=$1 started=true alive=true control_cgroup=$DNS_CGROUP record
  printf '%s\n' api.github.com bcr.bazel.build dl.google.com github.com proxy.golang.org > "$dir/denied-hosts.txt"
  if [ "$DNS_PLANT" = control-undeclared ]; then
    printf '%s\n' api.github.com dl.google.com github.com proxy.golang.org > "$dir/denied-hosts.txt"
  fi
  {
    for record in "${DNS_BEFORE[@]}"; do printf '%s\n' "$record"; done
    if [ "$DNS_PLANT" != no-begin ]; then printf '%s\n' "$DNS_BEGIN"; fi
    for record in "${DNS_WINDOW[@]}"; do printf '%s\n' "$record"; done
    if [ "$DNS_PLANT" = control-before-marker ]; then printf '%s\n' "$DNS_CONTROL"; fi
    if [ "$DNS_PLANT" != no-control-marker ]; then printf '%s\n' "$DNS_CONTROL_MARK"; fi
    case $DNS_PLANT in
      no-control | control-before-marker) ;;
      *) printf '%s\n' "$DNS_CONTROL" ;;
    esac
    if [ "$DNS_PLANT" != no-end ]; then printf '%s\n' "$DNS_END"; fi
    for record in "${DNS_AFTER[@]}"; do printf '%s\n' "$record"; done
  } > "$dir/dns-capture.jsonl"
  case $DNS_PLANT in
    tool-absent)
      started=false
      : > "$dir/dns-capture.jsonl"
      ;;
    empty) : > "$dir/dns-capture.jsonl" ;;
    control-outside-cgroup) control_cgroup=/system.slice/runner-provisioner.service ;;
    ended-early) alive=false ;;
  esac
  jq -n --argjson started "$started" --argjson alive "$alive" --arg tag "$DNS_TAG" \
    --arg control "$control_cgroup" --arg fill "$DNS_CGROUP" '
    {tool: "resolvectl monitor --json=short", started: $started, alive_at_end: $alive,
     begin_marker: ($tag + "-begin.example.com"), control_marker: ($tag + "-control.example.com"),
     control_host: "bcr.bazel.build", control_cgroup: $control, fill_cgroup: $fill,
     end_marker: ($tag + "-end.example.com")}' > "$dir/dns-capture.json"
  if [ "$DNS_PLANT" = missing ]; then rm -f "$dir/dns-capture.json" "$dir/dns-capture.jsonl"; fi
}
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
# job keeps it, its resolver capture included. Each record is "PROTOCOL DESTINATION [PORT]".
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
  dns_base "$dir"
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

# The resolver capture: which answers attribute a flow.
DNS_WINDOW=("$(dns_record success dl.google.com 'A dl.google.com 142.250.80.46')")
kernel_fixture dns:declared-answer-attributes "4 6" 3 0 true \
  '.complete and .dns_capture.complete and .unattributed_direct == []
   and (.attributed_direct | map([.destination, .hosts, .evidence])) == [["142.250.80.46", ["dl.google.com"], ["capture"]]]' \
  "${CALIBRATION[@]}" "TCP 142.250.80.46 443"
DNS_WINDOW=(
  "$(dns_record success dl.google.com 'CNAME dl.google.com www3.l.google.com' 'A www3.l.google.com 142.250.80.78')"
  "$(dns_record success 'dl.google.com>www3.l.google.com' 'raw:AAAA www3.l.google.com 2607:f8b0:4004:c1b::5b')"
)
kernel_fixture dns:cname-chain-origin-attributes "4 6" 3 1 true \
  '.complete and .unattributed_direct == [] and (.attributed_direct | map([.destination, .hosts]))
   == [["142.250.80.78", ["dl.google.com"]], ["2607:f8b0:4004:c1b::5b", ["dl.google.com"]]]' \
  "${CALIBRATION[@]}" "TCP 142.250.80.78 443" "TCP 2607:f8b0:4004:c1b::5b 443"
DNS_WINDOW=("$(dns_record success storage.googleapis.com 'A storage.googleapis.com 192.178.218.207')")
kernel_fixture dns:undeclared-answer-unattributed "4 6" 3 0 false \
  '.complete and .attributed_direct == []
   and (.unattributed_direct | map([.destination, .answered_for])) == [["192.178.218.207", ["storage.googleapis.com"]]]' \
  "${CALIBRATION[@]}" "TCP 192.178.218.207 443"
DNS_WINDOW=(
  "$(dns_record success api.github.com 'A api.github.com 140.82.112.6')"
  "$(dns_record success github.com 'A github.com 140.82.112.6')"
)
kernel_fixture dns:api-answer-is-api-destination "4 6" 3 0 false \
  '.complete and .api_destinations == ["140.82.112.6"] and .dns_capture.api_answers == ["140.82.112.6"]
   and .attributed_direct == [] and .unattributed_direct == []' \
  "${CALIBRATION[@]}" "TCP 140.82.112.6 443"
DNS_WINDOW=()
# An answer before the begin marker, another after the end marker, and a last line cut as a
# stopped monitor can leave it: none counts, and the cut line outside the window fails nothing.
DNS_BEFORE=("$(dns_record success dl.google.com 'A dl.google.com 142.250.80.46')")
DNS_AFTER=("$(dns_record success dl.google.com 'A dl.google.com 142.250.80.46')" '{"state":"success","question":[{"cla')
kernel_fixture dns:answers-outside-window-unattributed "4 6" 3 0 false \
  '.complete and .attributed_direct == [] and (.unattributed_direct | map(.destination)) == ["142.250.80.46"]
   and .dns_capture.declared_answers == {"185.199.108.153": ["bcr.bazel.build"]}' \
  "${CALIBRATION[@]}" "TCP 142.250.80.46 443"
DNS_BEFORE=()
DNS_AFTER=()
# Each fault of the capture or its control leaves the observation incomplete, so it is refused
# though the kernel side is complete and no direct flow is unattributed.
dns_incomplete_fixture() {
  DNS_PLANT=$2
  kernel_fixture "$1" "4 6" 2 0 false \
    ".kernel_complete and (.complete | not) and (.dns_capture.complete | not) and any(.dns_capture.missing[]; . == \"$3\")" \
    "${CALIBRATION[@]}"
  DNS_PLANT=none
}
dns_incomplete_fixture dns:capture-missing missing "no capture facts"
dns_incomplete_fixture dns:capture-empty empty "an empty capture"
dns_incomplete_fixture dns:capture-tool-absent tool-absent "the capture tool did not start"
dns_incomplete_fixture dns:no-begin-marker no-begin "no begin marker"
dns_incomplete_fixture dns:no-end-marker no-end "no end marker after the begin marker"
dns_incomplete_fixture dns:no-control-marker no-control-marker "no control marker inside the window"
dns_incomplete_fixture dns:control-missing no-control "no answered lookup of the control host after the control marker"
dns_incomplete_fixture dns:control-before-its-marker control-before-marker \
  "no answered lookup of the control host after the control marker"
dns_incomplete_fixture dns:control-outside-fill-cgroup control-outside-cgroup "the control lookup did not run in the fill's cgroup"
dns_incomplete_fixture dns:control-host-undeclared control-undeclared "the control host is not a declared host"
dns_incomplete_fixture dns:capture-ended-early ended-early "the capture was not running at the end of the window"
DNS_WINDOW=('{"state":"success","question":[{"cla')
dir=$(case_dir dns:unparseable-window-record)
kernel_base "$dir" 2 0 "${CALIBRATION[@]}"
DNS_WINDOW=()
ok=false
if ! kernel_judgment "$dir" "$PREFIX" "4 6" 2> "$dir/judgment-error.log"; then ok=true; fi
expect dns:unparseable-window-record "$ok" "kernel_judgment fails on an unparseable resolver record inside the window" null

# retained_kernel_fixture <case> <run> <expected> <jq predicate>: the fill-contacts directory of
# that run's retained isolation artifact, with the run's declared hosts beside it where the
# directory has no copy, judged; its observation must be refused and meet the predicate.
retained_kernel_fixture() {
  local name=$1 run=$2 line zip root dir member prefix families ok=false judgment=null
  dir=$(case_dir "$name")
  line=$(retained_zips proof-isolation- "$run" | head -n 1)
  if [ -n "$line" ]; then
    zip=${line%%"$TAB"*}
    root=${line#*"$TAB"}
    for member in api-addresses-before.tsv api-addresses-after.tsv denied-host-addresses.tsv kernel-connections.log \
      iptables4-counters.txt iptables6-counters.txt kernel-log-families.txt denied-hosts.txt dns-capture.json \
      dns-capture.jsonl; do
      unzip -p "$zip" "${root}cases/fill-contacts/$member" > "$dir/$member" 2> /dev/null || rm -f "$dir/$member"
    done
    if [ ! -f "$dir/denied-hosts.txt" ]; then
      unzip -p "$zip" "${root}denied-hosts.tsv" 2> /dev/null | cut -f 1 > "$dir/denied-hosts.txt"
    fi
    prefix=$(sed -n 's/.*prefix "\(legion-pf-[0-9]*\) ".*/\1 /p' "$dir/iptables4-counters.txt" | head -n 1)
    families=$(sed -n 's/^kernel connection logging for IP versions://p' "$dir/kernel-log-families.txt")
    if kernel_judgment "$dir" "$prefix" "$families" 2> "$dir/judgment-error.log"; then
      judgment=$(cat "$dir/kernel-judgment.json")
      if ! printf '%s' "$judgment" | direct_traffic_ok && printf '%s' "$judgment" | jq -e "$4" > /dev/null; then ok=true; fi
    fi
  fi
  expect "$name" "$ok" "$3" "$judgment"
}
if [ "${#RETAINED_DIRS[@]}" -gt 0 ]; then
  retained_kernel_fixture kernel:retained-runner-uid-flows "$OLD_RUN" \
    "run $OLD_RUN's 13 direct flows are unattributed and it holds no resolver capture, so its observation is refused" \
    '.kernel_complete and (.complete | not) and (.dns_capture.complete | not) and any(.dns_capture.missing[]; . == "no capture")
     and .api_destinations == [] and .attributed_direct == [] and (.unattributed_direct | length) == 13'
  retained_artifact "retained-artifacts:$NEW_RUN:isolation" proof-isolation- "$NEW_RUN" 1
  retained_kernel_fixture "kernel:retained-$NEW_RUN-no-capture" "$NEW_RUN" \
    "run $NEW_RUN's flow to 192.178.218.207 is unattributed and it holds no resolver capture, so its observation is refused" \
    '.kernel_complete and (.complete | not) and (.dns_capture.complete | not) and any(.dns_capture.missing[]; . == "no capture")
     and .api_destinations == [] and (.attributed_direct | map(.hosts)) == [["golang.org", "proxy.golang.org"], ["golang.org", "proxy.golang.org"]]
     and (.unattributed_direct | map([.protocol, .destination, .port])) == [["TCP", "192.178.218.207", 443]]'
fi

jq -c 'select(.ok != true)' "$RESULTS_FILE"
proof_finish
exit "$?"

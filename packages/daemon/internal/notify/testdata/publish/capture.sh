#!/usr/bin/env bash
# capture.sh makes the fixtures of the answers the Envoy listener's publish route gives a role
# publish request, one <id>.json per answer (README.md beside it lists the answers and the fixture
# layout, and says how to run this script). It builds packages/envoy/cmd/listener at the commit it
# is given, with the nats-server that commit's packages/envoy/go.mod requires, runs them on this
# machine's loopback, puts the role, the registry, the stream and NATS in each state through the
# listener's own routes, the nats CLI and the NATS servers' processes, and makes each request
# through the capture program (packages/daemon/internal/notify/publishcapture), built at the
# commit this script is checked out at, whose notify.HTTPPublisher.Publish sends an owner-step
# notice and whose own http.RoundTripper saves the request beside the answer.
#
#   CAPTURE_RUN=<run> capture.sh [--kept] <listener commit> [<answer id>...]
#
# With no answer id it attempts every confirming-listener answer in its list, retaining
# mismatches and continuing to later answers. 504-receipt-timeout is an older listener's answer
# and is attempted only when named:
#
#   capture.sh 69d535656cbbd4b0138e0e5fd0f265ccd727a8bf 413-forward-too-large 413-forward-relay-room
#   capture.sh d05a4bb416e691aafc56df0016894fd367116e2a 504-receipt-timeout
#
# It is heavy work: it compiles the listener and runs up to five NATS servers and two listeners at
# once, so it runs in a build Job or a CI step, never in an issue pod. It needs go, git, curl,
# python3 and jq. The script checks the selected fixtures' loopback ports before building and
# fetches the nats CLI it uses (natscli v0.5.2, the natscli row of .github/ci-tools.yaml, with
# .github/scripts/fetch-ci-tool.sh). Every listener and NATS server it starts listens on loopback
# alone.
#
# A listener of a commit whose tree holds packages/envoy/internal/testnats/cmd/fixturebuckets
# creates none of the buckets it copies, and keeps its /v1 shut until its NATS server holds them.
# For such a commit the script builds that command too, in the listener's worktree, from the same
# commit, and runs it on each NATS server before the first listener there (provision_buckets); it
# needs nothing but go to build. A listener of an older commit, such as either above, creates its
# buckets itself and its tree holds no fixturebuckets: the script builds none for it and starts its
# listeners on bare servers. The command is never built from this checkout for
# another commit's listener, and a failed build or provisioning fails the run.
#
# Environment:
#   CAPTURE_RUN   required: what each fixture's run holds, a placeholder for the run that made it
#                 (job/<capture-job>), which names no host and no private name
#   CAPTURE_OUT   where the fixtures are written (default: fixtures/ in CAPTURE_WORK); copy them
#                 into this directory after the run
#   CAPTURE_WORK  scratch directory, kept with every process's log (default: a new mktemp -d);
#                 set beneath the Job's collected output, separately for each command
#
# Each fixture names the checkout's HEAD as the commit the capture program was built at (base),
# and the program and the notify test binary are built from the checkout's packages/daemon, whose
# go.mod replaces github.com/sjawhar/envoy with ../envoy. So the script refuses to start when git
# status shows a change under packages/daemon or packages/envoy, before it builds anything.
#
# Each capture removes its fixture from CAPTURE_OUT before it publishes, so a capture that writes
# no fixture leaves none to judge. Each fixture is written whatever the listener answered, and then
# judged by the rules of ../../publish_answers_test.go and ../../publish_kept_answers_test.go, their
# one copy: the notify test binary, built once from this checkout, runs the judge of the run's
# mode (judged_test) over a directory that holds that fixture alone, as the subtest of the
# fixture's id, and the fixture passes only where the binary exits 0 and prints the PASS line of
# that test and of that subtest (judge). The run exits 0 when every fixture passed; 1 when one did
# not, a capture wrote none, or the relay-room search met an answer it cannot use
# (relay_band_answer), after it has written every fixture it could; 2 when it refuses to start (no
# listener commit, no CAPTURE_RUN, or a change under packages/daemon or packages/envoy); and, when
# a step of the run fails, such as a server that does not start within its bound, 1 where the
# script stops the run itself (die), else the status of the command that failed (set -e).
set -euo pipefail

usage() {
	echo "usage: CAPTURE_RUN=<run> capture.sh [--kept] <listener commit> [<answer id>...]" >&2
	echo "       capture.sh --check-ports   checks all capture ports without building or starting services" >&2
	echo "  writes the fixtures to CAPTURE_OUT, else to fixtures/ in CAPTURE_WORK" >&2
}

die() {
	echo "capture.sh: $*" >&2
	exit 1
}

# Keep listener ports below gVisor's ephemeral range (16000–65535). A runner server or client
# socket can claim a port in that range between an availability check and the listener's start.
main_port=15020
gate_port=15021
oidc_port=15022
open_port=15023
cluster_port=15030
full_port=15040
receipt_port=15050
issuer_port=15059
main_ports=(4221 8221 "$main_port")
cluster_ports=(4231 4232 4233 6231 6232 6233 8231 8232 8233 "$cluster_port")
full_ports=(4241 8241 "$full_port")
receipt_ports=(4251 8251 "$receipt_port")

check_ports() {
	python3 - "$@" <<'PY'
from contextlib import ExitStack
import os
import socket
import sys
from urllib.parse import urlsplit

runner_ports = {}
for name in ("LEGION_TEST_NATS_URL", "LEGION_TEST_NATS_MONITOR_URL", "BROKER_TEST_DATABASE_URL"):
    endpoint = urlsplit(os.environ.get(name, ""))
    if endpoint.hostname in ("127.0.0.1", "localhost") and endpoint.port:
        runner_ports[endpoint.port] = name

with ExitStack() as sockets:
    for value in sys.argv[1:]:
        port = int(value)
        sock = sockets.enter_context(socket.socket(socket.AF_INET, socket.SOCK_STREAM))
        try:
            sock.bind(("127.0.0.1", port))
        except OSError as error:
            owner = f" ({runner_ports[port]})" if port in runner_ports else ""
            sys.exit(f"capture.sh: loopback port 127.0.0.1:{port}{owner} is not available: {error.strerror}")
PY
}

if [ "$#" -eq 1 ] && [ "$1" = --check-ports ]; then
	check_ports "${main_ports[@]}" "$gate_port" "$oidc_port" "$open_port" "$issuer_port" \
		"${cluster_ports[@]}" "${full_ports[@]}" "${receipt_ports[@]}"
	exit 0
fi

mode=
capture_project=ACME
role_flags=()
if [ "${1:-}" = --kept ]; then
	mode=--kept
	capture_project=EXAMPLE
	role_flags=(-kept)
	shift
	[[ ${CAPTURE_BROKER_URL:-} =~ ^http://127\.0\.0\.1:[0-9]+$ ]] ||
		die "--kept needs the capture Job's loopback broker"
	[ -s "${CAPTURE_LISTENER_TOKEN_FILE:-}" ] && [ -s "${CAPTURE_DAEMON_TOKEN_FILE:-}" ] ||
		die "--kept needs the capture Job's scratch account token files"
fi

[ $# -ge 1 ] || {
	usage
	exit 2
}
[ -n "${CAPTURE_RUN:-}" ] || {
	echo "capture.sh: CAPTURE_RUN is required: what each fixture's run holds, a placeholder for the run that made it (job/<capture-job>), which names no host and no private name" >&2
	usage
	exit 2
}

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(git -C "$here" rev-parse --show-toplevel)
changed=$(git -C "$repo" status --porcelain -- packages/daemon packages/envoy)
[ -z "$changed" ] || {
	echo "capture.sh: the checkout's packages/daemon and packages/envoy must be as HEAD holds them, since each fixture names HEAD as the commit its capture program was built at; commit or remove these changes first:" >&2
	printf '%s\n' "$changed" >&2
	exit 2
}
listener_commit=$(git -C "$repo" rev-parse --verify "$1^{commit}") || die "$1 is no commit of $repo"
shift
base_commit=$(git -C "$repo" rev-parse HEAD)
command="capture.sh ${mode:+$mode }$listener_commit${*:+ $*}"
run=$CAPTURE_RUN
work=${CAPTURE_WORK:-$(mktemp -d)}
out=${CAPTURE_OUT:-$work/fixtures}
bin=$work/bin
logs=$work/logs
mkdir -p "$bin" "$logs" "$work/setup" "$out"

# The answers this script makes, each listed once, under the listener that makes it: main_ids
# the main listener's and those of the listeners started beside it, cluster_ids the frozen
# cluster's and full_ids the full stream's, which together, confirming, are every answer of a
# listener that confirms a role message before it answers and 400-forward-refused, which the run
# tries (forward_refused); and receipt_ids the older listener's. Which answers the route gives,
# and what each must hold, is the test's list (capturedAnswerRules, and capturedKeptAnswerRules
# for --kept), which judges each fixture and refuses one of an id it does not hold.
main_ids=(503-starting 401-unauthorized 503-identity-unchecked 421-host 413-body 200-holder
	200-duplicate 404-unclaimed 404-lapsed-unresponsive 404-lapsed-gone 403-capability
	403-publish-denied 413-forward-too-large 413-forward-relay-room 400-forward-refused
	500-claim-unreadable 503-bus-unanswered 503-stored-copy-unreadable)
cluster_ids=(503-maybe-stored-in-process)
full_ids=(504-delivery-failed 503-stored-copy-unreadable-maybe-stored)
receipt_ids=(504-receipt-timeout)
if [ "$mode" = --kept ]; then
	main_ids=(200-holder 202-unclaimed 403-capability 403-publish-denied)
	full_ids=()
	receipt_ids=()
fi
confirming=("${main_ids[@]}" "${cluster_ids[@]}" "${full_ids[@]}")
if [ $# -eq 0 ]; then
	wanted=("${confirming[@]}")
else
	wanted=("$@")
fi
for id in "${wanted[@]}"; do
	case " ${confirming[*]} ${receipt_ids[*]} " in
	*" $id "*) ;;
	*) die "$id is no answer this script makes" ;;
	esac
done

wants() {
	local id
	for id in "${wanted[@]}"; do
		[ "$id" = "$1" ] && return 0
	done
	return 1
}

wants_any() {
	local id
	for id; do
		wants "$id" && return 0
	done
	return 1
}

selected_ports=()
if wants_any "${main_ids[@]}"; then selected_ports+=("${main_ports[@]}"); fi
if wants 503-starting; then selected_ports+=("$gate_port"); fi
if wants 503-identity-unchecked; then selected_ports+=("$oidc_port" "$issuer_port"); fi
if wants 421-host; then selected_ports+=("$open_port"); fi
if wants_any "${cluster_ids[@]}"; then selected_ports+=("${cluster_ports[@]}"); fi
if wants_any "${full_ids[@]}"; then selected_ports+=("${full_ports[@]}"); fi
if wants_any "${receipt_ids[@]}"; then selected_ports+=("${receipt_ports[@]}"); fi
[ "${#selected_ports[@]}" -gt 0 ] || die "no fixture ports selected"
check_ports "${selected_ports[@]}"

# The bearers. token is the one every listener but the OIDC one takes; the JWT is shaped as a
# projected token is (three base64url parts), which is what sends the OIDC listener to its issuer;
# capture-wrong-token is one no listener takes. The capture program reads each from its file in
# the work directory (-token-file), so its arguments never hold one.
token=capture-token
b64url() { base64 | tr -d '\n=' | tr '+/' '-_'; }
jwt="$(printf '{"alg":"RS256","typ":"JWT"}' | b64url).$(printf '{"iss":"http://127.0.0.1:%s","sub":"system:serviceaccount:capture:daemon","aud":"envoy-capture"}' "$issuer_port" | b64url).$(printf 'capture-signature' | b64url)"
bearer=$work/bearer
capture_flags=(-token-file "$bearer")
if [ "$mode" = --kept ]; then
	capture_flags=(-kept)
fi
jwt_bearer=$work/bearer.jwt
wrong_bearer=$work/bearer.wrong
(
	umask 077
	printf '%s\n' "$token" >"$bearer"
	printf '%s\n' "$jwt" >"$jwt_bearer"
	printf '%s\n' capture-wrong-token >"$wrong_bearer"
)

pids=()
cleanup() {
	local status=$? pid
	for pid in "${pids[@]}"; do
		kill -CONT "$pid" 2>/dev/null || true
		kill "$pid" 2>/dev/null || true
	done
	wait 2>/dev/null || true
	git -C "$repo" worktree remove --force "$work/listener" 2>/dev/null || true
	return "$status"
}
trap cleanup EXIT

# start <name> <command...> runs the command in the background, appending its output to
# logs/<name>.log so a restart keeps the earlier output, and leaves its pid in started.
start() {
	local name=$1
	shift
	"$@" >>"$logs/$name.log" 2>&1 &
	started=$!
	pids+=("$started")
}

# stop <pid> ends a process start started, and waits for it.
stop() {
	kill -CONT "$1" 2>/dev/null || true
	kill "$1" 2>/dev/null || true
	wait "$1" 2>/dev/null || true
}

# until_true <seconds> <what> <log> <command...> runs the command once a second until it succeeds.
# At the bound it prints the tail of the caller's known native log, then fails the run.
until_true() {
	local deadline=$((SECONDS + $1)) what=$2 log=$3
	shift 3
	until "$@"; do
		if [ "$SECONDS" -ge "$deadline" ]; then
			echo "capture.sh: the last 40 lines of $log:" >&2
			tail -n 40 -- "$log" >&2 || true
			die "$what did not happen within its bound"
		fi
		sleep 1
	done
}

# --- Build ---------------------------------------------------------------------------------------

echo "capture.sh: listener $listener_commit, capture program at $base_commit, answers: ${wanted[*]}"
git -C "$repo" worktree add --quiet --detach --force "$work/listener" "$listener_commit"
(cd "$work/listener/packages/envoy" && go build -o "$bin/listener" ./cmd/listener)
# The listener commit's own fixturebuckets, where its tree holds one (provision_buckets); empty
# for an older commit, whose listener creates its buckets itself.
fixturebuckets=
if [ -d "$work/listener/packages/envoy/internal/testnats/cmd/fixturebuckets" ]; then
	(cd "$work/listener/packages/envoy" && go build -o "$bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets)
	fixturebuckets=$bin/fixturebuckets
fi
nats_server_version=$(cd "$work/listener/packages/envoy" && GOWORK=off go list -m -f '{{.Version}}' github.com/nats-io/nats-server/v2)
# shellcheck source=scripts/e2e/lib/nats-server.sh
source "$repo/scripts/e2e/lib/nats-server.sh"
build_nats_server "$work/listener/packages/envoy" "$nats_server_version" "$bin/nats-server"
"$repo/.github/scripts/fetch-ci-tool.sh" natscli "$bin/nats"
(cd "$repo/packages/daemon" && go build -o "$bin/capture" ./internal/notify/publishcapture)
(cd "$repo/packages/daemon" && go test -c -o "$bin/notify.test" ./internal/notify)
echo "capture.sh: built the listener${fixturebuckets:+ and its fixturebuckets}, nats-server $nats_server_version, the capture program and the notify test binary, and fetched natscli v0.5.2"

# --- NATS and the listener -----------------------------------------------------------------------

# nats_server <name> <config> starts a nats-server on the configuration given, and leaves its pid
# in started.
nats_server() {
	printf '%s\n' "$2" >"$work/$1.conf"
	start "$1" "$bin/nats-server" -c "$work/$1.conf"
}

# nats_healthy <monitor port> is whether that server's JetStream answers.
nats_healthy() {
	curl -fsS "http://127.0.0.1:$1/healthz" >/dev/null 2>&1
}

# nats_login_url <user> <password> <port> prints the URL of the local test NATS server on that
# port with that test login. It is built in two parts, so no line of this script holds a URL with
# its login, which the repository's leak check refuses.
nats_login_url() {
	printf 'nats://%s:%s' "$1" "$2"
	printf '@127.0.0.1:%s' "$3"
}

# provision_buckets <server> <NATS URL> creates on that server, before the first listener starts
# on it, the buckets a listener copies, in one copy each, the copies of every listener this script
# starts (none sets ENVOY_NATS_REPLICAS), and the marker of a fixture's server, with the
# fixturebuckets built at the listener's commit. A listener of that commit creates none of them and
# opens no /v1 without them; where the commit's tree holds no fixturebuckets, its listener creates
# them itself, and nothing is run. fixturebuckets acts once per server, so each later listener on
# the server, a restart included, finds the buckets as the run left them. The URL can carry a
# login, so fixturebuckets reads it through FIXTUREBUCKETS_URL in its environment, never in its arguments.
# A subshell attempts to unset each exported variable listed by compgen -e and ignores failures.
# It then exports FIXTUREBUCKETS_URL and PATH=/usr/bin:/bin and execs the command.
# Readonly exported variables and exported functions can remain. This does not guarantee an empty environment.
# Its output goes to logs/<server>.fixturebuckets.log. A failure stops the run with that output,
# where fixturebuckets names only the server's host and port. A
# fixturebuckets that reads no FIXTUREBUCKETS_URL answers its usage, `usage: fixturebuckets -url`,
# with no mention of the variable: the run then stops saying so, since it puts no server's URL in
# any fixturebuckets' arguments, and builds no other fixturebuckets for that commit.
provision_buckets() {
	[ -n "$fixturebuckets" ] || return 0
	local name=$1 url=$2 binary=$fixturebuckets log=$logs/$1.fixturebuckets.log var
	if ! (
		while IFS= read -r var; do unset -v "$var" 2>/dev/null || true; done < <(compgen -e)
		export PATH=/usr/bin:/bin FIXTUREBUCKETS_URL="$url"
		exec "$binary" -replicas 1
	) >"$log" 2>&1; then
		if grep -qF 'usage: fixturebuckets -url' "$log" && ! grep -qF FIXTUREBUCKETS_URL "$log"; then
			die "fixturebuckets did not provision $name: the fixturebuckets of listener commit $listener_commit cannot read FIXTUREBUCKETS_URL, and this script gives no fixturebuckets a server's URL in its arguments, where a URL's login is open to every user of the machine; capture a listener commit whose fixturebuckets reads FIXTUREBUCKETS_URL (its output, kept in $log: $(cat "$log"))"
		fi
		die "fixturebuckets did not provision $name with the buckets a listener copies: $(cat "$log")"
	fi
}

# listener <name> <port> <VAR=value...> starts the listener built at the commit on 127.0.0.1:<port>
# with those settings and no others: env -i passes it none of this run's environment, but an
# explicit PATH and a HOME of its own under the work directory. It leaves its pid in started.
listener() {
	local name=$1 port=$2
	shift 2
	mkdir -p "$work/home/$name"
	if [ "$mode" = --kept ]; then
		set -- "$@" ENVOY_AGENT_SECRETS_URL="$CAPTURE_BROKER_URL" \
			ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$CAPTURE_LISTENER_TOKEN_FILE" \
			ENVOY_PUBLIC_URL="http://127.0.0.1:$port"
	fi
	start "$name" env -i PATH=/usr/bin:/bin HOME="$work/home/$name" \
		ENVOY_LISTEN_HOST=127.0.0.1 PORT="$port" ENVOY_MACHINE_ID="capture-$name" "$@" "$bin/listener"
}

# answers_http <port> <path> is whether anything answers HTTP on the port, whatever its status: a
# listener serves /healthz from the moment it binds, 503 while its start waits on NATS.
answers_http() {
	[ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$1$2")" != 000 ]
}

# v1_answers <port> <status> [bearer] is whether GET /v1/sessions answers status, sent with the
# capture's bearer when the third word is `bearer` and with no Authorization header otherwise: the
# listener's /v1 gate is open once it answers anything but its starting 503. curl reads the
# bearer's header on its standard input (`-H @-`), so curl's arguments never hold it.
v1_answers() {
	local port=$1 want=$2 url="http://127.0.0.1:$1/v1/sessions"
	if [ "${3:-}" = bearer ]; then
		[ "$(printf 'Authorization: Bearer %s' "$token" | curl -s -o /dev/null -w '%{http_code}' -H @- "$url")" = "$want" ]
	else
		[ "$(curl -s -o /dev/null -w '%{http_code}' "$url")" = "$want" ]
	fi
}

# await_v1 <port> <log> waits until the listener's /v1 serves the capture's bearer.
await_v1() {
	until_true 180 "the listener on $1 opening /v1" "$2" v1_answers "$1" 200 bearer
}

# api <port> <method> <path> [body] is one call of the listener's own routes with the capture's
# bearer, which curl reads on its standard input, as v1_answers sends it; it fails unless the call
# is answered 2xx, and prints the answer's body.
api() {
	local port=$1 method=$2 path=$3 body=${4:-} status
	local args=(-sS -o "$work/api.out" -w '%{http_code}' -X "$method" -H @-)
	if [ -n "$body" ]; then
		args+=(-H 'Content-Type: application/json' --data-binary "$body")
	fi
	status=$(printf 'Authorization: Bearer %s' "$token" | curl "${args[@]}" "http://127.0.0.1:$port$path")
	case $status in
	2??) cat "$work/api.out" ;;
	*) die "$method $path on $port answered $status: $(cat "$work/api.out")" ;;
	esac
}

# register <port> <session> [capabilities] registers a session as a plugin does, with a consumer
# of its own; it is live for the listener's live window from now.
register() {
	api "$1" POST /v1/interests/subscribe "$(jq -nc --arg s "$2" --argjson c "${3:-[]}" \
		'{session_id: $s, title: "capture holder", topics: ["notifications.team.capture"], self_subscribed: true, capabilities: $c, delivery: {consumer: true, epoch: "capture"}}')" >/dev/null
}

# register_receipt <port> <session> registers a session as the plugin of a listener that waits
# for receipts does: self-subscribed, with no consumer.
register_receipt() {
	api "$1" POST /v1/interests/subscribe "$(jq -nc --arg s "$2" \
		'{session_id: $s, title: "capture holder", topics: ["notifications.team.capture"], port: 0, self_subscribed: true}')" >/dev/null
}

# role <issue> is the role of the issue's owner, its architect's token, which the capture program
# prints (-print-role) by the rule its publish names that role by (record.OwnerClaim).
role() {
	"$bin/capture" "${role_flags[@]}" -print-role -issue "$1"
}

# claim <port> <session> <issue> gives the session the role of the issue's owner: a claim that is
# not soft, which takes the role whoever holds it.
claim() {
	api "$1" POST /v1/roles/set "$(jq -nc --arg s "$2" --arg r "$(role "$3")" '{session_id: $s, role: $r}')" >/dev/null
}

# capture <id> <listener URL> [capture flags...] makes one publish with the capture's bearer and
# writes its fixture; a -token-file among the flags sends that file's bearer instead. It first
# removes the fixture of id and its gzipped body from CAPTURE_OUT, so where this publish writes
# no fixture, judge finds none, and no fixture an earlier run or try wrote passes for it.
capture() {
	local id=$1 url=$2
	shift 2
	rm -f "$out/$id.json" "$out/$id.request.json.gz"
	"$bin/capture" -listener "$url" "${capture_flags[@]}" -answer "$id" -out "$out" \
		-listener-commit "$listener_commit" -base-commit "$base_commit" -command "$command" -run "$run" "$@"
}

# setup_publish <listener URL> [capture flags...] makes a publish the state of a later answer
# needs, its fixture kept with the scratch, removed first as capture removes its own.
setup_publish() {
	local url=$1
	shift
	rm -f "$work/setup/setup.json" "$work/setup/setup.request.json.gz"
	"$bin/capture" -listener "$url" "${capture_flags[@]}" -answer setup -out "$work/setup" "$@" >/dev/null
	jq -e '.response.status == 200' "$work/setup/setup.json" >/dev/null ||
		die "a setup publish was answered $(jq -c '.response' "$work/setup/setup.json")"
}

mismatched=()

# judged_test is the notify test that judges each fixture of this run's mode: an ordinary run's
# by capturedAnswerRules (../../publish_capture_operator_test.go), a --kept run's by
# capturedKeptAnswerRules (../../publish_kept_answers_test.go).
judged_test=TestACapturedPublishAnswerHoldsItsRule
if [ "$mode" = --kept ]; then
	judged_test=TestEveryKeptPublishAnswerHasACapturedFixture
fi

# judge <id> is whether the fixture of id holds the answer id names, as the test judges it: the
# notify test binary runs judged_test's subtest of id over judged/<id>, a directory that holds
# that fixture and its gzipped body alone, which LEGION_TEST_PUBLISH_FIXTURES names, so a fixture
# of an id the test's list does not hold is refused too, and so is an id with no fixture. Beside
# it, LEGION_TEST_PUBLISH_LISTENER_REVISION names listener_commit, the full commit this run built
# its listener at: the test holds the fixture's listener, and the commit its command names, to
# that commit rather than to the one its committed set pins (each ordinary rule's listener, or
# publish-kept/listener.rev), holds it to every other rule of the answer as it holds the committed
# fixtures, and refuses the directory without the commit. The fixture passes only where the
# binary exits 0 and its -test.v output holds the PASS line of judged_test and of its subtest id:
# the binary also exits 0 where -test.run matches no test, as after judged_test is renamed,
# printing neither line; where the test skips, as the ordinary judge does without both variables,
# printing a SKIP line; and where it matches judged_test but none of its subtests, as after the
# subtests are named otherwise, printing judged_test's line alone. The test's output goes to
# logs/<id>.judged.log.
judge() {
	local id=$1 dir=$work/judged/$1 log=$logs/$1.judged.log
	rm -rf "$dir"
	mkdir -p "$dir"
	if [ -f "$out/$id.json" ]; then
		cp "$out/$id.json" "$dir/"
	fi
	if [ -f "$out/$id.request.json.gz" ]; then
		cp "$out/$id.request.json.gz" "$dir/"
	fi
	LEGION_TEST_PUBLISH_FIXTURES=$dir LEGION_TEST_PUBLISH_LISTENER_REVISION=$listener_commit \
		"$bin/notify.test" -test.v -test.run "^$judged_test\$/^$id\$" >"$log" 2>&1 &&
		grep -qE "^--- PASS: $judged_test \(" "$log" &&
		grep -qE "^ +--- PASS: $judged_test/$id \(" "$log"
}

# expect <id> records whether the fixture of id holds the answer id names (judge), and prints the
# test's judgment where it does not.
expect() {
	if judge "$1"; then
		echo "capture.sh: $1: captured"
	elif [ -f "$out/$1.json" ]; then
		echo "capture.sh: MISMATCH: $1 answered $(jq -c '.response | {status, body}' "$out/$1.json" 2>/dev/null | cut -c1-800)"
		cut -c1-800 "$logs/$1.judged.log"
		mismatched+=("$1")
	else
		echo "capture.sh: MISMATCH: $1: its capture wrote no fixture"
		mismatched+=("$1")
	fi
}

# --- The main listener: one server, two NATS users ------------------------------------------------

main_url=http://127.0.0.1:$main_port
main_nats() { "$bin/nats" --server nats://127.0.0.1:4221 --user admin --password capture-admin "$@"; }

# main_open starts the main NATS server and listener and puts every role the main answers read in
# its state. The listener connects as a user the server denies one holder's agent subject
# (403-publish-denied); the CLI connects as an admin, and so does fixturebuckets, where the commit
# has one, which provisions the server before the listener starts.
main_open() {
	nats_server main-nats "server_name: capture-main
listen: 127.0.0.1:4221
http: 127.0.0.1:8221
jetstream { store_dir: \"$work/main-nats\" }
authorization {
  users = [
    { user: listener, password: capture-listener, permissions: { publish: { deny: [\"notifications.agent.ses_capture_denied\"] } } }
    { user: admin, password: capture-admin }
  ]
}"
	main_nats_pid=$started
	until_true 60 "the main NATS server answering" "$logs/main-nats.log" nats_healthy 8221
	provision_buckets main-nats "$(nats_login_url admin capture-admin 4221)"
	listener main "$main_port" NATS_URLS="$(nats_login_url listener capture-listener 4221)" ENVOY_API_TOKEN="$token"
	main_pid=$started
	await_v1 "$main_port" "$logs/main.log"
	if [ "$mode" = --kept ]; then
		register "$main_port" ses_capture_holder
		claim "$main_port" ses_capture_holder EXAMPLE-9001
		register "$main_port" ses_capture_denied
		claim "$main_port" ses_capture_denied EXAMPLE-9006
		return
	fi

	# 404-lapsed-unresponsive: a holder that registers now and never again, so its record is past
	# the live window (5 min) and inside the gone horizon (1 h) when it is read.
	register "$main_port" ses_capture_silent
	claim "$main_port" ses_capture_silent ACME-9004
	silent_since=$SECONDS
	# 200-holder and the answers of a live holder.
	register "$main_port" ses_capture_holder
	claim "$main_port" ses_capture_holder ACME-9001
	# 403-publish-denied: a live holder whose agent subject the listener's user may not publish.
	register "$main_port" ses_capture_denied
	claim "$main_port" ses_capture_denied ACME-9006
	# 404-unclaimed and 404-lapsed-gone are read in a project whose registry answers: its daemon
	# said it answers, and the registry names a session for each role, gone, so that without the
	# request's "handoff": false either would be handed off.
	api "$main_port" PUT /v1/legion/projects/acme "$(jq -nc '{answering: true, updated_at: (now | strftime("%Y-%m-%dT%H:%M:%SZ"))}')" >/dev/null
	api "$main_port" PUT /v1/legion/agents "$(jq -nc --arg gone "$(role ACME-9002)" --arg deleted "$(role ACME-9003)" '(now - 7200 | strftime("%Y-%m-%dT%H:%M:%SZ")) as $t | {entries: [
		{session_id: "ses_capture_long_gone", legion_project: "acme", issue: "ACME-9002", role: "architect", role_token: $gone, title: "capture", harness: "omp", started_at: $t},
		{session_id: "ses_capture_deleted", legion_project: "acme", issue: "ACME-9003", role: "architect", role_token: $deleted, title: "capture", harness: "omp", started_at: $t}]}')" >/dev/null
	register "$main_port" ses_capture_deleted
	claim "$main_port" ses_capture_deleted ACME-9003
}

kept_main_answers() {
	if wants 200-holder; then
		capture 200-holder "$main_url" -issue EXAMPLE-9001 -row 206
		expect 200-holder
	fi
	if wants 202-unclaimed; then
		capture 202-unclaimed "$main_url" -issue EXAMPLE-9002 -row 207
		expect 202-unclaimed
	fi
	if wants 403-capability; then
		capture 403-capability "$main_url" -issue EXAMPLE-9001 -row 211 -delivery-mode steer
		expect 403-capability
	fi
	if wants 403-publish-denied; then
		capture 403-publish-denied "$main_url" -issue EXAMPLE-9006 -row 212
		expect 403-publish-denied
	fi
}

# relay_band_probe <task bytes> records one real publish under scratch, not CAPTURE_OUT. Its
# caller owns the row counter and probe directory; all rows, including the final capture's, have
# six digits so each forward's dedupe key and stored headers keep the same serialized length.
# A fresh row is essential: a confirmed key can return 200 before the forward's size check.
# It leaves the answer's status in probe_status, except a 200 that is not a new forward to the
# live holder, which it leaves as 200-not-new, so no caller takes it as accepted; every other
# answer is its caller's to judge. It stops the run (die) only where its rows run out or the
# capture program wrote no answer.
relay_band_probe() {
	local bytes=$1 out
	relay_row=$((relay_row + 1))
	[ "$relay_row" -le 999999 ] || die "the relay-band probes exhausted their six-digit rows"
	probe_dir=$band/$relay_row
	out=$probe_dir
	mkdir -p "$out"
	printf '%s\t%s\n' "$relay_row" "$bytes" >>"$band/inputs.tsv"
	capture probe "$main_url" -issue ACME-9001 -row "$relay_row" -task-bytes "$bytes" \
		>"$probe_dir/capture.log" 2>&1 || die "the relay-band probe wrote no answer: $probe_dir/capture.log"
	probe_status=$(jq -er '.response.status' "$probe_dir/probe.json")
	jq -r --arg row "$relay_row" --arg bytes "$bytes" \
		'[$row, $bytes, .response.status, .request.body_sha256] | @tsv' \
		"$probe_dir/probe.json" >>"$band/answers.tsv"
	if [ "$probe_status" = 200 ]; then
		jq -e '.response.body | fromjson |
			.holder == "ses_capture_holder" and .holder_state == "live" and (has("duplicate") | not)' \
			"$probe_dir/probe.json" >/dev/null ||
			probe_status=200-not-new
	fi
}

# relay_band_mismatch <probe directory> <what the search needed> records 413-forward-relay-room
# as a mismatch where an answer of the search is not the one it needs: it prints that probe's
# answer, whose fixture stays in the probe directory, as expect prints a fixture's, and adds the
# id to mismatched, so the run goes on to every later answer and exits 1 at its end.
relay_band_mismatch() {
	echo "capture.sh: MISMATCH: 413-forward-relay-room: $2; $1 answered $(jq -c '.response | {status, body}' "$1/probe.json" 2>/dev/null | cut -c1-800)"
	mismatched+=(413-forward-relay-room)
}

# relay_band_answer bisects real Publisher/listener exchanges, from an ordinary 200 to the
# existing physical-413 input. Above its original length, -task-bytes adds one ASCII byte to
# the notice's task and therefore to the serialized forward; no envelope or header is rebuilt
# here. The first refused byte must name the relay frame, whose check follows the physical
# check, and the adjacent smaller input must still reach this same live holder. It first removes
# the fixture of 413-forward-relay-room from CAPTURE_OUT, as capture does. Where an answer is not
# the one the search needs, such as an older listener's physical 413, whose error lacks "its
# headers included", it records the mismatch (relay_band_mismatch), captures nothing under that
# id and returns, so main_answers goes on to its later answers.
relay_band_answer() {
	local low=0 high=$((1536 * 1024)) mid relay_row=800000
	local band probe_dir probe_status refused
	rm -f "$out/413-forward-relay-room.json" "$out/413-forward-relay-room.request.json.gz"
	band=$(mktemp -d "$work/relay-band.XXXXXX")
	printf 'row\ttask_bytes\n' >"$band/inputs.tsv"
	printf 'row\ttask_bytes\tstatus\tbody_sha256\n' >"$band/answers.tsv"
	relay_band_probe "$low"
	if [ "$probe_status" != 200 ]; then
		relay_band_mismatch "$probe_dir" "the ordinary input of $low task bytes was not a new forward to the live holder"
		return 0
	fi
	relay_band_probe "$high"
	if ! jq -e '.response.status == 413 and
		(.response.body | fromjson | .error | contains("bytes, its headers included, against the server'\''s max payload of"))' \
		"$probe_dir/probe.json" >/dev/null; then
		relay_band_mismatch "$probe_dir" "the upper input of $high task bytes was not the physical 413"
		return 0
	fi
	refused=$probe_dir
	while [ $((high - low)) -gt 1 ]; do
		mid=$(((low + high) / 2))
		relay_band_probe "$mid"
		case "$probe_status" in
		200) low=$mid ;;
		413)
			high=$mid
			refused=$probe_dir
			;;
		*)
			relay_band_mismatch "$probe_dir" "the input of $mid task bytes was neither a new forward to the live holder nor a 413"
			return 0
			;;
		esac
	done
	if ! jq -e '.response.status == 413 and
		(.response.body | fromjson | .error | contains("which reaches a session in a relay frame of"))' \
		"$refused/probe.json" >/dev/null; then
		relay_band_mismatch "$refused" "the first refused input, $high task bytes, was not the relay-room 413"
		return 0
	fi
	relay_band_probe "$low"
	if [ "$probe_status" != 200 ]; then
		relay_band_mismatch "$probe_dir" "the adjacent smaller input of $low task bytes was not a new forward to the live holder"
		return 0
	fi
	relay_row=$((relay_row + 1))
	[ "$relay_row" -le 999999 ] || die "the relay-band capture exhausted its six-digit rows"
	printf 'accepted_task_bytes\t%s\nrefused_task_bytes\t%s\naccepted_probe\t%s\nrefused_probe\t%s\ncapture_row\t%s\n' \
		"$low" "$high" "$probe_dir" "$refused" "$relay_row" >"$band/boundary.tsv"
	echo "capture.sh: relay-room task bytes $high, adjacent accepted $low; evidence: $band"
	capture 413-forward-relay-room "$main_url" -issue ACME-9001 -row "$relay_row" -task-bytes "$high"
	expect 413-forward-relay-room
}

# main_answers makes every answer of the main listener but the two that wait or stop it.
main_answers() {
	if wants 503-starting; then
		# A listener whose NATS user's password is wrong: the server refuses the credential, the
		# listener waits it out (180 s), and its /v1 gate stays shut while /healthz answers.
		listener gate "$gate_port" NATS_URLS="$(nats_login_url listener wrong-password 4221)" ENVOY_API_TOKEN="$token"
		local gate=$started
		until_true 60 "the starting listener answering on its port" "$logs/gate.log" answers_http "$gate_port" /healthz
		capture 503-starting "http://127.0.0.1:$gate_port" -issue ACME-9001 -row 101
		stop "$gate"
		expect 503-starting
	fi
	if wants 401-unauthorized; then
		capture 401-unauthorized "$main_url" -token-file "$wrong_bearer" -issue ACME-9001 -row 102
		expect 401-unauthorized
	fi
	if wants 503-identity-unchecked; then
		# A listener that verifies projected tokens against an issuer that is stopped: nothing
		# listens on issuer_port, so the token is never judged.
		listener oidc "$oidc_port" NATS_URLS="$(nats_login_url listener capture-listener 4221)" \
			ENVOY_OIDC_ISSUER="http://127.0.0.1:$issuer_port" ENVOY_OIDC_AUDIENCE=envoy-capture
		local oidc=$started
		until_true 180 "the OIDC listener opening /v1" "$logs/oidc.log" v1_answers "$oidc_port" 401
		capture 503-identity-unchecked "http://127.0.0.1:$oidc_port" -token-file "$jwt_bearer" -issue ACME-9001 -row 103
		stop "$oidc"
		expect 503-identity-unchecked
	fi
	if wants 421-host; then
		# An open listener, one that takes no bearer, which serves loopback and capture.invalid
		# alone (ENVOY_ALLOWED_HOSTS), sent the Host 192.0.2.1:19023, a documentation address
		# (RFC 5737), on a connection to 127.0.0.1: the listener judges the request's Host.
		listener open "$open_port" NATS_URLS="$(nats_login_url listener capture-listener 4221)" ENVOY_ALLOWED_HOSTS=capture.invalid
		local open=$started
		await_v1 "$open_port" "$logs/open.log"
		capture 421-host "http://127.0.0.1:$open_port" -host 192.0.2.1:19023 -issue ACME-9001 -row 104
		stop "$open"
		expect 421-host
	fi
	if wants 413-body; then
		# A payload of 4.5 MiB, past the 4 MiB the listener reads of a body. The listener answers
		# before it reads the body; a connection the listener closed before the answer came back
		# saves nothing, and is tried again.
		local try
		for try in 1 2 3; do
			capture 413-body "$main_url" -issue ACME-9001 -row 105 -task-bytes $((4608 * 1024)) && break
		done
		expect 413-body
	fi
	if wants_any 200-holder 200-duplicate; then
		capture 200-holder "$main_url" -issue ACME-9001 -row 106
		expect 200-holder
		# The same dedupe key again: the listener's record of the forward it stored answers it.
		capture 200-duplicate "$main_url" -issue ACME-9001 -row 106
		expect 200-duplicate
	fi
	if wants 413-forward-too-large; then
		# A payload of 1.5 MiB: the body is read whole, and the forward is past NATS's max_payload
		# of 1 MiB.
		capture 413-forward-too-large "$main_url" -issue ACME-9001 -row 113 -task-bytes $((1536 * 1024))
		expect 413-forward-too-large
	fi
	if wants 413-forward-relay-room; then
		relay_band_answer
	fi
	if wants 403-capability; then
		# A payload whose delivery mode the holder, registered with no capability, does not advertise.
		capture 403-capability "$main_url" -issue ACME-9001 -row 111 -delivery-mode steer
		expect 403-capability
	fi
	if wants 403-publish-denied; then
		capture 403-publish-denied "$main_url" -issue ACME-9006 -row 112
		expect 403-publish-denied
	fi
	if wants 404-unclaimed; then
		capture 404-unclaimed "$main_url" -issue ACME-9002 -row 108
		expect 404-unclaimed
	fi
	if wants 404-lapsed-gone; then
		# The holder's session record deleted through the listener's own route, as the daemon's
		# clean stop deletes it; the claim stands until the role reaper finds it unrenewed.
		api "$main_port" DELETE /v1/sessions/ses_capture_deleted >/dev/null
		capture 404-lapsed-gone "$main_url" -issue ACME-9003 -row 110
		expect 404-lapsed-gone
	fi
	if wants 500-claim-unreadable; then
		main_nats kv put envoy_roles "$(role ACME-9005)" '{}' >/dev/null
		capture 500-claim-unreadable "$main_url" -issue ACME-9005 -row 115
		expect 500-claim-unreadable
	fi
	if wants 503-stored-copy-unreadable; then
		# A publish the stream stored for the holder, its stored message deleted, then the same key
		# again: the listener's record of that forward names the deleted copy.
		setup_publish "$main_url" -issue ACME-9001 -row 118
		local seq
		seq=$(stored_forward main_nats ses_capture_holder 118)
		main_nats stream rmm ENVOY_NOTIFICATIONS "$seq" -f >/dev/null
		capture 503-stored-copy-unreadable "$main_url" -issue ACME-9001 -row 118
		expect 503-stored-copy-unreadable
	fi
	if wants 400-forward-refused; then
		forward_refused
	fi
}

# stored_forward <nats CLI> <session> <row> prints the sequence of the forward of row's key the
# stream holds on the session's agent subject, the newest message there, and fails where that
# message is another key's.
stored_forward() {
	local stored
	stored=$("$1" stream get ENVOY_NOTIFICATIONS --last-for "notifications.agent.$2" --json)
	[ "$(jq -r '.data' <<<"$stored" | base64 -d | jq -r '.dedupe_key')" = "envoy.role.forward.legion-outbox:$3" ] ||
		die "the newest message on notifications.agent.$2 is not the forward of legion-outbox:$3: $stored"
	jq -r '.seq' <<<"$stored"
}

# forward_refused tries 400-forward-refused, which the test's list (capturedAnswerRules) does not
# hold: a live holder whose session id makes an invalid agent subject (an empty token), which no
# route of the listener registers, so its session record and its claim are copies of a real
# holder's, written with the nats CLI. nats.go refuses such a key itself (its keyValid refuses
# ".."), so where nats kv put refuses it the record is published to the key's subject with nats pub
# --jetstream, and the NATS server decides. Where the server takes no such record, or the listener
# answers the publish with anything but the 400, no fixture is written, and the evidence stays in
# the logs (400-forward-refused.*). Where the listener answers the 400, the fixture is written and
# the run fails, since the test refuses a fixture of no answer of its list: that answer then
# belongs in the list.
forward_refused() {
	local dotted=ses_capture..dotted now record held
	now=$(($(date +%s) * 1000))
	record=$(main_nats kv get envoy_sessions ses_capture_holder --raw | jq -c --arg s "$dotted" --argjson now "$now" '.session_id = $s | .updated_at = $now')
	if ! main_nats kv put envoy_sessions "$dotted" "$record" >"$logs/400-forward-refused.kv-put.log" 2>&1; then
		echo "capture.sh: 400-forward-refused: nats kv put refused the key $dotted: $(cat "$logs/400-forward-refused.kv-put.log")"
		if ! main_nats pub --jetstream "\$KV.envoy_sessions.$dotted" "$record" >"$logs/400-forward-refused.pub.log" 2>&1; then
			echo "capture.sh: 400-forward-refused is no answer of the list: the NATS server took no record under $dotted: $(cat "$logs/400-forward-refused.pub.log")"
			return
		fi
		echo "capture.sh: 400-forward-refused: the NATS server stored the record under $dotted: $(cat "$logs/400-forward-refused.pub.log")"
	fi
	main_nats stream get KV_envoy_sessions --last-for "\$KV.envoy_sessions.$dotted" --json >"$logs/400-forward-refused.stored.json" 2>&1 || true
	held=$(main_nats kv get envoy_roles "$(role ACME-9001)" --raw | jq -c --arg s "$dotted" --argjson now "$now" \
		'.holder_session_id = $s | .previous_session_id = "" | .claimed_at = $now | (if has("renewed_at") then .renewed_at = $now else . end) | del(.client_instance_id)')
	main_nats kv put envoy_roles "$(role ACME-9007)" "$held" >"$logs/400-forward-refused.claim-put.log" 2>&1 ||
		die "the claim naming $dotted was not written: $(cat "$logs/400-forward-refused.claim-put.log")"
	capture 400-forward-refused "$main_url" -issue ACME-9007 -row 114
	if jq -e '.response.status == 400 and ((.response.body | fromjson).error | contains("notifications.agent."))' \
		"$out/400-forward-refused.json" >/dev/null 2>&1; then
		echo "capture.sh: MISMATCH: 400-forward-refused answered $(jq -c '.response | {status, body}' "$out/400-forward-refused.json" | cut -c1-600), an answer capturedAnswerRules does not hold"
		mismatched+=(400-forward-refused)
	else
		mv "$out/400-forward-refused.json" "$logs/400-forward-refused.json"
		echo "capture.sh: 400-forward-refused is no answer of the list: the listener answered $(jq -c '.response | {status, body}' "$logs/400-forward-refused.json" | cut -c1-600)"
	fi
}

# main_close makes the two answers of the main listener that wait or stop it: the silent holder,
# once its record is past the live window, and the NATS server stopped under the listener.
main_close() {
	if wants 404-lapsed-unresponsive; then
		local left=$((silent_since + 330 - SECONDS))
		if [ "$left" -gt 0 ]; then
			echo "capture.sh: waiting ${left}s for ses_capture_silent to pass the live window"
			sleep "$left"
		fi
		capture 404-lapsed-unresponsive "$main_url" -issue ACME-9004 -row 109
		expect 404-lapsed-unresponsive
	fi
	if wants 503-bus-unanswered; then
		stop "$main_nats_pid"
		capture 503-bus-unanswered "$main_url" -issue ACME-9001 -row 116
		expect 503-bus-unanswered
	fi
	stop "$main_pid"
	stop "$main_nats_pid"
}

# --- A three-server cluster whose followers are frozen --------------------------------------------

cluster_nats() { "$bin/nats" --server nats://127.0.0.1:4231 "$@"; }

# The changes of a stream's copies are made through the JetStream API ($JS.API.STREAM.UPDATE and
# .LEADER.STEPDOWN) with nats req: the CLI's own stream commands refuse a bucket's stream without a
# terminal to confirm on, and nats kv edit writes the bucket's configuration back through the KV
# abstraction. The update sends the stream's own configuration with only its copies changed. Each
# call and its answer go to logs/placement.log.

# n1_leads <stream> is whether n1 leads the stream, asking it to take the lead where it does not.
n1_leads() {
	[ "$(cluster_nats stream info "$1" --json | jq -r '.cluster.leader')" = n1 ] && return 0
	cluster_act req "\$JS.API.STREAM.LEADER.STEPDOWN.$1" '{"placement":{"preferred":"n1"}}'
	return 1
}

# copies <stream> <count> asks for the stream in that many copies.
copies() {
	cluster_act req "\$JS.API.STREAM.UPDATE.$1" "$(cluster_nats stream info "$1" --json | jq -c --argjson n "$2" '.config | .num_replicas = $n')"
}

# cluster_act <nats CLI args...> runs one change of the cluster, its output in logs/placement.log.
cluster_act() {
	echo "== $(date -u +%H:%M:%S) $*" | cut -c1-300 >>"$logs/placement.log"
	cluster_nats "$@" >>"$logs/placement.log" 2>&1 || true
}

# placed is whether the cluster holds the listener's stream in three current copies led by n1, and
# each of its buckets in one copy on n1, moving each there where it is not. A bucket's read is a
# direct get, which any copy may answer, so only a bucket held on n1 alone is read while n2 and n3
# are stopped; the stream's forward needs copies the stopped servers hold. The listener runs with
# one copy of each (no ENVOY_NATS_REPLICAS), and keeps the stream's three, since it only raises a
# stream's copies. A bucket on another server is raised to three copies, led by n1, and lowered to
# one again, which a scale down keeps on the leader (nats-server's sortScaleDownPeers). Every other
# stream is placed as a bucket is: the marker stream fixturebuckets leaves on a server it
# provisioned (provision_buckets) is moved to n1 too.
placed() {
	local stream info replicas current leader placed=0
	for stream in $(cluster_nats stream ls --names); do
		info=$(cluster_nats stream info "$stream" --json) || return 1
		replicas=$(jq '.config.num_replicas' <<<"$info")
		current=$(jq '[.cluster.replicas[]? | select(.current)] | length' <<<"$info")
		leader=$(jq -r '.cluster.leader' <<<"$info")
		if [ "$stream" = ENVOY_NOTIFICATIONS ]; then
			if [ "$replicas" != 3 ]; then
				copies "$stream" 3
				placed=1
			elif [ "$current" != 2 ]; then
				placed=1
			else
				n1_leads "$stream" || placed=1
			fi
		elif [ "$replicas" = 1 ] && [ "$leader" = n1 ] && [ "$(jq '.cluster.replicas | length' <<<"$info")" = 0 ]; then
			:
		elif [ "$replicas" = 1 ] && [ "$leader" != n1 ]; then
			copies "$stream" 3
			placed=1
		elif [ "$replicas" = 3 ] && [ "$current" = 2 ] && [ "$leader" = n1 ]; then
			copies "$stream" 1
			placed=1
		elif [ "$replicas" = 3 ] && [ "$current" = 2 ]; then
			n1_leads "$stream" || true
			placed=1
		else
			placed=1
		fi
	done
	return "$placed"
}

# cluster_answer makes 503-maybe-stored-in-process: the listener talks to n1 alone, which leads its
# stream's three copies and holds its buckets' one copy each (placed); n2 and n3 are stopped
# (SIGSTOP), so no follower hears n1's proposal of the forward, while n1 answers every read. The
# first forward waits out its 2 s unanswered, the second is refused as in process under the same
# Nats-Msg-Id until the send's 4 s window ends.
cluster_answer() {
	local i routes="nats-route://127.0.0.1:6231, nats-route://127.0.0.1:6232, nats-route://127.0.0.1:6233"
	local cluster_pids=()
	for i in 1 2 3; do
		nats_server "n$i" "server_name: n$i
listen: 127.0.0.1:423$i
http: 127.0.0.1:823$i
jetstream { store_dir: \"$work/n$i\" }
cluster { name: capture, listen: 127.0.0.1:623$i, routes: [ $routes ] }"
		cluster_pids+=("$started")
	done
	for i in 1 2 3; do
		until_true 120 "n$i's JetStream answering" "$logs/n$i.log" nats_healthy "823$i"
	done
	provision_buckets n1 nats://127.0.0.1:4231
	listener cluster "$cluster_port" NATS_URLS=nats://127.0.0.1:4231 ENVOY_API_TOKEN="$token"
	local cluster_listener=$started
	await_v1 "$cluster_port" "$logs/cluster.log"
	until_true 300 "the stream and the buckets placed on n1" "$logs/placement.log" placed
	register "$cluster_port" ses_capture_cluster
	claim "$cluster_port" ses_capture_cluster "$capture_project-9008"
	setup_publish "http://127.0.0.1:$cluster_port" -issue "$capture_project-9008" -row 1170
	for stream in $(cluster_nats stream ls --names); do
		cluster_nats stream info "$stream" --json | jq -c '{stream: .config.name, replicas: .config.num_replicas, leader: .cluster.leader}'
	done
	local try row
	for try in 1 2 3; do
		until_true 300 "the stream and the buckets placed on n1" "$logs/placement.log" placed
		row=$((1170 + try))
		[ "$try" = 1 ] && row=117
		kill -STOP "${cluster_pids[1]}" "${cluster_pids[2]}"
		capture 503-maybe-stored-in-process "http://127.0.0.1:$cluster_port" -issue "$capture_project-9008" -row "$row" || true
		kill -CONT "${cluster_pids[1]}" "${cluster_pids[2]}"
		judge 503-maybe-stored-in-process && break
		echo "capture.sh: 503-maybe-stored-in-process: try $try answered $(jq -c '.response | {status, body}' "$out/503-maybe-stored-in-process.json" 2>/dev/null | cut -c1-400)"
		for i in 1 2 3; do
			until_true 120 "n$i's JetStream answering again" "$logs/n$i.log" nats_healthy "823$i"
		done
	done
	expect 503-maybe-stored-in-process
	stop "$cluster_listener"
	for i in 0 1 2; do
		stop "${cluster_pids[$i]}"
	done
}

# --- A full stream -------------------------------------------------------------------------------

full_url=http://127.0.0.1:$full_port
full_nats() { "$bin/nats" --server nats://127.0.0.1:4241 "$@"; }

full_listener() {
	listener full "$full_port" NATS_URLS=nats://127.0.0.1:4241 ENVOY_STREAM_MAX_BYTES=1048576 ENVOY_API_TOKEN="$token"
	full_pid=$started
	await_v1 "$full_port" "$logs/full.log"
}

# fill fills the listener's stream to its byte limit (ENVOY_STREAM_MAX_BYTES, which it refuses
# past, keeping what it holds) with messages on a team topic, each size until one is refused. Each
# body goes to the nats CLI on its standard input, since one argument of 256 KiB is past the bound
# Linux puts on a single argument (MAX_ARG_STRLEN, 128 KiB), and the refusal that ends each size is
# kept in logs/fill.log.
fill() {
	local size n
	for size in 262144 16384 1024 64 1; do
		for ((n = 0; n < 200; n++)); do
			head -c "$size" /dev/zero | tr '\0' x |
				full_nats pub --jetstream --force-stdin --quiet notifications.team.capturefill >>"$logs/fill.log" 2>&1 || break
		done
	done
	full_nats stream info ENVOY_NOTIFICATIONS --json | jq -c '{bytes: .state.bytes, max_bytes: .config.max_bytes}'
}

# full_answers makes the two answers of a stream that refuses every forward because it is full: the
# 504 of a send that never stored one, and the stored-copy 503 that says maybe_stored, of a send
# whose forwards to one holder failed before its claim moved to a holder whose forward the stream
# already knows by its message id and whose stored copy is deleted. The claim is moved back while
# the stream is full with nats kv put: the listener's own claim route writes a takeover record to
# the stream before it takes a live holder's role, and a full stream refuses that record.
full_answers() {
	nats_server full-nats "server_name: capture-full
listen: 127.0.0.1:4241
http: 127.0.0.1:8241
jetstream { store_dir: \"$work/full-nats\" }"
	local full_nats_pid=$started
	until_true 60 "the full NATS server answering" "$logs/full-nats.log" nats_healthy 8241
	provision_buckets full-nats nats://127.0.0.1:4241
	full_listener
	register "$full_port" ses_capture_full_a
	register "$full_port" ses_capture_full_b
	local held_b=
	if wants 503-stored-copy-unreadable-maybe-stored; then
		claim "$full_port" ses_capture_full_b ACME-9010
		setup_publish "$full_url" -issue ACME-9010 -row 119
		local seq
		seq=$(stored_forward full_nats ses_capture_full_b 119)
		full_nats stream rmm ENVOY_NOTIFICATIONS "$seq" -f >/dev/null
		held_b=$(full_nats kv get envoy_roles "$(role ACME-9010)" --raw)
		# The role goes to ses_capture_full_a while the stream still has room for the takeover.
		claim "$full_port" ses_capture_full_a ACME-9010
		# A listener started again keeps no record of the forward to ses_capture_full_b, so the
		# send's forward to it meets the stream's own duplicate verdict, which names the copy
		# deleted.
		stop "$full_pid"
		full_listener
		register "$full_port" ses_capture_full_a
		register "$full_port" ses_capture_full_b
	fi
	echo "capture.sh: the full stream: $(fill)"
	if wants 504-delivery-failed; then
		claim "$full_port" ses_capture_full_a ACME-9009
		capture 504-delivery-failed "$full_url" -issue ACME-9009 -row 120
		expect 504-delivery-failed
	fi
	if wants 503-stored-copy-unreadable-maybe-stored; then
		capture 503-stored-copy-unreadable-maybe-stored "$full_url" -issue ACME-9010 -row 119 &
		local sending=$! now
		sleep 1
		now=$(($(date +%s) * 1000))
		full_nats kv put envoy_roles "$(role ACME-9010)" "$(jq -c --argjson now "$now" \
			'.claimed_at = $now | (if has("renewed_at") then .renewed_at = $now else . end)' <<<"$held_b")" >/dev/null
		wait "$sending" || true
		expect 503-stored-copy-unreadable-maybe-stored
	fi
	stop "$full_pid"
	stop "$full_nats_pid"
}

# --- A listener that waits for its holder's receipt ----------------------------------------------

# receipt_answer makes 504-receipt-timeout: a live, self-subscribed holder that no process answers
# for, so no receipt of the forward ever comes.
receipt_answer() {
	nats_server receipt-nats "server_name: capture-receipt
listen: 127.0.0.1:4251
http: 127.0.0.1:8251
jetstream { store_dir: \"$work/receipt-nats\" }"
	local receipt_nats_pid=$started
	until_true 60 "the receipt NATS server answering" "$logs/receipt-nats.log" nats_healthy 8251
	provision_buckets receipt-nats nats://127.0.0.1:4251
	listener receipt "$receipt_port" NATS_URLS=nats://127.0.0.1:4251 ENVOY_API_TOKEN="$token"
	local receipt_pid=$started
	await_v1 "$receipt_port" "$logs/receipt.log"
	register_receipt "$receipt_port" ses_capture_receipt
	claim "$receipt_port" ses_capture_receipt ACME-9011
	capture 504-receipt-timeout "http://127.0.0.1:$receipt_port" -issue ACME-9011 -row 121
	expect 504-receipt-timeout
	stop "$receipt_pid"
	stop "$receipt_nats_pid"
}

# --- The run -------------------------------------------------------------------------------------

# The main listener's silent holder waits out the live window while the cluster and the full
# stream make theirs.
if wants_any "${main_ids[@]}"; then
	main_open
	if [ "$mode" = --kept ]; then
		kept_main_answers
	else
		main_answers
	fi
fi
if wants_any "${cluster_ids[@]}"; then
	cluster_answer
fi
if wants_any "${full_ids[@]}"; then
	full_answers
fi
if wants_any "${main_ids[@]}"; then
	main_close
fi
if wants_any "${receipt_ids[@]}"; then
	receipt_answer
fi

if [ ${#mismatched[@]} -gt 0 ]; then
	echo "capture.sh: not the answers their ids name: ${mismatched[*]} (logs in $logs)" >&2
	exit 1
fi
if [ "$mode" = --kept ] && [ $# -eq 0 ]; then
	printf '%s\n' "$listener_commit" >"$out/listener.rev"
fi
echo "capture.sh: every answer captured: ${wanted[*]}; the fixtures are in $out, to be copied into $here"

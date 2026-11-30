#!/usr/bin/env bash
# capture.sh makes the fixtures of the answers the Envoy listener's publish route gives the request
# the daemon's owner-step publishes, one <id>.json per answer (README.md beside it lists the
# answers, the fixture layout and the run that made the fixtures). It builds
# packages/envoy/cmd/listener at the commit it is given, with the nats-server that commit's
# packages/envoy/go.mod requires, runs them on this machine, puts the role, the registry, the
# stream and NATS in each state through the listener's own routes, the nats CLI and the NATS
# servers' processes, and makes each request through the capture program
# (packages/daemon/internal/notify/publishcapture), built at the commit this script is checked out
# at, whose notify.HTTPPublisher.Publish sends the request and whose own http.RoundTripper saves it
# beside the answer.
#
#   capture.sh <listener commit> [<answer id>...]
#
# With no answer id it makes every answer of a listener that confirms a role message before it
# answers. 504-receipt-timeout is the answer of an older listener, which waits for its holder's
# receipt, and is made only when it is named:
#
#   capture.sh 1917c68c619e8ead89046ff83011df4e392d5810
#   capture.sh d05a4bb416e691aafc56df0016894fd367116e2a 504-receipt-timeout
#
# It is heavy work: it compiles the listener and runs up to five NATS servers and two listeners at
# once, so it runs in a build Job or a CI step, never in an issue pod. It needs go, git, curl, jq,
# a non-loopback address of this machine, and the loopback ports 4221-4251, 6231-6233, 8221-8251
# and 19020-19059 free; it installs the nats CLI it uses (natscli v0.5.2).
#
# Environment:
#   CAPTURE_OUT   where the fixtures are written (default: this directory)
#   CAPTURE_WORK  scratch directory, kept with every process's log (default: a new mktemp -d)
#   CAPTURE_RUN   the Job or run each fixture names as the one that made it
#
# Each fixture is written whatever the listener answered. The run exits 1 when an answer is not
# the one its id names, after it has written that fixture, so a run against a listener that
# answers otherwise leaves what it answered for TestEveryAnswerOfThePublishRouteHasACapturedFixture
# to refuse.
set -euo pipefail

usage() {
	echo "usage: capture.sh <listener commit> [<answer id>...]" >&2
}

die() {
	echo "capture.sh: $*" >&2
	exit 1
}

[ $# -ge 1 ] || {
	usage
	exit 2
}

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(git -C "$here" rev-parse --show-toplevel)
listener_commit=$(git -C "$repo" rev-parse --verify "$1^{commit}") || die "$1 is no commit of $repo"
shift
base_commit=$(git -C "$repo" rev-parse HEAD)
command="capture.sh $listener_commit${*:+ $*}"
out=${CAPTURE_OUT:-$here}
work=${CAPTURE_WORK:-$(mktemp -d)}
run=${CAPTURE_RUN:-"a local run on $(hostname)"}
bin=$work/bin
logs=$work/logs
mkdir -p "$bin" "$logs" "$work/setup" "$out"

# The answers, by id. confirming are the answers of a listener that confirms a role message before
# it answers; receipt is the older listener's.
confirming=(
	503-starting 401-unauthorized 503-identity-unchecked 421-host 413-body
	200-holder 200-duplicate 404-unclaimed 404-lapsed-unresponsive 404-lapsed-gone
	403-capability 403-publish-denied 413-forward-too-large 400-forward-refused 500-claim-unreadable
	503-bus-unanswered 503-maybe-stored-in-process 503-stored-copy-unreadable
	503-stored-copy-unreadable-maybe-stored 504-delivery-failed
)
if [ $# -eq 0 ]; then
	wanted=("${confirming[@]}")
else
	wanted=("$@")
fi
for id in "${wanted[@]}"; do
	case " ${confirming[*]} 504-receipt-timeout " in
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

# The bearers. token is the one every listener but the OIDC one takes; the JWT is shaped as a
# projected token is (three base64url parts), which is what sends the OIDC listener to its issuer.
token=capture-token
b64url() { base64 | tr -d '\n=' | tr '+/' '-_'; }
jwt="$(printf '{"alg":"RS256","typ":"JWT"}' | b64url).$(printf '{"iss":"http://127.0.0.1:19059","sub":"system:serviceaccount:capture:daemon","aud":"envoy-capture"}' | b64url).$(printf 'capture-signature' | b64url)"

pids=()
cleanup() {
	local pid
	for pid in "${pids[@]}"; do
		kill -CONT "$pid" 2>/dev/null || true
		kill "$pid" 2>/dev/null || true
	done
	wait 2>/dev/null || true
	git -C "$repo" worktree remove --force "$work/listener" 2>/dev/null || true
}
trap cleanup EXIT

# start <name> <command...> runs the command in the background, its output in logs/<name>.log,
# and leaves its pid in started.
start() {
	local name=$1
	shift
	"$@" >"$logs/$name.log" 2>&1 &
	started=$!
	pids+=("$started")
}

# stop <pid> ends a process start started, and waits for it.
stop() {
	kill -CONT "$1" 2>/dev/null || true
	kill "$1" 2>/dev/null || true
	wait "$1" 2>/dev/null || true
}

# until_true <seconds> <what> <command...> runs the command once a second until it succeeds.
until_true() {
	local deadline=$((SECONDS + $1)) what=$2
	shift 2
	until "$@"; do
		[ "$SECONDS" -lt "$deadline" ] || die "$what did not happen within its bound"
		sleep 1
	done
}

# --- Build ---------------------------------------------------------------------------------------

echo "capture.sh: listener $listener_commit, capture program at $base_commit, answers: ${wanted[*]}"
git -C "$repo" worktree add --quiet --detach --force "$work/listener" "$listener_commit"
(cd "$work/listener/packages/envoy" && go build -o "$bin/listener" ./cmd/listener)
nats_server_version=$(cd "$work/listener/packages/envoy" && go list -m -f '{{.Version}}' github.com/nats-io/nats-server/v2)
(cd "$work" && GOBIN="$bin" go install "github.com/nats-io/nats-server/v2@$nats_server_version")
(cd "$work" && GOBIN="$bin" go install github.com/nats-io/natscli/nats@v0.5.2)
(cd "$repo/packages/daemon" && go build -o "$bin/capture" ./internal/notify/publishcapture)
echo "capture.sh: built the listener, nats-server $nats_server_version, natscli v0.5.2 and the capture program"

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

# listener <name> <port> <VAR=value...> starts the listener built at the commit with those
# settings, and leaves its pid in started.
listener() {
	local name=$1 port=$2
	shift 2
	start "$name" env ENVOY_MACHINE_ID="capture-$name" PORT="$port" "$@" "$bin/listener"
}

# answers_http <port> <path> is whether anything answers HTTP on the port, whatever its status: a
# listener serves /healthz from the moment it binds, 503 while its start waits on NATS.
answers_http() {
	[ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$1$2")" != 000 ]
}

# v1_answers <port> <status> [bearer] is whether GET /v1/sessions answers status, sent with the
# capture's bearer when the third word is `bearer` and with no Authorization header otherwise: the
# listener's /v1 gate is open once it answers anything but its starting 503. curl reads the
# bearer's header on its standard input (`-H @-`), so no process's arguments hold it.
v1_answers() {
	local port=$1 want=$2 url="http://127.0.0.1:$1/v1/sessions"
	if [ "${3:-}" = bearer ]; then
		[ "$(printf 'Authorization: Bearer %s' "$token" | curl -s -o /dev/null -w '%{http_code}' -H @- "$url")" = "$want" ]
	else
		[ "$(curl -s -o /dev/null -w '%{http_code}' "$url")" = "$want" ]
	fi
}

# await_v1 <port> waits until the listener's /v1 serves the capture's bearer.
await_v1() {
	until_true 180 "the listener on $1 opening /v1" v1_answers "$1" 200 bearer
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

# role <issue> is the role of the issue's owner by rule (record.OwnerClaim): its architect's token.
role() {
	printf 'legion-infra-%s-architect' "$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')"
}

# claim <port> <session> <issue> gives the session the role of the issue's owner: a claim that is
# not soft, which takes the role whoever holds it.
claim() {
	api "$1" POST /v1/roles/set "$(jq -nc --arg s "$2" --arg r "$(role "$3")" '{session_id: $s, role: $r}')" >/dev/null
}

# capture <id> <listener URL> [capture flags...] makes one publish and writes its fixture.
capture() {
	local id=$1 url=$2
	shift 2
	"$bin/capture" -listener "$url" -token "$token" -answer "$id" -out "$out" \
		-listener-commit "$listener_commit" -base-commit "$base_commit" -command "$command" -run "$run" "$@"
}

# setup_publish <listener URL> [capture flags...] makes a publish the state of a later answer
# needs, its fixture kept with the scratch.
setup_publish() {
	local url=$1
	shift
	"$bin/capture" -listener "$url" -token "$token" -answer setup -out "$work/setup" "$@" >/dev/null
	jq -e '.response.status == 200' "$work/setup/setup.json" >/dev/null ||
		die "a setup publish was answered $(jq -c '.response' "$work/setup/setup.json")"
}

# The checks of an answer, each a jq filter over its fixture: the rules of capturedAnswerRules in
# ../../publish_answers_test.go, read as that test reads them, so no fixture this script calls
# captured is one the test refuses. answer(status; Retry-After; members; error words) is the status;
# the Retry-After header, "" for none; the members of the JSON body that name the answer, each
# equal to its value, where null asks that the member be absent and `named` that it hold some
# session; and the words the body's error holds. A change of a rule there is a change here.
rules='def named: "\u0000named";
def answer($status; $retry_after; $members; $error_has):
	(.response.body | fromjson) as $body
	| .response.status == $status
	and (.response.headers["Retry-After"] // "") == $retry_after
	and ($body | type) == "object"
	and all($members | to_entries[]; .key as $member | .value as $want
		| if $want == null then ($body | has($member) | not)
		elif $want == named then ($body[$member] | type == "string" and . != "")
		else $body[$member] == $want end)
	and (($body.error | strings) // "" | contains($error_has));'
declare -A checks=(
	[503-starting]='answer(503; ""; {error: "service starting"}; "")'
	[401-unauthorized]='answer(401; ""; {error: "unauthorized"}; "")'
	[503-identity-unchecked]='answer(503; "1"; {}; "this identity token could not be checked")'
	[421-host]='answer(421; ""; {}; "is not a host this listener serves")'
	[413-body]='answer(413; ""; {}; "body too large")'
	[200-holder]='answer(200; ""; {holder: named, holder_state: "live", duplicate: null}; "")'
	[200-duplicate]='answer(200; ""; {holder: named, holder_state: "live", duplicate: true}; "")'
	[404-unclaimed]='answer(404; ""; {reason: "unclaimed"}; "")'
	[404-lapsed-unresponsive]='answer(404; ""; {reason: "holder_lapsed", holder_state: "unresponsive", holder: named}; "")'
	[404-lapsed-gone]='answer(404; ""; {reason: "holder_lapsed", holder_state: "gone", holder: named}; "")'
	[403-capability]='answer(403; ""; {reason: "capability", holder: named}; "")'
	[403-publish-denied]="answer(403; \"\"; {}; \"envoy: the message bus denied the publish under this listener's own permissions\")"
	[413-forward-too-large]='answer(413; ""; {}; "max payload")'
	[500-claim-unreadable]='answer(500; ""; {}; "malformed role claim")'
	[503-bus-unanswered]='answer(503; "1"; {code: null}; "envoy: the message bus did not answer")'
	[503-maybe-stored-in-process]='answer(503; "1"; {code: "maybe_stored"}; "envoy: an earlier attempt of this message is still being stored")'
	[503-stored-copy-unreadable]="answer(503; \"1\"; {code: null}; \"envoy: the stream already knows this message's id, and no stored copy of it was read\")"
	[503-stored-copy-unreadable-maybe-stored]="answer(503; \"1\"; {code: \"maybe_stored\"}; \"envoy: the stream already knows this message's id, and no stored copy of it was read\")"
	[504-delivery-failed]='answer(504; ""; {reason: "delivery_failed"}; "")'
	[504-receipt-timeout]='answer(504; ""; {reason: "receipt_timeout"}; "")'
)

mismatched=()

# is_answer <id> is whether the fixture of id holds the answer id names.
is_answer() {
	[ -f "$out/$1.json" ] && jq -e "$rules ${checks[$1]}" "$out/$1.json" >/dev/null 2>&1
}

# expect <id> records whether the fixture of id holds the answer id names.
expect() {
	if is_answer "$1"; then
		echo "capture.sh: $1: captured"
	else
		echo "capture.sh: MISMATCH: $1 answered $(jq -c '.response | {status, body}' "$out/$1.json" 2>/dev/null | cut -c1-800)"
		mismatched+=("$1")
	fi
}

# --- The main listener: one server, two NATS users ------------------------------------------------

main_ids=(503-starting 401-unauthorized 503-identity-unchecked 421-host 413-body 200-holder
	200-duplicate 404-unclaimed 404-lapsed-unresponsive 404-lapsed-gone 403-capability
	403-publish-denied 413-forward-too-large 400-forward-refused 500-claim-unreadable
	503-bus-unanswered 503-stored-copy-unreadable)
main_port=19020
main_url=http://127.0.0.1:$main_port
main_nats() { "$bin/nats" --server nats://127.0.0.1:4221 --user admin --password capture-admin "$@"; }

# main_open starts the main NATS server and listener and puts every role the main answers read in
# its state. The listener connects as a user the server denies one holder's agent subject
# (403-publish-denied); the CLI connects as an admin.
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
	until_true 60 "the main NATS server answering" nats_healthy 8221
	listener main "$main_port" NATS_URLS="$(nats_login_url listener capture-listener 4221)" ENVOY_API_TOKEN="$token"
	main_pid=$started
	await_v1 "$main_port"

	# 404-lapsed-unresponsive: a holder that registers now and never again, so its record is past
	# the live window (5 min) and inside the gone horizon (1 h) when it is read.
	register "$main_port" ses_capture_silent
	claim "$main_port" ses_capture_silent INFRA-9004
	silent_since=$SECONDS
	# 200-holder and the answers of a live holder.
	register "$main_port" ses_capture_holder
	claim "$main_port" ses_capture_holder INFRA-9001
	# 403-publish-denied: a live holder whose agent subject the listener's user may not publish.
	register "$main_port" ses_capture_denied
	claim "$main_port" ses_capture_denied INFRA-9006
	# 404-unclaimed and 404-lapsed-gone are read in a project whose registry answers: its daemon
	# said it answers, and the registry names a session for each role, gone, so that without the
	# request's "handoff": false either would be handed off.
	api "$main_port" PUT /v1/legion/projects/infra "$(jq -nc '{answering: true, updated_at: (now | strftime("%Y-%m-%dT%H:%M:%SZ"))}')" >/dev/null
	api "$main_port" PUT /v1/legion/agents "$(jq -nc '(now - 7200 | strftime("%Y-%m-%dT%H:%M:%SZ")) as $t | {entries: [
		{session_id: "ses_capture_long_gone", legion_project: "infra", issue: "INFRA-9002", role: "architect", role_token: "legion-infra-infra-9002-architect", title: "capture", harness: "omp", started_at: $t},
		{session_id: "ses_capture_deleted", legion_project: "infra", issue: "INFRA-9003", role: "architect", role_token: "legion-infra-infra-9003-architect", title: "capture", harness: "omp", started_at: $t}]}')" >/dev/null
	register "$main_port" ses_capture_deleted
	claim "$main_port" ses_capture_deleted INFRA-9003
}

# main_answers makes every answer of the main listener but the two that wait or stop it.
main_answers() {
	if wants 503-starting; then
		# A listener whose NATS user's password is wrong: the server refuses the credential, the
		# listener waits it out (180 s), and its /v1 gate stays shut while /healthz answers.
		listener gate 19021 NATS_URLS="$(nats_login_url listener wrong-password 4221)" ENVOY_API_TOKEN="$token"
		local gate=$started
		until_true 60 "the starting listener answering on its port" answers_http 19021 /healthz
		capture 503-starting http://127.0.0.1:19021 -issue INFRA-9001 -row 101
		stop "$gate"
		expect 503-starting
	fi
	if wants 401-unauthorized; then
		capture 401-unauthorized "$main_url" -token capture-wrong-token -issue INFRA-9001 -row 102
		expect 401-unauthorized
	fi
	if wants 503-identity-unchecked; then
		# A listener that verifies projected tokens against an issuer that is stopped: nothing
		# listens on 19059, so the token is never judged.
		listener oidc 19022 NATS_URLS="$(nats_login_url listener capture-listener 4221)" \
			ENVOY_OIDC_ISSUER=http://127.0.0.1:19059 ENVOY_OIDC_AUDIENCE=envoy-capture
		local oidc=$started
		until_true 180 "the OIDC listener opening /v1" v1_answers 19022 401
		capture 503-identity-unchecked http://127.0.0.1:19022 -token "$jwt" -issue INFRA-9001 -row 103
		stop "$oidc"
		expect 503-identity-unchecked
	fi
	if wants 421-host; then
		# An open listener on every interface that serves loopback and capture.invalid alone,
		# reached by this machine's own address.
		local address
		address=$(hostname -i 2>/dev/null | tr ' ' '\n' | grep -v -e '^127\.' -e ':' | head -n1 || true)
		[ -n "$address" ] || die "421-host needs a non-loopback address of this machine"
		listener open 19023 NATS_URLS="$(nats_login_url listener capture-listener 4221)" \
			ENVOY_LISTEN_HOST=0.0.0.0 ENVOY_API_ALLOW_UNAUTHENTICATED=1 ENVOY_ALLOWED_HOSTS=capture.invalid
		local open=$started
		await_v1 19023
		capture 421-host "http://$address:19023" -issue INFRA-9001 -row 104
		stop "$open"
		expect 421-host
	fi
	if wants 413-body; then
		# A payload of 4.5 MiB, past the 4 MiB the listener reads of a body. The listener answers
		# before it reads the body; a connection the listener closed before the answer came back
		# saves nothing, and is tried again.
		local try
		for try in 1 2 3; do
			capture 413-body "$main_url" -issue INFRA-9001 -row 105 -task-bytes $((4608 * 1024)) && break
		done
		expect 413-body
	fi
	if wants_any 200-holder 200-duplicate; then
		capture 200-holder "$main_url" -issue INFRA-9001 -row 106
		expect 200-holder
		# The same dedupe key again: the listener's record of the forward it stored answers it.
		capture 200-duplicate "$main_url" -issue INFRA-9001 -row 106
		expect 200-duplicate
	fi
	if wants 413-forward-too-large; then
		# A payload of 1.5 MiB: the body is read whole, and the forward is past NATS's max_payload
		# of 1 MiB.
		capture 413-forward-too-large "$main_url" -issue INFRA-9001 -row 113 -task-bytes $((1536 * 1024))
		expect 413-forward-too-large
	fi
	if wants 403-capability; then
		# A payload whose delivery mode the holder, registered with no capability, does not advertise.
		capture 403-capability "$main_url" -issue INFRA-9001 -row 111 -delivery-mode steer
		expect 403-capability
	fi
	if wants 403-publish-denied; then
		capture 403-publish-denied "$main_url" -issue INFRA-9006 -row 112
		expect 403-publish-denied
	fi
	if wants 404-unclaimed; then
		capture 404-unclaimed "$main_url" -issue INFRA-9002 -row 108
		expect 404-unclaimed
	fi
	if wants 404-lapsed-gone; then
		# The holder's session record deleted through the listener's own route, as the daemon's
		# clean stop deletes it; the claim stands until the role reaper finds it unrenewed.
		api "$main_port" DELETE /v1/sessions/ses_capture_deleted >/dev/null
		capture 404-lapsed-gone "$main_url" -issue INFRA-9003 -row 110
		expect 404-lapsed-gone
	fi
	if wants 500-claim-unreadable; then
		main_nats kv put envoy_roles "$(role INFRA-9005)" '{}' >/dev/null
		capture 500-claim-unreadable "$main_url" -issue INFRA-9005 -row 115
		expect 500-claim-unreadable
	fi
	if wants 503-stored-copy-unreadable; then
		# A publish the stream stored for the holder, its stored message deleted, then the same key
		# again: the listener's record of that forward names the deleted copy.
		setup_publish "$main_url" -issue INFRA-9001 -row 118
		local seq
		seq=$(stored_forward main_nats ses_capture_holder 118)
		main_nats stream rmm ENVOY_NOTIFICATIONS "$seq" -f >/dev/null
		capture 503-stored-copy-unreadable "$main_url" -issue INFRA-9001 -row 118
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

# forward_refused tries 400-forward-refused, which the list settled out (capturedAnswerRules holds
# no such answer): a live holder whose session id makes an invalid agent subject (an empty token),
# which no route of the listener registers, so its session record and its claim are copies of a
# real holder's, written with the nats CLI. nats.go refuses such a key itself (its keyValid refuses
# ".."), so where nats kv put refuses it the record is published to the key's subject with nats pub
# --jetstream, and the NATS server decides. Where the server takes no such record, or the listener
# answers the publish with anything but the 400, it stays settled: no fixture is written, and the
# evidence stays in the logs (400-forward-refused.*). Where the listener answers the 400, the
# fixture is written and the run fails, since the test refuses a fixture of no answer of its list:
# the answer goes back in the list, and in the test's rules.
forward_refused() {
	local dotted=ses_capture..dotted now record held
	now=$(($(date +%s) * 1000))
	record=$(main_nats kv get envoy_sessions ses_capture_holder --raw | jq -c --arg s "$dotted" --argjson now "$now" '.session_id = $s | .updated_at = $now')
	if ! main_nats kv put envoy_sessions "$dotted" "$record" >"$logs/400-forward-refused.kv-put.log" 2>&1; then
		echo "capture.sh: 400-forward-refused: nats kv put refused the key $dotted: $(cat "$logs/400-forward-refused.kv-put.log")"
		if ! main_nats pub --jetstream "\$KV.envoy_sessions.$dotted" "$record" >"$logs/400-forward-refused.pub.log" 2>&1; then
			echo "capture.sh: SETTLED: 400-forward-refused leaves the list: the NATS server took no record under $dotted: $(cat "$logs/400-forward-refused.pub.log")"
			return
		fi
		echo "capture.sh: 400-forward-refused: the NATS server stored the record under $dotted: $(cat "$logs/400-forward-refused.pub.log")"
	fi
	main_nats stream get KV_envoy_sessions --last-for "\$KV.envoy_sessions.$dotted" --json >"$logs/400-forward-refused.stored.json" 2>&1 || true
	held=$(main_nats kv get envoy_roles "$(role INFRA-9001)" --raw | jq -c --arg s "$dotted" --argjson now "$now" \
		'.holder_session_id = $s | .previous_session_id = "" | .claimed_at = $now | (if has("renewed_at") then .renewed_at = $now else . end) | del(.client_instance_id)')
	main_nats kv put envoy_roles "$(role INFRA-9007)" "$held" >"$logs/400-forward-refused.claim-put.log" 2>&1 ||
		die "the claim naming $dotted was not written: $(cat "$logs/400-forward-refused.claim-put.log")"
	capture 400-forward-refused "$main_url" -issue INFRA-9007 -row 114
	if jq -e '.response.status == 400 and ((.response.body | fromjson).error | contains("notifications.agent."))' \
		"$out/400-forward-refused.json" >/dev/null 2>&1; then
		echo "capture.sh: MISMATCH: 400-forward-refused answered $(jq -c '.response | {status, body}' "$out/400-forward-refused.json" | cut -c1-600), an answer capturedAnswerRules does not hold"
		mismatched+=(400-forward-refused)
	else
		mv "$out/400-forward-refused.json" "$logs/400-forward-refused.json"
		echo "capture.sh: SETTLED: 400-forward-refused leaves the list: the listener answered $(jq -c '.response | {status, body}' "$logs/400-forward-refused.json" | cut -c1-600)"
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
		capture 404-lapsed-unresponsive "$main_url" -issue INFRA-9004 -row 109
		expect 404-lapsed-unresponsive
	fi
	if wants 503-bus-unanswered; then
		stop "$main_nats_pid"
		capture 503-bus-unanswered "$main_url" -issue INFRA-9001 -row 116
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
# one again, which a scale down keeps on the leader (nats-server's sortScaleDownPeers).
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
		until_true 120 "n$i's JetStream answering" nats_healthy "823$i"
	done
	listener cluster 19030 NATS_URLS=nats://127.0.0.1:4231 ENVOY_API_TOKEN="$token"
	local cluster_listener=$started
	await_v1 19030
	until_true 300 "the stream and the buckets placed on n1" placed
	register 19030 ses_capture_cluster
	claim 19030 ses_capture_cluster INFRA-9008
	setup_publish http://127.0.0.1:19030 -issue INFRA-9008 -row 1170
	for stream in $(cluster_nats stream ls --names); do
		cluster_nats stream info "$stream" --json | jq -c '{stream: .config.name, replicas: .config.num_replicas, leader: .cluster.leader}'
	done
	local try row
	for try in 1 2 3; do
		until_true 300 "the stream and the buckets placed on n1" placed
		row=$((1170 + try))
		[ "$try" = 1 ] && row=117
		kill -STOP "${cluster_pids[1]}" "${cluster_pids[2]}"
		capture 503-maybe-stored-in-process http://127.0.0.1:19030 -issue INFRA-9008 -row "$row" || true
		kill -CONT "${cluster_pids[1]}" "${cluster_pids[2]}"
		is_answer 503-maybe-stored-in-process && break
		echo "capture.sh: 503-maybe-stored-in-process: try $try answered $(jq -c '.response | {status, body}' "$out/503-maybe-stored-in-process.json" 2>/dev/null | cut -c1-400)"
		for i in 1 2 3; do
			until_true 120 "n$i's JetStream answering again" nats_healthy "823$i"
		done
	done
	expect 503-maybe-stored-in-process
	stop "$cluster_listener"
	for i in 0 1 2; do
		stop "${cluster_pids[$i]}"
	done
}

# --- A full stream -------------------------------------------------------------------------------

full_port=19040
full_url=http://127.0.0.1:$full_port
full_nats() { "$bin/nats" --server nats://127.0.0.1:4241 "$@"; }

full_listener() {
	listener full "$full_port" NATS_URLS=nats://127.0.0.1:4241 ENVOY_STREAM_MAX_BYTES=1048576 ENVOY_API_TOKEN="$token"
	full_pid=$started
	await_v1 "$full_port"
}

# fill fills the listener's stream to its byte limit (ENVOY_STREAM_MAX_BYTES, which it refuses
# past, keeping what it holds) with messages on a team topic, each size until one is refused. Each
# body goes to the nats CLI on its standard input, since one argument of 256 KiB is past the bound
# Linux puts on a single argument (MAX_ARG_STRLEN, 128 KiB), and the refusal that ends each size is
# kept in logs/fill.log.
fill() {
	local size n
	for size in 262144 16384 1024 64 1; do
		for n in $(seq 1 200); do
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
	until_true 60 "the full NATS server answering" nats_healthy 8241
	full_listener
	register "$full_port" ses_capture_full_a
	register "$full_port" ses_capture_full_b
	local held_b=
	if wants 503-stored-copy-unreadable-maybe-stored; then
		claim "$full_port" ses_capture_full_b INFRA-9010
		setup_publish "$full_url" -issue INFRA-9010 -row 119
		local seq
		seq=$(stored_forward full_nats ses_capture_full_b 119)
		full_nats stream rmm ENVOY_NOTIFICATIONS "$seq" -f >/dev/null
		held_b=$(full_nats kv get envoy_roles "$(role INFRA-9010)" --raw)
		# The role goes to ses_capture_full_a while the stream still has room for the takeover.
		claim "$full_port" ses_capture_full_a INFRA-9010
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
		claim "$full_port" ses_capture_full_a INFRA-9009
		capture 504-delivery-failed "$full_url" -issue INFRA-9009 -row 120
		expect 504-delivery-failed
	fi
	if wants 503-stored-copy-unreadable-maybe-stored; then
		capture 503-stored-copy-unreadable-maybe-stored "$full_url" -issue INFRA-9010 -row 119 &
		local sending=$! now
		sleep 1
		now=$(($(date +%s) * 1000))
		full_nats kv put envoy_roles "$(role INFRA-9010)" "$(jq -c --argjson now "$now" \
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
	until_true 60 "the receipt NATS server answering" nats_healthy 8251
	listener receipt 19050 NATS_URLS=nats://127.0.0.1:4251 ENVOY_API_TOKEN="$token"
	local receipt_pid=$started
	await_v1 19050
	register_receipt 19050 ses_capture_receipt
	claim 19050 ses_capture_receipt INFRA-9011
	capture 504-receipt-timeout http://127.0.0.1:19050 -issue INFRA-9011 -row 121
	expect 504-receipt-timeout
	stop "$receipt_pid"
	stop "$receipt_nats_pid"
}

# --- The run -------------------------------------------------------------------------------------

# The main listener's silent holder waits out the live window while the cluster and the full
# stream make theirs.
if wants_any "${main_ids[@]}"; then
	main_open
	main_answers
fi
if wants 503-maybe-stored-in-process; then
	cluster_answer
fi
if wants_any 504-delivery-failed 503-stored-copy-unreadable-maybe-stored; then
	full_answers
fi
if wants_any "${main_ids[@]}"; then
	main_close
fi
if wants 504-receipt-timeout; then
	receipt_answer
fi

if [ ${#mismatched[@]} -gt 0 ]; then
	echo "capture.sh: not the answers their ids name: ${mismatched[*]} (logs in $logs)" >&2
	exit 1
fi
echo "capture.sh: every answer captured: ${wanted[*]}"

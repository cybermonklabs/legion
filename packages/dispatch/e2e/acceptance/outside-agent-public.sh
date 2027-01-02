#!/usr/bin/env bash
# shellcheck source-path=SCRIPTDIR

if [ -z "${BASH_VERSION:-}" ]; then
  echo 'UNKNOWN: run this with bash: bash outside-agent-public.sh'
  exit 2
fi
set -u
LC_ALL=C
export LC_ALL

case $0 in */*) here=${0%/*} ;; *) here=. ;; esac
here=$(cd "$here" && pwd)
if [ ! -r "$here/outside-agent-lib.sh" ]; then
  echo "UNKNOWN: outside-agent-lib.sh is not beside this file in $here"
  exit 2
fi
# shellcheck source=outside-agent-lib.sh
. "$here/outside-agent-lib.sh"
tab=$(printf '\t')
newline='
'
allow_http=${OUTSIDE_ALLOW_HTTP:-}

tsv=${OUTSIDE_AGENT_PUBLIC_TSV:-}
if [ -n "$tsv" ]; then
  : >"$tsv" || tsv=''
fi

emit() {
  printf '%s\n' "$1"
  [ -z "$tsv" ] || printf '%s\n' "$1" >>"$tsv"
}

fails=0
unknowns=0
row() {
  emit "$1$tab$(cell "$2")$tab$(cell "$3")$tab$4"
  printf -v "verdict_${1//-/_}" '%s' "$4"
  case $4 in
    PASS) ;;
    FAIL) fails=$((fails + 1)) ;;
    *) unknowns=$((unknowns + 1)) ;;
  esac
}
passed() {
  local name="verdict_${1//-/_}"
  [ "${!name:-}" = PASS ]
}
say() { printf 'outside-agent-public: %s\n' "$1" >&2; }
stamp() { printf '%s000' "$(date -u '+%s')"; }

emit "row${tab}want${tab}got${tab}verdict"

dispatch=${OUTSIDE_DISPATCH_URL:-}
broker=${OUTSIDE_BROKER_URL:-}
listener=${OUTSIDE_LISTENER_URL:-}
nats_servers=${OUTSIDE_NATS_SERVERS:-}
project=${OUTSIDE_PROJECT:-}
person=${OUTSIDE_PERSON:-}
peer=${OUTSIDE_PEER_SESSION:-}

work=''
secrets=''
tmux_socket=''
background=''
# shellcheck disable=SC2329 # run by the EXIT trap below
cleanup() {
  reap
  [ -z "$tmux_socket" ] || stop_tmux "$tmux_socket"
  [ -z "$work" ] || rm -rf "$work"
  [ -z "$secrets" ] || rm -rf "$secrets"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
nonce=$(od -An -N6 -tx1 /dev/urandom 2>/dev/null | tr -d ' \n')
[ -n "$nonce" ] || nonce=$$
probe_session="outside-e2e-probe-$nonce"
secrets=$(mktemp -d -p /dev/shm outside-agent-public.XXXXXX) || secrets=''
[ -z "$secrets" ] || work=$(mktemp -d "${TMPDIR:-/tmp}/outside-agent-public.XXXXXX") || work=''
home="$work/home"
session_dir=''
if [ -n "$work" ] && ! { mkdir -p "$home/.config" "$work/outside-e2e-$nonce" && ln -s "$secrets" "$home/.config/legion"; }; then
  rm -rf "$work"
  work=''
fi
[ -z "$work" ] || session_dir=$(cd "$work/outside-e2e-$nonce" && pwd -P)
tools_problem=''
[ -z "$work" ] || tools_problem=$(real_tools "$work/tools" bun omp tmux)

session_env=(
  "PATH=$work/tools:$PATH"
  "HOME=$home"
  "TERM=${TERM:-xterm-256color}"
  "TMPDIR=${TMPDIR:-/tmp}"
  "OMP_SKIP_SETUP=1"
  "ENVOY_URL=$listener"
  "NATS_AUTH=broker"
  "ENVOY_NATIVE_NATS_URL=$nats_servers"
  "DISPATCH_URL=$dispatch"
  "DISPATCH_TOKEN_BROKER=1"
  "AGENT_SECRETS_URL=$broker"
  "AGENT_SECRETS_MACHINE_IDENTITY=device-login"
  "AGENT_SECRETS_PROJECTS=$project"
)

pane() { tmux -S "$tmux_socket" capture-pane -p -J -S -3000 -t outside-e2e 2>/dev/null; }

probe() {
  env -i "${session_env[@]}" OUTSIDE_LISTENER_URL="$listener" OUTSIDE_DISPATCH_URL="$dispatch" \
    OUTSIDE_PROBE_SESSION="${probe_as:-$probe_session}" \
    bun "$here/outside-agent-probe.ts" "$@" 2>>"$work/probe.log" </dev/null
}
unknown_of() { json_field unknown "$1"; }

plugin_dir="$home/.omp/plugins/node_modules/@sjawhar/pi-envoy"
target=${OUTSIDE_PI_ENVOY_PACKAGE:-}
version=${OUTSIDE_PI_ENVOY_VERSION:-}
want1="@sjawhar/pi-envoy ${version:-<OUTSIDE_PI_ENVOY_VERSION>} installed by omp, under section (c)'s settings alone"
if [ -z "$target" ] && [ -z "$version" ]; then
  row P1 "$want1" "OUTSIDE_PI_ENVOY_VERSION is unset" UNKNOWN
elif [ -z "$work" ]; then
  row P1 "$want1" "mktemp -d made no scratch directory, or none in /dev/shm for the sign-in" UNKNOWN
elif problem=$(tool_problem omp bun) && [ -n "$problem" ]; then
  row P1 "$want1" "$problem" UNKNOWN
elif [ -n "$tools_problem" ]; then
  row P1 "$want1" "$tools_problem" UNKNOWN
else
  [ -n "$target" ] || target="@sjawhar/pi-envoy@$version"
  say "P1: omp plugin install $target"
  env -i "${session_env[@]}" omp plugin install "$target" >"$work/p1.log" 2>&1 </dev/null
  installed=$?
  got=''
  if [ -f "$plugin_dir/package.json" ]; then
    got=$(json_field version "$(tr -d ' \n' <"$plugin_dir/package.json")")
  fi
  if [ "$installed" -ne 0 ] || [ -z "$got" ]; then
    row P1 "$want1" "omp plugin install $target exited $installed, and no package.json was read" UNKNOWN
  elif [ -n "$version" ] && [ "$got" != "$version" ]; then
    row P1 "$want1" "installed $got" FAIL
  else
    row P1 "$want1" "installed $got from $target" PASS
  fi
fi

want2="dispatch login --device --person ${person:-<OUTSIDE_PERSON>} prints a code, the approve command approves it, the login exits 0 and keeps ~/.config/legion/device-login.json mode 0600"
login_file="$home/.config/legion/device-login.json"
problem=$(lacking OUTSIDE_BROKER_URL OUTSIDE_PERSON OUTSIDE_APPROVE_COMMAND)
if [ -n "$problem" ]; then
  row P2 "$want2" "$problem" UNKNOWN
elif ! passed P1; then
  row P2 "$want2" "not run: P1 did not pass, so the plugin's dispatch command is not installed" UNKNOWN
else
  say "P2: dispatch login --device --person $person"
  : >"$work/p2.log"
  env -i "${session_env[@]}" "$plugin_dir/bin/dispatch" login --device --person "$person" \
    >"$work/p2.log" 2>&1 </dev/null &
  p2_pid=$!
  background="$background $p2_pid"
  code=''
  p2_ended=''
  deadline=$(($(now) + 60))
  while [ -z "$code" ] && [ -z "$p2_ended" ] && [ "$(now)" -lt "$deadline" ]; do
    running_child "$p2_pid" || p2_ended=yes
    while IFS= read -r line; do
      case $line in *'and enter the code '*) code=${line##*and enter the code } ;; esac
    done <"$work/p2.log"
    [ -n "$code" ] || [ -n "$p2_ended" ] || pause
  done
  if [ -z "$code" ]; then
    last=$(tr '\n' ' ' <"$work/p2.log")
    if [ -n "$p2_ended" ]; then
      row P2 "$want2" "dispatch login ended and printed no code: ${last:0:300}" UNKNOWN
    else
      row P2 "$want2" "dispatch login printed no code within 60 s: ${last:0:300}" UNKNOWN
    fi
  else
    set -f
    # shellcheck disable=SC2086 # a command line, split on blanks on purpose
    set -- $OUTSIDE_APPROVE_COMMAND
    set +f
    "$@" "$code" >"$work/p2.approve" 2>&1 </dev/null
    approved=$?
    p2_code=$code
    answer=$(tr '\n' ' ' <"$work/p2.approve")
    await_child "$p2_pid" 300
    exited=$child_exit
    mode=''
    # shellcheck disable=SC2012 # one file this run named, so no name can confuse the read
    [ ! -f "$login_file" ] || mode=$(ls -ln "$login_file" | { read -r perms _ && printf '%s' "$perms"; })
    case $approved in
      0) ;;
      1) row P2 "$want2" "the approve command refused code $code (exit 1)" FAIL ;;
      *) row P2 "$want2" "the approve command could not tell (exit $approved)" UNKNOWN ;;
    esac
    if [ "$approved" -eq 0 ]; then
      case $answer in *"APPROVED $code"*) ;; *)
        row P2 "$want2" "the approve command exited 0 without printing APPROVED $code" UNKNOWN
        ;;
      esac
    fi
    if [ -z "${verdict_P2:-}" ]; then
      if [ -z "$exited" ]; then
        row P2 "$want2" "code $code approved; dispatch login had not ended 300 s later" UNKNOWN
      elif [ "$exited" -ne 0 ]; then
        last=$(tr '\n' ' ' <"$work/p2.log")
        row P2 "$want2" "code $code approved; dispatch login exited $exited: ${last:0:300}" FAIL
      elif [ "$mode" != -rw------- ]; then
        row P2 "$want2" "code $code approved, login exit 0, device-login.json mode ${mode:-absent}" FAIL
      else
        row P2 "$want2" "code $code approved, login exit 0, device-login.json mode $mode" PASS
      fi
    fi
  fi
fi

probe_problem() {
  if ! passed P2; then
    printf 'not run: P2 did not pass, so there is no device login to trade'
  else
    tool_problem bun
  fi
}

person_lower=$(printf '%s' "$person" | tr '[:upper:]' '[:lower:]')
want3="GET /api/v1/whoami: kind agent, owner ${person_lower:-<OUTSIDE_PERSON>}, project ${project:-<OUTSIDE_PROJECT>}, scopes []"
problem=$(lacking OUTSIDE_DISPATCH_URL OUTSIDE_PROJECT)
[ -n "$problem" ] || problem=$(probe_problem)
if [ -n "$problem" ]; then
  row P3 "$want3" "$problem" UNKNOWN
else
  answer=$(probe whoami)
  if [ -n "$(unknown_of "$answer")" ] || [ "$(json_field status "$answer")" != 200 ]; then
    row P3 "$want3" "${answer:0:400}" UNKNOWN
  else
    case $answer in
      *'"kind":"agent"'*'"owner":"'"$person_lower"'"'*'"project":"'"$project"'"'*'"scopes":[]'*)
        row P3 "$want3" "$answer" PASS
        ;;
      *) row P3 "$want3" "$answer" FAIL ;;
    esac
  fi
fi

want4="the session at ${listener:-<OUTSIDE_LISTENER_URL>} pings ${peer:-<OUTSIDE_PEER_SESSION>}, and holds its pong and its hello within 10 s of the peer's sends; it replies to the hello, and holds the peer's done within 10 s"
problem=$(lacking OUTSIDE_LISTENER_URL OUTSIDE_NATS_SERVERS OUTSIDE_PEER_SESSION OUTSIDE_PROJECT)
[ -n "$problem" ] || problem=$(tool_problem tmux omp)
[ -n "$problem" ] || problem=$(probe_problem)
session_id=''
session_seen_at=''
model_port=''
if [ -z "$problem" ]; then
  env -i "${session_env[@]}" bun "$here/outside-agent-probe.ts" model >"$work/model.log" 2>&1 </dev/null &
  background="$background $!"
  deadline=$(($(now) + 30))
  while [ -z "$model_port" ] && [ "$(now)" -lt "$deadline" ]; do
    model_port=$(json_field port "$(cat "$work/model.log")")
    [ -n "$model_port" ] || pause
  done
  if [ -n "$model_port" ]; then
    mkdir -p "$home/.omp/agent"
    printf '%s\n' 'providers:' '  outside-e2e:' "    baseUrl: http://127.0.0.1:$model_port/v1" \
      '    auth: none' '    api: openai-completions' '    models:' '      - id: scripted' \
      '        name: outside-e2e scripted reply' '        reasoning: false' '        input: [text]' \
      '        contextWindow: 128000' '        maxTokens: 1024' >"$home/.omp/agent/models.yml"
  else
    problem="the scripted model did not listen within 30 s: $(text_of "$work/model.log")"
  fi
fi
if [ -n "$problem" ]; then
  row P4 "$want4" "$problem" UNKNOWN
else
  tmux_socket="$work/tmux.sock"
  say "P4: starting omp in tmux (tmux -S $tmux_socket attach -t outside-e2e)"
  env -i "${session_env[@]}" tmux -S "$tmux_socket" new-session -d -s outside-e2e -x 220 -y 50 \
    -c "$session_dir" omp --model outside-e2e/scripted --session-dir "$work/omp-sessions" </dev/null
  send_problem=''
  send_verdict=UNKNOWN
  p4_send() {
    local answer status
    answer=$(probe_as=$session_id probe send "$peer" "$1")
    status=$(json_field status "$answer")
    case $status in
      2??) return 0 ;;
      4??) send_verdict=FAIL ;;
      *) send_verdict=UNKNOWN ;;
    esac
    send_problem="the send of '$1' as $session_id: ${answer:0:200}"
    return 1
  }
  shown_text() { cat "$work"/omp-sessions/*.jsonl "$work"/omp-sessions/*/*.jsonl 2>/dev/null; }
  seen() {
    local text line sent
    text=$(shown_text)
    case $text in *"outside-e2e $1 $nonce"*) ;; *) return 1 ;; esac
    while IFS= read -r line; do
      case $line in *"outside-e2e $1 $nonce"*) break ;; esac
    done <<EOF
$text
EOF
    if [[ $line =~ at:\ \\?\"([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z) ]] &&
      sent=$(iso_seconds "${BASH_REMATCH[1]}") && [ -n "$sent" ]; then
      printf '%s' "$((sent * 1000))"
    else
      printf unread
    fi
  }
  wait_seen() {
    local deadline stamped
    deadline=$(($(now) + $2))
    while [ "$(now)" -lt "$deadline" ]; do
      if stamped=$(seen "$1"); then
        case $stamped in
          unread) printf unread ;;
          *) printf '%s' $(($(now) - stamped / 1000)) ;;
        esac
        return 0
      fi
      pause
    done
    return 1
  }
  ready=''
  deadline=$(($(now) + 60))
  while [ -z "$ready" ] && [ "$(now)" -lt "$deadline" ]; do
    case $(pane) in *"outside-e2e-$nonce"*) ready=yes ;; *) pause ;; esac
  done
  omp_clear_screens "$tmux_socket" outside-e2e
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    session_id=$(json_field at_dir "$(probe sessions "$session_dir")")
    [ -z "$session_id" ] || [ "$session_id" = null ] || break
    session_id=''
    sleep 3
  done
  [ -z "$session_id" ] || session_seen_at=$(now)
  pong_lag=''
  hello_lag=''
  done_lag=''
  ping_at=''
  reply_at=''
  ping_sent=''
  reply_sent=''
  if [ -n "$ready" ] && [ -n "$session_id" ]; then
    ping_at=$(stamp)
    if p4_send "outside-e2e ping $nonce at $ping_at"; then
      ping_sent=yes
      pong_lag=$(wait_seen pong 240) || pong_lag=''
      [ -z "$pong_lag" ] || { hello_lag=$(wait_seen hello 240) || hello_lag=''; }
      if [ -n "$hello_lag" ]; then
        reply_at=$(stamp)
        if p4_send "outside-e2e reply $nonce at $reply_at"; then
          reply_sent=yes
          done_lag=$(wait_seen 'done' 240) || done_lag=''
        fi
      fi
    fi
  fi
  marks="nonce=$nonce ping_at=${ping_at:-none} reply_at=${reply_at:-none}"
  if [ -z "$ready" ]; then
    row P4 "$want4" "the Oh My Pi TUI did not name its directory within 60 s" UNKNOWN
  elif [ -z "$session_id" ]; then
    shown=$(pane | tr -s ' \n' '  ')
    [ "${#shown}" -le 300 ] || shown=${shown:$((${#shown} - 300))}
    row P4 "$want4" "the Oh My Pi session is not on $listener's session list (GET /v1/sessions by its directory); its pane ends: $shown" UNKNOWN
  elif [ -z "$ping_sent" ]; then
    row P4 "$want4" "session $session_id registered; $send_problem; $marks" "$send_verdict"
  elif [ -z "$pong_lag" ]; then
    row P4 "$want4" "session $session_id: no pong from $peer held within 240 s of the ping; $marks" FAIL
  elif [ -z "$hello_lag" ]; then
    row P4 "$want4" "session $session_id: pong held ${pong_lag} s after the peer sent it; no hello within 240 s; $marks" FAIL
  elif [ -z "$reply_sent" ]; then
    row P4 "$want4" "session $session_id: pong and hello held; $send_problem; $marks" "$send_verdict"
  elif [ -z "$done_lag" ]; then
    row P4 "$want4" "session $session_id: pong and hello held; no done from $peer within 240 s of the reply; $marks" FAIL
  elif [ "$pong_lag" = unread ] || [ "$hello_lag" = unread ] || [ "$done_lag" = unread ]; then
    row P4 "$want4" "session $session_id: pong, hello and done held, and the transcript gave no send time for one of them (pong $pong_lag, hello $hello_lag, done $done_lag); $marks" UNKNOWN
  elif [ "$pong_lag" -gt 10 ] || [ "$hello_lag" -gt 10 ] || [ "$done_lag" -gt 10 ]; then
    row P4 "$want4" "session $session_id: pong ${pong_lag} s, hello ${hello_lag} s and done ${done_lag} s after the peer sent them; $marks" FAIL
  elif [ "$pong_lag" -lt -2 ] || [ "$hello_lag" -lt -2 ] || [ "$done_lag" -lt -2 ]; then
    row P4 "$want4" "session $session_id: pong ${pong_lag} s, hello ${hello_lag} s and done ${done_lag} s after the peer sent them, one before it was sent, so the two clocks disagree; $marks" UNKNOWN
  else
    row P4 "$want4" "session $session_id: pong ${pong_lag} s, hello ${hello_lag} s and done ${done_lag} s after the peer sent them; $marks" PASS
  fi
fi

foreign="$peer-foreign"
want6="GET /v1/sessions lists ${peer:-<OUTSIDE_PEER_SESSION>} (the control) and not ${peer:-<OUTSIDE_PEER_SESSION>}-foreign, a session of a private project that is not ${project:-<OUTSIDE_PROJECT>}; a send to that session answered 404, as to a session no listener knows"
problem=$(lacking OUTSIDE_LISTENER_URL OUTSIDE_PEER_SESSION)
[ -n "$problem" ] || problem=$(probe_problem)
if [ -n "$problem" ]; then
  row P6 "$want6" "$problem" UNKNOWN
else
  listed=$(probe sessions)
  sent=$(probe send "$foreign" "outside-e2e foreign-send $nonce")
  wrong=''
  unread=''
  peer_listed=unread
  foreign_listed=unread
  if [ -n "$(unknown_of "$listed")" ] || [ "$(json_field status "$listed")" != 200 ]; then
    unread="GET /v1/sessions: ${listed:0:200}"
  else
    foreign_listed=no
    peer_listed=no
    case $listed in *"\"$foreign\""*) foreign_listed=yes wrong="the list holds $foreign" ;; esac
    case $listed in *"\"$peer\""*) peer_listed=yes ;; *) unread="the list does not hold $peer, so its absences prove nothing" ;; esac
  fi
  sent_status=$(json_field status "$sent")
  if [ -n "$(unknown_of "$sent")" ] || [ -z "$sent_status" ]; then
    foreign_send=unread
    unread="${unread:+$unread; }the send to $foreign: ${sent:0:200}"
  elif [ "$sent_status" = 404 ]; then
    foreign_send=refused
  elif [ "${sent_status#5}" != "$sent_status" ]; then
    foreign_send=unread
    unread="${unread:+$unread; }the send to $foreign answered $sent_status"
  elif [ "${sent_status#2}" != "$sent_status" ]; then
    foreign_send=accepted
    wrong="${wrong:+$wrong; }a send to $foreign was accepted ($sent_status)"
  else
    foreign_send=$sent_status
    wrong="${wrong:+$wrong; }a send to $foreign answered $sent_status, not the 404 of a session no listener knows: ${sent:0:200}"
  fi
  marks="peer_listed=$peer_listed foreign_listed=$foreign_listed foreign_send=$foreign_send"
  if [ -n "$wrong" ]; then
    row P6 "$want6" "$wrong${unread:+; $unread}; $marks" FAIL
  elif [ -n "$unread" ]; then
    row P6 "$want6" "$unread; $marks" UNKNOWN
  else
    row P6 "$want6" "$peer listed, $foreign not; the send to it answered 404; $marks" PASS
  fi
fi

want7="POST /api/v2/me/agent-tokens and POST /api/v1/credential-requests/<id>/approve with the agent's token: 403 OAUTH_SCOPE_REQUIRED each"
problem=$(lacking OUTSIDE_DISPATCH_URL)
[ -n "$problem" ] || problem=$(probe_problem)
if [ -n "$problem" ]; then
  row P7 "$want7" "$problem" UNKNOWN
else
  wrong=''
  unread=''
  for call in agent-token approve; do
    answer=$(probe "$call")
    status=$(json_field status "$answer")
    if [ -n "$(unknown_of "$answer")" ] || [ -z "$status" ]; then
      unread="${unread:+$unread; }$call: ${answer:0:200}"
    else
      case $status in
        403)
          case $(json_field code "$answer") in
            OAUTH_SCOPE_REQUIRED) ;;
            *) wrong="${wrong:+$wrong; }$call answered 403 $(json_field code "$answer"), not OAUTH_SCOPE_REQUIRED: ${answer:0:200}" ;;
          esac
          ;;
        401 | 5*) unread="${unread:+$unread; }$call answered $status, so the token was not read" ;;
        *) wrong="${wrong:+$wrong; }$call answered $status: ${answer:0:200}" ;;
      esac
    fi
  done
  if [ -n "$wrong" ]; then
    row P7 "$want7" "$wrong${unread:+; $unread}" FAIL
  elif [ -n "$unread" ]; then
    row P7 "$want7" "$unread" UNKNOWN
  else
    row P7 "$want7" "both 403 OAUTH_SCOPE_REQUIRED" PASS
  fi
fi

want8="the Oh My Pi session, listed for 330 s and so past the 300 s of its first token, holds a message within 10 s of the send"
problem=$(lacking OUTSIDE_LISTENER_URL)
[ -n "$problem" ] || problem=$(probe_problem)
if [ -n "$problem" ]; then
  row P8 "$want8" "$problem" UNKNOWN
elif ! passed P4; then
  row P8 "$want8" "not run: P4 did not pass, so no session is known to receive" UNKNOWN
else
  left=$((session_seen_at + 330 - $(now)))
  if [ "$left" -gt 0 ]; then
    say "P8: waiting $left s for the session's first token to expire"
    sleep "$left"
  fi
  sent=$(probe send "$session_id" "outside-e2e after-expiry $nonce")
  sent_at=$(now)
  shown=''
  while [ -z "$shown" ] && [ "$(now)" -le $((sent_at + 10)) ]; do
    case $(shown_text) in *"outside-e2e after-expiry $nonce"*) shown=$(($(now) - sent_at)) ;; *) pause ;; esac
  done
  sent_status=$(json_field status "$sent")
  if [ -n "$(unknown_of "$sent")" ] || [ -z "$sent_status" ]; then
    row P8 "$want8" "the send: ${sent:0:200}" UNKNOWN
  elif [ "${sent_status#2}" = "$sent_status" ]; then
    row P8 "$want8" "the send answered $sent_status: ${sent:0:200}" FAIL
  elif [ -z "$shown" ]; then
    row P8 "$want8" "a message sent $((sent_at - session_seen_at)) s after the session was first listed was not held within 10 s" FAIL
  else
    row P8 "$want8" "a message sent $((sent_at - session_seen_at)) s after the session was first listed was held in $shown s" PASS
  fi
fi

want9="outside-path-reach.sh from ${dispatch:-<OUTSIDE_DISPATCH_URL>}: PASS, every target unreachable"
problem=$(lacking OUTSIDE_DISPATCH_URL OUTSIDE_PATH_TARGETS)
if [ -n "$problem" ]; then
  row P9 "$want9" "$problem" UNKNOWN
elif [ ! -f "$here/outside-path-reach.sh" ]; then
  row P9 "$want9" "outside-path-reach.sh is not beside this file in $here" UNKNOWN
else
  reach=$(OUTSIDE_ORIGIN="$dispatch" OUTSIDE_PATH_TARGETS="$OUTSIDE_PATH_TARGETS" \
    OUTSIDE_PATH_ALLOW_HTTP="$allow_http" bash "$here/outside-path-reach.sh" 2>&1 </dev/null)
  status=$?
  printf '%s\n' "$reach" >&2
  last=${reach##*"$newline"}
  case $status in
    0) row P9 "$want9" "$last" PASS ;;
    1) row P9 "$want9" "$last" FAIL ;;
    *) row P9 "$want9" "exit $status: $last" UNKNOWN ;;
  esac
fi

codex_rows='C0 C1 C2 C3 C4 C5 C6 C7'
problem=$(probe_problem)
[ -n "$problem" ] || [ -f "$here/outside-agent-codex.sh" ] ||
  problem="outside-agent-codex.sh is not beside this file in $here"
if [ -n "$problem" ]; then
  for name in $codex_rows; do row "$name" "the Codex leg's row $name" "$problem" UNKNOWN; done
else
  say "C0-C7: outside-agent-codex.sh"
  : >"$work/codex.tsv"
  env -i "PATH=$work/tools:$PATH" "HOME=$home" "TERM=${TERM:-xterm-256color}" \
    "TMPDIR=${TMPDIR:-/tmp}" OUTSIDE_DISPATCH_URL="$dispatch" OUTSIDE_BROKER_URL="$broker" \
    OUTSIDE_LISTENER_URL="$listener" OUTSIDE_NATS_SERVERS="$nats_servers" OUTSIDE_INSIDE_DISPATCH_URL="${OUTSIDE_INSIDE_DISPATCH_URL:-}" \
    OUTSIDE_PROJECT="$project" OUTSIDE_PERSON="$person" OUTSIDE_PEER_SESSION="$peer" \
    OUTSIDE_DEVICE_LOGIN_HOME="$home" OUTSIDE_ALLOW_HTTP="$allow_http" \
    OUTSIDE_CODEX_ENVOY_VERSION="${OUTSIDE_CODEX_ENVOY_VERSION:-}" \
    OUTSIDE_CODEX_ENVOY_COMMIT="${OUTSIDE_CODEX_ENVOY_COMMIT:-}" \
    OUTSIDE_DEVICE_LOGIN_COMMIT="${OUTSIDE_DEVICE_LOGIN_COMMIT:-}" \
    OUTSIDE_CODEX_ENVOY_SOURCE="${OUTSIDE_CODEX_ENVOY_SOURCE:-}" \
    OUTSIDE_CODEX_TSV="$work/codex.tsv" bash "$here/outside-agent-codex.sh" >/dev/null </dev/null
  codex_exit=$?
  for name in $codex_rows; do
    line=$(worst_row "$work/codex.tsv" "$name")
    if [ -z "$line" ]; then
      row "$name" "the Codex leg's row $name" "outside-agent-codex.sh wrote no $name row (exit $codex_exit)" UNKNOWN
      continue
    fi
    IFS="$tab" read -r _ want got verdict <<EOF
$line
EOF
    case $verdict in PASS | FAIL | UNKNOWN) row "$name" "$want" "$got" "$verdict" ;; *)
      row "$name" "$want" "the Codex leg's row reads $(cell "$verdict"), which is no verdict: $got" UNKNOWN ;;
    esac
  done
fi

want_revoke="every device login the run approved but P2's revoked before the T5 window"
if [ -z "${OUTSIDE_REVOKE_COMMAND:-}" ]; then
  row revocations "$want_revoke" "OUTSIDE_REVOKE_COMMAND is unset" UNKNOWN
else
  set -f
  # shellcheck disable=SC2086 # a command line, split on blanks on purpose
  set -- $OUTSIDE_REVOKE_COMMAND
  set +f
  OUTSIDE_EDGE_REVOKE_KEEP=${p2_code:-} "$@" >"$work/revoke.log" 2>&1 </dev/null
  revoked=$?
  case $revoked in
    0) row revocations "$want_revoke" "the revoke command exited 0, keeping ${p2_code:-no code}" PASS ;;
    1) row revocations "$want_revoke" "the revoke command failed (exit 1)" FAIL ;;
    *) row revocations "$want_revoke" "the revoke command could not tell (exit $revoked)" UNKNOWN ;;
  esac
fi

t5_seconds=${OUTSIDE_T5_SECONDS:-1200}
want_t5a="once the owner removes ${person:-<OUTSIDE_PERSON>}: a fresh trade of the device login is refused, and no later trade is answered"
want_t5c="the person's cookie answered 401 after the removal"
want_t5p="the person's passkey sign-in refused after the removal"
problem=$(lacking OUTSIDE_LISTENER_URL OUTSIDE_PEER_SESSION)
[ -n "$problem" ] || problem=$(probe_problem)
if [ -n "$problem" ]; then
  row T5-agent "$want_t5a" "$problem" UNKNOWN
  row T5-cookie "$want_t5c" "not run: the window did not open: $problem" UNKNOWN
  row T5-passkey "$want_t5p" "not run: the window did not open: $problem" UNKNOWN
else
  opened=$(now)
  deadline=$((opened + t5_seconds))
  told=$(probe send "$peer" "outside-e2e t5-open $nonce at $(stamp)")
  say "T5: window open for up to $t5_seconds s: $told"
  t5_driver=''
  if [ -n "${OUTSIDE_T5_COMMAND:-}" ]; then
    : >"$work/t5.tsv"
    set -f
    # shellcheck disable=SC2086 # a command line, split on blanks on purpose
    set -- $OUTSIDE_T5_COMMAND
    set +f
    OUTSIDE_T5_DEADLINE=$deadline OUTSIDE_T5_TSV="$work/t5.tsv" "$@" >"$work/t5-driver.log" 2>&1 </dev/null &
    t5_driver=$!
    background="$background $t5_driver"
  fi
  refused_at=''
  refusal=''
  refusals=0
  answered_after=''
  unread_after=''
  last_answered_at=''
  while [ "$(now)" -lt "$deadline" ]; do
    answer=$(probe trade)
    case $(json_field traded "$answer") in
      false)
        refused_at=$(now)
        refusal=$answer
        refusals=1
        break
        ;;
      true) last_answered_at=$(now) ;;
    esac
    sleep 10
  done
  if [ -n "$refused_at" ]; then
    while [ "$refusals" -lt 4 ]; do
      sleep 10
      answer=$(probe trade)
      case $(json_field traded "$answer") in
        false) refusals=$((refusals + 1)) ;;
        true)
          answered_after=$(now)
          break
          ;;
        *)
          unread_after=1
          break
          ;;
      esac
    done
  fi
  marks="opened_at=$opened last_answered_at=${last_answered_at:-none} refused_at=${refused_at:-none} refusals=$refusals"
  if [ -z "$refused_at" ]; then
    row T5-agent "$want_t5a" "no trade refused in the ${t5_seconds} s window, the last answered at ${last_answered_at:-none}; $marks" UNKNOWN
  elif [ -n "$answered_after" ]; then
    row T5-agent "$want_t5a" "a trade was answered at $answered_after, $((answered_after - refused_at)) s after the first refusal; $marks" FAIL
  elif [ -n "$unread_after" ]; then
    row T5-agent "$want_t5a" "a trade after the first refusal got no readable answer, so whether it was refused is not read: ${answer:0:200}; $marks" UNKNOWN
  else
    row T5-agent "$want_t5a" "the trades were refused (status $(json_field status "$refusal")); $marks" PASS
  fi
  if [ -z "$t5_driver" ]; then
    row T5-cookie "$want_t5c" "OUTSIDE_T5_COMMAND is unset, so the browser was not read" UNKNOWN
    row T5-passkey "$want_t5p" "OUTSIDE_T5_COMMAND is unset, so the browser was not read" UNKNOWN
  else
    await_child "$t5_driver" $((deadline + 30 - $(now)))
    driver_end="${child_exit:+exit $child_exit}"
    driver_end=${driver_end:-still running}
    for name in T5-cookie T5-passkey; do
      line=$(worst_row "$work/t5.tsv" "$name")
      if [ -z "$line" ]; then
        want=$want_t5c
        [ "$name" = T5-cookie ] || want=$want_t5p
        row "$name" "$want" "OUTSIDE_T5_COMMAND wrote no $name row ($driver_end)" UNKNOWN
        continue
      fi
      IFS="$tab" read -r _ want got verdict <<EOF
$line
EOF
      case $verdict in PASS | FAIL | UNKNOWN) row "$name" "$want" "$got" "$verdict" ;; *)
        row "$name" "$want" "the browser's row reads $(cell "$verdict"), which is no verdict: $got" UNKNOWN ;;
      esac
    done
  fi
fi

if [ "$fails" -gt 0 ]; then
  emit "verdict${tab}every row PASS${tab}$fails FAIL, $unknowns UNKNOWN${tab}FAIL"
  exit 1
elif [ "$unknowns" -gt 0 ]; then
  emit "verdict${tab}every row PASS${tab}$unknowns UNKNOWN${tab}UNKNOWN"
  exit 2
fi
emit "verdict${tab}every row PASS${tab}every row PASS${tab}PASS"
exit 0

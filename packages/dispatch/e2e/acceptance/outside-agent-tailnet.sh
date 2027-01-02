#!/usr/bin/env bash
# shellcheck source-path=SCRIPTDIR

if [ -z "${BASH_VERSION:-}" ]; then
  echo 'UNKNOWN: run this with bash: bash outside-agent-tailnet.sh <project>'
  exit 2
fi
set -u
LC_ALL=C
export LC_ALL

case $0 in */*) here=${0%/*} ;; *) here=. ;; esac
here=$(cd "$here" && pwd)
for support in outside-agent-lib.sh outside-agent-peer.sh outside-agent-sweep.sh outside-agent-pins.sh outside-agent-grants.sh; do
  if [ ! -r "$here/$support" ]; then
    echo "UNKNOWN: $support is not beside this file in $here"
    exit 2
  fi
done
# shellcheck source=outside-agent-lib.sh
. "$here/outside-agent-lib.sh"
# shellcheck source=outside-agent-peer.sh
. "$here/outside-agent-peer.sh"
# shellcheck source=outside-agent-sweep.sh
. "$here/outside-agent-sweep.sh"
# shellcheck source=outside-agent-pins.sh
. "$here/outside-agent-pins.sh"
# shellcheck source=outside-agent-grants.sh
. "$here/outside-agent-grants.sh"
tab=$(printf '\t')
newline='
'
allow_http=${OUTSIDE_ALLOW_HTTP:-}

tsv=${OUTSIDE_TAILNET_TSV:-}
if [ -n "$tsv" ]; then
  : >"$tsv" || tsv=''
fi
emit() {
  printf '%s\n' "$1"
  [ -z "$tsv" ] || printf '%s\n' "$1" >>"$tsv"
  [ -z "${work:-}" ] || printf '%s\n' "$1" >>"$work/result.tsv"
}
fails=0
unknowns=0
not_passed=''
row() {
  emit "$1$tab$(cell "$2")$tab$(cell "$3")$tab$4"
  printf -v "verdict_${1//-/_}" '%s' "$4"
  case $4 in
    PASS) ;;
    FAIL) fails=$((fails + 1)) ;;
    *) unknowns=$((unknowns + 1)) ;;
  esac
  [ "$4" = PASS ] || not_passed="${not_passed:+$not_passed, }$1 $(cell "$4")"
}
passed() {
  local name="verdict_${1//-/_}"
  [ "${!name:-}" = PASS ]
}
say() { printf 'outside-agent-tailnet: %s\n' "$1" >&2; }
mark() {
  local rest=${2#*"$1="}
  [ "$rest" != "$2" ] || return 0
  rest=${rest%%[!0-9]*}
  printf '%s' "$rest"
}
mark_word() {
  local rest=" $2"
  rest=${rest#*" $1="}
  [ "$rest" != " $2" ] || return 0
  printf '%s' "${rest%%[ ;]*}"
}

public_rows='P1 P2 P3 P4 P5 P6 P7 P8 P9 P10 C0 C1 C2 C3 C4 C5 C6 C7'
project=${1:-}
person=${OUTSIDE_PERSON:-}
canary=${OUTSIDE_CANARY:-}
repository=${OUTSIDE_REPOSITORY:-}
commit=${OUTSIDE_ENROLL_REFUSAL_COMMIT:-}
nonce=$(od -An -N6 -tx1 /dev/urandom 2>/dev/null | tr -d ' \n')
[ -n "$nonce" ] || nonce=$$
peer=${OUTSIDE_PEER_SESSION:-outside-e2e-peer-$nonce}
outside_gate=${OUTSIDE_GATE:-all}
browser_rows='refusals reach sign-in projects limits grants'
gate_words='both legs'
if [ "$outside_gate" = browser ]; then
  public_rows=''
  gate_words='the browser leg'
fi

work=''
secrets=''
background=''
peer_tmux=''
added_person=''
# shellcheck disable=SC2329 # run by the EXIT trap below
cleanup() {
  local left='' listed=''
  if [ -n "$added_person" ]; then
    owner OUTSIDE_OWNER_REMOVE_COMMAND "$work/owner-remove" "$added_person" "$project" >/dev/null
    listed=$(owner_lists "$added_person")
    [ "$listed" = false ] || left=$added_person
  fi
  [ -z "${control_credential:-}" ] ||
    browser DELETE "/api/v2/machine-logins/$control_credential" "$work/control-revoke.json" >/dev/null 2>&1
  reap
  peer_stop
  [ -z "$work" ] || rm -rf "$work"
  [ -z "$secrets" ] || rm -rf "$secrets"
  [ -n "$left" ] || return 0
  say "REMOVE $left FROM $project'S ACCESS LIST BY HAND: this run added them, and after its removal the list does not read without them ($listed)"
  exit 1
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
work_root=${TMPDIR:-/tmp}
longest_socket="$work_root/outside-agent-tailnet.XXXXXX/peer-tmux.sock"
if [ "${#longest_socket}" -gt 107 ]; then
  say "$longest_socket is ${#longest_socket} bytes, past the 107 a unix socket path holds; the scratch directory goes under /tmp"
  work_root=/tmp
fi
secrets=$(mktemp -d -p /dev/shm outside-agent-tailnet.XXXXXX) || secrets=''
[ -z "$secrets" ] || work=$(mktemp -d "$work_root/outside-agent-tailnet.XXXXXX") || work=''
tools="$work/tools"
tools_problem=''
[ -z "$work" ] || tools_problem=$(real_tools "$tools" bun omp tmux agent-secrets agent-secrets-helper)

emit "row${tab}want${tab}got${tab}verdict"

rest_rows="pins issue T1 T2 T3 T4 T5 $public_rows public sweep pins-end"
[ "$outside_gate" != browser ] || rest_rows="pins issue unlisted T5 $browser_rows public sweep pins-end"
skip_from() {
  local reason=$1 from=$2 name on=''
  for name in $rest_rows; do
    [ "$name" = "$from" ] && on=yes
    [ -n "$on" ] || continue
    row "$name" "-" "not run: $reason" UNKNOWN
  done
}
gate() {
  local verdict=PASS
  [ "$unknowns" -eq 0 ] || verdict=UNKNOWN
  [ "$fails" -eq 0 ] || verdict=FAIL
  emit "gate${tab}every row PASS${tab}$(cell "$fails FAIL, $unknowns UNKNOWN${not_passed:+: $not_passed}")${tab}$verdict"
  if [ -n "${OUTSIDE_RESULT_ISSUE:-}" ] && [ -n "$work" ] && command -v dispatch >/dev/null 2>&1; then
    {
      printf 'The outside acceptance of %s, %s, %s:\n\n```\n' "$project" "$gate_words" "$(date -u '+%Y-%m-%dT%H:%M:%SZ')"
      cat "$work/result.tsv"
      printf '```\n'
    } | dispatch comment --issue "$OUTSIDE_RESULT_ISSUE" --body-file - >&2 ||
      say "the result could not be posted to $OUTSIDE_RESULT_ISSUE"
  fi
  case $verdict in
    PASS) exit 0 ;;
    FAIL) exit 1 ;;
  esac
  exit 2
}
case $outside_gate in
  all | browser) ;;
  *)
    skip_from "OUTSIDE_GATE must be all or browser, not $outside_gate" pins
    gate
    ;;
esac


dispatch_commits=${OUTSIDE_DISPATCH_COMMITS:-}
pin_names='broker dispatch edge-listener'
[ "$outside_gate" != browser ] || pin_names='broker dispatch'
want_pins="the broker's pin holds ${commit:-<OUTSIDE_ENROLL_REFUSAL_COMMIT>}; Dispatch serves its pin's build on every process (/healthz commit and fleet_commit), and that build holds ${dispatch_commits:-<OUTSIDE_DISPATCH_COMMITS>}; the pins printed"
problem=$(lacking OUTSIDE_PINS OUTSIDE_ENROLL_REFUSAL_COMMIT OUTSIDE_DISPATCH_COMMITS OUTSIDE_TAILNET_DISPATCH_URL)
[ -n "$project" ] || problem="${problem:+$problem; }the project key (\$1) is not given"
[ -n "$work" ] || problem="${problem:+$problem; }mktemp -d made no scratch directory, or none in /dev/shm for the sign-ins"
[ -z "$tools_problem" ] || problem="${problem:+$problem; }$tools_problem"
if [ -z "$problem" ] && [ ! -r "$OUTSIDE_PINS" ]; then
  problem="OUTSIDE_PINS names $OUTSIDE_PINS, which cannot be read"
fi
read -r -a dispatch_shas <<<"$dispatch_commits"
if [ -z "$problem" ] && [ "${#dispatch_shas[@]}" -eq 0 ]; then
  problem="OUTSIDE_DISPATCH_COMMITS names no commit"
fi
for sha in "$commit" "${dispatch_shas[@]}"; do
  case $sha in
    *[!0-9a-f]* | '') ;;
    *) [ "${#sha}" -eq 40 ] && continue ;;
  esac
  [ -n "$problem" ] || problem="${sha:-an empty word} is no 40-character commit id (OUTSIDE_ENROLL_REFUSAL_COMMIT, OUTSIDE_DISPATCH_COMMITS)"
done
if [ -n "$problem" ]; then
  row pins "$want_pins" "$problem" UNKNOWN
  skip_from "the pins were not read: $problem" issue
  gate
fi
read_pins
if [ -n "$pins_problem" ]; then
  row pins "$want_pins" "$pins_problem" UNKNOWN
  skip_from "the pins were not read" issue
  gate
fi
pins_start=$pins_text
read_serving
serving_start=$serving_commit
broker_revision=''
dispatch_revision=''
while IFS=' ' read -r name image revision; do
  case $name in
    broker) broker_revision=$revision ;;
    dispatch) dispatch_revision=$revision ;;
  esac
done <<EOF
$pins_text
EOF
checkout=${OUTSIDE_LEGION_CHECKOUT:-$here}
lacks=''
problem=$serving_problem
dispatch_build=${serving_commit:-$dispatch_revision}
if [ -n "$serving_commit" ]; then
  case $serving_commit in
    "$dispatch_revision"*) ;;
    *) problem="Dispatch serves $serving_commit, and its pin names $dispatch_revision" ;;
  esac
fi
if ! command -v git >/dev/null 2>&1; then
  problem="${problem:+$problem; }git not on PATH"
else
  held=$(holds "$broker_revision" "$commit")
  case $held in
    yes) ;;
    no) lacks="the broker's build $broker_revision does not hold $commit" ;;
    *) problem="${problem:+$problem; }$held" ;;
  esac
  for sha in "${dispatch_shas[@]}"; do
    held=$(holds "$dispatch_build" "$sha")
    case $held in
      yes) ;;
      no) lacks="${lacks:+$lacks; }Dispatch's build $dispatch_build does not hold $sha" ;;
      *) problem="${problem:+$problem; }$held" ;;
    esac
  done
fi
pins_line="$(printf '%s' "$pins_text" | tr '\n' ';') Dispatch serves ${serving_commit:-no commit read} (fleet ${serving_fleet:-none})"
if [ -n "$lacks" ]; then
  row pins "$want_pins" "$lacks${problem:+; $problem}; $pins_line" FAIL
  skip_from "a pin lacks a change the check needs, so the legs do not start" issue
  gate
elif [ -n "$problem" ]; then
  row pins "$want_pins" "$problem; $pins_line" UNKNOWN
  skip_from "the builds the check runs against are not read as it needs: $problem" issue
  gate
fi
row pins "$want_pins" "$pins_line" PASS

issue_title=$(outside_issue_title)
want_issue="an issue of $project named '$issue_title' on ${repository:-<OUTSIDE_REPOSITORY>}"
problem=$(lacking OUTSIDE_REPOSITORY)
[ -n "$problem" ] || problem=$(tool_problem dispatch)
if [ -n "$problem" ]; then
  row issue "$want_issue" "$problem" UNKNOWN
else
  listed=$(dispatch issues --project "$project" --limit 250 2>&1 </dev/null)
  key=''
  while IFS= read -r line; do
    case $line in *"$issue_title"*)
      line=${line#*"$project"-}
      line=${line%%[!0-9]*}
      [ -z "$line" ] || key="$project-$line"
      ;;
    esac
    [ -z "$key" ] || break
  done <<EOF
$listed
EOF
  if [ -z "$key" ]; then
    made=$(dispatch issue --project "$project" --title "$issue_title" --repo "$repository" --force 2>&1 </dev/null)
    case $made in *"$project-"[0-9]*)
      made=${made#*"$project"-}
      key="$project-${made%%[!0-9]*}"
      ;;
    esac
  fi
  if [ -z "$key" ]; then
    row issue "$want_issue" "no issue found or made: ${made:-$listed}" UNKNOWN
  else
    read=$(dispatch read --issue "$key" 2>&1 </dev/null)
    lower=$(printf '%s' "$repository" | tr '[:upper:]' '[:lower:]')
    case $(printf '%s' "$read" | tr '[:upper:]' '[:lower:]') in
      *"$lower"*) row issue "$want_issue" "$key names $repository" PASS ;;
      *) row issue "$want_issue" "$key does not name $repository: ${read:0:300}" FAIL ;;
    esac
  fi
fi
issue_key=''
! passed issue || issue_key=$key

helper_env() {
  mkdir -p "$1/home" "$1/run" "$1/state" "$1/keys"
  chmod 700 "$1" "$1/home" "$1/run" "$1/state" "$1/keys"
  printf '%s\n' "$2" >"$1/operator"
  helper_vars=(
    "PATH=$tools:$PATH"
    "HOME=$1/home"
    "XDG_RUNTIME_DIR=$1/run"
    "XDG_STATE_HOME=$1/state"
    "TMPDIR=${TMPDIR:-/tmp}"
    "AGENT_SECRETS_HELPER_SOCK=$1/helper.sock"
    "AGENT_SECRETS_MACHINE_FILE=$1/machine.json"
    "AGENT_SECRETS_STATE_FILE=$1/sessions.json"
    "AGENT_SECRETS_KEY_DIR=$1/keys"
    "AGENT_SECRETS_OPERATOR_FILE=$1/operator"
    "AGENT_SECRETS_URL=${OUTSIDE_TAILNET_BROKER_URL:-}"
  )
}
start_login() {
  local deadline line login_ended=''
  login_code=''
  login_problem=''
  login_pid=''
  env -i "${helper_vars[@]}" agent-secrets-helper serve >"$1/helper.log" 2>&1 </dev/null &
  helper_pid=$!
  background="$background $helper_pid"
  deadline=$(($(now) + 30))
  while [ ! -S "$1/helper.sock" ] && running_child "$helper_pid" && [ "$(now)" -lt "$deadline" ]; do
    pause
  done
  if [ ! -S "$1/helper.sock" ]; then
    if running_child "$helper_pid"; then
      login_problem="the scratch helper made no socket within 30 s: $(text_of "$1/helper.log")"
    else
      login_problem="the scratch helper ended before it made a socket: $(text_of "$1/helper.log")"
    fi
    return
  fi
  : >"$1/login.log"
  env -i "${helper_vars[@]}" agent-secrets machine login >"$1/login.log" 2>&1 </dev/null &
  login_pid=$!
  background="$background $login_pid"
  deadline=$(($(now) + 60))
  while [ -z "$login_code" ] && [ -z "$login_ended" ] && [ "$(now)" -lt "$deadline" ]; do
    running_child "$login_pid" || login_ended=yes
    while IFS= read -r line; do
      case $line in 'machine login code: '*) login_code=${line#machine login code: } ;; esac
    done <"$1/login.log"
    [ -n "$login_code" ] || [ -n "$login_ended" ] || pause
  done
  if [ -z "$login_code" ] && [ -n "$login_ended" ]; then
    login_problem="agent-secrets machine login ended and printed no code: $(text_of "$1/login.log")"
  elif [ -z "$login_code" ]; then
    login_problem="agent-secrets machine login printed no code within 60 s: $(text_of "$1/login.log")"
  fi
}
scratch="$secrets/scratch"
code=''
scratch_login_pid=''
helper_problem=''
if [ "$outside_gate" = all ]; then
  helper_env "$scratch" "$person"
  scratch_env=("${helper_vars[@]}")
  problem=$(lacking OUTSIDE_TAILNET_BROKER_URL OUTSIDE_PERSON OUTSIDE_CANARY)
  [ -n "$problem" ] || problem=$(tool_problem agent-secrets agent-secrets-helper)
  helper_problem=$problem
  if [ -z "$helper_problem" ]; then
    say "starting the scratch helper in $scratch"
    start_login "$scratch"
    code=$login_code
    scratch_login_pid=$login_pid
    helper_problem=$login_problem
  fi
fi

if [ "$outside_gate" = all ]; then
  probe_env=()
  while IFS= read -r name; do
    case $name in AGENT_SECRETS_* | XDG_* | GCE_METADATA_HOST | HOME | TMPDIR) ;; *) continue ;; esac
    probe_env+=("$name=${!name}")
  done <<EOF
$(compgen -e)
EOF
  probe_env+=("PATH=$tools:$PATH")
  peer_setup
  peer_start
  foreign_start
fi

full_login=''
browser_problem=$(lacking OUTSIDE_FULL_COOKIE_FILE)
if [ -z "$browser_problem" ] && [ ! -r "$OUTSIDE_FULL_COOKIE_FILE" ]; then
  browser_problem="OUTSIDE_FULL_COOKIE_FILE names $OUTSIDE_FULL_COOKIE_FILE, which cannot be read"
fi
if [ -z "$browser_problem" ]; then
  case $(tr -d '\r\n' <"$OUTSIDE_FULL_COOKIE_FILE") in
    *=*) ;;
    *) browser_problem='OUTSIDE_FULL_COOKIE_FILE holds no <name>=<value>, as the Cookie header carries it' ;;
  esac
fi
browser() {
  local status
  local -a data=()
  [ -z "${4:-}" ] || data=(-H 'Content-Type: application/json' --data-binary "@$4")
  status=$(printf 'Cookie: %s\n' "$(tr -d '\r\n' <"$OUTSIDE_FULL_COOKIE_FILE")" |
    curl -q -sS -g --noproxy '*' --max-time 15 -X "$1" -o "$3" -w '%{http_code}' \
    -H @- -H "Origin: $OUTSIDE_TAILNET_DISPATCH_URL" ${data[@]+"${data[@]}"} \
    "$OUTSIDE_TAILNET_DISPATCH_URL$2" 2>"$work/browser.err")
  [ "${#status}" -eq 3 ] || status=000
  printf '%s' "$status"
}
if [ -z "$browser_problem" ]; then
  status=$(browser GET /api/v1/whoami "$work/full-whoami.json")
  answer=$(tr -d ' \n' <"$work/full-whoami.json" 2>/dev/null)
  full_login=$(json_field login "$answer")
  case $status:$answer in
    200:*'"kind":"user"'*) [ -n "$full_login" ] || browser_problem="whoami with the full member's cookie names no login: ${answer:0:200}" ;;
    *) browser_problem="whoami with the full member's cookie answered $status: ${answer:0:200} $(text_of "$work/browser.err")" ;;
  esac
fi

token_problem=$(token_setup)

sweep_setup
sweep_prepare
sweep_proxy_control

owner() {
  local name=$1 out=$2
  local -a command
  shift 2
  set -f
  # shellcheck disable=SC2206 # a command line, split on blanks on purpose
  command=(${!name:-})
  set +f
  if [ "${#command[@]}" -eq 0 ]; then
    if [ -z "$browser_problem" ]; then
      owner_by_browser "$name" "$out" "$@"
    else
      printf 127
    fi
    return
  fi
  "${command[@]}" "$@" >"$out" 2>"$out.err" </dev/null
  printf '%s' "$?"
}
owner_input() {
  [ -z "${!1:-}" ] || return 0
  [ -n "$browser_problem" ] || return 0
  printf 'neither %s nor the owner'"'"'s browser session OUTSIDE_FULL_COOKIE_FILE is given (%s)' "$1" "$browser_problem"
}
owner_by_browser() {
  local name=$1 out=$2 address='' key status answer words path rest each
  shift 2
  case $name in
    OUTSIDE_OWNER_LIST_COMMAND) key=$1 ;;
    *) address=$1 key=$2 ;;
  esac
  : >"$out"
  : >"$out.err"
  case "$address $key" in *[!A-Za-z0-9@._+\ -]*)
    printf 2
    return
    ;;
  esac
  path="/api/v2/projects/$key/access"
  printf '{}\n' >"$work/owner-body.json"
  case $name in
    OUTSIDE_OWNER_ADD_COMMAND) status=$(browser PUT "$path/persons/$address" "$out.json" "$work/owner-body.json") ;;
    OUTSIDE_OWNER_REMOVE_COMMAND) status=$(browser DELETE "$path/persons/$address" "$out.json") ;;
    OUTSIDE_OWNER_INVITE_COMMAND) status=$(browser POST "$path/people/$address/invitations" "$out.json" "$work/owner-body.json") ;;
    OUTSIDE_OWNER_LIST_COMMAND) status=$(browser GET "$path" "$out.json") ;;
    *)
      printf 127
      return
      ;;
  esac
  answer=$(tr -d ' \n' <"$out.json" 2>/dev/null)
  words=$(tr -d '\n' <"$out.json" 2>/dev/null)
  rm -f "$out.json"
  case $status in
    2??) ;;
    000)
      printf 2
      return
      ;;
    *)
      each=$(json_field code "$answer")
      [ -n "$each" ] || each=$(json_field error "$words" | tr -cd 'A-Za-z0-9_ ')
      printf '%s %s\n' "$status" "$each" >"$out"
      printf 1
      return
      ;;
  esac
  case $name in
    OUTSIDE_OWNER_LIST_COMMAND)
      case $answer in *'"people":['*) ;; *)
        printf 2
        return
        ;;
      esac
      rest=${answer#*\"people\":[}
      rest=${rest%%]*}
      rest=${rest//\"/}
      while [ -n "$rest" ]; do
        each=${rest%%,*}
        [ -z "$each" ] || printf '%s\n' "$each" >>"$out"
        [ "$each" != "$rest" ] || break
        rest=${rest#*,}
      done
      ;;
    OUTSIDE_OWNER_INVITE_COMMAND)
      each=$(json_field url "$answer")
      if [ -z "$each" ]; then
        printf 2
        return
      fi
      printf '%s\n' "$each" >"$out"
      ;;
  esac
  printf 0
}
owner_lists() {
  local listed line want found=false
  listed=$(owner OUTSIDE_OWNER_LIST_COMMAND "$work/owner-list" "$project")
  if [ "$listed" != 0 ]; then
    printf 'the owner list command exited %s' "$listed"
    return
  fi
  want=$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')
  while IFS= read -r line || [ -n "$line" ]; do
    line=$(printf '%s' "${line//[[:space:]]/}" | tr '[:upper:]' '[:lower:]')
    [ "$line" != "$want" ] || found=true
  done <"$work/owner-list"
  printf '%s' "$found"
}
owner_refusal() {
  local first=''
  IFS= read -r first <"$1"
  first=${first%$'\r'}
  [[ $first =~ ^[1-5][0-9][0-9]\ [A-Za-z][A-Za-z0-9_\ ]*$ ]] && printf '%s' "$first"
}
invite_link=''
link_problem=''
if [ "$outside_gate" = browser ]; then
  link_problem=$(lacking OUTSIDE_PERSON)
  for each in OUTSIDE_OWNER_ADD_COMMAND OUTSIDE_OWNER_LIST_COMMAND OUTSIDE_OWNER_INVITE_COMMAND OUTSIDE_OWNER_REMOVE_COMMAND; do
    problem=$(owner_input "$each")
    [ -z "$problem" ] || link_problem="${link_problem:+$link_problem; }$problem"
  done
  [ -n "$link_problem" ] || [ -n "$work" ] || link_problem='mktemp -d made no scratch directory, or none in /dev/shm for the sign-ins'
  if [ -z "$link_problem" ]; then
    listed=$(owner_lists "$person")
    case $listed in
      true) ;;
      false) added_person=$person ;;
      *) link_problem="$project's access list was not read before the add, so nobody was added ($listed)" ;;
    esac
  fi
  if [ -z "$link_problem" ]; then
    say "the owner puts $person on $project's access list and makes their link"
    added=$(owner OUTSIDE_OWNER_ADD_COMMAND "$work/owner-add" "$person" "$project")
    listed=$(owner_lists "$person")
    if [ "$listed" != true ]; then
      link_problem="the owner add command exited $added$(added_said=$(owner_refusal "$work/owner-add") && printf ' (%s)' "$added_said"), and then $person is not read on $project's access list ($listed)"
    else
      invited=$(owner OUTSIDE_OWNER_INVITE_COMMAND "$secrets/owner-invite" "$person" "$project")
      line=''
      IFS= read -r line <"$secrets/owner-invite"
      line=${line%$'\r'}
      refused=''
      [ "$invited" != 1 ] || refused=$(owner_refusal "$secrets/owner-invite")
      rm -f "$secrets/owner-invite" "$secrets/owner-invite.err"
      case $invited:$line in
        0:*[[:space:][:cntrl:]]*) link_problem="the owner invite command printed a first line holding a blank or a control character, which is no link (its output is not quoted)" ;;
        0:https://?*\#?*) invite_link=$line ;;
        0:http://127.0.0.1:*\#?* | 0:http://localhost:*\#?*)
          if [ "$allow_http" = 1 ]; then
            invite_link=$line
          else
            link_problem="the owner invite command printed an http link, which only OUTSIDE_ALLOW_HTTP=1 lets through"
          fi
          ;;
        0:*) link_problem="the owner invite command exited 0 and printed no https://<host>/<path>#<token> link on its first line (its output is not quoted)" ;;
        1:*) link_problem="the owner invite command was refused ${refused:-with no <status> <code> on its first line}" ;;
        *) link_problem="the owner invite command exited $invited (its output is not quoted)" ;;
      esac
    fi
  fi

  unlisted=${OUTSIDE_UNLISTED_PERSON:-outside-e2e-unlisted-$nonce@example.com}
  want_unlisted="the owner's invite for $unlisted, an address on no access list of $project, refused 409 PERSON_NOT_LISTED, beside the owner's invite for ${person:-<OUTSIDE_PERSON>} answered with a link; a link made reads FAIL, any other answer UNKNOWN"
  problem=$(owner_input OUTSIDE_OWNER_INVITE_COMMAND)
  [ -n "$problem" ] || [ -n "$work" ] || problem='mktemp -d made no scratch directory, or none in /dev/shm for the sign-ins'
  if [ -n "$problem" ]; then
    row unlisted "$want_unlisted" "$problem" UNKNOWN
  else
    invited=$(owner OUTSIDE_OWNER_INVITE_COMMAND "$secrets/owner-unlisted" "$unlisted" "$project")
    refused=''
    [ "$invited" != 1 ] || refused=$(owner_refusal "$secrets/owner-unlisted")
    rm -f "$secrets/owner-unlisted" "$secrets/owner-unlisted.err"
    case $invited:$refused in
      0:*) row unlisted "$want_unlisted" "the owner's invite made a link for $unlisted (exit 0; the link is not printed)" FAIL ;;
      1:'409 PERSON_NOT_LISTED')
        if [ -n "$invite_link" ]; then
          row unlisted "$want_unlisted" "refused 409 PERSON_NOT_LISTED, and the owner's invite made ${person}'s link" PASS
        else
          row unlisted "$want_unlisted" "refused 409 PERSON_NOT_LISTED, and no positive control: $link_problem" UNKNOWN
        fi
        ;;
      1:?*) row unlisted "$want_unlisted" "refused $refused, which is not the refusal of an address no list names" UNKNOWN ;;
      1:) row unlisted "$want_unlisted" "the owner invite command exited 1 with no <status> <code> on its first line (its output is not quoted)" UNKNOWN ;;
      *) row unlisted "$want_unlisted" "the owner invite command exited $invited (its output is not quoted)" UNKNOWN ;;
    esac
  fi
fi

grants_problem=''
grants_probe=''
grants_enrollment=''

results="$work/public"
mkdir -p "$results"
public_problem=''
public_end=''
public_pid=''
run_id=''
if [ "$outside_gate" = browser ] && [ -n "$link_problem" ]; then
  public_problem="not started: no invitation link for ${person:-<OUTSIDE_PERSON>}: $link_problem"
elif [ "$outside_gate" = browser ] && [ -n "${OUTSIDE_PUBLIC_COMMAND:-}" ]; then
  public_problem="not started: OUTSIDE_PUBLIC_COMMAND runs the agents' public leg here, and the browser gate opens its window only on the workflow's step status"
elif [ -n "$helper_problem" ]; then
  public_problem="not started: the scratch helper has no code: $helper_problem"
elif [ -n "${OUTSIDE_PUBLIC_COMMAND:-}" ]; then
  say "starting the public leg here: $OUTSIDE_PUBLIC_COMMAND"
  set -f
  # shellcheck disable=SC2086 # a command line, split on blanks on purpose
  set -- $OUTSIDE_PUBLIC_COMMAND
  set +f
  OUTSIDE_TAILNET_USER_CODE=$code OUTSIDE_PEER_SESSION=$peer \
    OUTSIDE_SWEEP_FILLS=$sweep_fills OUTSIDE_PUBLIC_RESULTS=$results \
    "$@" >"$work/public.log" 2>&1 </dev/null &
  public_pid=$!
  background="$background $public_pid"
else
  problem=$(lacking OUTSIDE_WORKFLOW_REPO)
  [ -n "$problem" ] || problem=$(tool_problem gh)
  if [ -z "$problem" ]; then
    visibility=$(gh repo view "$OUTSIDE_WORKFLOW_REPO" --json visibility --jq .visibility 2>/dev/null </dev/null)
    viewed=$?
    case $viewed:$visibility in
      0:PRIVATE | 0:INTERNAL) ;;
      0:) problem="the visibility of $OUTSIDE_WORKFLOW_REPO could not be read, and a run's inputs are as readable as its repository" ;;
      0:*) problem="$OUTSIDE_WORKFLOW_REPO is $visibility, not PRIVATE or INTERNAL, and a run's inputs are as readable as its repository" ;;
      *) problem="the visibility of $OUTSIDE_WORKFLOW_REPO could not be read (gh repo view exited $viewed), and a run's inputs are as readable as its repository" ;;
    esac
  fi
  if [ -n "$problem" ]; then
    public_problem="not started: $problem"
  else
    if [ "$outside_gate" = browser ]; then
      inputs="{\"checks\":\"browser\",\"project\":$(json_string "$project"),\"routed_controls\":\"dispatch-healthz\",\"invite_url\":$(json_string "$invite_link")"
      [ -z "$issue_key" ] || inputs="$inputs,\"sweep_member_issue\":$(json_string "$issue_key")"
      grants_read_before
      [ -z "$grants_probe" ] || inputs="$inputs,\"grants_probe_id\":$(json_string "$grants_probe")"
    else
      inputs="{\"checks\":\"all\",\"project\":$(json_string "$project"),\"peer_session\":$(json_string "$peer"),\"tailnet_user_code\":$(json_string "$code")"
    fi
    [ -z "${OUTSIDE_SWEEP_PROJECT:-}" ] || inputs="$inputs,\"sweep_project\":$(json_string "$OUTSIDE_SWEEP_PROJECT")"
    [ -z "$sweep_fills" ] || inputs="$inputs,\"sweep_fills\":$(json_string "$sweep_fills")"
    while IFS= read -r pair; do
      if [ "$outside_gate" = browser ] && [ "${pair%%=*}" = invite_url ]; then
        say "OUTSIDE_WORKFLOW_INPUTS holds invite_url, which the browser gate takes from the owner's invite; it is left out"
        continue
      fi
      case $pair in
        '') ;;
        *=*) inputs="$inputs,$(json_string "${pair%%=*}"):$(json_string "${pair#*=}")" ;;
        *) say "OUTSIDE_WORKFLOW_INPUTS holds a line with no name=value; it is left out" ;;
      esac
    done <<EOF
${OUTSIDE_WORKFLOW_INPUTS:-}
EOF
    inputs="$inputs}"
    workflow=${OUTSIDE_WORKFLOW:-outside-edge-e2e.yaml}
    say "gh workflow run $workflow -R $OUTSIDE_WORKFLOW_REPO --json, its inputs on stdin"
    started=$(printf '%s' "$inputs" | gh workflow run "$workflow" -R "$OUTSIDE_WORKFLOW_REPO" --json 2>&1)
    case $started in */actions/runs/[0-9]*)
      run_id=${started##*/actions/runs/}
      run_id=${run_id%%[!0-9]*}
      ;;
    esac
    [ -n "$run_id" ] || public_problem="gh workflow run printed no run URL: ${started:0:300}"
  fi
fi

want_t1="the scratch helper's machine login completes: its machine file holds a credential, and machine list names ${person:-<OUTSIDE_PERSON>} as its approver"
credential=''
if [ "$outside_gate" = browser ]; then
  :
elif [ -n "$helper_problem" ]; then
  row T1 "$want_t1" "$helper_problem" UNKNOWN
elif [ -n "$public_problem" ]; then
  row T1 "$want_t1" "not run: only the public leg approves code $code, and it did not start: $public_problem" UNKNOWN
else
  say "T1: waiting for the code $code to be approved (the code waits 15 minutes)"
  await_child "$scratch_login_pid" 960
  exited=$child_exit
  [ ! -f "$scratch/machine.json" ] || credential=$(json_field credential_id "$(tr -d ' \n' <"$scratch/machine.json")")
  listed=$(env -i "${scratch_env[@]}" agent-secrets machine list --json 2>&1 </dev/null)
  person_lower=$(printf '%s' "$person" | tr '[:upper:]' '[:lower:]')
  if [ -z "$exited" ]; then
    row T1 "$want_t1" "code $code was not approved within 16 minutes" UNKNOWN
  elif [ "$exited" -ne 0 ]; then
    case $(tr '\n' ' ' <"$scratch/login.log") in
      *'machine login: expired'*)
        row T1 "$want_t1" "code $code was never approved: the login expired" UNKNOWN
        ;;
      *) row T1 "$want_t1" "machine login exited $exited: $(text_of "$scratch/login.log")" FAIL ;;
    esac
  elif [ -z "$credential" ]; then
    row T1 "$want_t1" "machine login exited 0 and the machine file holds no credential_id" FAIL
  else
    case $(printf '%s' "$listed" | tr '[:upper:]' '[:lower:]') in
      *"\"credential_id\":\"$credential\""*"\"approved_by\":\"$person_lower\""*)
        row T1 "$want_t1" "credential $credential, approved by $person_lower" PASS
        ;;
      *) row T1 "$want_t1" "credential $credential; machine list: ${listed:0:300}" FAIL ;;
    esac
  fi
fi

cat >"$work/length.sh" <<'SH'
#!/bin/sh
said=$(agent-secrets request "$1" 2>&1 >/dev/null)
echo "request-exit $?"
printf 'request-said %s\n' "$(printf '%s' "$said" | tr '\n' ' ')"
printf 'length %s\n' "$(agent-secrets "$1" -- sh -c 'printenv "$0" | tr -d "\n" | wc -c' "$1" 2>/dev/null | tr -d ' ')"
SH
chmod 700 "$work/length.sh"
read_length() {
  local line
  request_exit='' request_said='' length=''
  while IFS= read -r line; do
    case $line in
      'request-exit '*) request_exit=${line#request-exit } ;;
      'request-said '*) request_said=${line#request-said } ;;
      'length '*) length=${line#length } ;;
    esac
  done <"$1"
}

member_refusal='403 RESTRICTED_MEMBER_ENROLLS_NOTHING'
want_t2="an enrollment through the scratch helper refused $member_refusal; ${canary:-<OUTSIDE_CANARY>} asked for through it gets no value, its session refused by that code"
if [ "$outside_gate" = browser ]; then
  :
elif ! passed T1; then
  row T2 "$want_t2" "not run: T1 did not pass, so the scratch helper holds no login" UNKNOWN
else
  env -i "${scratch_env[@]}" agent-secrets register --session-id "outside-e2e-t2-$nonce" --wait 15 \
    --exec -- agent-secrets whoami >"$work/t2.out" 2>"$work/t2.err" </dev/null
  said=$(tr '\n' ' ' <"$work/t2.out")
  refusal=$(tr '\n' ' ' <"$work/t2.err")
  env -i "${scratch_env[@]}" agent-secrets register --session-id "outside-e2e-t2b-$nonce" \
    --exec -- sh "$work/length.sh" "$canary" >"$work/t2b.out" 2>"$work/t2b.err" </dev/null
  read_length "$work/t2b.out"
  canary_refusal="$(tr '\n' ' ' <"$work/t2b.err") $request_said"
  asked="the canary asked for through it: request exit ${request_exit:-none} (${request_said:-nothing said}), length ${length:-none}"
  case $said in
    *enrollment_id*)
      row T2 "$want_t2" "the scratch helper's session enrolled: ${said:0:300}" FAIL
      ;;
    *)
      case $refusal in
        *"$member_refusal"*)
          if [ -n "$length" ] && [ "$length" != 0 ]; then
            row T2 "$want_t2" "refused, and yet the canary reached the session: a value $length long" FAIL
          else
            case $canary_refusal in
              *"$member_refusal"*)
                row T2 "$want_t2" "refused by that code, and whoami inside reads no enrollment; the canary's session refused by that code too, and no value; $asked" PASS
                ;;
              *MEMBER_KIND_UNCHECKABLE*)
                row T2 "$want_t2" "the broker could not ask Dispatch the member kind for the canary's session: ${canary_refusal:0:300}" UNKNOWN
                ;;
              *)
                row T2 "$want_t2" "the enrollment was refused by that code, but the canary got no value for another reason, which says nothing of the member kind: ${canary_refusal:0:300}; $asked" FAIL
                ;;
            esac
          fi
          ;;
        *MEMBER_KIND_UNCHECKABLE*)
          row T2 "$want_t2" "the broker could not ask Dispatch the member kind: ${refusal:0:300}" UNKNOWN
          ;;
        *) row T2 "$want_t2" "no RESTRICTED_MEMBER_ENROLLS_NOTHING: ${refusal:0:300}; $asked" FAIL ;;
      esac
      ;;
  esac
fi

p7_control=''
control_helper_problem=$browser_problem
[ "$outside_gate" = all ] || control_helper_problem='the browser gate makes no full member helper'
[ -n "$control_helper_problem" ] || control_helper_problem=$(lacking OUTSIDE_TAILNET_BROKER_URL)
[ -n "$control_helper_problem" ] || control_helper_problem=$(tool_problem agent-secrets agent-secrets-helper)
control_env=()
minted=''
approved=''
if [ -z "$control_helper_problem" ]; then
  say "the full member's helper: the browser mints an agent token and approves a machine login"
  printf '{"name":"outside-e2e-control-%s"}\n' "$nonce" >"$work/mint-body.json"
  minted=$(browser POST /api/v2/me/agent-tokens "$secrets/mint.json" "$work/mint-body.json")
  token_id=$(json_field id "$(tr -d ' \n' <"$secrets/mint.json" 2>/dev/null)")
  rm -f "$secrets/mint.json"
  dropped=none
  [ -z "$token_id" ] || dropped=$(browser DELETE "/api/v2/tokens/$token_id" "$work/mint-revoke.json")
  control="$secrets/control"
  helper_env "$control" "$full_login"
  control_env=("${helper_vars[@]}")
  start_login "$control"
  control_login_pid=$login_pid
  control_helper_pid=$helper_pid
  control_credential=''
  if [ -n "$login_problem" ]; then
    approved="no code: $login_problem"
  else
    printf '{"code":"%s"}\n' "$login_code" >"$work/code-body.json"
    looked=$(browser POST /api/v2/machine-login-lookups "$work/lookup.json" "$work/code-body.json")
    record=$(json_field record_id "$(tr -d ' \n' <"$work/lookup.json" 2>/dev/null)")
    if [ "$looked" != 200 ] || [ -z "$record" ]; then
      approved="the lookup of its code answered $looked: $(text_of "$work/lookup.json")"
    else
      printf '{"state":"approved","code":"%s"}\n' "$login_code" >"$work/approve-body.json"
      approved=$(browser PUT "/api/v2/credential-requests/$record/state" "$work/approve.json" "$work/approve-body.json")
      control_credential=$(json_field credential_id "$(tr -d ' \n' <"$work/approve.json" 2>/dev/null)")
      if [ -z "${control_credential#null}" ]; then
        approved="$approved, with no credential_id: $(text_of "$work/approve.json")"
        browser POST /api/v2/machine-login-lookups "$work/approved.json" "$work/code-body.json" >/dev/null
        control_credential=$(json_field credential_id "$(tr -d ' \n' <"$work/approved.json" 2>/dev/null)")
        control_credential=${control_credential#null}
      fi
    fi
  fi
  child_exit=''
  [ -z "$control_credential" ] || await_child "$control_login_pid" 30
  case $approved:$child_exit in
    2??:0) ;;
    2??:*) control_helper_problem="the full member's machine login did not complete within 30 s of its approval (${child_exit:+exit $child_exit}${child_exit:-still running})" ;;
    *) control_helper_problem="the full member's browser approved no machine login: $approved" ;;
  esac
fi
p7_control_problem=$control_helper_problem
if [ -z "$p7_control_problem" ]; then
  case $minted in
    201) p7_control="the full member's browser minted an agent token, 201 (revoked: $dropped), and approved a machine login, $approved" ;;
    *) p7_control_problem="the full member's browser mint of an agent token answered $minted" ;;
  esac
fi

want_t3="a fresh session enrolled through a full member's scratch helper whose broker is ${OUTSIDE_TAILNET_BROKER_URL:-<OUTSIDE_TAILNET_BROKER_URL>} is granted ${canary:-<OUTSIDE_CANARY>} at once, a value 64 long"
problem=$(lacking OUTSIDE_CANARY)
[ -n "$problem" ] || problem=$control_helper_problem
if [ "$outside_gate" = browser ]; then
  :
elif [ -n "$problem" ]; then
  row T3 "$want_t3" "no full member's helper at the broker: $problem" UNKNOWN
else
  env -i "${control_env[@]}" agent-secrets register --session-id "outside-e2e-t3-$nonce" \
    --wait 30 --exec -- sh "$work/length.sh" "$canary" >"$work/t3.out" 2>"$work/t3.err" </dev/null
  read_length "$work/t3.out"
  case $request_exit:$length in
    0:64) row T3 "$want_t3" "granted at once, a value 64 long" PASS ;;
    0:*[0-9]*) row T3 "$want_t3" "granted, a value $length long" FAIL ;;
    75:*) row T3 "$want_t3" "the request waits for a person's approval (exit 75), not granted at once" FAIL ;;
    77:*) row T3 "$want_t3" "the request was denied (exit 77): $request_said" FAIL ;;
    *) row T3 "$want_t3" "request exit ${request_exit:-none}, length ${length:-none}: $request_said $(text_of "$work/t3.err")" UNKNOWN ;;
  esac
fi

if [ -n "${control_helper_pid:-}" ]; then
  revoked=none
  [ -z "${control_credential:-}" ] ||
    revoked=$(browser DELETE "/api/v2/machine-logins/$control_credential" "$work/control-revoke.json")
  [ -z "${control_login_pid:-}" ] || stop_child "$control_login_pid"
  stop_child "$control_helper_pid"
  case $revoked in
    2??) control_credential='' ;;
    *) say "the full member's helper's machine login was not revoked ($revoked); the leg's cleanup asks again" ;;
  esac
  case $dropped in 2??) ;; *) say "the control's agent token outside-e2e-control-$nonce was not revoked ($dropped)" ;; esac
  [ -z "$p7_control" ] || p7_control="$p7_control (revoked: $revoked)"
fi

window_step='The delisting window'
listed_now() {
  local status answer people
  if [ "$outside_gate" = browser ]; then
    owner_lists "$person"
    return
  fi
  if [ -n "$browser_problem" ]; then
    printf 'the full member'"'"'s browser session was not read: %s' "$browser_problem"
    return
  fi
  status=$(browser GET "/api/v2/projects/$project/access" "$work/access.json")
  answer=$(tr -d ' \n' <"$work/access.json" 2>/dev/null)
  case $status:$answer in
    200:*'"people":['*)
      people=${answer#*\"people\":[}
      people=${people%%]*}
      case ",$(printf '%s' "$people" | tr '[:upper:]' '[:lower:]')," in
        *",\"$(printf '%s' "$person" | tr '[:upper:]' '[:lower:]')\","*) printf true ;;
        *) printf false ;;
      esac
      ;;
    *) printf 'GET /api/v2/projects/%s/access answered %s: %s' "$project" "$status" "${answer:0:200}" ;;
  esac
}
window_read() {
  gh run view "$run_id" -R "$OUTSIDE_WORKFLOW_REPO" --json status,jobs \
    --jq ".status + \" \" + ([.jobs[].steps[]? | select(.name == \"$window_step\") | .status] | first // \"absent\")" \
    2>/dev/null </dev/null
}
public_running() {
  if [ -n "$run_id" ]; then
    case $(gh run view "$run_id" -R "$OUTSIDE_WORKFLOW_REPO" --json status --jq .status 2>/dev/null </dev/null) in
      completed) return 1 ;;
    esac
    return 0
  fi
  [ -n "$public_pid" ] && running_child "$public_pid"
}
removal_from=''
removal_to=''
t5_problem=''
if [ "$outside_gate" = browser ]; then
  [ -z "$public_problem" ] || t5_problem="the workflow did not start: $public_problem"
else
  [ -n "$t5_problem" ] || [ -z "$public_problem" ] || t5_problem="the public leg did not start: $public_problem"
  [ -n "$t5_problem" ] || [ -z "$peer_problem" ] || t5_problem="no peer, which the window is opened to: $peer_problem"
  [ -n "$t5_problem" ] || [ -n "${OUTSIDE_OWNER_REMOVE_COMMAND:-}" ] || { : </dev/tty; } 2>/dev/null ||
    t5_problem="there is no terminal to ask the owner for the removal on, and no OUTSIDE_OWNER_REMOVE_COMMAND"
fi
if [ -z "$t5_problem" ]; then
  opened=''
  window_problem=''
  window_deadline=$(($(now) + 3600))
  if [ "$outside_gate" = browser ]; then
    say "T5: waiting for run $run_id's step '$window_step' to run"
    read_status=''
    while :; do
      read_status=$(window_read)
      case $read_status in
        *' in_progress') opened=yes && break ;;
        'completed '* | *' completed' | *' skipped') break ;;
      esac
      [ "$(now)" -lt "$window_deadline" ] || break
      sleep 10
    done
    case $opened:$read_status in
      yes:*) ;;
      :'completed '*) window_problem="run $run_id ended before this leg read its step '$window_step' running (the step read ${read_status#completed })" ;;
      :*' completed' | :*' skipped') window_problem="run $run_id's step '$window_step' read ${read_status##* } before this leg read it running" ;;
      *) window_problem="run $run_id's step '$window_step' was not read running within an hour (last read: ${read_status:-nothing})" ;;
    esac
  else
    say "T5: waiting for the public leg to open its window"
    run_asked=0
    while [ -z "$opened" ]; do
      case $(peer_text) in *'outside-e2e t5-open '*) opened=yes && break ;; esac
      if [ -z "$run_id" ] || [ "$(now)" -ge $((run_asked + 5)) ]; then
        public_running || break
        run_asked=$(now)
      fi
      [ "$(now)" -lt "$window_deadline" ] || break
      pause
    done
    if [ -z "$opened" ] && public_running; then
      window_problem="the public leg had not opened its window within an hour"
    elif [ -z "$opened" ]; then
      window_problem="the public leg ended without opening its window"
    fi
  fi
  before=''
  [ -n "$window_problem" ] || before=$(listed_now)
  if [ -n "$window_problem" ]; then
    t5_problem=$window_problem
  elif [ "$before" != true ]; then
    t5_problem="before the removal $person is not read on the access list ($before), so a refusal would prove nothing"
  else
    removal_from=$(now)
    if [ "$outside_gate" = browser ]; then
      removed=$(owner OUTSIDE_OWNER_REMOVE_COMMAND "$work/t5.remove" "$person" "$project")
      if [ "$removed" = 0 ]; then
        added_person=''
      else
        say "T5: the owner remove command exited $removed"
      fi
    elif [ -n "${OUTSIDE_OWNER_REMOVE_COMMAND:-}" ]; then
      set -f
      # shellcheck disable=SC2086 # a command line, split on blanks on purpose
      set -- $OUTSIDE_OWNER_REMOVE_COMMAND
      set +f
      "$@" "$person" "$project" >"$work/t5.remove" 2>&1 </dev/null ||
        say "T5: the removal command exited non-zero: $(text_of "$work/t5.remove")"
    else
      printf 'outside-agent-tailnet: T5: remove %s from %s'"'"'s access list now, then press Enter here.\n' \
        "$person" "$project" >/dev/tty
      read -r _ </dev/tty
    fi
    removal_to=$(now)
    say "T5: the removal made between $((removal_to - removal_from)) s and 0 s ago, read at $(date -u '+%H:%M:%SZ')"
  fi
fi

if [ -z "$public_problem" ] && [ -n "$run_id" ]; then
  say "waiting for run $run_id, reading its status every 2 minutes"
  run_deadline=$(($(now) + 7200))
  while public_running && [ "$(now)" -lt "$run_deadline" ]; do
    sleep 120
  done
  if public_running; then
    public_problem="run $run_id had not ended within two hours"
  else
    artifacts='outside-agent-public outside-edge-revocations restricted-sweep'
    [ "$outside_gate" != browser ] ||
      artifacts='outside-edge-refusals outside-path-reach outside-edge outside-edge-grants restricted-sweep outside-edge-t5'
    for artifact in $artifacts; do
      gh run download "$run_id" -R "$OUTSIDE_WORKFLOW_REPO" -n "$artifact" -D "$results" >/dev/null 2>&1 </dev/null
    done
    public_end=$(gh run view "$run_id" -R "$OUTSIDE_WORKFLOW_REPO" --json conclusion --jq .conclusion 2>/dev/null </dev/null)
    say "run $run_id: ${public_end:-no conclusion read}"
  fi
elif [ -z "$public_problem" ]; then
  say "waiting for the public leg's command"
  await_child "$public_pid" 3600
  if [ -z "$child_exit" ]; then
    public_problem="the public leg's command had not ended within an hour"
  else
    public_end=$child_exit
  fi
fi
sweep_writer_stop
public_tsv="$results/outside-agent-public.tsv"
[ "$outside_gate" = browser ] || [ -n "$public_problem" ] || [ -f "$public_tsv" ] ||
  public_problem="the public leg left no outside-agent-public.tsv"

tsv_part() {
  local each rest
  each=$(worst_row "$1" "$2")
  [ -n "$each" ] || return 0
  rest=${each#*"$tab"*"$tab"}
  printf '%s\t%s' "${rest##*"$tab"}" "${rest%"$tab"*}"
}
public_part() { tsv_part "$public_tsv" "$1"; }

want_t4="the public leg's revoke step revokes the scratch login before the T5 window (its revoke row PASS); machine list through the scratch helper is then refused LAUNCHER_INVALID"
if [ "$outside_gate" = browser ]; then
  :
elif ! passed T1; then
  row T4 "$want_t4" "not run: T1 did not pass, so there is no scratch login" UNKNOWN
elif [ ! -f "$results/outside-edge-revocations.tsv" ]; then
  row T4 "$want_t4" "no outside-edge-revocations.tsv from the public leg${public_problem:+: $public_problem}" UNKNOWN
else
  revoked=$(worst_row "$results/outside-edge-revocations.tsv" "revoke-$credential")
  [ -z "$revoked" ] || revoked=${revoked##*"$tab"}
  ended=$(env -i "${scratch_env[@]}" agent-secrets machine list 2>&1 </dev/null)
  ended_exit=$?
  if [ -z "$revoked" ]; then
    row T4 "$want_t4" "the revocations hold no row for credential $credential" FAIL
  elif [ "$revoked" != PASS ]; then
    case $revoked in
      FAIL | UNKNOWN) row T4 "$want_t4" "revoke-$credential reads $revoked" "$revoked" ;;
      *) row T4 "$want_t4" "revoke-$credential reads $(cell "$revoked"), which is no verdict" UNKNOWN ;;
    esac
  elif [ "$ended_exit" -eq 0 ]; then
    row T4 "$want_t4" "revoked, and machine list through the scratch helper still answers" FAIL
  else
    case $ended in
      *LAUNCHER_INVALID*) row T4 "$want_t4" "revoke-$credential reads PASS; machine list through the scratch helper is then refused LAUNCHER_INVALID" PASS ;;
      *) row T4 "$want_t4" "revoked; machine list exited $ended_exit: ${ended:0:300}" UNKNOWN ;;
    esac
  fi
fi

want_t5="once the owner removes ${person:-<OUTSIDE_PERSON>} from ${project:-<project>}'s access list: the person's cookie gets 401 within 30 s, their passkey sign-in is refused, a fresh trade of their live device login is refused and no later trade answered, and the relay socket open then, opened before the removal, closes 4401 or 4403, each within 325 s"
trade_bound=325
t5_tsv=$public_tsv
t5_source='the public TSV'
t5_parts="T5-agent:refused_at:$trade_bound T5-agent:socket_closed_at:$trade_bound T5-cookie:at:30 T5-passkey:at:$trade_bound"
t5_readd="Re-adding ${person:-<OUTSIDE_PERSON>} is the owner's own act"
if [ "$outside_gate" = browser ]; then
  want_t5="once the owner's remove command takes ${person:-<OUTSIDE_PERSON>} off ${project:-<project>}'s access list while the workflow's step '$window_step' runs: the person's cookie gets 401 within 30 s, and their passkey sign-in is refused within $trade_bound s"
  t5_tsv="$results/outside-edge-t5.tsv"
  t5_source='outside-edge-t5.tsv'
  t5_parts="T5-cookie:at:30 T5-passkey:at:$trade_bound"
  t5_readd="The next run's owner add puts ${person:-<OUTSIDE_PERSON>} back on the list"
fi
if [ -n "$t5_problem" ]; then
  row T5 "$want_t5" "$t5_problem" UNKNOWN
else
  after=$(listed_now)
  lags=''
  wrong=''
  unread=''
  agent_got=''
  [ "$outside_gate" = browser ] || agent_got=$(public_part T5-agent)
  agent_got=${agent_got#*"$tab"}
  last_answered=$(mark last_answered_at "$agent_got")
  if [ -n "$last_answered" ] && [ "$after" = false ] && [ $((last_answered - removal_to)) -gt "$trade_bound" ]; then
    wrong="T5-agent: a trade was answered $((last_answered - removal_to)) s after the removal, past $trade_bound s"
  fi
  for part in $t5_parts; do
    name=${part%%:*}
    rest=${part#*:}
    key=${rest%%:*}
    bound=${rest#*:}
    read_row=$(tsv_part "$t5_tsv" "$name")
    verdict=${read_row%%"$tab"*}
    got=${read_row#*"$tab"}
    at=$(mark "$key" "$got")
    opened_at=$(mark socket_opened_at "$got")
    if [ -z "$read_row" ]; then
      unread="${unread:+$unread; }$t5_source has no $name row"
    elif [ "$verdict" = FAIL ]; then
      wrong="${wrong:+$wrong; }$name: $got"
    elif [ "$verdict" != PASS ] || [ -z "$at" ]; then
      unread="${unread:+$unread; }$name ($key) not read: ${got:0:200}"
    elif [ "$key" = socket_closed_at ] && { [ -z "$opened_at" ] || [ "$opened_at" -ge "$removal_from" ]; }; then
      unread="${unread:+$unread; }$name: the socket open at the refusal opened at ${opened_at:-no time read}, not before the removal began at $removal_from, so its close says nothing of the removal"
    elif [ "$at" -lt "$removal_from" ]; then
      unread="${unread:+$unread; }$name ($key) stopped $((removal_from - at)) s before the removal began, for another reason"
    elif [ $((at - removal_from)) -le "$bound" ]; then
      lags="${lags:+$lags, }$name $key at most $((at - removal_from)) s"
    elif [ $((at - removal_to)) -gt "$bound" ]; then
      wrong="${wrong:+$wrong; }$name ($key) $((at - removal_to)) s after the removal, past $bound s"
    else
      unread="${unread:+$unread; }$name ($key) $((at - removal_to)) to $((at - removal_from)) s after the removal, which was made somewhere in those $((removal_to - removal_from)) s, so whether it is within $bound s is unread"
    fi
  done
  if [ "$after" != false ]; then
    row T5 "$want_t5" "after the run the access list reads $after, so the removal was not made" UNKNOWN
  elif [ -n "$wrong" ]; then
    row T5 "$want_t5" "$wrong${unread:+; $unread}" FAIL
  elif [ -n "$unread" ]; then
    row T5 "$want_t5" "$unread${lags:+; read: $lags}" UNKNOWN
  else
    row T5 "$want_t5" "after the removal: $lags. $t5_readd" PASS
  fi
fi

for name in $public_rows; do
  line=''
  [ -n "$public_problem" ] || line=$(worst_row "$public_tsv" "$name")
  if [ -z "$line" ]; then
    row "$name" "the public leg's row $name" "${public_problem:-the public TSV has no $name row}" UNKNOWN
    continue
  fi
  IFS="$tab" read -r _ want got verdict <<EOF
$line
EOF
  case $verdict in PASS | FAIL | UNKNOWN) ;; *)
    row "$name" "$want" "the public TSV's verdict is $verdict: $got" UNKNOWN
    continue
    ;;
  esac
  held_by=''
  case $name:$verdict in
    P4:*) held_by=$peer_problem ;;
    P5:PASS) passed issue || held_by="the issue row did not pass, so no repository is known to resolve to $project" ;;
    P6:PASS) held_by=$peer_problem${foreign_problem:+${peer_problem:+; }$foreign_problem} ;;
    C4:PASS) [ -z "$foreign_problem" ] || held_by="its control's session outside the project: $foreign_problem" ;;
    P6:FAIL)
      case $(mark_word sub "$got") in
        refused | unread) [ -z "$foreign_in_project" ] || held_by=$foreign_in_project ;;
      esac
      ;;
    P7:PASS) held_by=${p7_control_problem:+no positive control: $p7_control_problem} ;;
  esac
  if [ -n "$held_by" ] && [ "$verdict" != UNKNOWN ]; then
    row "$name" "$want" "$verdict as the public leg read it, unproven here: $held_by; $got" UNKNOWN
  elif [ "$name:$verdict" = P4:PASS ]; then
    exchange=${got##*nonce=}
    exchange=${exchange%% *}
    lags=''
    late=''
    ahead=''
    unseen=''
    for word in ping reply; do
      seen_line=''
      while IFS= read -r each; do
        case $each in "$word $exchange "*) seen_line=$each ;; esac
      done <"$peer_seen"
      if [ -z "$seen_line" ]; then
        unseen="${unseen:+$unseen, }$word"
        continue
      fi
      set -f
      # shellcheck disable=SC2086 # the four fields of one line of peer_seen, split on purpose
      set -- $seen_line
      set +f
      lag=$((($4 - $3) / 1000))
      lags="${lags:+$lags, }$word $lag s"
      [ "$lag" -le 10 ] || late="${late:+$late, }$word $lag s"
      [ "$lag" -ge -2 ] || ahead="${ahead:+$ahead, }$word $lag s"
    done
    if [ -n "$late" ]; then
      row P4 "$want" "the $peer_kind peer was shown the public side's $late after it was sent; $got" FAIL
    elif [ -n "$unseen" ]; then
      row P4 "$want" "PASS as the public leg read it, unproven here: the $peer_kind peer's transcript never held its $unseen of nonce $exchange; $got" UNKNOWN
    elif [ -n "$ahead" ]; then
      row P4 "$want" "PASS as the public leg read it, unproven here: the $peer_kind peer was shown the public side's $ahead, before it was sent, so the runner's clock and this box's disagree; $got" UNKNOWN
    elif [ "$peer_kind" = probe ]; then
      row P4 "$want" "$got; the scripted control peer was shown the $lags after they were sent: the path passes with no model in the loop, and the gate needs the model peer (OUTSIDE_PEER=omp)" UNKNOWN
    else
      row P4 "$want" "$got; the $peer_kind peer was shown the $lags after they were sent" PASS
    fi
  elif [ "$name:$verdict" = P7:PASS ]; then
    row P7 "$want" "$got; the positive control: $p7_control" PASS
  else
    row "$name" "$want" "$got" "$verdict"
  fi
done

check_row() {
  local code last='' line
  if [ -n "$public_problem" ]; then
    row "$1" "$3" "$public_problem" UNKNOWN
    return
  fi
  [ ! -f "$results/$2.code" ] || code=$(tr -d ' \r\n' <"$results/$2.code")
  if [ -f "$results/$2.txt" ]; then
    while IFS= read -r line || [ -n "$line" ]; do
      [ -z "$line" ] || last=$line
    done <"$results/$2.txt"
  fi
  case ${code:-} in
    0) row "$1" "$3" "$2 exited 0: ${last:0:300}" PASS ;;
    1) row "$1" "$3" "$2 exited 1: ${last:0:300}" FAIL ;;
    2) row "$1" "$3" "$2 exited 2: ${last:0:300}" UNKNOWN ;;
    '') row "$1" "$3" "the run left no $2.code, so its exit is not read: ${last:0:300}" UNKNOWN ;;
    *) row "$1" "$3" "$2.code holds $(cell "${code:0:40}"), which is no exit of 0, 1 or 2: ${last:0:300}" UNKNOWN ;;
  esac
}
driver_row() {
  local read_row verdict got
  if [ -n "$public_problem" ]; then
    row "$1" "$2" "$public_problem" UNKNOWN
    return
  fi
  read_row=$(tsv_part "$results/outside-edge.tsv" "$1")
  verdict=${read_row%%"$tab"*}
  got=${read_row#*"$tab"}
  if [ ! -f "$results/outside-edge.tsv" ]; then
    row "$1" "$2" "the run left no outside-edge.tsv" UNKNOWN
  elif [ -z "$read_row" ]; then
    row "$1" "$2" "outside-edge.tsv holds no $1 row" UNKNOWN
  else
    case $verdict in
      PASS | FAIL | UNKNOWN) row "$1" "$2" "$got" "$verdict" ;;
      *) row "$1" "$2" "the driver's verdict is $(cell "$verdict"): $got" UNKNOWN ;;
    esac
  fi
}
limits_row() {
  local tsv="$results/outside-edge.tsv" names='' each rest read_row verdict got failed='' unread='' read_ok=''
  if [ -n "$public_problem" ]; then
    row limits "$1" "$public_problem" UNKNOWN
    return
  fi
  if [ ! -f "$tsv" ]; then
    row limits "$1" "the run left no outside-edge.tsv" UNKNOWN
    return
  fi
  while IFS="$tab" read -r each rest || [ -n "$each" ]; do
    case $each in
      limit-* | limits) case " $names " in *" $each "*) ;; *) names="$names $each" ;; esac ;;
    esac
  done <"$tsv"
  for each in $names; do
    read_row=$(tsv_part "$tsv" "$each")
    verdict=${read_row%%"$tab"*}
    got=${read_row#*"$tab"}
    case $verdict in
      PASS) read_ok="${read_ok:+$read_ok; }$each: $got" ;;
      FAIL) failed="${failed:+$failed; }$each: $got" ;;
      *) unread="${unread:+$unread; }$each $(cell "$verdict"): $got" ;;
    esac
  done
  if [ -n "$failed" ]; then
    row limits "$1" "$failed${unread:+; $unread}" FAIL
  elif [ -n "$unread" ]; then
    row limits "$1" "$unread${read_ok:+; read: $read_ok}" UNKNOWN
  elif [ -z "$read_ok" ]; then
    row limits "$1" "outside-edge.tsv holds no limit row" UNKNOWN
  else
    row limits "$1" "$read_ok" PASS
  fi
}
grants_row() {
  local tsv="$results/outside-edge-grants.tsv" list_read revoke_read list_verdict revoke_verdict
  local want got control after_problem
  want="the test person's own credential-grants list holds no grant of another session (grants-list PASS), and their revoke of a grant no person may end is refused by Dispatch itself, 403 RESTRICTED_MEMBER (grants-revoke PASS); the control: the same safe existing service holder and live grant in self metadata before and after the run"
  list_read=$(tsv_part "$tsv" grants-list)
  revoke_read=$(tsv_part "$tsv" grants-revoke)
  list_verdict=${list_read%%"$tab"*}
  revoke_verdict=${revoke_read%%"$tab"*}
  got="grants-list ${list_verdict:-absent}${list_read:+: ${list_read#*"$tab"}}; grants-revoke ${revoke_verdict:-absent}${revoke_read:+: ${revoke_read#*"$tab"}}"
  [ -f "$tsv" ] || got="the run left no outside-edge-grants.tsv"
  if [ -n "$public_problem" ]; then
    case " $list_verdict $revoke_verdict " in
      *' FAIL '*) row grants "$want" "$got; $public_problem" FAIL ;;
      *) row grants "$want" "$public_problem" UNKNOWN ;;
    esac
    return
  fi
  after_problem=''
  if [ -n "$grants_problem" ]; then
    control="no control: $grants_problem"
  else
    after_problem=$(grants_read after "$grants_enrollment" "$grants_probe")
    if [ -n "$after_problem" ]; then
      control="no control: $after_problem"
    else
      control="the same service holder $grants_enrollment held safe grant $grants_probe before and after the run"
    fi
  fi
  case " $list_verdict $revoke_verdict " in
    *' FAIL '*) row grants "$want" "$got; $control" FAIL ;;
    ' PASS PASS ')
      if [ -z "$grants_problem" ] && [ -z "$after_problem" ] && [ -n "$grants_probe" ] && [ -n "$grants_enrollment" ]; then
        row grants "$want" "$got; $control" PASS
      else
        row grants "$want" "$got; $control" UNKNOWN
      fi
      ;;
    *) row grants "$want" "$got; $control" UNKNOWN ;;
  esac
}
if [ "$outside_gate" = browser ]; then
  check_row refusals outside-edge-refusals "the workflow's HTTPS refusal check (outside-edge-refusals.sh), with dispatch-healthz its one routed control, exits 0: that control shows its marker, and every refusal line is answered the edge's own 404"
  check_row reach outside-path-reach "the workflow's TCP reach check (outside-path-reach.sh) exits 0: no internal address, and no port of the edge address but 443, answers the runner"
  driver_row sign-in "the driver's row sign-in PASS: the owner's link enrolls one passkey and signs ${person:-<OUTSIDE_PERSON>} in at the edge's Dispatch origin, and GET /auth/whoami names them"
  driver_row projects "the driver's row projects PASS: GET /api/v1/projects lists exactly [$project]"
  limits_row "every limit row of the driver PASS, at least one: the run's peak stays under half of each rule of the edge's Dispatch origin"
  grants_row
fi

want_public="the public leg's verdict row PASS, its revocations row PASS, and its end: exit 0, or the run's conclusion success"
[ "$outside_gate" != browser ] ||
  want_public="the workflow run's conclusion success: its Verdict step read every check it ran PASS, and no output naming the runner or holding the link"
if [ -n "$public_problem" ]; then
  row public "$want_public" "$public_problem" UNKNOWN
elif [ "$outside_gate" = browser ]; then
  exits=''
  failed=''
  for each in outside-edge-refusals.code outside-path-reach.code outside-edge.code outside-edge-grants.code restricted-sweep.exit outside-edge-t5.code; do
    read_exit=none
    [ ! -f "$results/$each" ] || read_exit=$(tr -d ' \r\n' <"$results/$each")
    exits="${exits:+$exits, }${each%.*} $(cell "${read_exit:0:40}")"
    [ "$read_exit" != 1 ] || failed=yes
  done
  read_public="conclusion ${public_end:-not read}; exits: $exits"
  case $public_end:$failed in
    success:*) row public "$want_public" "$read_public" PASS ;;
    failure:yes) row public "$want_public" "$read_public" FAIL ;;
    *) row public "$want_public" "$read_public" UNKNOWN ;;
  esac
else
  verdict_read=$(public_part verdict)
  revoke_read=$(public_part revocations)
  public_verdict=${verdict_read%%"$tab"*}
  revoke_verdict=${revoke_read%%"$tab"*}
  case $public_end in
    0 | success) end_verdict=PASS ;;
    1) end_verdict=FAIL ;;
    failure)
      end_verdict=UNKNOWN
      [ "$public_verdict" != FAIL ] || end_verdict=FAIL
      ;;
    *) end_verdict=UNKNOWN ;;
  esac
  read_public="verdict row ${public_verdict:-absent}${verdict_read:+ (${verdict_read#*"$tab"})}, revocations row ${revoke_verdict:-absent}, end ${public_end:-not read}"
  case " $public_verdict $revoke_verdict $end_verdict " in
    *' FAIL '*) row public "$want_public" "$read_public" FAIL ;;
    ' PASS PASS PASS ') row public "$want_public" "$read_public" PASS ;;
    *) row public "$want_public" "$read_public" UNKNOWN ;;
  esac
fi

sweep_row

want_pins_end="the pins read again at the end, from ${OUTSIDE_PINS_REPO:-<OUTSIDE_PINS_REPO>}'s main, are those read at the start, and Dispatch serves the build it served at the start"
if [ -z "${OUTSIDE_PINS_REPO:-}" ]; then
  row pins-end "$want_pins_end" "OUTSIDE_PINS_REPO is unset: the pins are local files, so whether the deployment repository's main moved during the run is not read" UNKNOWN
else
  read_pins
  read_serving
  if [ -n "$pins_problem" ] || [ -n "$serving_problem" ]; then
    row pins-end "$want_pins_end" "at the end: $pins_problem${serving_problem:+${pins_problem:+; }$serving_problem}" UNKNOWN
  elif [ "$pins_text" != "$pins_start" ]; then
    row pins-end "$want_pins_end" "a pin moved between the legs: at the start $(printf '%s' "$pins_start" | tr '\n' ';'), at the end $(printf '%s' "$pins_text" | tr '\n' ';')" UNKNOWN
  elif [ "$serving_commit" != "$serving_start" ]; then
    row pins-end "$want_pins_end" "Dispatch served $serving_start at the start and serves $serving_commit (fleet ${serving_fleet:-none}) at the end" UNKNOWN
  else
    row pins-end "$want_pins_end" "the same pins at the end; Dispatch still serves $serving_commit on every process" PASS
  fi
fi

gate

#!/usr/bin/env bash
# shellcheck source-path=SCRIPTDIR

if [ -z "${BASH_VERSION:-}" ]; then
  echo 'UNKNOWN: run this with bash: bash outside-agent-codex.sh'
  exit 2
fi
set -u
LC_ALL=C
export LC_ALL

case $0 in */*) here=${0%/*} ;; *) here=. ;; esac
here=$(cd "$here" && pwd)
for support in outside-agent-lib.sh outside-agent-codex-install.sh; do
  if [ ! -r "$here/$support" ]; then
    echo "UNKNOWN: $support is not beside this file in $here"
    exit 2
  fi
done
# shellcheck source=outside-agent-lib.sh
. "$here/outside-agent-lib.sh"
# shellcheck source=outside-agent-codex-install.sh
. "$here/outside-agent-codex-install.sh"
tab=$(printf '\t')
newline='
'
allow_http=${OUTSIDE_ALLOW_HTTP:-}

readonly codex_model=gpt-5.5
readonly market=outside-e2e
readonly wait_calls=60
readonly wait_seconds=2
readonly main_seconds=300
readonly short_seconds=150
list_seconds=${OUTSIDE_CODEX_LIST_SECONDS:-30}
case $list_seconds in '' | *[!0-9]*) list_seconds=30 ;; esac
start_seconds=${OUTSIDE_CODEX_START_SECONDS:-90}
case $start_seconds in '' | *[!0-9]*) start_seconds=90 ;; esac
readonly inbound_bound=20
readonly outbound_bound=10
readonly refused_origin=http://127.0.0.1:1

tsv=${OUTSIDE_CODEX_TSV:-}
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
  emit "$1$tab$(cell "$2")$tab$(cell "$3; $ran")$tab$4"
  case $4 in
    PASS) ;;
    FAIL) fails=$((fails + 1)) ;;
    *) unknowns=$((unknowns + 1)) ;;
  esac
}
say() { printf 'outside-agent-codex: %s\n' "$1" >&2; }

emit "row${tab}want${tab}got${tab}verdict"

dispatch=${OUTSIDE_DISPATCH_URL:-}
broker=${OUTSIDE_BROKER_URL:-}
listener=${OUTSIDE_LISTENER_URL:-}
agent_token_file=${OUTSIDE_AGENT_TOKEN_FILE:-}
case $agent_token_file in '' | /*) ;; *) agent_token_file="$PWD/$agent_token_file" ;; esac
inside=${OUTSIDE_INSIDE_DISPATCH_URL:-}
project=${OUTSIDE_PROJECT:-}
person=${OUTSIDE_PERSON:-}
person_lower=$(printf '%s' "$person" | tr '[:upper:]' '[:lower:]')
peer=${OUTSIDE_PEER_SESSION:-}
login_home=${OUTSIDE_DEVICE_LOGIN_HOME:-}
checkout=${OUTSIDE_LEGION_CHECKOUT:-$here/../../../..}
source=${OUTSIDE_CODEX_ENVOY_SOURCE:-npm}
envoy_version=${OUTSIDE_CODEX_ENVOY_VERSION:-}
envoy_commit=${OUTSIDE_CODEX_ENVOY_COMMIT:-}
login_commit=${OUTSIDE_DEVICE_LOGIN_COMMIT:-}
readonly envoy_package=@sjawhar/codex-envoy
readonly release_repository=https://github.com/cybermonklabs/legion
readonly release_workflow=.github/workflows/release.yaml
ran="ran: @openai/codex@$codex_release, -m $codex_model on the stand-in model"

first_start=${OUTSIDE_CODEX_FIRST_START:-op3}
hooks_choice='Trust all and continue'
model_choice='Use existing model'
control_note=''
case $first_start in
  no-trust) hooks_choice='Continue without trusting' ;;
  new-model) model_choice='Try new model' ;;
esac
[ "$first_start" = op3 ] ||
  control_note="; a control run (OUTSIDE_CODEX_FIRST_START=$first_start): '$hooks_choice' and '$model_choice'"
screens=''
send_allowed_at=''

work=''
background=''
tmux_sockets=''
# shellcheck disable=SC2329 # run by the EXIT trap below
cleanup() {
  local sock
  reap
  for sock in $tmux_sockets; do stop_tmux "$sock"; done
  [ -z "$work" ] || rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
nonce=$(od -An -N6 -tx1 /dev/urandom 2>/dev/null | tr -d ' \n')
[ -n "$nonce" ] || nonce=$$
work=$(mktemp -d "${TMPDIR:-/tmp}/outside-agent-codex.XXXXXX") || work=''

want0="$envoy_package@${envoy_version:-<OUTSIDE_CODEX_ENVOY_VERSION>} has npm provenance: built by $release_repository's $release_workflow on refs/heads/main from ${envoy_commit:-<OUTSIDE_CODEX_ENVOY_COMMIT>}, which holds ${login_commit:-<OUTSIDE_DEVICE_LOGIN_COMMIT>} (the device login), as its signing certificate names too; its attestation is verified (npm audit signatures) and attests the registry's tarball, which is the tree Codex installed, entry by entry"
want1="the Codex session registers at ${listener:-<OUTSIDE_LISTENER_URL>} under its own session id, the Codex thread"
want2="dispatch whoami through the plugin's dispatch tool, in the Codex session, names that session, ${person_lower:-<OUTSIDE_PERSON>} and ${project:-<OUTSIDE_PROJECT>}; with DISPATCH_URL at ${inside:-<OUTSIDE_INSIDE_DISPATCH_URL>} the same call is refused (the command exits 1 or more)"
want3="a comment the Codex session writes through the dispatch tool on the scratch issue lands: the probe reads it, written by the Codex session (author kind session, its id that session, proven), owner ${person_lower:-<OUTSIDE_PERSON>}, project ${project:-<OUTSIDE_PROJECT>}"
want4="a message the probe sends the Codex session through the edge is in the model's next request (the plugin's PostToolUse hook) within $inbound_bound s; one sent to ${peer:-<OUTSIDE_PEER_SESSION>}-foreign, a session of another project, is answered 404 and never reaches it"
want5="the Codex session's envoy_send to the probe's session reaches the probe within $outbound_bound s, from the Codex session"
want6="with the edge listener refused (ENVOY_URL at $refused_origin, which refuses a connection), dispatch whoami through the tool still names ${person_lower:-<OUTSIDE_PERSON>} and ${project:-<OUTSIDE_PROJECT>}"
want7="the installed plugin's own entry from a terminal, bun <installed plugin root>/dist/dispatch.js whoami under P2's login, names ${person_lower:-<OUTSIDE_PERSON>} and ${project:-<OUTSIDE_PROJECT>}"
all_unknown() {
  row C0 "$want0" "$1" UNKNOWN
  row C1 "$want1" "$1" UNKNOWN
  row C2 "$want2" "$1" UNKNOWN
  row C3 "$want3" "$1" UNKNOWN
  row C4 "$want4" "$1" UNKNOWN
  row C5 "$want5" "$1" UNKNOWN
  row C6 "$want6" "$1" UNKNOWN
  row C7 "$want7" "$1" UNKNOWN
}
finish() {
  if [ "$fails" -gt 0 ]; then exit 1; fi
  if [ "$unknowns" -gt 0 ]; then exit 2; fi
  exit 0
}

problem=$(lacking OUTSIDE_DISPATCH_URL OUTSIDE_BROKER_URL OUTSIDE_LISTENER_URL OUTSIDE_AGENT_TOKEN_FILE OUTSIDE_PROJECT OUTSIDE_PERSON OUTSIDE_PEER_SESSION OUTSIDE_DEVICE_LOGIN_HOME)
if [ -z "$problem" ]; then
  if [ ! -f "$agent_token_file" ] || [ ! -r "$agent_token_file" ]; then
    problem="OUTSIDE_AGENT_TOKEN_FILE does not name a readable file"
  elif [[ ! $(<"$agent_token_file") =~ ^[[:space:]]*dsp_[A-Za-z0-9_-]{43}[[:space:]]*$ ]]; then
    problem="OUTSIDE_AGENT_TOKEN_FILE does not hold a Dispatch personal agent token"
  fi
fi
[ -n "$problem" ] || [ -n "$work" ] || problem="mktemp -d made no scratch directory"
if [ -z "$problem" ] && [ ! -f "$login_home/.config/legion/device-login.json" ]; then
  problem="no device login at $login_home/.config/legion/device-login.json"
fi
[ -n "$problem" ] || problem=$(tool_problem bun curl tmux)
case $first_start in
  op3 | no-trust | new-model) ;;
  *) problem="${problem:+$problem; }OUTSIDE_CODEX_FIRST_START is $first_start, not op3, no-trust or new-model" ;;
esac
if [ -z "$problem" ]; then
  case $source in
    npm)
      case $envoy_version in
        '') problem="OUTSIDE_CODEX_ENVOY_VERSION is unset: it names the exact $envoy_package release to install" ;;
        *[!0-9A-Za-z.-]* | [!0-9]*) problem="OUTSIDE_CODEX_ENVOY_VERSION is no exact version: $envoy_version" ;;
        [0-9]*.[0-9]*.[0-9]*) ;;
        *) problem="OUTSIDE_CODEX_ENVOY_VERSION is no exact version: $envoy_version" ;;
      esac
      ;;
    checkout) ;;
    *) problem="OUTSIDE_CODEX_ENVOY_SOURCE is $source, not npm or checkout" ;;
  esac
fi
if [ -n "$problem" ]; then
  all_unknown "$problem"
  finish
fi

if ! tools_problem=$(real_tools "$work/tools" bun npm node git tmux); then
  all_unknown "$tools_problem"
  finish
fi
tools_path="$work/tools:$PATH"
if [ -n "$(PATH=$tools_path tool_problem npm)" ]; then
  all_unknown "npm not on PATH, so @openai/codex@$codex_release is not installed"
  finish
fi
codex_install_unknown() {
  if [ -n "${2:-}" ]; then
    all_unknown "$1: $(text_of "$2")"
  else
    all_unknown "$1"
  fi
  finish
}
say "npm install @openai/codex@$codex_release"
codex_install_pinned "$work/codex" "$work" codex_install_unknown "$tools_path" "$work/npm-home"

codex_home="$work/codex-home"
market_dir="$work/market"
data_dir="$codex_home/plugins/data/codex-envoy-$market"
mkdir -p "$codex_home" "$market_dir/.agents/plugins" "$work/session"
session_dir=$(cd "$work/session" && pwd -P)
if ! git init -q --template= "$session_dir" >"$work/git-init.log" 2>&1 </dev/null; then
  all_unknown "git init of the session folder failed: $(text_of "$work/git-init.log")"
  finish
fi
checkout_commit=$(git -C "$checkout" rev-parse HEAD 2>/dev/null </dev/null) || checkout_commit=''
if [ "$source" = checkout ]; then
  say "building the plugin from ${checkout_commit:-$checkout} (a development run)"
  build="$checkout/packages/claude-envoy/scripts/build.ts"
  if [ ! -f "$build" ]; then
    all_unknown "no plugin build at $build"
    finish
  fi
  env -i "PATH=$tools_path" "HOME=$work/npm-home" "TMPDIR=${TMPDIR:-/tmp}" \
    bun "$build" --codex-out "$market_dir/plugins/codex-envoy" >"$work/build.log" 2>&1 </dev/null
  built=$?
  if [ "$built" -ne 0 ]; then
    all_unknown "the plugin build exited $built: $(text_of "$work/build.log")"
    finish
  fi
  plugin_source='{"path":"./plugins/codex-envoy","source":"local"}'
else
  plugin_source="{\"package\":\"$envoy_package\",\"source\":\"npm\",\"version\":\"$envoy_version\"}"
fi
printf '%s\n' "{\"name\":\"$market\",\"plugins\":[{\"category\":\"Productivity\",\"name\":\"codex-envoy\",\"policy\":{\"authentication\":\"ON_INSTALL\",\"installation\":\"AVAILABLE\"},\"source\":$plugin_source}]}" \
  >"$market_dir/.agents/plugins/marketplace.json"
codex_env=(
  "PATH=$tools_path"
  "HOME=$login_home"
  "TERM=${TERM:-xterm-256color}"
  "TMPDIR=${TMPDIR:-/tmp}"
  "CODEX_HOME=$codex_home"
  "ENVOY_URL=$listener"
  "ENVOY_INBOUND=listener"
  "ENVOY_TOKEN_FILE=$agent_token_file"
  "DISPATCH_URL=$dispatch"
  "DISPATCH_TOKEN_BROKER=1"
  "AGENT_SECRETS_URL=$broker"
  "AGENT_SECRETS_MACHINE_IDENTITY=device-login"
  "AGENT_SECRETS_PROJECTS=$project"
)

probe_session="outside-e2e-codex-probe-$nonce"
probe_env=(
  "PATH=$tools_path"
  "HOME=$login_home"
  "TMPDIR=${TMPDIR:-/tmp}"
  "ENVOY_URL=$listener"
  "ENVOY_INBOUND=listener"
  "OUTSIDE_AGENT_TOKEN_FILE=$agent_token_file"
  "DISPATCH_URL=$dispatch"
  "DISPATCH_TOKEN_BROKER=1"
  "AGENT_SECRETS_URL=$broker"
  "AGENT_SECRETS_MACHINE_IDENTITY=device-login"
  "AGENT_SECRETS_PROJECTS=$project"
  "OUTSIDE_LISTENER_URL=$listener"
  "OUTSIDE_DISPATCH_URL=$dispatch"
)
probe() {
  env -i "${probe_env[@]}" OUTSIDE_PROBE_SESSION="${probe_as:-$probe_session}" \
    bun "$here/outside-agent-probe.ts" "$@" 2>>"$work/probe.log" </dev/null
}
probe_exec() {
  exec env -i "${probe_env[@]}" OUTSIDE_PROBE_SESSION="${probe_as:-$probe_session}" \
    bun "$here/outside-agent-probe.ts" "$@" 2>>"$work/probe.log" </dev/null
}
unknown_of() { json_field unknown "$1"; }

title=$(outside_issue_title)
found=$(probe issue "$project" "$title")
issue=$(json_field key "$found")
[ "$issue" != null ] || issue=''
issue_problem=''
[ -n "$issue" ] || issue_problem="no issue of $project titled '$title' was read: ${found:0:200}"

comment_text="outside-e2e codex-comment $nonce"
inbound_text="outside-e2e codex-in $nonce"
control_text="outside-e2e codex-control $nonce"
outbound_text="outside-e2e codex-out $nonce"
receiver="outside-e2e-codex-$nonce"
printf '{"nonce":%s,"issue":%s,"comment":%s,"inbound":%s,"control":%s,"outbound":%s,"outboundTo":%s,"waitCalls":%s,"waitSeconds":%s}\n' \
  "$(json_string "$nonce")" "$(json_string "$issue")" "$(json_string "$comment_text")" \
  "$(json_string "$inbound_text")" "$(json_string "$control_text")" \
  "$(json_string "$outbound_text")" "$(json_string "$receiver")" "$wait_calls" "$wait_seconds" \
  >"$work/plan.json"
: >"$work/model.log"
env -i "PATH=$tools_path" "HOME=$work/npm-home" "TMPDIR=${TMPDIR:-/tmp}" \
  bun "$here/outside-agent-codex-model.ts" "$work/plan.json" "$work/model.log" \
  >"$work/model.out" 2>&1 </dev/null &
background="$background $!"
model_port=''
ready_port=''
squatted=''
deadline=$(($(now) + 30))
while [ -z "$ready_port" ] && [ -z "$squatted" ] && [ "$(now)" -lt "$deadline" ]; do
  model_line=$(cat "$work/model.out")
  model_port=$(json_field port "$model_line")
  case $model_port in
    '' | *[!0-9]*) ;;
    *)
      model_ready=$(curl -q -sf --max-time 2 "http://127.0.0.1:$model_port/_ready" 2>/dev/null </dev/null)
      if [ "$model_ready" = "$nonce" ]; then
        ready_port=$model_port
      elif [ -n "$model_ready" ]; then
        case $model_line in *'"port":'*'}'*) squatted=$model_ready ;; esac
      fi
      ;;
  esac
  [ -n "$ready_port" ] || [ -n "$squatted" ] || pause
done
if [ -n "$squatted" ]; then
  all_unknown "the stand-in model did not answer this run's nonce at the port it printed ($model_port): the server there answered $(cell "${squatted:0:100}"): $(text_of "$work/model.out")"
  finish
elif [ -z "$ready_port" ]; then
  all_unknown "the stand-in model did not answer this run's nonce at the port it printed (${model_port:-none}) within 30 s: $(text_of "$work/model.out")"
  finish
fi
model_port=$ready_port
printf '%s\n' "model = \"$codex_model\"" "model_provider = \"$market\"" "[model_providers.$market]" \
  'name = "outside-e2e stand-in"' "base_url = \"http://127.0.0.1:$model_port/v1\"" \
  'wire_api = "responses"' 'requires_openai_auth = false' >"$codex_home/config.toml"

codex_install() {
  local added
  env -i "${codex_env[@]}" "$codex_bin" "$@" >>"$work/install.log" 2>&1 </dev/null
  added=$?
  [ "$added" -eq 0 ] && return 0
  all_unknown "codex $* exited $added: $(text_of "$work/install.log")"
  finish
}
codex_install plugin marketplace add "$market_dir"
codex_install plugin add "codex-envoy@$market"
plugin_root=''
while IFS= read -r line; do
  case $line in *'Installed plugin root: '*) plugin_root=${line##*Installed plugin root: } ;; esac
done <"$work/install.log"
plugin_version=''
[ ! -f "$plugin_root/package.json" ] ||
  plugin_version=$(json_field version "$(tr -d ' \n' <"$plugin_root/package.json")")
if [ -z "$plugin_version" ]; then
  all_unknown "codex plugin add named no installed plugin root with a package.json (root: ${plugin_root:-none}): $(text_of "$work/install.log")"
  finish
fi
if [ "$source" = npm ] && [ "$plugin_version" != "$envoy_version" ]; then
  all_unknown "Codex installed $envoy_package $plugin_version at $plugin_root, not $envoy_version"
  finish
fi
release=''
integrity='not read'
if [ "$source" = npm ]; then
  release=$(env -i "PATH=$tools_path" "HOME=$work/npm-home" "TMPDIR=${TMPDIR:-/tmp}" \
    bun "$here/outside-agent-codex-provenance.ts" attestation "$envoy_package" "$envoy_version" "$work/release.tgz" \
    2>>"$work/provenance.log" </dev/null)
  integrity=$(json_field integrity "$release") || integrity='not read'
  ran="ran: $codex_reported (@openai/codex@$codex_release), -m $codex_model on the stand-in model, $envoy_package@$plugin_version from npm (integrity $integrity), installed at $plugin_root"
else
  ran="ran: $codex_reported (@openai/codex@$codex_release), -m $codex_model on the stand-in model, codex-envoy $plugin_version built from the checkout at ${checkout_commit:-a commit not read} (OUTSIDE_CODEX_ENVOY_SOURCE=checkout, a development run), installed at $plugin_root"
fi

entry="$plugin_root/dist/dispatch.js"
terminal_session="outside-e2e-codex-terminal-$nonce"
terminal_out=''
terminal_exit=''
if [ -f "$entry" ]; then
  terminal_out=$(cd "$session_dir" && env -i "${codex_env[@]}" DISPATCH_HOST=codex \
    "CODEX_THREAD_ID=$terminal_session" bun "$entry" whoami 2>&1 </dev/null)
  terminal_exit=$?
fi

c0_wrong=''
c0_unread=''
c0_read=''
commit_problem() {
  case $2 in
    '') printf '%s is unset' "$1" ;;
    *[!0-9a-f]*) printf '%s is no 40-character commit id: %s' "$1" "$2" ;;
    ????????????????????????????????????????) ;;
    *) printf '%s is no 40-character commit id: %s' "$1" "$2" ;;
  esac
}
git_has() {
  git -C "$checkout" cat-file -e "$1^{commit}" 2>/dev/null </dev/null && return 0
  git -C "$checkout" fetch --quiet --no-tags origin "$1" >/dev/null 2>&1 </dev/null
  git -C "$checkout" cat-file -e "$1^{commit}" 2>/dev/null </dev/null
}
if [ "$source" = npm ]; then
  c0_unread=$(commit_problem OUTSIDE_CODEX_ENVOY_COMMIT "$envoy_commit")
  problem=$(commit_problem OUTSIDE_DEVICE_LOGIN_COMMIT "$login_commit")
  [ -z "$problem" ] || c0_unread="${c0_unread:+$c0_unread; }$problem"
  if [ -n "$(json_field unknown "$release")" ] || [ -z "$(json_field status "$release")" ]; then
    c0_unread="${c0_unread:+$c0_unread; }the registry's record of $envoy_package@$envoy_version: ${release:0:200}"
  elif [ "$(json_field provenance "$release")" != true ]; then
    c0_wrong="$envoy_package@$envoy_version has no provenance attestation: it was not published by a workflow with npm publish --provenance"
  else
    attested_repository=$(json_field repository "$release")
    attested_workflow=$(json_field workflow "$release")
    attested_commit=$(json_field commit "$release")
    attested_ref=$(json_field ref "$release")
    c0_read="provenance: $attested_repository $attested_workflow at $attested_ref, commit $attested_commit"
    [ "$attested_repository" = "$release_repository" ] && [ "$attested_workflow" = "$release_workflow" ] ||
      c0_wrong="the provenance names $attested_repository's $attested_workflow, not $release_repository's $release_workflow"
    [ "$attested_ref" = refs/heads/main ] ||
      c0_wrong="${c0_wrong:+$c0_wrong; }the provenance names the ref $attested_ref, not refs/heads/main"
    [ -n "$envoy_commit" ] && [ "$attested_commit" != "$envoy_commit" ] &&
      c0_wrong="${c0_wrong:+$c0_wrong; }the provenance names commit $attested_commit, not OUTSIDE_CODEX_ENVOY_COMMIT $envoy_commit"
    [ "$(json_field subject_matches "$release")" = true ] ||
      c0_wrong="${c0_wrong:+$c0_wrong; }the provenance attests another tarball than the registry's ($integrity)"
    certificate_unread=$(json_field certificate_unread "$release")
    case $(json_field certificate_matches "$release") in
      true) c0_read="$c0_read; its signing certificate names the same repository, workflow, ref and commit" ;;
      false)
        if [ -n "$certificate_unread" ]; then
          c0_unread="${c0_unread:+$c0_unread; }the attestation's signing certificate was not read: $certificate_unread"
        else
          c0_wrong="${c0_wrong:+$c0_wrong; }$(json_field certificate_problem "$release")"
        fi
        ;;
      *) c0_unread="${c0_unread:+$c0_unread; }the provenance read gave no reading of its signing certificate" ;;
    esac
  fi
  if [ -n "$(json_field status "$release")" ] && [ -z "$(json_field unknown "$release")" ]; then
    if [ "$(json_field tarball_matches "$release")" != true ]; then
      c0_wrong="${c0_wrong:+$c0_wrong; }the tarball the registry serves is not the bytes its integrity ($integrity) names"
    elif ! { mkdir -p "$work/tarball" && tar -xzf "$work/release.tgz" -C "$work/tarball" 2>/dev/null </dev/null &&
      [ -d "$work/tarball/package" ]; }; then
      c0_unread="${c0_unread:+$c0_unread; }the release's tarball did not extract to a package directory"
    else
      tree=$(env -i "PATH=$tools_path" "HOME=$work/npm-home" bun \
        "$here/outside-agent-codex-provenance.ts" tree "$work/tarball/package" "$plugin_root" 2>/dev/null </dev/null)
      if [ -n "$(json_field unknown "$tree")" ] || [ -z "$(json_field equal "$tree")" ]; then
        c0_unread="${c0_unread:+$c0_unread; }the installed tree was not compared with the tarball: ${tree:0:200}"
      elif [ -n "$(json_field differ "$tree")$(json_field only_tarball "$tree")$(json_field only_installed "$tree")" ]; then
        c0_wrong="${c0_wrong:+$c0_wrong; }the tree Codex installed is not the tarball: differ: $(json_field differ "$tree"); only in the tarball: $(json_field only_tarball "$tree"); only installed: $(json_field only_installed "$tree")"
      else
        c0_read="${c0_read:+$c0_read; }the tree Codex installed is the tarball, file by file ($(json_field equal "$tree") files)"
      fi
    fi
  fi
  mkdir -p "$work/audit"
  printf '%s\n' '{"name":"outside-e2e-audit","version":"0.0.0","private":true}' >"$work/audit/package.json"
  (cd "$work/audit" && env -i "PATH=$tools_path" "HOME=$work/npm-home" "TMPDIR=${TMPDIR:-/tmp}" \
    npm install --no-audit --no-fund --ignore-scripts --loglevel=error \
    "$envoy_package@$envoy_version" >"$work/audit.log" 2>&1 </dev/null)
  audit_installed=$?
  audit=$(cd "$work/audit" && env -i "PATH=$tools_path" "HOME=$work/npm-home" \
    "TMPDIR=${TMPDIR:-/tmp}" npm audit signatures 2>&1 </dev/null)
  audited=$?
  if [ "$audit_installed" -ne 0 ]; then
    c0_unread="${c0_unread:+$c0_unread; }npm install $envoy_package@$envoy_version for npm audit signatures exited $audit_installed: $(text_of "$work/audit.log")"
  elif [ "$audited" -eq 1 ]; then
    c0_wrong="${c0_wrong:+$c0_wrong; }npm audit signatures found an invalid signature or attestation: $(cell "${audit:0:200}")"
  elif [ "$audited" -ne 0 ]; then
    c0_unread="${c0_unread:+$c0_unread; }npm audit signatures exited $audited: $(cell "${audit:0:200}")"
  else
    case $audit in
      *'audited 1 package'*'1 package has a verified attestation'*)
        c0_read="${c0_read:+$c0_read; }npm audit signatures: the attestation is verified"
        ;;
      *'audited 1 package'*) c0_wrong="${c0_wrong:+$c0_wrong; }npm audit signatures verified no attestation of $envoy_package@$envoy_version" ;;
      *) c0_unread="${c0_unread:+$c0_unread; }npm audit signatures did not audit $envoy_package alone: $(cell "${audit:0:200}")" ;;
    esac
  fi
  if [ -z "$(commit_problem x "$envoy_commit")$(commit_problem x "$login_commit")" ]; then
    if [ "$(git -C "$checkout" rev-parse --is-shallow-repository 2>/dev/null </dev/null)" = true ]; then
      c0_unread="${c0_unread:+$c0_unread; }$checkout is a shallow clone, so whether $envoy_commit holds $login_commit is not read: check it out with its whole history"
    elif ! git_has "$envoy_commit" || ! git_has "$login_commit"; then
      c0_unread="${c0_unread:+$c0_unread; }$checkout holds $envoy_commit or $login_commit not, nor fetched it from its origin"
    else
      git -C "$checkout" merge-base --is-ancestor "$login_commit" "$envoy_commit" 2>/dev/null </dev/null
      case $? in
        0) c0_read="${c0_read:+$c0_read; }$envoy_commit holds the device login $login_commit" ;;
        1) c0_wrong="${c0_wrong:+$c0_wrong; }$envoy_commit does not hold the device login $login_commit" ;;
        *) c0_unread="${c0_unread:+$c0_unread; }git merge-base could not read whether $envoy_commit holds $login_commit" ;;
      esac
    fi
  fi
fi

codex_start() {
  local run=$1
  shift
  tmux_sockets="${tmux_sockets:+$tmux_sockets }$work/tmux-$run.sock"
  known_records=$(ls "$data_dir/codex-sessions"/*.json 2>/dev/null)
  env -i "${codex_env[@]}" "$@" tmux -S "$work/tmux-$run.sock" -f /dev/null new-session -d \
    -s codex -x 200 -y 50 -c "$session_dir" "$codex_bin" --no-daemon -m "$codex_model" \
    "outside-e2e codex-run $run $nonce" >>"$work/tmux.log" 2>&1 </dev/null
}
codex_pane() { tmux -S "$work/tmux-$1.sock" capture-pane -p -J -t codex 2>/dev/null </dev/null; }
codex_alive() { tmux -S "$work/tmux-$1.sock" has-session -t codex 2>/dev/null </dev/null; }
codex_stop() { stop_tmux "$work/tmux-$1.sock"; }
screen_text() {
  local line out=''
  while IFS= read -r line; do
    case $line in *[![:space:]]*) out="${out:+$out / }$line" ;; esac
  done <<EOF
$1
EOF
  out=$(cell "$out")
  printf '%s' "${out:0:300}"
}
choose() {
  local line number chosen target key sent=''
  while [ "$(now)" -lt "$3" ]; do
    chosen=''
    target=''
    while IFS= read -r line; do
      case $line in *[0-9]'. '*) ;; *) continue ;; esac
      number=${line%%. *}
      number=${number##*[!0-9]}
      [ -n "$number" ] || continue
      case $line in *'›'*) chosen=$number ;; esac
      case $line in *[0-9]". $2"*) target=$number ;; esac
    done <<EOF
$(codex_pane "$1")
EOF
    if [ -n "$chosen" ] && [ -n "$target" ] && [ "$chosen" != "$sent" ]; then
      if [ "$chosen" -eq "$target" ]; then
        key=Enter
      elif [ "$chosen" -lt "$target" ]; then
        key=Down
      else
        key=Up
      fi
      tmux -S "$work/tmux-$1.sock" send-keys -t codex "$key" 2>/dev/null </dev/null
      [ "$key" != Enter ] || return 0
      sent=$chosen
    fi
    pause
  done
  return 1
}
answer_screen() {
  local run=$1 mark title choice pane
  case $(codex_pane "$run") in
    *'Trust this folder?'*) mark='Trust this folder?' title='Folder access' choice='Trust and continue' ;;
    *'Hooks need review'*) mark='Hooks need review' title=$mark choice=$hooks_choice ;;
    *'Meet GPT-6 Sol'*) mark='Meet GPT-6 Sol' title=$mark choice=$model_choice ;;
    *'Allow the envoy MCP server to run tool "envoy_send"?'*)
      mark='Allow the envoy MCP server to run tool "envoy_send"?' title=$mark choice='Always allow' ;;
    *) return 2 ;;
  esac
  if ! choose "$run" "$choice" "$2"; then
    drive_problem="the screen '$title' offered no '$choice', or drew no move toward it, in time: $(screen_text "$(codex_pane "$run")")"
    return 1
  fi
  case $mark in Allow*) send_allowed_at=$(now) ;; esac
  screens="${screens:+$screens; }$run: $title -> $choice"
  while [ "$(now)" -lt "$2" ]; do
    case $(codex_pane "$run") in *"$mark"*) pause ;; *) return 0 ;; esac
  done
  pane=$(codex_pane "$run")
  case $pane in *"$mark"*) ;; *) return 0 ;; esac
  drive_problem="the screen '$title' stayed after '$choice' was taken: $(screen_text "$pane")"
  return 1
}
drive() {
  local run=$1 deadline screen=''
  drive_problem=''
  deadline=$(($(now) + $2))
  while [ "$(now)" -lt "$deadline" ]; do
    [ -z "$(logged "$run" tools)" ] || return 0
    if ! codex_alive "$run"; then
      drive_problem="Codex ended before its turn began; its last screen: $(screen_text "$screen")"
      return 1
    fi
    screen=$(codex_pane "$run")
    answer_screen "$run" "$deadline"
    [ "$?" -ne 1 ] || return 1
    pause
  done
  [ -z "$(logged "$run" tools)" ] || return 0
  drive_problem="Codex's turn did not begin within $2 s, held by a screen this leg does not expect: $(screen_text "$(codex_pane "$run")")"
  return 1
}
session_of() {
  local deadline each past
  session_found=''
  record_ended="within $2 s of its turn's start"
  deadline=$(($(now) + $2))
  while :; do
    past=''
    [ -z "$(logged "$1" whoami)$(logged "$1" end)" ] || past=yes
    for each in "$data_dir/codex-sessions"/*.json; do
      [ -f "$each" ] || continue
      case $newline$known_records$newline in *"$newline$each$newline"*) continue ;; esac
      session_found=$(json_field session_id "$(tr -d '\n' <"$each")")
      [ -z "$session_found" ] || break
    done
    [ -z "$session_found" ] || break
    if [ -n "$past" ]; then
      record_ended="by its turn's next request, after which no record comes"
      break
    fi
    [ "$(now)" -lt "$deadline" ] || break
    pause
  done
}
logged() {
  local each
  while IFS= read -r each; do
    case $each in *"\"run\":\"$1\",\"step\":\"$2\""*)
      printf '%s' "$each"
      return 0
      ;;
    esac
  done <"$work/model.log"
}
turn_read() {
  local run=$1 step tools
  shift
  for step in "$@"; do [ -z "$(logged "$run" "$step")" ] || return 0; done
  tools=$(logged "$run" tools)
  [ -n "$tools" ] || return 1
  [ -n "$(json_field dispatch "$tools")" ] || return 0
  [ "$run" = main ] && [ -z "$(json_field send "$tools")" ]
}
finish_run() {
  local run=$1 seconds=$2 deadline
  shift 2
  drive_problem=''
  deadline=$(($(now) + seconds))
  while ! turn_read "$run" "$@" && codex_alive "$run" && [ "$(now)" -lt "$deadline" ]; do
    answer_screen "$run" "$deadline"
    [ "$?" -ne 1 ] || break
    pause
  done
  if turn_read "$run" "$@"; then
    run_end="the turn of $run logged what its rows read"
  elif [ -n "$drive_problem" ]; then
    run_end=$drive_problem
  elif codex_alive "$run"; then
    run_end="the turn of $run had not logged what its rows read within $seconds s; its screen: $(screen_text "$(codex_pane "$run")")"
  else
    run_end="Codex $run ended before its turn did"
  fi
  codex_stop "$run"
}

probe_as=$receiver probe_exec receive "$main_seconds" "$outbound_text" >"$work/receive.out" &
receive_pid=$!
background="$background $receive_pid"
receiver_ready=''
deadline=$(($(now) + 30))
while [ -z "$receiver_ready" ] && [ "$(now)" -lt "$deadline" ] && running_child "$receive_pid"; do
  case $(cat "$work/receive.out") in *'"ready":true'*) receiver_ready=yes ;; *) pause ;; esac
done
receiver_problem=''
[ -n "$receiver_ready" ] || receiver_problem="the probe's receiver did not start: $(text_of "$work/receive.out")"

say "codex --no-daemon main in tmux (codex-envoy@$market, CODEX_HOME $codex_home)"
codex_start main
started=$(now)
main_problem=''
drive main "$start_seconds" || main_problem=$drive_problem
session=''
main_record_ended="within $list_seconds s of its turn's start"
[ -n "$main_problem" ] || {
  session_of main "$list_seconds"
  session=$session_found
  main_record_ended=$record_ended
}
listed=''
list_answer=''
list_read=''
if [ -n "$session" ]; then
  deadline=$(($(now) + list_seconds))
  while codex_alive main; do
    list_answer=$(probe sessions)
    if [ -z "$(unknown_of "$list_answer")" ] && [ "$(json_field status "$list_answer")" = 200 ]; then
      list_read=yes
      case $list_answer in *"\"$session\""*) listed=yes ;; esac
    fi
    [ -z "$listed" ] || break
    [ "$(now)" -lt "$deadline" ] || break
    sleep 2
  done
fi
control_answer=''
inbound_answer=''
inbound_sent_at=''
listing_ran_out=''
if [ -n "$listed" ]; then
  control_answer=$(probe_as=$receiver probe send "$peer-foreign" "$control_text")
  inbound_sent_at=$(now)
  inbound_answer=$(probe_as=$receiver probe send "$session" "$inbound_text")
  finish_run main $((main_seconds - ($(now) - started))) sent wait-ended
  main_end=$run_end
elif [ -z "$main_problem" ] && codex_alive main; then
  [ -z "$session" ] || listing_ran_out=yes
  codex_stop main
  if [ -n "$session" ]; then
    main_end="Codex main was stopped once its session had not been listed in $list_seconds s"
  else
    main_end="Codex main was stopped once it had filed no session record $main_record_ended"
  fi
else
  codex_stop main
  main_end=${main_problem:-Codex main ended}
fi
main_sent=$(logged main sent)
if [ -n "$receiver_ready" ]; then
  child_exit=''
  [ -z "$main_sent" ] || await_child "$receive_pid" 15
  [ -n "$child_exit" ] || stop_child "$receive_pid"
fi

refuses() {
  curl -q -s -o /dev/null --max-time 5 "$1/" </dev/null
  [ "$?" -eq 7 ]
}
refused_session=''
refused_before=''
refused_after=''
refused_end="not run: $refused_origin did not refuse a connection before the run"
if refuses "$refused_origin"; then
  refused_before=yes
  say "codex --no-daemon edge-refused (ENVOY_URL $refused_origin)"
  codex_start edge-refused "ENVOY_URL=$refused_origin"
  if drive edge-refused "$start_seconds"; then
    session_of edge-refused "$list_seconds"
    refused_session=$session_found
    finish_run edge-refused "$short_seconds" whoami
    refused_end=$run_end
  else
    codex_stop edge-refused
    refused_end=$drive_problem
  fi
  if refuses "$refused_origin"; then refused_after=yes; fi
fi
inside_end=''
if [ -n "$inside" ]; then
  problem=$(lacking OUTSIDE_INSIDE_DISPATCH_URL)
  if [ -n "$problem" ]; then
    inside_end=$problem
  else
    say "codex --no-daemon inside (DISPATCH_URL $inside)"
    codex_start inside "DISPATCH_URL=$inside"
    if drive inside "$start_seconds"; then
      finish_run inside "$short_seconds" whoami
      inside_end=$run_end
    else
      codex_stop inside
      inside_end=$drive_problem
    fi
  fi
fi
ran="$ran; screens answered: ${screens:-none}${control_note}"

tools_line=$(logged main tools)
tools_note=''
[ -z "$tools_line" ] || [ -n "$(json_field send "$tools_line")" ] ||
  tools_note="; Codex listed no envoy_send to the model"
[ -z "$tools_line" ] || [ -n "$(json_field dispatch "$tools_line")" ] ||
  tools_note="; Codex listed no dispatch tool to the model"

if [ "$source" = checkout ]; then
  row C0 "$want0" "the plugin was built from the checkout (OUTSIDE_CODEX_ENVOY_SOURCE=checkout), a development run: no release's provenance is read" UNKNOWN
elif [ -n "$c0_wrong" ]; then
  row C0 "$want0" "$c0_wrong${c0_unread:+; $c0_unread}${c0_read:+; read: $c0_read}" FAIL
elif [ -n "$c0_unread" ]; then
  row C0 "$want0" "$c0_unread${c0_read:+; read: $c0_read}" UNKNOWN
else
  row C0 "$want0" "$c0_read" PASS
fi

if [ -z "$session" ]; then
  row C1 "$want1" "Codex filed no session record $main_record_ended ($main_end)$tools_note" UNKNOWN
elif [ -n "$listed" ]; then
  row C1 "$want1" "session $session listed at $listener" PASS
elif [ -z "$list_read" ]; then
  row C1 "$want1" "session $session: the session list was not read: ${list_answer:0:200}" UNKNOWN
elif [ -n "$listing_ran_out" ]; then
  row C1 "$want1" "session $session was not on $listener's session list $list_seconds s after Codex recorded it, while Codex ran" FAIL
else
  row C1 "$want1" "session $session was not listed before $main_end" UNKNOWN
fi

whoami_reading() {
  local owner project_read session_read elsewhere wrong=''
  owner=$(json_field owner "$1")
  project_read=$(json_field project "$1")
  session_read=$(json_field session "$1")
  elsewhere=$(json_field elsewhere "$1")
  [ "$owner" = "$person_lower" ] || wrong="owner ${owner:-none}"
  [ "$project_read" = "$project" ] || wrong="${wrong:+$wrong, }project ${project_read:-none}"
  [ -z "$2" ] || [ "$session_read" = "$2" ] || wrong="${wrong:+$wrong, }session ${session_read:-none}, not $2"
  [ -z "$elsewhere" ] || wrong="${wrong:+$wrong, }the credential names session $elsewhere"
  printf '%s' "$wrong"
}

whoami=$(logged main whoami)
main_whoami=''
if [ -z "$session" ]; then
  row C2 "$want2" "not run: Codex filed no session record ($main_end)" UNKNOWN
elif [ -z "$whoami" ]; then
  row C2 "$want2" "the model's dispatch whoami call got no output ($main_end)$tools_note" UNKNOWN
else
  wrong=$(whoami_reading "$whoami" "$session")
  whoami_exit=$(json_field exit "$whoami")
  if [ "$whoami_exit" != 0 ]; then
    case $(json_field detail "$whoami") in
      *'dispatch config: '*) row C2 "$want2" "the plugin's dispatch refused its configuration (exit $whoami_exit): $(json_field detail "$whoami")" FAIL ;;
      *) row C2 "$want2" "dispatch whoami through the tool exited $whoami_exit: $(json_field detail "$whoami")" UNKNOWN ;;
    esac
  elif [ -n "$wrong" ]; then
    row C2 "$want2" "dispatch whoami through the tool named $wrong" FAIL
  else
    main_whoami=yes
    reading="session $session, owner $person_lower, project $project"
    inside_line=$(logged inside whoami)
    if [ -z "$inside" ]; then
      row C2 "$want2" "$reading; OUTSIDE_INSIDE_DISPATCH_URL is unset, so the control at the inside origin did not run" UNKNOWN
    elif [ -z "$inside_line" ]; then
      row C2 "$want2" "$reading; the control's whoami at $inside got no output (${inside_end:-not run})" UNKNOWN
    else
      inside_exit=$(json_field exit "$inside_line")
      case $inside_exit in
        [1-9] | [1-9][0-9] | [1-9][0-9][0-9])
          row C2 "$want2" "$reading; at $inside the tool's dispatch whoami refused (exit $inside_exit): $(json_field detail "$inside_line")" PASS
          ;;
        0)
          if [ -z "$(whoami_reading "$inside_line" '')" ]; then
            row C2 "$want2" "$reading; at $inside the tool answered the same, so this reading does not tell the edge from the inside origin" UNKNOWN
          else
            row C2 "$want2" "$reading; at $inside the tool answered (exit 0, owner $(json_field owner "$inside_line"), project $(json_field project "$inside_line")), which is no refusal" UNKNOWN
          fi
          ;;
        *) row C2 "$want2" "$reading; at $inside the tool's call ended with no exit of the command (exit ${inside_exit:-unread}: a timeout, a cancel or a kill), which is no refusal: $(json_field detail "$inside_line")" UNKNOWN ;;
      esac
    fi
  fi
fi

comment=$(logged main comment)
if [ -n "$issue_problem" ]; then
  row C3 "$want3" "$issue_problem" UNKNOWN
elif [ -z "$comment" ]; then
  row C3 "$want3" "the model's dispatch comment call on $issue got no output ($main_end)$tools_note" UNKNOWN
elif [ "$(json_field exit "$comment")" = 1 ]; then
  row C3 "$want3" "Dispatch refused dispatch comment on $issue through the tool (exit 1)" FAIL
elif [ "$(json_field exit "$comment")" != 0 ]; then
  row C3 "$want3" "dispatch comment on $issue through the tool exited $(json_field exit "$comment")" UNKNOWN
else
  read_back=$(probe comment-find "$issue" "$comment_text")
  kind=$(json_field author_kind "$read_back")
  written_as=$(json_field author_id "$read_back")
  proven=$(json_field proven "$read_back")
  owner=$(json_field owner "$read_back")
  written_in=$(json_field project "$read_back")
  wrong=''
  [ "$kind" = session ] || wrong="author kind ${kind:-none}"
  [ -z "$session" ] || [ "$written_as" = "$session" ] || wrong="${wrong:+$wrong, }session ${written_as:-none}, not $session"
  [ "$proven" = true ] || wrong="${wrong:+$wrong, }not proven by its credential"
  { [ "$owner" != null ] && [ "$owner" = "$person_lower" ]; } || wrong="${wrong:+$wrong, }owner ${owner:-none}"
  [ "$written_in" = "$project" ] || wrong="${wrong:+$wrong, }project ${written_in:-none} (a token naming no project, as a broker that does not name a restricted member's trade mints, reads FAIL)"
  if [ -n "$(unknown_of "$read_back")" ] || [ "$(json_field status "$read_back")" != 200 ]; then
    row C3 "$want3" "dispatch comment exited 0; the probe's read of $issue's comments: ${read_back:0:200}" UNKNOWN
  elif [ "$(json_field found "$read_back")" != true ]; then
    row C3 "$want3" "dispatch comment exited 0, and no comment of $issue holds '$comment_text'" FAIL
  elif [ -n "$wrong" ]; then
    row C3 "$want3" "comment $(json_field id "$read_back") on $issue was written with $wrong" FAIL
  elif [ -z "$session" ]; then
    row C3 "$want3" "comment $(json_field id "$read_back") on $issue was written by $owner's session $written_as, and Codex filed no session record to hold it to" UNKNOWN
  else
    row C3 "$want3" "comment $(json_field id "$read_back") on $issue: by session $session, proven, owner $owner, project $written_in" PASS
  fi
fi

inbound=$(logged main inbound)
control=$(logged main control)
control_status=$(json_field status "$control_answer")
inbound_status=$(json_field status "$inbound_answer")
if [ -z "$listed" ]; then
  row C4 "$want4" "not run: the session was not listed at the edge (C1)" UNKNOWN
elif [ -n "$control" ]; then
  row C4 "$want4" "the message sent to $peer-foreign, a session of another project (answered ${control_status:-unread}), reached the Codex session's model" FAIL
elif [ -n "$(unknown_of "$inbound_answer")" ] || [ -z "$inbound_status" ] || [ "${inbound_status#5}" != "$inbound_status" ]; then
  row C4 "$want4" "the probe's send to $session got no answer it could read: ${inbound_answer:0:200}" UNKNOWN
elif [ "${inbound_status#2}" = "$inbound_status" ]; then
  row C4 "$want4" "the edge refused the probe's send to $session, a session of its own project ($inbound_status)" FAIL
elif [ -z "$inbound" ]; then
  if [ -n "$(logged main wait-ended)" ]; then
    row C4 "$want4" "the send to $session answered $inbound_status, and no model request held it after $wait_calls sleeps of $wait_seconds s" FAIL
  else
    row C4 "$want4" "the send to $session answered $inbound_status, and no model request held it before $main_end" UNKNOWN
  fi
elif [ "$control_status" != 404 ]; then
  row C4 "$want4" "the message reached the model; the control's send to $peer-foreign answered ${control_status:-no status}, not 404, so it is not the refusal the control reads: ${control_answer:0:200}" UNKNOWN
else
  inbound_at=$(json_field at "$inbound")
  case $inbound_at in '' | *[!0-9]*) inbound_at='' ;; esac
  if [ -z "$inbound_at" ]; then
    row C4 "$want4" "the message reached the model at a time the model's log does not give" UNKNOWN
  elif [ $((inbound_at / 1000 - inbound_sent_at)) -gt "$inbound_bound" ]; then
    row C4 "$want4" "the message reached the model $((inbound_at / 1000 - inbound_sent_at)) s after the send" FAIL
  else
    row C4 "$want4" "the message reached the model $((inbound_at / 1000 - inbound_sent_at)) s after the send, after $(json_field waits "$inbound") sleeps; the control's send to $peer-foreign answered 404 and never reached it" PASS
  fi
fi

send=$(logged main send)
received=$(cat "$work/receive.out" 2>/dev/null)
received_line=''
while IFS= read -r each; do
  case $each in *'"read":'*) received_line=$each ;; esac
done <<EOF
$received
EOF
if [ -z "$inbound" ]; then
  row C5 "$want5" "not run: the session never held the probe's message, after which the model sends" UNKNOWN
elif [ -n "$receiver_problem" ]; then
  row C5 "$want5" "$receiver_problem" UNKNOWN
elif [ -z "$main_sent" ]; then
  row C5 "$want5" "the model's envoy_send call got no output ($main_end)$tools_note" UNKNOWN
elif [ "$(json_field ok "$main_sent")" != true ]; then
  row C5 "$want5" "envoy_send answered an error: $(json_field detail "$main_sent")" FAIL
elif [ -z "$received_line" ] || [ "$(json_field read "$received_line")" = null ]; then
  row C5 "$want5" "envoy_send answered $(json_field detail "$main_sent"); the probe's session $receiver got no message holding it" FAIL
elif [ "$(json_field from "$received_line")" != "$session" ]; then
  row C5 "$want5" "the probe read the message from $(json_field from "$received_line"), not from the Codex session $session" FAIL
else
  read_at=$(json_field at "$received_line")
  send_at=$(json_field at "$send")
  case $read_at$send_at in '' | *[!0-9]*) read_at='' ;; esac
  from="the model's send"
  if [ -n "$read_at" ] && [ -n "$send_allowed_at" ] && [ $((send_allowed_at * 1000)) -gt "$send_at" ]; then
    send_at=$((send_allowed_at * 1000))
    from="the leg allowed the model's send at Codex's prompt"
  fi
  if [ -z "$read_at" ] || [ -z "$send_at" ]; then
    row C5 "$want5" "the probe read the message from $session, at times the logs do not give" UNKNOWN
  elif [ $(((read_at - send_at) / 1000)) -gt "$outbound_bound" ]; then
    row C5 "$want5" "the probe read the message $(((read_at - send_at) / 1000)) s after $from" FAIL
  else
    row C5 "$want5" "the probe's session $receiver read it from $session $(((read_at - send_at) / 1000)) s after $from" PASS
  fi
fi

refused=$(logged edge-refused whoami)
if [ -z "$main_whoami" ]; then
  row C6 "$want6" "not read: C2's whoami, with the edge listener there, did not name the session, the person and the project, so this one compares with nothing" UNKNOWN
elif [ -z "$refused_before" ] || [ -z "$refused_after" ]; then
  row C6 "$want6" "$refused_origin did not refuse a connection $([ -z "$refused_before" ] && printf 'before' || printf 'after') the run, so the run did not read a refused listener ($refused_end)" UNKNOWN
elif [ -z "$refused_session" ]; then
  row C6 "$want6" "Codex filed no session record for the run with the edge listener refused ($refused_end)" UNKNOWN
elif [ -z "$refused" ]; then
  row C6 "$want6" "the model's dispatch whoami call got no output with the edge listener refused ($refused_end)" UNKNOWN
else
  wrong=$(whoami_reading "$refused" "$refused_session")
  if [ "$(json_field exit "$refused")" != 0 ]; then
    row C6 "$want6" "with the edge listener refused, dispatch whoami through the tool exited $(json_field exit "$refused")" FAIL
  elif [ -n "$wrong" ]; then
    row C6 "$want6" "with the edge listener refused, dispatch whoami through the tool named $wrong" FAIL
  else
    row C6 "$want6" "session $refused_session, owner $person_lower, project $project, with ENVOY_URL at $refused_origin, which refused a connection before and after the run" PASS
  fi
fi

if [ ! -f "$entry" ]; then
  row C7 "$want7" "the installed plugin at $plugin_root has no dist/dispatch.js, the entry the install text logs in with" FAIL
elif [ "$terminal_exit" != 0 ]; then
  case $terminal_out in
    *'dispatch config: '*) row C7 "$want7" "bun $entry whoami, as session $terminal_session, refused its configuration (exit $terminal_exit): $(cell "${terminal_out:0:300}")" FAIL ;;
    *) row C7 "$want7" "bun $entry whoami, as session $terminal_session, exited $terminal_exit: $(cell "${terminal_out:0:300}")" UNKNOWN ;;
  esac
else
  case $terminal_out in
    *'Your credential names session '*)
      row C7 "$want7" "bun $entry whoami: the credential names another session than $terminal_session: $(cell "${terminal_out:0:300}")" FAIL
      ;;
    *" acts for $person_lower:"*"Its token names project $project."* | \
      *" acts for $person_lower:"*"may write project $project and no other"*)
      row C7 "$want7" "bun $entry whoami, as session $terminal_session: acts for $person_lower, its token names project $project" PASS
      ;;
    *) row C7 "$want7" "bun $entry whoami named another person or project: $(cell "${terminal_out:0:300}")" FAIL ;;
  esac
fi

finish

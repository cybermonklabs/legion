#!/usr/bin/env bash

set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DATABASE_URL=postgres://user@127.0.0.1:5433/<a database of this run's own> \
         [DISPATCH_DEFAULT_ASSIGNEE=alice] replace-blocks.sh
       (starts a Dispatch of its own with `bun run dispatch:local`, which truncates and reseeds
       that database, and stops it again; PLAYWRIGHT_BASE_URL and DISPATCH_E2E_PROCESSES are
       refused, since that command refuses them; DISPATCH_DEFAULT_ASSIGNEE names the person the
       project this run makes hands its unowned work to, and defaults to alice, whom that
       instance seeds and signs in)

       DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token \
         DISPATCH_DEFAULT_ASSIGNEE=<a person who has signed in there> [PROJECT=CORE] \
         replace-blocks.sh
       (the caller's own running server; DISPATCH_TOKEN_FILE=<file holding the bearer> in place of
       DISPATCH_TOKEN; with no PROJECT the run makes a project of its own, and the server refuses
       that create unless it names the person the project's unowned work lands on, since this
       bearer acts for none, so DISPATCH_DEFAULT_ASSIGNEE is required then and unread with a
       PROJECT)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

require_commands bun curl jq grep sed head mktemp date

script_dir="$(cd -- "$(dirname -- "$0")" && pwd)"
readonly script_dir
readonly repo_root="$script_dir/../../../.."
# shellcheck source-path=SCRIPTDIR source=../../../../scripts/e2e/lib/process-tree.sh
. "$repo_root/scripts/e2e/lib/process-tree.sh"
# shellcheck source-path=SCRIPTDIR source=../../../envoy/scripts/lib/pg-url.sh
. "$repo_root/packages/envoy/scripts/lib/pg-url.sh"
readonly cli_entry="$script_dir/../../../envoy-client/bin/dispatch.ts"

readonly instance_seconds=900

server_answer() {
  case "$1" in
    postgres://* | postgresql://*) pg_url_run "$1" psql_server_answer ;;
    *) psql_server_answer "$1" ;;
  esac
}

psql_server_answer() {
  env -u PGHOSTADDR PGCONNECT_TIMEOUT=10 \
    psql -XAtqw --dbname="$1" -c 'select current_database(), inet_server_port()' \
    </dev/null 2>/dev/null
}

scrubbed_server_answer() {
  (
    local name
    local -a inherited
    mapfile -t inherited < <(compgen -e)
    for name in "${inherited[@]}"; do
      [[ "$name" != PG* ]] || unset "$name"
    done
    server_answer "$1"
  )
}

read_answer() {
  [[ "$2" == *"|"* && "$2" != *$'\n'* ]] || unread_dsn "$1"
  answered_database="${2%|*}"
  answered_port="${2##*|}"
  [[ -n "$answered_database" && "$answered_port" =~ ^[0-9]*$ ]] || unread_dsn "$1"
}


unread_dsn() {
  printf '%s could not be read: psql, asking through it which database it reaches, got no answer this run can read. The dispatch:local command truncates and reseeds the database it is given, so this run refuses a connection string it cannot read. Give it as postgres://user@host:port/<database>, naming a database that exists.\n' \
    "$1" >&2
  usage
  exit 2
}

shared_database() {
  printf 'DATABASE_URL reaches a database named %s, as LEGION_TEST_PG_DSN does, on a server this run cannot prove is another one: the dispatch:local command truncates and reseeds the database it is given, and that one holds every other check of this pod. Make a database of this run'"'"'s own with createdb and name it in the path of DATABASE_URL.\n' \
    "$1" >&2
  usage
  exit 2
}

refuse_keyword_password() {
  local xtrace="" held=false value
  [[ $- != *x* ]] || { xtrace=1 && { set +x; } 2>/dev/null; }
  value="${!2}"
  case "$value" in
    postgres://* | postgresql://*) ;;
    *) [[ "${value,,}" =~ password[[:space:]]*= ]] && held=true ;;
  esac
  value=""
  [ -z "$xtrace" ] || set -x
  if [ "$held" = true ]; then
    printf '%s holds a password key, which psql would carry in its arguments, where every user of this machine can read it. Give the password in PGPASSWORD and leave it out of %s, or give %s as a postgres:// URL, whose password this run hands psql in PGPASSWORD.\n' \
      "$1" "$1" "$1" >&2
    usage
    exit 2
  fi
}

default_assignee="${DISPATCH_DEFAULT_ASSIGNEE:-}"

readonly database_url="${DATABASE_URL:-}"
if [[ -n "$database_url" ]]; then
  own_instance=1
  if [[ -n "${PLAYWRIGHT_BASE_URL:-}" || -n "${DISPATCH_E2E_PROCESSES:-}" ]]; then
    printf 'unset PLAYWRIGHT_BASE_URL and DISPATCH_E2E_PROCESSES: the dispatch:local command this run starts refuses to start with either of them set\n' >&2
    usage
    exit 2
  fi
  require_commands psql setsid ps tail
  shared_dsn="${LEGION_TEST_PG_DSN-}"
  shared_dsn="${shared_dsn#[\"\']}"
  shared_dsn="${shared_dsn%[\"\']}"
  refuse_keyword_password DATABASE_URL database_url
  [[ -z "$shared_dsn" ]] || refuse_keyword_password LEGION_TEST_PG_DSN shared_dsn
  answer="$(scrubbed_server_answer "$database_url")" || unread_dsn DATABASE_URL
  read_answer DATABASE_URL "$answer"
  readonly seeded_database="$answered_database"
  readonly seeded_port="$answered_port"
  if [[ -n "$shared_dsn" ]]; then
    answer="$(server_answer "$shared_dsn")" || unread_dsn LEGION_TEST_PG_DSN
    read_answer LEGION_TEST_PG_DSN "$answer"
    if [[ "$seeded_database" == "$answered_database" ]] &&
      [[ -z "$seeded_port" || -z "$answered_port" || "$seeded_port" == "$answered_port" ]]; then
      shared_database "$seeded_database"
    fi
  fi
  # shellcheck disable=SC2031 # the DISPATCH_URL `cli` exports is its own; this one is the caller's
  if [[ -n "${DISPATCH_URL:-}" ]]; then
    printf 'replace-blocks.sh: DATABASE_URL names the Dispatch to start, so the DISPATCH_URL in the environment is left alone.\n'
  fi
  mapfile -t inherited < <(compgen -e)
  for name in "${inherited[@]}"; do
    case "$name" in
      DISPATCH_* | ENVOY_* | NATS_* | PG*) unset "$name" ;;
    esac
  done
  token=e2e-token
  default_assignee="${default_assignee:-alice}"
else
  own_instance=0
  require_env DISPATCH_URL
  [[ -n "${PROJECT:-}" ]] || require_env DISPATCH_DEFAULT_ASSIGNEE
  read_bearer
  # shellcheck disable=SC2031 # the DISPATCH_URL `cli` exports is its own; this one is the caller's
  base="${DISPATCH_URL%/}"
fi
readonly own_instance
readonly default_assignee

session="replace-blocks-$(date +%s)-$$"
readonly session

work_dir
cli_env

instance_pid=""
instance_group=""
issue_key=""

stop_instance() {
  local waited=0
  [[ -n "$instance_pid" ]] || return 0
  if [[ -n "$instance_group" ]]; then
    kill -TERM -"$instance_group" 2>/dev/null || return 0
  else
    kill -TERM "$instance_pid" 2>/dev/null || return 0
  fi
  while ((waited < 60)); do
    instance_running || return 0
    sleep 0.5
    waited=$((waited + 1))
  done
  if [[ -n "$instance_group" ]]; then
    kill -KILL -"$instance_group" 2>/dev/null || true
  else
    kill -KILL "$instance_pid" 2>/dev/null || true
  fi
}

instance_running() {
  if [[ -n "$instance_group" ]]; then
    kill -0 -"$instance_group" 2>/dev/null
  else
    kill -0 "$instance_pid" 2>/dev/null
  fi
}

cleanup() {
  local code=$?
  if [[ -n "$issue_key" ]]; then
    cli issue-update --issue "$issue_key" --status "done" \
      --reason "The replace check closes the issue it wrote." \
      >"$work/cleanup" 2>&1 ||
      printf 'replace-blocks.sh: could not close %s: %s\n' "$issue_key" "$(<"$work/cleanup")" >&2
  fi
  stop_instance
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

instance_log_tail() {
  sed '/^Dispatch local instance is up\./,$d' "$work/instance.log" | tail -n 10
}

start_instance() {
  local deadline=$((SECONDS + instance_seconds)) own_group line
  printf 'replace-blocks.sh: starting a Dispatch of its own with bun run dispatch:local. It builds the dashboard, builds the server and seeds %s first, so this takes minutes.\n' \
    "$seeded_database"
  (cd "$repo_root" && DATABASE_URL="$database_url" exec setsid bun run dispatch:local) \
    >"$work/instance.log" 2>&1 </dev/null &
  instance_pid=$!
  own_group="$(proc_group $$)"
  instance_group=""
  while ((SECONDS < deadline)); do
    instance_group="$(proc_group "$instance_pid")"
    if [[ -z "$instance_group" || "$instance_group" != "$own_group" ]]; then
      break
    fi
    instance_group=""
    sleep 0.2
  done
  while :; do
    line="$(grep -m 1 -F '  Open (signed in as alice): ' "$work/instance.log" 2>/dev/null || true)"
    if [[ -n "$line" ]]; then
      base="${line#"  Open (signed in as alice): "}"
      base="${base%%/auth/_dev/signin*}"
      [[ "$base" == http*://* ]] ||
        fail setup "read the instance's base URL" "its signed-in line reads $line"
      printf 'replace-blocks.sh: the instance is up at %s.\n' "$base"
      return 0
    fi
    instance_running ||
      fail setup "the Dispatch this run started" \
        "it stopped while it started; the last lines of its log: $(instance_log_tail)"
    ((SECONDS < deadline)) ||
      fail setup "the Dispatch this run started" \
        "it printed no signed-in line in ${instance_seconds}s; the last lines of its log: $(instance_log_tail)"
    sleep 2
  done
}

if ((own_instance == 1)); then
  start_instance
fi
readonly base

version_of() {
  local status
  status="$(curl -sS -H "@$work/auth" -o "$work/body" -w '%{http_code}' \
    "$base/api/v1/issues/$issue_key/artifacts/spec/text" 2>"$work/curl")" ||
    fail "$1" "$2" "curl failed: $(<"$work/curl")"
  [[ "$status" == 200 ]] || fail "$1" "$2" "HTTP $status: $(head -c 400 "$work/body")"
  version="$(jq -er '.version' "$work/body")" ||
    fail "$1" "$2" "no version in: $(head -c 400 "$work/body")"
}

edit() {
  run "$1" "$2" doc-edit --issue "$issue_key" --artifact spec --ops-json "$3"
  cp "$work/out" "$4"
  pass "$1" "$2"
}

refused_edit() {
  cli doc-edit --issue "$issue_key" --artifact spec --ops-json "$3" >"$work/out" 2>&1 &&
    fail "$1" "$2" "the edit was accepted: $(<"$work/out")"
  grep -qF -- "$4" "$work/out" || fail "$1" "$2" "$(<"$work/out")"
  pass "$1" "$2"
}

unchanged() {
  version_of "$1" "$2"
  [[ "$version" == "$3" ]] || fail "$1" "$2" "the document stands at version $version, want $3"
  pass "$1" "$2"
}

blocks() {
  run "$1" "$2" doc-read --issue "$issue_key" --artifact spec --blocks
  cp "$work/out" "$work/blocks"
}

block() {
  local count body indent
  count="$(grep -cE -- "^ *($3)\$" "$work/blocks" || true)"
  [[ "$count" == 1 ]] ||
    fail "$1" "$2" "$count blocks read $3; the read-back is: $(<"$work/blocks")"
  line="$(grep -E -- "^ *($3)\$" "$work/blocks")"
  body="${line#"${line%%[![:space:]]*}"}"
  indent=$((${#line} - ${#body}))
  ((indent % 2 == 0)) || fail "$1" "$2" "the block is indented $indent spaces: $line"
  depth=$((indent / 2))
}

at_depth() {
  block "$1" "$2" "$4"
  [[ "$depth" == "$3" ]] || fail "$1" "$2" "it stands at depth $depth, want $3: $line"
  pass "$1" "$2"
}

written() {
  local got
  got="$(sed -n '/^Applied /,/^This edit did not carry the document.s token/p' "$3" | sed '1d;$d')"
  [[ "$got" == "$4" ]] ||
    fail "$1" "$2" "the answer reads $(printf '%q' "$got"), want $(printf '%q' "$4")"
  pass "$1" "$2"
}


printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

project="${PROJECT:-}"
if [[ -z "$project" ]]; then
  project="RB$(date -u +%H%M%S)$(printf '%02d' $(($$ % 100)))"
  run setup "create the project $project" project --key "$project" --name "Replace with blocks" \
    --default-assignee "$default_assignee"
  pass setup "created the project $project, whose unowned work lands on $default_assignee"
fi
readonly project

cat >"$work/spec.md" <<'SPEC'
The replace check's spec.

Replace the whole text of this paragraph.

## A heading that holds one line of text

| Step | Note |
| --- | --- |
| Parse | A cell that holds one paragraph. |

- An outer item.

  - An inner item.
SPEC

run setup "create the issue" issue --project "$project" --title "Replace writes the blocks its text names" \
  --spec-file "$work/spec.md" --force
[[ "$(<"$work/out")" =~ Created\ ([A-Z][A-Z0-9]*-[0-9]+): ]] ||
  fail setup "create the issue" "no issue key in: $(<"$work/out")"
issue_key="${BASH_REMATCH[1]}"
readonly issue_key
pass setup "created $issue_key in $project, with the spec the sections write on"


one_find="Replace the whole text of this paragraph."
one_with="$(printf 'Here is the plan:\n\n- parse the with\n- fit the blocks')"
readonly one_find one_with
edit one "a list written over a paragraph's whole text" \
  "$(jq -cn --arg f "$one_find" --arg w "$one_with" '[{op: "replace", find: $f, with: $w}]')" \
  "$work/edit-one"
blocks one "read the blocks back"
at_depth one "the paragraph holds the first line of what the edit wrote" 0 \
  '[0-9a-f-]+ paragraph \(.+\): Here is the plan:'
at_depth one "a bullet_list stands where the paragraph's other text was written" 0 \
  '[0-9a-f-]+ bullet_list \(.+\): - parse the with - fit the blocks'
at_depth one "the list holds its first item" 1 '[0-9a-f-]+ paragraph \(.+\): parse the with'
at_depth one "the list holds its second item" 1 '[0-9a-f-]+ paragraph \(.+\): fit the blocks'
grep -qF -- "$one_find" "$work/blocks" &&
  fail one "the matched text is gone" "$(<"$work/blocks")"
pass one "the text the replace matched is gone from the document"


two_find="An inner item."
two_with="$(printf 'An inner item.\n- a point inside the item')"
readonly two_find two_with
edit two "a list written over the text of a nested list item" \
  "$(jq -cn --arg f "$two_find" --arg w "$two_with" '[{op: "replace", find: $f, with: $w}]')" \
  "$work/edit-two"
blocks two "read the blocks back"
at_depth two "the list the item stands in holds the item and what was written in it" 1 \
  '[0-9a-f-]+ bullet_list \(.+\): - An inner item. - a point inside the item'
block two "the inner item's own text" '[0-9a-f-]+ paragraph \(.+\): An inner item.'
item_depth="$depth"
readonly item_depth
pass two "the inner item's own text stands at depth $item_depth"
block two "the list the edit wrote" '[0-9a-f-]+ bullet_list \(.+\): - a point inside the item'
[[ "$depth" == "$item_depth" ]] ||
  fail two "the list stands inside the inner item" \
    "the list stands at depth $depth and the item's own text at $item_depth"
pass two "the list stands inside the inner item, beside the item's own text at depth $depth"
at_depth two "the list the edit wrote holds its item" $((item_depth + 1)) \
  '[0-9a-f-]+ paragraph \(.+\): a point inside the item'


version_of three "read the version the refusals must leave"
held="$version"
readonly held

refused_edit three "a list written over a heading's text is refused" \
  "$(jq -cn --arg f "A heading that holds one line of text" \
    --arg w "$(printf 'A heading the check rewrites\n\n- a point under the heading')" \
    '[{op: "replace", find: $f, with: $w}]')" \
  "the match is in a heading, which holds one line of text and no block of its own"
unchanged three "the heading refusal left the document at version $held" "$held"

refused_edit three "a list written over a table cell's text is refused" \
  "$(jq -cn --arg f "A cell that holds one paragraph." \
    --arg w "$(printf 'A cell the check rewrites\n\n- a point in the cell')" \
    '[{op: "replace", find: $f, with: $w}]')" \
  "the match is in a table cell, which holds one paragraph of text"
unchanged three "the table cell refusal left the document at version $held" "$held"

refused_edit three "a with opening with the matched item's own marker is refused" \
  "$(jq -cn --arg f "An outer item." \
    --arg w "$(printf -- '- the outer item rewritten\n- a point beside it')" \
    '[{op: "replace", find: $f, with: $w}]')" \
  "with begins with a marker of the same kind as the matched block's own"
unchanged three "the repeated marker refusal left the document at version $held" "$held"


written four "the first edit answered with the paragraph and the list it wrote" \
  "$work/edit-one" "$one_with"
written four "the second edit answered with the list it wrote the item into" \
  "$work/edit-two" "$(printf -- '- An outer item.\n\n  - An inner item.\n    - a point inside the item')"

version_of four "read the version the run's edits left"
[[ "$version" == 3 ]] ||
  fail four "the run wrote two versions of the document" \
    "the document stands at version $version; the spec's upload and the run's two edits make 3"
pass four "the document stands at version 3: its upload and the two edits the run applied"

#!/usr/bin/env bash
# Drives the warning `dispatch artifact` prints when Dispatch stores a Markdown `--path` file in
# another spelling (INFRA-4345 R16), end to end against a running server, as an agent sees it. It
# writes the nine-line file of R16's report - a heading, a list numbered 1., 1., 1. whose first
# item runs over two lines, and a paragraph that runs over two lines, which Dispatch stores as 7
# lines - and runs four steps in order: the dry run of its upload; the upload, under a new name;
# `dispatch doc-read` of the stored document; and the upload of the 7 stored lines as a file under
# another name.
#
# By default it asserts that the dry run exits 0, stores nothing, and prints on stderr the one
# warning line that names the file, line 3 as the first line that differs, 9 lines and 7 lines,
# and says that a line number taken from the file can name another line of the stored document;
# that the upload exits 0 with the same stderr; that `doc-read` prints the 7 stored lines; and
# that the last upload exits 0 with nothing on stderr.
#
# With CONTROL=1 it runs the same four steps whatever each answers, prints each step's exit code
# and stderr, and asserts that each step exits 0, that the upload made the document, which
# `doc-read` prints, and that no step printed a warning: what a `dispatch` command from before
# R16 does (CLI_ENTRY of a checkout at 1eac9b9e, or at a branch's merge base). Run with this
# checkout's command it fails on the warning, which shows that the control mode can fail.
#
# Inputs: DISPATCH_URL (the server), DISPATCH_TOKEN or DISPATCH_TOKEN_FILE (an agent bearer, read
# here and never printed), DISPATCH_DEFAULT_ASSIGNEE (a person who has signed in to that server),
# CLI_ENTRY (the `dispatch` entry the steps run; default this checkout's
# packages/envoy-client/bin/dispatch.ts) and CONTROL (1 for the control mode; default unset). The
# bearer acts for no person, so the project it creates names DISPATCH_DEFAULT_ASSIGNEE. It makes
# its own project (SPELLWARN, taken as it stands where the server already holds it) and one issue
# in that project, holding the documents the steps upload; it closes that issue and removes its
# work directory on exit, also when an assertion fails. Nothing it writes is read by a second run,
# so it may be run again at once.
# Each passing assertion prints `PASS: <section> <what>` on stderr; the first failing one prints
# `FAIL: <section> <what>: <observed>` there and the script exits 1. Every diagnostic goes to
# stderr: the one line a run writes on stdout is its last, `all <n> assertions passed`, written
# only by a run that reached the end.
#
# Every check is `cmd || fail …`, never part of an `&&` list: under `set -e` a failing command
# anywhere but last in such a list does not stop the script.

# shellcheck disable=SC2016 # the single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token DISPATCH_DEFAULT_ASSIGNEE=alice \
         [CLI_ENTRY=<checkout>/packages/envoy-client/bin/dispatch.ts] [CONTROL=1] file-spelling-warning.sh
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN;
       DISPATCH_DEFAULT_ASSIGNEE names a person who has signed in to that server)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL DISPATCH_DEFAULT_ASSIGNEE
require_commands bun curl jq
read_bearer
# No child process inherits the bearer from here: read_bearer has unset it from the environment,
# curl reads it from a header file, and the CLI gets it in an environment this script builds.

readonly base="${DISPATCH_URL%/}"
# This driver's own project, so it needs no existing one; a server that already holds it keeps it.
readonly project="SPELLWARN"
script_dir="$(cd -- "$(dirname -- "$0")" && pwd)"
readonly script_dir
readonly cli_entry="${CLI_ENTRY:-$script_dir/../../../envoy-client/bin/dispatch.ts}"
[[ -f "$cli_entry" ]] || {
  printf 'file-spelling-warning.sh: CLI_ENTRY %s is no file\n' "$cli_entry" >&2
  exit 2
}
readonly control="${CONTROL:-}"
case "$control" in
  "" | 1) ;;
  *)
    printf 'file-spelling-warning.sh: CONTROL is 1 or unset, not %s\n' "$control" >&2
    exit 2
    ;;
esac
bun_bin="$(command -v bun)"
readonly bun_bin
readonly saved_path="$PATH"
readonly saved_tmpdir="${TMPDIR:-}"
session="file-spelling-warning-$(date +%s)-$$"
readonly session

umask 077
work="$(mktemp -d)"
readonly work
mkdir "$work/home" "$work/state"
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

key=""
closed=0
# How many assertions have passed: the number the last line reports.
count=0
cleanup() {
  local code=$?
  if [[ -n "$key" && "$closed" == 0 ]]; then
    cli issue-update --issue "$key" --status "done" \
      --reason "file-spelling-warning.sh stopped before its last check; closing the issue it wrote." \
      >"$work/cleanup" 2>&1 ||
      printf 'file-spelling-warning.sh: could not close %s: %s\n' "$key" "$(<"$work/cleanup")" >&2
  fi
  rm -rf -- "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

pass() {
  count=$((count + 1))
  printf 'PASS: %s %s\n' "$1" "$2" >&2
}
fail() {
  printf 'FAIL: %s %s: %s\n' "$1" "$2" "$3" >&2
  exit 1
}

# The real `dispatch` CLI as an agent session runs it, in an environment holding only what this
# driver names: nothing a calling shell exported (its Dispatch URL, token file or Envoy config)
# reaches it.
cli() {
  (
    set +x
    local name
    local -a exported
    mapfile -t exported < <(compgen -e)
    for name in "${exported[@]}"; do
      unset "$name" 2>/dev/null || true
    done
    export PATH="$saved_path" HOME="$work/home" DISPATCH_STATE_DIR="$work/state"
    if [[ -n "$saved_tmpdir" ]]; then
      export TMPDIR="$saved_tmpdir"
    fi
    export DISPATCH_HOST=omp DISPATCH_SESSION_ID="$session" DISPATCH_URL="$base"
    export DISPATCH_TOKEN="$token"
    exec "$bun_bin" "$cli_entry" "$@"
  )
}

# run SECTION WHAT ARGS...: runs the CLI with ARGS, its output in $work/out; a non-zero exit fails.
run() {
  local section="$1" what="$2"
  shift 2
  cli "$@" >"$work/out" 2>&1 || fail "$section" "$what" "dispatch $1 exited $?: $(<"$work/out")"
}

# step NAME ARGS...: runs the CLI with ARGS whatever it answers: its stdout in $work/NAME.out, its
# stderr in $work/NAME.err and its exit code in $work/NAME.code. The control mode prints the exit
# code and the stderr of each step.
step() {
  local name="$1" code=0
  shift
  cli "$@" >"$work/$name.out" 2>"$work/$name.err" || code=$?
  printf '%s\n' "$code" >"$work/$name.code"
  if [[ "$control" == 1 ]]; then
    printf 'STEP %s: dispatch %s exited %s; stderr: %s\n' "$name" "$1" "$code" \
      "$(<"$work/$name.err")" >&2
  fi
}

# send METHOD PATH [JSON]: sends METHOD PATH with the bearer in $work/auth. The answer's body goes
# to $work/body and its HTTP status to $status.
send() {
  local -a data=()
  [[ $# -lt 3 ]] || data=(-H 'Content-Type: application/json' --data-binary "$3")
  status="$(curl -sS -X "$1" -o "$work/body" -w '%{http_code}' -H "@$work/auth" "${data[@]}" \
    "$base$2" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
}

# get PATH: send GET PATH.
get() { send GET "$1"; }
body() { head -c 600 "$work/body"; }

# Setup: this driver's project, which a server that already holds it keeps, and one issue in it.
# The bearer acts for nobody, so the create names the person the project's unowned work lands on.
send POST "/api/v1/projects" "$(jq -cn --arg k "$project" --arg s "$session" \
  --arg a "$DISPATCH_DEFAULT_ASSIGNEE" \
  '{key: $k, name: "Files stored in another spelling", default_assignee: $a, actor: {kind: "session", id: $s}}')"
case "$status" in
  201 | 409) ;;
  *) fail setup "create the project $project" "HTTP $status: $(body)" ;;
esac
printf 'A Markdown file Dispatch stores in another spelling is uploaded with a warning.\n' \
  >"$work/spec.md"
run setup "create the issue" issue --project "$project" \
  --title "Upload a file Dispatch stores in another spelling" --spec-file "$work/spec.md" --force
[[ "$(<"$work/out")" =~ Created\ ([A-Z][A-Z0-9]*-[0-9]+): ]] ||
  fail setup "create the issue" "no issue key in: $(<"$work/out")"
key="${BASH_REMATCH[1]}"
printf 'file-spelling-warning.sh: writing in %s of %s with %s%s\n' "$key" "$project" "$cli_entry" \
  "${control:+ (CONTROL=1)}" >&2

# The file of R16's report: 9 lines, which Dispatch stores as the 7 lines of `stored`.
readonly nine="$work/nine.md"
printf '%s' '# Notes

1. The first item, which
   runs over two lines.
1. The second item.
1. The third item.

A paragraph that runs
over two lines.
' >"$nine"
readonly stored='# Notes

1. The first item, which runs over two lines.
2. The second item.
3. The third item.

A paragraph that runs over two lines.'
# The warning's fixed parts: what it names before the first difference, and what it says after.
readonly warned="dispatch: warning: Dispatch stores $nine under another spelling: line 3 "
readonly counted="The file has 9 lines and the stored text 7; a line number taken from the file can name another line of the stored document."

# The four steps. The dry run's store is read before the upload, so "stores nothing" is its own.
step dry artifact --issue "$key" --name nine.md --path "$nine" --dry-run
get "/api/v1/issues/$key/artifacts/nine-md"
dry_status="$status"
step upload artifact --issue "$key" --name nine.md --path "$nine"
step read doc-read --issue "$key" --artifact nine-md
get "/api/v1/issues/$key/artifacts/nine-md/text"
text_status="$status"
stored_text=""
if [[ "$text_status" == 200 ]]; then
  stored_text="$(jq -r '.markdown' "$work/body")"
fi
printf '%s\n' "$stored_text" >"$work/seven.md"
step seven artifact --issue "$key" --name seven.md --path "$work/seven.md"

code() { printf '%s' "$(<"$work/$1.code")"; }
# warning STEP: whether STEP printed a `dispatch: warning:` line on stderr.
warning() { grep -q '^dispatch: warning:' "$work/$1.err"; }
# read_holds_stored: whether `doc-read` printed the 7 stored lines first, as the document's text.
read_holds_stored() { [[ "$(head -n 7 "$work/read.out")" == "$stored" ]]; }

if [[ "$control" == 1 ]]; then
  for name in dry upload read seven; do
    [[ "$(code "$name")" == 0 ]] ||
      fail "$name" "the step exits 0" "exit $(code "$name"): $(<"$work/$name.err")"
    pass "$name" "the step exits 0"
  done
  [[ "$text_status" == 200 ]] ||
    fail upload "the upload made nine-md" "HTTP $text_status reading its text: $(body)"
  read_holds_stored || fail read "doc-read prints the stored document" "$(<"$work/read.out")"
  pass read "the upload made nine-md, and doc-read prints its 7 stored lines"
  for name in dry upload read seven; do
    if warning "$name"; then
      fail "$name" "the step prints no warning" "$(<"$work/$name.err")"
    fi
  done
  pass all "no step printed a warning"
else
  # 1: the dry run exits 0, prints the warning alone on stderr, and stores nothing.
  [[ "$(code dry)" == 0 ]] || fail 1 "the dry run exits 0" "exit $(code dry): $(<"$work/dry.err")"
  dry_err="$(<"$work/dry.err")"
  [[ "$dry_err" == "$warned"* && "$dry_err" == *" $counted" && "$dry_err" != *$'\n'* ]] ||
    fail 1 "the dry run prints the one warning line naming line 3, 9 lines and 7 lines" \
      "stderr: $dry_err"
  [[ "$dry_status" == 404 ]] ||
    fail 1 "the dry run stores nothing" "HTTP $dry_status reading nine-md after it: $(body)"
  pass 1 "the dry run exits 0, stores nothing, and warns: $dry_err"

  # 2: the upload exits 0 with the same stderr, and is made.
  [[ "$(code upload)" == 0 ]] ||
    fail 2 "the upload exits 0" "exit $(code upload): $(<"$work/upload.err")"
  [[ "$(<"$work/upload.err")" == "$dry_err" ]] ||
    fail 2 "the upload prints the dry run's warning" "stderr: $(<"$work/upload.err")"
  grep -qF 'Uploaded nine.md as version 1' "$work/upload.out" ||
    fail 2 "the upload reports version 1" "$(<"$work/upload.out")"
  pass 2 "the upload exits 0, prints the same warning, and is made"

  # 3: doc-read prints the 7 stored lines.
  [[ "$(code read)" == 0 ]] || fail 3 "doc-read exits 0" "exit $(code read): $(<"$work/read.err")"
  [[ "$stored_text" == "$stored" ]] ||
    fail 3 "Dispatch stores the 7 lines" "HTTP $text_status, text: $stored_text"
  read_holds_stored || fail 3 "doc-read prints the 7 stored lines" "$(<"$work/read.out")"
  pass 3 "doc-read prints the 7 stored lines"

  # 4: the 7 stored lines, uploaded as a file, go up with nothing on stderr.
  [[ "$(code seven)" == 0 ]] ||
    fail 4 "the upload of the stored lines exits 0" "exit $(code seven): $(<"$work/seven.err")"
  [[ ! -s "$work/seven.err" ]] ||
    fail 4 "the upload of the stored lines prints nothing on stderr" "$(<"$work/seven.err")"
  pass 4 "the upload of the 7 stored lines exits 0 with nothing on stderr"
fi

run close "close $key" issue-update --issue "$key" --status "done" \
  --reason "file-spelling-warning.sh passed every check against this issue."
closed=1
printf 'file-spelling-warning.sh: %s is done\n' "$key" >&2

printf 'all %d assertions passed\n' "$count"

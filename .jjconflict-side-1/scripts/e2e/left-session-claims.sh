#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
base_commit=''
base_given=false
while [ $# -gt 0 ]; do
  case "$1" in
    --base-commit)
      if [ $# -lt 2 ]; then
        echo "FAIL setup: --base-commit takes the commit the negative control's tree is taken from" >&2
        exit 2
      fi
      base_commit=$2
      base_given=true
      shift 2
      ;;
    --base-commit=*)
      base_commit=${1#--base-commit=}
      base_given=true
      shift
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --base-commit <rev> alone" >&2
      exit 2
      ;;
  esac
done
if [ "$base_given" = true ] && [ -z "$base_commit" ]; then
  echo "FAIL setup: --base-commit was given an empty commit; it takes the commit the negative control's tree is taken from" >&2
  exit 2
fi
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

test_name=TestLeftSessionClaimsLive
driver_file=packages/daemon/internal/daemon/left_session_claims_live_test.go

base_failures=(
  'a-fresh-session-releases-the-left-session released'
  'a-persons-claim-stays-with-its-reason claim-left'
)

base_work=''
base_evidence=''

control_cleanup() {
  local status=$?
  [ -z "$base_work" ] || rm -rf "$base_work"
  run_verdict "$status" \
    "left session claims negative control: PASS in $((SECONDS - started))s (evidence: $base_evidence)" \
    "left session claims negative control: FAIL at $check after $((SECONDS - started))s (evidence: $base_evidence)"
}

negative_control() {
  local base_sha status expected step assertion line detail tool db_host
  started=$SECONDS
  base_evidence=${LEFT_SESSION_CLAIMS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-left-session-claims-base-evidence.XXXXXXXX")}
  mkdir -p "$base_evidence"
  trap control_cleanup EXIT
  transcript_to "$base_evidence/negative-control.log"

  begin base-tree
  [ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
    refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the daemon migrates and runs on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
  for tool in git tar bun python3; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  unset PGHOSTADDR PGSERVICE PGSERVICEFILE
  require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops a database there" ||
    refuse "$db_host"
  base_sha=$(git -C "$root" rev-parse --verify "$base_commit^{commit}" 2>/dev/null) ||
    refuse "--base-commit '$base_commit' names no commit of this repository"
  base_work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-left-session-claims-base.XXXXXXXX")
  git -C "$root" archive "$base_sha" | tar -x -C "$base_work" ||
    fail "could not take the tree of $base_sha"
  cp "$root/$driver_file" "$base_work/$driver_file" ||
    fail "could not lay $driver_file over the tree of $base_sha"
  (cd "$base_work" && bun install --frozen-lockfile --ignore-scripts) >"$base_evidence/bun-install.log" 2>&1 ||
    fail "bun install in the tree of $base_sha failed; see $base_evidence/bun-install.log"
  note "the tree of $base_sha in $base_work, with this checkout's $driver_file laid over it and node_modules of its own"
  pass

  rm -f "$base_evidence/proof.log"
  set +e
  (
    set -e
    root=$base_work
    require_dispatch_cli
    live_daemon_proof "left session claims at ${base_sha:0:12}" left-session-claims-base "$test_name" "$base_evidence"
  )
  status=$?
  set -e
  if [ "$status" -eq 2 ]; then
    check=base-run
    exit 2
  fi

  begin negative-control
  [ "$status" -ne 0 ] || fail "the run over $base_sha passed every step, so this proof tells it from this checkout in nothing"
  grep -q '^== a-persons-claim-stays-with-its-reason$' "$base_evidence/proof.log" 2>/dev/null ||
    fail "the run over $base_sha reached no last step: it failed before its proof; see $base_evidence/transcript.log"
  for expected in "${base_failures[@]}"; do
    step=${expected% *}
    assertion=${expected#* }
    line=$(grep -m1 -E "^FAIL $step at " "$base_evidence/proof.log") ||
      fail "$step passed over $base_sha; it was to fail at $assertion"
    case "$line" in
      "FAIL $step at $assertion ("*) ;;
      *) fail "$step failed over $base_sha elsewhere than at $assertion: $line" ;;
    esac
    detail=$(awk -v step="$step" -v said=": $assertion: " '
      $0 == "== " step { inside = 1; next }
      inside && index($0, "FAIL " step " at ") == 1 { exit }
      inside && $0 ~ /left_session_claims_live_test\.go:[0-9]+: / && index($0, said) { print; exit }
    ' "$base_evidence/proof.log")
    note "$line"
    note "  ${detail#"${detail%%[![:space:]]*}"}"
  done
  line=$(grep -m1 -E "^(ok|FAIL) a-move-releases-its-trees-claim " "$base_evidence/proof.log") ||
    line="no outcome for a-move-releases-its-trees-claim"
  note "as it came: $line"
  pass
  run_end
}

if [ -z "$base_commit" ]; then
  require_dispatch_cli
  live_daemon_proof 'left session claims' left-session-claims "$test_name" \
    "${LEFT_SESSION_CLAIMS_EVIDENCE_DIR:-}"
else
  negative_control
fi

#!/usr/bin/env bash
# Shared fixtures for the scanner's rules, deployment term list and audited upstream files.
# Tee each harness's output to a log that finish_self_log scans for leaks.
#
# Each case builds a miniature git repository under that directory and symlinks the real script
# into it, so the script under test is the file CI runs: it resolves its root from its own path,
# which the symlink puts at the fixture root. The names it hunts are assembled from pieces below,
# so neither this file nor a harness holds one and the check scans them like any other file.
#
# Not executable: a harness sources it after its own `set -euo pipefail` and `set +x`.
# shellcheck disable=SC2034 # the pieces, terms and paths below are the harnesses' to read

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-private-names.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# Every case's stdout (echoed "case:" lines and `check`'s PASS/FAIL lines) is the harness's own
# output — the log of its Bazel target, which the ci job prints — so it is also teed to self_log,
# which finish_self_log, the last case of each harness, scans with the guard itself: a future case
# that prints an assembled form or a placeholder term turns red there, in the suite, before it ever
# reaches a real job log. `exec 3>&1 4>&2` keeps the real terminal fds reachable so the redirection
# can be undone before reading the file: a process substitution's write end must close (and its
# process be waited on) before its output is guaranteed to be flushed to disk.
self_log="$work/suite-output.log"
exec 3>&1 4>&2
exec > >(tee "$self_log") 2>&1
tee_pid=$!

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

command -v git > /dev/null || { echo "  FAIL: git is required" >&2; exit 1; }

repo="agent""-c"
repo_snake="agent""_c"
repo_joined="agent""c"
repo_spaced="agent"" c"
repo_en_dash="agent""–c"
repo_nonbreaking_hyphen="agent""‑c"
repo_percent_hyphen="agent""%2Dc"
nbsp=$'\xc2\xa0'
en_dash=$'\xe2\x80\x93'
key="AGENT""C"
company="traj""ectory"
company_proper="T""rajectory"
labs="labs"
internal="internal"
private_host_suffix="private.example"
example_host_suffix="example"
vendored_nats="packages/claude-envoy/dist/envoy-channel.js"
tailnet_suffix="ts.net"
tailnet_label="realtailnet"

# The term list every case runs the guard under, unless a case sets its own: placeholder terms
# standing in for the deployment's own list (PRIVATE_NAME_TERMS, an Actions secret), on a pull
# request's event. One holds regex characters, to show a term is a fixed string, and one a "/",
# standing in for an owner/repository form. Whatever list or event the job's own environment
# holds is replaced, never read: no test leg of ci.yaml holds the deployment's list.
planted="zephyr-orchard"
planted_dotted="copper.kettle"
planted_owner="lanternfish/harbor-map"
planted_terms=$(printf '%s\n' "$planted" "$planted_dotted" "$planted_owner")
export GITHUB_EVENT_NAME=pull_request
export PRIVATE_NAME_TERMS=$planted_terms

names_planted() {
  local term
  for term in "$planted" "$planted_dotted" "$planted_owner" "${planted_owner%%/*}" "${planted_owner#*/}"; do
    if grep -q -i -F -- "$term" <<< "$1"; then
      echo true
      return
    fi
  done
  echo false
}

fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/docs"
  ln -s "$check_script" "$root/.github/scripts/check-private-names.sh"
  printf '# Notes\n\nNothing private here.\n' > "$root/docs/notes.md"
  git -C "$root" init -q
  git -C "$root" add docs/notes.md
  echo "$root"
}

run_check() {
  local root=$1
  shift
  set +e
  out=$(cd "$root" && .github/scripts/check-private-names.sh "$@" 2>&1)
  status=$?
  set -e
}

# run_check_as <event> <terms> <root> [path...]: run_check under that GITHUB_EVENT_NAME and
# PRIVATE_NAME_TERMS, where `-` leaves the variable unset (a run outside Actions, a job that maps
# no secret). With stdout_only=yes in its environment, `out` holds the script's stdout alone: the
# verdict a caller reads there, apart from the notice or warning on stderr.
run_check_as() {
  local event=$1 list=$2 root=$3
  shift 3
  set +e
  out=$(
    if [ "$event" = - ]; then unset GITHUB_EVENT_NAME; else export GITHUB_EVENT_NAME=$event; fi
    if [ "$list" = - ]; then unset PRIVATE_NAME_TERMS; else export PRIVATE_NAME_TERMS=$list; fi
    if [ "${stdout_only:-no}" = yes ]; then exec 2> /dev/null; else exec 2>&1; fi
    cd "$root" && .github/scripts/check-private-names.sh "$@"
  )
  status=$?
  set -e
}

# argv_grep <file> <log>: writes a grep for a case's PATH that appends to <log> each pattern it is
# handed on its command line (an -e or --regexp value, or the first operand when it has neither -e
# nor -f), never a file's path, then runs the grep that PATH named when argv_grep ran, with the
# same arguments. A call shaped as check-private-names.sh's search runs grep (-o and -Z) also
# appends one line, `<search grep -f>` when its patterns came from a file and `<search grep -e>`
# otherwise, so a case sees that the search itself reached this grep: the masking's own greps fill
# the log too. Both paths are written into the script as it is made, before the case puts it on
# PATH, so it never finds itself as the grep it runs.
argv_grep() {
  {
    printf '#!/usr/bin/env bash\nREAL_GREP=%q\nARGV_LOG=%q\n' "$(command -v grep)" "$2"
    cat <<'GREP'
skip=no explicit=no operand=no only=no null=no from=-e
for a in "$@"; do
  if [ "$skip" = pattern ]; then printf '%s\n' "$a" >> "$ARGV_LOG"; skip=no; continue; fi
  if [ "$skip" = yes ]; then skip=no; continue; fi
  case $a in
    -e | --regexp) skip=pattern; explicit=yes ;;
    --regexp=*) printf '%s\n' "${a#--regexp=}" >> "$ARGV_LOG"; explicit=yes ;;
    -f | --file) skip=yes; explicit=yes; from=-f ;;
    --file=*) explicit=yes; from=-f ;;
    -m | -A | -B | -C) skip=yes; explicit=yes ;;
    -o) only=yes ;;
    -Z) null=yes ;;
    -*) ;;
    *) if [ "$explicit" = no ] && [ "$operand" = no ]; then printf '%s\n' "$a" >> "$ARGV_LOG"; fi; operand=yes ;;
  esac
done
if [ "$only" = yes ] && [ "$null" = yes ]; then printf '<search grep %s>\n' "$from" >> "$ARGV_LOG"; fi
exec "$REAL_GREP" "$@"
GREP
  } > "$1"
  chmod +x "$1"
}

# failing_git <dir> <word>...: writes <dir>/git, a git that fails as a read that breaks does when
# its arguments hold every <word>, and otherwise runs the git that PATH named when this ran.
failing_git() {
  local dir=$1
  shift
  mkdir -p "$dir"
  {
    printf '#!/usr/bin/env bash\nREAL_GIT=%q\nWORDS=(' "$(command -v git)"
    printf ' %q' "$@"
    printf ' )\n'
    cat <<'GIT'
for word in "${WORDS[@]}"; do
  found=no
  for a in "$@"; do if [ "$a" = "$word" ]; then found=yes; fi; done
  [ "$found" = yes ] || exec "$REAL_GIT" "$@"
done
echo "fatal: the case refuses this read" >&2
exit 128
GIT
  } > "$dir/git"
  chmod +x "$dir/git"
}

finish_self_log() {
  local suite_status=0
  echo "case: the suite's own output never names a private thing"
  exec 1>&3 2>&4
  wait "$tee_pid" 2> /dev/null || true
  "$check_script" "$self_log" > /dev/null 2>&1 || suite_status=$?
  check "the suite's own PASS/FAIL log passes the guard, its placeholder terms included" \
    "$(is "$suite_status" 0)"
}

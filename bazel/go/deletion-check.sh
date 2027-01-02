#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
usage: bazel/go/deletion-check.sh [workspace_packages|vet_tags [rule.bzl]]

Checks that the repository rules which list the main repository's directories,
bazel/go/workspace_packages_repository.bzl and bazel/go/vet_tags_repository.bzl, survive deleting a
directory in the same Bazel server and across bazel shutdown, and replacing the directory with a
file in the same server (bazelbuild/bazel#30883, which Bazel 9.3.0 fixes). Run it after
changing .bazelversion.

With no argument it checks both rules; with a rule's name it checks that rule, or the given copy of
it. For each rule it copies the rule and .bazelversion into a scratch workspace with its own output
base, fetches the rule's repository, changes a directory three levels down, and fetches it again.
It checks vet_tags a second time as on a hosted CI runner, where the rule also watches whole trees.
Two copies of the rule must reproduce the Bazel error before the rule can pass: one without its
per-level watches, on the deletion, and one without its directory watches, on the replacement.

Exit status: 0 when each rule passes and each copy reproduces the error; 1 when a rule fails; 2 when
a check could not run; 3 when all checks run and pass except that a copy survives; 4 when a rule runs
again at a server start with nothing changed. BAZEL names the Bazel client (default: bazel), which
must honour .bazelversion.
EOF
  exit 2
}
(( $# <= 2 )) || usage
(( $# < 2 )) || [[ -n $2 ]] || usage
case ${1:-} in
  '') (( $# == 0 )) || usage; kinds=(workspace_packages vet_tags) ;;
  workspace_packages | vet_tags) kinds=("$1") ;;
  *) usage ;;
esac
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)

readonly gone=kept/deep/gone
kind=
label=
workspace=
output_base=
server_pid=

cannot_run() {
  echo "cannot run: ${label:+$label: }$*" >&2
  exit 2
}

bazel=$(type -P -- "${BAZEL:-bazel}") || cannot_run "no Bazel client ${BAZEL:-bazel}"
[[ $bazel == /* ]] || bazel=$PWD/$bazel
version=$(cat -- "$root/.bazelversion") || cannot_run "could not read .bazelversion"
scratch=$(mktemp -d) || cannot_run "could not create a scratch directory"
[[ $scratch == /* ]] || scratch=$PWD/$scratch
scratch=$(realpath -e -- "$scratch") || cannot_run "could not resolve the scratch directory"

run_bazel() {
  (cd "$workspace" && "$bazel" --ignore_all_rc_files --max_idle_secs=60 --output_base="$output_base" "$@")
}

stop_server() {
  run_bazel shutdown >/dev/null && [[ ! -e $output_base/server/server.pid.txt ]] || return 1
  server_pid=
}

shutdown() {
  stop_server || cannot_run "bazel shutdown did not stop the server for $output_base"
}

# shellcheck disable=SC2329 # the EXIT trap in run_case runs it
cleanup_server() {
  [[ -n $workspace && -d $output_base ]] || return 0
  stop_server && return 0
  echo "${label:+$label: }bazel shutdown did not stop the server for $output_base; trying once more" >&2
  shutdown
}

cleanup() {
  local pid_file
  for pid_file in "$scratch"/scenario.*/output_base/server/server.pid.txt; do
    if [[ -e $pid_file ]]; then
      echo "Bazel left a server PID file at $pid_file. Scratch directory kept at $scratch." >&2
      return
    fi
  done
  chmod -R u+w "$scratch" 2>/dev/null || true
  rm -rf -- "$scratch" || cannot_run "could not remove $scratch"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

change_gone() (
  local parent="${workspace:?}/${gone%/*}" name=${gone##*/}
  cd -P -- "$parent" && [[ $PWD == "$parent" ]] ||
    cannot_run "the fixture parent is not the directory at $parent"
  rm -rf -- "$name" || cannot_run "could not delete $gone"
  case $1 in
    restore)
      if ! { mkdir -p "$name/below" && : >"$name/BUILD.bazel" && : >"$name/below/BUILD.bazel"; }; then
        cannot_run "could not restore the fixture at $gone"
      fi
      if [[ $kind == vet_tags ]]; then
        if ! { echo 'package gone' >"$name/gone.go" && echo 'package below' >"$name/below/below.go"; }; then
          cannot_run "could not restore the fixture Go files at $gone"
        fi
      fi
      ;;
    replace) : >"$name" || cannot_run "could not create the replacement file at $gone" ;;
  esac
)

setup() {
  workspace=$2/workspace
  output_base=$2/output_base
  mkdir -p "$workspace/kept/deep/sibling" || cannot_run "could not create the fixture directories"
  cp -- "$root/.bazelversion" "$workspace/.bazelversion" || cannot_run "could not copy .bazelversion"
  cp -- "$1" "$workspace/${kind}_repository.bzl" || cannot_run "could not copy the fixture rule from $1"
  cat >"$workspace/MODULE.bazel" <<EOF || cannot_run "could not write MODULE.bazel"
${kind}_repository = use_repo_rule("//:${kind}_repository.bzl", "${kind}_repository")

${kind}_repository(name = "legion_${kind}")
EOF
  printf 'ignore_directories([\n])\n' >"$workspace/REPO.bazel" || cannot_run "could not write REPO.bazel"
  : >"$workspace/.bazelrc" || cannot_run "could not write the fixture's .bazelrc"
  if [[ $kind == vet_tags ]]; then
    if ! {
      mkdir -p "$workspace/bazel/go" &&
        cp -- "$root/go.work" "$workspace/go.work" &&
        cp -- "$root/bazel/go/go_build_tags.py" "$root/bazel/go/vet_tag_matrix.py" "$workspace/bazel/go/" &&
        printf 'module example.com/kept\n\ngo 1.21\n' >"$workspace/kept/go.mod" &&
        echo 'package sibling' >"$workspace/kept/deep/sibling/sibling.go" &&
        : >"$workspace/bazel/go/BUILD.bazel"
    }; then
      cannot_run "could not prepare the Go fixture"
    fi
  fi
  for dir in . kept kept/deep kept/deep/sibling; do
    : >"$workspace/$dir/BUILD.bazel" || cannot_run "could not write the fixture's $dir/BUILD.bazel"
  done
  change_gone restore || exit $?
}

check_server() {
  local pid
  pid=$(cat -- "$output_base/server/server.pid.txt") || cannot_run "could not read the Bazel server PID"
  [[ $pid =~ ^[1-9][0-9]*$ ]] || cannot_run "invalid Bazel server PID '$pid'"
  [[ -z $server_pid || $server_pid == "$pid" ]] ||
    cannot_run "Bazel restarted without a shutdown (PID $server_pid changed to $pid)"
  server_pid=$pid
}

fetch() {
  local log line
  log=$(mktemp "$scratch/fetch.XXXXXX") || cannot_run "could not create a Bazel log"
  if run_bazel build --nobuild --lockfile_mode=off --symlink_prefix=/ \
    "@legion_${kind}//:BUILD.bazel" >"$log" 2>&1; then
    check_server
    return 0
  fi
  while IFS= read -r line; do
    case "$line" in
      'ERROR: Inconsistent filesystem operations'*" $workspace/$gone is no longer an existing directory."* | \
        'ERROR: Inconsistent filesystem operations'*" $workspace/$gone/below is no longer an existing directory."*)
        printf '%s: %s\n' "$label" "$line" >&2
        check_server
        return 1
        ;;
    esac
  done <"$log"
  cat "$log" >&2
  cannot_run "the fetch $1 failed for another reason"
}

listed() {
  local file=$1 pattern status
  shift
  [[ -f $file && ! -L $file ]] || cannot_run "no regular output file at $file"
  for pattern; do
    status=0
    grep -qF -e "$pattern" -- "$file" || status=$?
    (( status <= 1 )) || cannot_run "could not read $file"
    (( status == 0 )) || return 1
  done
}

scenario() {
  local source=$1 mode=$2
  local dir release repo file parent child kept marker written current stage
  dir=$(mktemp -d "$scratch/scenario.XXXXXX") || cannot_run "could not create a scenario directory"
  setup "$source" "$dir"
  if [[ $mode == hosted ]]; then
    export RUNNER_ENVIRONMENT=github-hosted GITHUB_WORKFLOW_REF=cybermonklabs/legion/.github/workflows/ci.yaml@refs/heads/fixture
    # A tree watch that follows this cycle fails the first fetch.
    mkdir "$workspace/kept/deep/sibling/testdata" && ln -s .. "$workspace/kept/deep/sibling/testdata/cycle" ||
      cannot_run "could not create a symlink cycle in testdata"
    # A name with a newline must not hide the link below it.
    mkdir -p "$workspace/kept/deep/two"$'\n'"lines/testdata" && ln -s .. "$workspace/kept/deep/two"$'\n'"lines/testdata/cycle" ||
      cannot_run "could not create a symlink cycle below a name with a newline"
  else
    unset RUNNER_ENVIRONMENT GITHUB_WORKFLOW_REF
  fi
  if [[ $kind == workspace_packages && $mode == rule ]]; then
    mkdir -p "$workspace/kept/x.go" &&
      : >"$workspace/kept/x.go/directory-fixture" &&
      : >"$workspace/kept/deep/sibling/real.go" &&
      : >"$workspace/kept/deep/sibling/file-fixture" ||
      cannot_run "could not create the Go file and directory fixtures"
  fi
  fetch "with $gone present" || cannot_run "the first fetch failed"
  release=$(run_bazel info --lockfile_mode=off release) ||
    cannot_run "bazel info release failed"
  [[ $release == "release $version" ]] ||
    cannot_run "Bazel reports '$release', not the 'release $version' that .bazelversion pins"
  case $kind in
    workspace_packages)
      file=packages.bzl
      parent="(\"$gone\"," child="(\"$gone/below\"," kept='("kept/deep/sibling",'
      ;;
    vet_tags)
      file=request.json
      parent="/$gone/gone.go\"" child="/$gone/below/below.go\"" kept='/kept/deep/sibling/sibling.go"'
      ;;
  esac
  local repos=("$output_base"/external/*"+legion_$kind")
  [[ ${#repos[@]} == 1 && -d ${repos[0]} && ! -L ${repos[0]} ]] ||
    cannot_run "expected one repository directory for @legion_$kind in $output_base/external"
  repo=${repos[0]}
  if [[ $kind == workspace_packages && $mode == rule ]]; then
    local gazelle_paths=$repo/gazelle_paths.bzl
    listed "$gazelle_paths" '"kept/deep/sibling/file-fixture"' ||
      cannot_run "Gazelle's input list lacks a file beside a Go source file"
    if listed "$gazelle_paths" '"kept/x.go/directory-fixture"'; then
      echo "FAIL: a directory named x.go added its contents to Gazelle's input list" >&2
      exit 1
    fi
  fi
  file=$repo/$file
  marker=$output_base/external/@${repo##*/}.marker
  [[ -f $marker && ! -L $marker ]] || cannot_run "no regular marker file at $marker"
  if [[ $kind == vet_tags && $mode != control ]]; then
    local watches=("FILE:@@//$gone/gone.go " 'FILE:@@//kept/deep/sibling/sibling.go ')
    [[ $mode != hosted ]] || watches+=("DIRTREE:@@//$gone ")
    if ! listed "$marker" "${watches[@]}"; then
      echo "FAIL: $label lacks one of these watches: ${watches[*]}" >&2
      exit 1
    fi
  fi
  listed "$file" "$parent" "$child" "$kept" || cannot_run "the output lacks part of the fixture before the change"
  cp -- "$marker" "$scratch/marker.before" || cannot_run "could not copy $marker"
  touch -m -d '1 day ago' -- "$marker" || cannot_run "could not set a baseline timestamp on $marker"
  written=$(stat -c %y "$marker") || cannot_run "could not stat $marker"
  fetch "again with nothing changed" || cannot_run "a fetch with nothing changed failed"
  current=$(stat -c %y "$marker") || cannot_run "could not stat $marker"
  if [[ $current != "$written" ]] || ! cmp -s "$marker" "$scratch/marker.before"; then
    cannot_run "the marker changed on a fetch with nothing changed"
  fi

  shutdown
  fetch "after bazel shutdown with nothing changed" ||
    cannot_run "a fetch after bazel shutdown with nothing changed failed"
  current=$(stat -c %y "$marker") || cannot_run "could not stat $marker"
  if [[ $current != "$written" ]] || ! cmp -s "$marker" "$scratch/marker.before"; then
    echo "$label: the rule ran again at a server start with nothing changed (the marker changed)" >&2
    exit 4
  fi

  reproduced=
  for stage in 'deleting it in the same server' 'deleting it across bazel shutdown' \
    'replacing it with a file in the same server'; do
    if [[ $stage != 'deleting it in the same server' ]]; then
      change_gone restore || exit $?
      fetch "after restoring $gone" || cannot_run "the fetch after restoring $gone failed"
      listed "$file" "$parent" "$child" "$kept" || cannot_run "the output lacks part of the fixture after restoration"
      [[ $stage != *'across bazel shutdown' ]] || shutdown
    fi

    if [[ $stage == replacing* ]]; then
      change_gone replace || exit $?
    else
      change_gone delete || exit $?
    fi
    if ! fetch "after $stage"; then
      if [[ $mode == control ]]; then
        reproduced=$stage
        break
      fi
      echo "FAIL: $kind failed after $stage ($gone) on Bazel $version" >&2
      exit 1
    fi
    if listed "$file" "$parent" || listed "$file" "$child" || ! listed "$file" "$kept"; then
      if [[ $mode == control ]]; then
        cannot_run "the control returned incorrect output after $stage ($gone)"
      fi
      echo "FAIL: $kind returned incorrect output after $stage ($gone) on Bazel $version" >&2
      exit 1
    fi
  done
}

control() {
  local source=$1 watch=$2 expected_stage=$3
  local copy=$scratch/${kind}_without_$watch.bzl
  awk -v watch="$watch" '
    function remove_watch(line) {
      sub(/[^[:space:]].*$/, "pass", line)
      print line
      removed++
    }
    watch == "per-level" && /^[[:space:]]*ctx[.]watch[(]level_breaks[.]get_child[(]/ {
      remove_watch($0)
      next
    }
    watch == "directory" {
      if (pending != "") {
        if ($0 ~ /^[[:space:]]*below[.]append[(]/) {
          remove_watch(pending)
        } else {
          print pending
        }
        pending = ""
      }
      if ($0 ~ /^[[:space:]]*ctx[.]watch[(]entry[)][[:space:]]*(#.*)?$/) {
        pending = $0
        next
      }
    }
    { print }
    END {
      if (pending != "") print pending
      if (removed != 1) exit 2
    }
  ' <"$source" >"$copy" || cannot_run "expected to remove exactly one $watch watch from $source"
  scenario "$copy" control
  if [[ -z $reproduced ]]; then
    echo "$label: the copy survived all scenarios on Bazel $version" >&2
    exit 3
  fi
  [[ $reproduced == "$expected_stage" ]] ||
    cannot_run "the copy failed after $reproduced, expected failure after $expected_stage"
}

run_case() {
  local action=$1 source=$2 resolved
  shift 2
  case_status=0
  (
    trap cleanup_server EXIT
    if [[ $action == control ]]; then
      label="$kind: the control without $1 watches"
    fi
    resolved=$(realpath -e -- "$source") || cannot_run "could not resolve the rule path $source"
    if [[ $action == control ]]; then
      control "$resolved" "$@"
    else
      scenario "$resolved" "$action"
    fi
  ) || case_status=$?
  case $case_status in
    0) ;;
    3) [[ $result != 0 ]] || result=3 ;;
    1) [[ $result != 0 && $result != 3 ]] || result=1 ;;
    4) result=4 ;;
    *) [[ $result == 4 ]] || result=2 ;;
  esac
}

result=0
for kind in "${kinds[@]}"; do
  label="$kind: the rule"
  rule=${2:-$root/bazel/go/${kind}_repository.bzl}
  run_case rule "$rule"
  (( case_status == 0 )) || continue
  if [[ $kind == vet_tags ]]; then
    label="$kind: the rule on a hosted runner"
    run_case hosted "$rule"
    (( case_status == 0 )) || continue
  fi
  run_case control "$rule" per-level 'deleting it in the same server'
  level_status=$case_status
  run_case control "$rule" directory 'replacing it with a file in the same server'
  if (( level_status == 0 && case_status == 0 )); then
    echo "PASS on Bazel $version: $kind followed deletion in the same server and across bazel shutdown, and replacement in the same server. Both controls reproduced bazelbuild/bazel#30883 at the expected stages."
  fi
done
trap - EXIT
cleanup
exit "$result"

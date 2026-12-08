#!/usr/bin/env bash
# The profiler of ci-caches.yaml's notices diagnostic: the uncached baseline of
# //.github/scripts:go_release_notices, read by component rather than as one total. It appends one
# record for each command it times to the file NOTICES_PROFILE_LOG names, and changes nothing the
# command does: the command gets the same arguments, standard input, standard output, standard
# error and environment (with three NOTICES_PROFILE_* variables more), and its exit status, or the
# signal that ended it, is this script's own.
#
#   notices-profile.sh --header
#   notices-profile.sh --step <family> <operation> <subject> <command> [<argument>...]
#   notices-profile.sh <tool> [<argument>...]        (go's -toolexec)
#
# --header prints the record's column names, the first line of the file (HEADER below).
# --step times <command> as <operation> of <subject>, for the release <family> (empty: the family
#   of the --step this one runs under). It exports to <command> NOTICES_PROFILE_FAMILY,
#   NOTICES_PROFILE_PATH (the operations it runs within and its own, joined with /) and
#   NOTICES_PROFILE_PARENT (its record's id), so each record made inside it names the record it
#   is part of. .github/scripts/go-release-notices.sh times each release build and each notices
#   script so, and scripts/go-third-party-notices.sh each go command and go-licenses run of its
#   own.
# <tool>: `go build -toolexec=<this script>` runs each tool of the toolchain (compile, asm, cgo,
#   link) as `<this script> <tool> <argument>...`, with TOOLEXEC_IMPORTPATH naming the package and
#   GOOS, GOARCH and CGO_ENABLED as the go command set them for the tool (cmd/go's main sets every
#   `go env` variable in its own environment before it starts one). The record names the tool, the
#   package, that platform and the -buildid go passed (the action ID: two compiles with one ID did
#   the same work twice; two for other platforms did not). The probes go reads a tool's identity
#   from are exec'ed unchanged and recorded nowhere: `<tool> -V=full` (cmd/go/internal/work
#   buildid.go, toolID), whose output go parses and keys every action of the build cache on, and a
#   C compiler's identity probe (gccToolID): a dash followed by three hashes.
#
# Without NOTICES_PROFILE_LOG each form but --header runs its command as it is (exec), recording
# nothing.
#
# Each timed command writes two lines: `begin` before it starts, and `end` after it ends. A command
# that a signal ended along with this script (Bazel's test timeout signals the test's whole process
# group) leaves its `begin` alone: notices-profile-job.sh's report reads such a line as censored,
# its time a lower bound and its outcome a failure, never as a row to leave out.
#
# The times are bash's `time` (TIMEFORMAT below): the real, user and system seconds of the command
# and of every process it waited for, one clock for every record of a run. span_s is this
# script's own real time around the command, from before its `begin` line to after the command:
# span_s less elapsed_s is the profiler's cost. An exit status above 128 is read as the signal 128
# less than it, as a shell reads it, and that signal is raised on this script, so its caller sees
# the command's death and not an exit status; a command that exits with such a status itself is
# recorded and passed on as that signal too.
#
# A record that cannot be written stops the run: before the command it is not run, and after it
# this script exits 2. A baseline with a component missing in silence is not a baseline.

HEADER=$'event\tid\tparent\tkind\tpath\tfamily\tgoos\tgoarch\tcgo\toperation\tsubject\tbuildid\tstart\telapsed_s\tuser_s\tsys_s\tspan_s\toutcome\tpid\tppid'

refuse() {
  echo "notices-profile.sh: $1" >&2
  exit 2
}

# as_fields <name>...: sets each named variable to its value as one TSV field: tabs and line
# breaks as spaces, and `-` for empty. In place, with no subshell: the profiler runs once for every
# compile of the build, and its own cost is what span_s less elapsed_s shows.
as_fields() {
  local _name _value
  for _name in "$@"; do
    _value=${!_name}
    _value=${_value//[$'\t\n\r']/ }
    printf -v "$_name" '%s' "${_value:--}"
  done
}

# finish <status>: exit as the command did: by its signal where the status is 128 plus one
# (a signal that stops or is ignored by default is passed on as the status), else with the status.
finish() {
  local status=$1 signal
  if ((status > 128 && status <= 128 + 64)); then
    signal=$(kill -l "$status" 2>/dev/null)
    case $signal in
      '' | STOP | TSTP | TTIN | TTOU | CHLD | CONT | URG | WINCH) ;;
      *)
        trap - "$signal"
        kill -s "$signal" "$$"
        ;;
    esac
  fi
  exit "$status"
}

# timed <kind> <parent> <path> <family> <operation> <subject> <buildid> <command>...: runs the
# command, writing its two records, and ends as it ended.
timed() {
  local kind=$1 parent=$2 path=$3 family=$4 operation=$5 subject=$6 buildid=$7
  shift 7
  local goos=${GOOS-} goarch=${GOARCH-} cgo=${CGO_ENABLED-unset}
  local start id fields line timing status end micros span real user sys outcome out err
  start=$EPOCHREALTIME
  id=$$.${start//[!0-9]/}
  as_fields parent path family goos goarch cgo operation subject buildid
  fields="$id	$parent	$kind	$path	$family	$goos	$goarch	$cgo	$operation	$subject	$buildid	$start"
  printf -v line 'begin\t%s\t-\t-\t-\t-\t-\t%s\t%s' "$fields" "$$" "$PPID"
  printf '%s\n' "$line" 2>/dev/null >>"$NOTICES_PROFILE_LOG" ||
    refuse "cannot append to NOTICES_PROFILE_LOG ($NOTICES_PROFILE_LOG), so $operation of $subject is not run"
  [ "$kind" = tool ] || export NOTICES_PROFILE_PARENT=$id
  # The command's output and error go to this script's own, through descriptors it closes for the
  # command; the substitution takes the error of the shell that runs it: `time`'s line, last, and
  # before it the line that shell prints for a command a signal ended, which goes nowhere: this
  # script then ends by the same signal, and its caller says so as it would of the command.
  exec {out}>&1 {err}>&2
  TIMEFORMAT=$'%3R\t%3U\t%3S'
  timing=$({ time "$@" 1>&"$out" 2>&"$err" {out}>&- {err}>&-; } 2>&1)
  status=$?
  end=$EPOCHREALTIME
  exec {out}>&- {err}>&-
  IFS=$'\t' read -r real user sys <<<"${timing##*$'\n'}"
  as_fields real user sys
  micros=$((10#${end//[!0-9]/} - 10#${start//[!0-9]/}))
  printf -v span '%d.%06d' $((micros / 1000000)) $((micros % 1000000))
  outcome=exit:$status
  if ((status > 128 && status <= 128 + 64)); then
    outcome=signal:$(kill -l "$status" 2>/dev/null)
  fi
  printf -v line 'end\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s' "$fields" "$real" "$user" "$sys" "$span" "$outcome" "$$" "$PPID"
  printf '%s\n' "$line" 2>/dev/null >>"$NOTICES_PROFILE_LOG" ||
    refuse "cannot append to NOTICES_PROFILE_LOG ($NOTICES_PROFILE_LOG) the end of $operation of $subject, which ended $outcome"
  finish "$status"
}

case ${1-} in
  --header)
    printf '%s\n' "$HEADER"
    ;;
  --step)
    [ "$#" -ge 5 ] || refuse "usage: notices-profile.sh --step <family> <operation> <subject> <command> [<argument>...]"
    shift
    [ -n "${NOTICES_PROFILE_LOG-}" ] || exec "${@:4}"
    family=${1:-${NOTICES_PROFILE_FAMILY-}}
    operation=$2
    subject=$3
    shift 3
    parent=${NOTICES_PROFILE_PARENT-}
    path=${NOTICES_PROFILE_PATH:+$NOTICES_PROFILE_PATH/}$operation
    export NOTICES_PROFILE_FAMILY=$family NOTICES_PROFILE_PATH=$path
    timed step "$parent" "$path" "$family" "$operation" "$subject" - "$@"
    ;;
  '' | -*)
    refuse "usage: notices-profile.sh --header | --step <family> <operation> <subject> <command>... | <tool> <argument>..."
    ;;
  *)
    tool=$1
    shift
    case ${1-} in
      -V | -V=* | '-###') exec "$tool" "$@" ;;
    esac
    [ -n "${NOTICES_PROFILE_LOG-}" ] || exec "$tool" "$@"
    # compile takes `-buildid <id>`, link `-buildid=<id>` (cmd/go/internal/work/gc.go).
    buildid=
    previous=
    for argument in "$@"; do
      if [ "$previous" = -buildid ]; then
        buildid=$argument
        break
      fi
      case $argument in
        -buildid=*)
          buildid=${argument#-buildid=}
          break
          ;;
      esac
      previous=$argument
    done
    kind=${tool##*/}
    timed tool "${NOTICES_PROFILE_PARENT-}" "${NOTICES_PROFILE_PATH-}" "${NOTICES_PROFILE_FAMILY-}" "${kind%.exe}" \
      "${TOOLEXEC_IMPORTPATH-}" "$buildid" "$tool" "$@"
    ;;
esac

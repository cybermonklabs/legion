#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
BEP_DIR=${BEP_DIR:-${RUNNER_TEMP:?}/bazel-bep}
state=$RUNNER_TEMP/ci-build-and-test

ci_bazel_prepare() {
  local deadline_seconds=$1
  ci_bazel_binary=$(type -P bazel)
  mkdir -p "$BEP_DIR" "$state"
  "$script_dir/ci-oom-kills.sh" > "$RUNNER_TEMP/oom-kills-before"
  ci_bazel_started=$SECONDS
  ci_bazel_deadline=$((ci_bazel_started + deadline_seconds))
  ci_bazel_expired='' ci_bazel_outside=''
  # The build service's options when this job may sign in to it, else none (build-service.sh).
  local remote status=0
  remote=$(bash "$script_dir/build-service.sh" sign-in) || status=$?
  # Bazel writes its client's whole environment into each event file as --client_env options, and CI
  # uploads those files as public artifacts, so they must hold no credential and no private value. Only
  # the sign-in reads the OIDC request, BUILD_SERVICE and BUILD_SERVICE_TAILNET, so no later command of
  # this step gets them.
  unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL BUILD_SERVICE BUILD_SERVICE_TAILNET
  ((status == 0)) || return "$status"
  ci_bazel_remote=()
  if [[ -n $remote ]]; then mapfile -t ci_bazel_remote <<< "$remote"; fi
}

ci_bazel_said() {
  local said
  said=$(cat)
  if [[ -n $said ]]; then printf '%s\n' "$said" >&2 || :; fi
  [[ $said != *' KILL '* ]]
}

# ci_bazel_cancel passes a cancel to timeout, the background process $1, as SIGTERM. A shell starts a background
# command with SIGINT ignored, so timeout would lose a SIGINT that came before it set its handlers. A SIGTERM then
# stops timeout before it starts Bazel, and after that timeout passes it to Bazel's client, which cancels the
# server's command as it does for SIGINT, but does not count it towards the third interrupt that kills the server.
# It waits for the exec: until then the child is a copy of this shell, which would take the signal for the trap.
# The signal then goes to timeout's process group too, for a client that timeout has started: coreutils 9.4 (Ubuntu
# 24.04) can take a signal after it starts the client and before it knows the client's process ID, and then exits
# without passing it on. The group exists only after timeout made it, before it starts the client, and the client
# takes extra SIGTERMs as the same cancel.
ci_bazel_cancel() {
  local child=$1 own='' name state field value started=$SECONDS
  read -r own 2> /dev/null < "/proc/$BASHPID/comm" || :
  while [[ -n $own ]] && ((SECONDS - started < 3)); do
    name='' state=''
    while read -r field value; do
      case $field in Name:) name=$value ;; State:) state=$value ;; esac
    done 2> /dev/null < "/proc/$child/status" || return 0
    case $state in Z* | X* | '') return 0 ;; esac
    if [[ $name != "$own" ]]; then break; fi
    sleep 0.01
  done
  kill -TERM "$child" 2> /dev/null || :
  kill -TERM -- "-$child" 2> /dev/null || :
}

ci_bazel_run() {
  local - command=${ci_bazel_phase:-$1} status=0 remaining=$((ci_bazel_deadline - SECONDS)) grace=5 expired='' judged unwritten=''
  set -o pipefail
  # No command starts after the job was cancelled.
  if [[ -n ${ci_bazel_cancelled-} ]]; then return 130; fi
  if (( remaining > 0 )); then
    printf '%s\n' "$command" > "$state/command" || return
    : > "$state/$command.timeout" || return
    local -a bazel_locale=() ended=(0 0) argv=("$@")
    if printenv LC_ALL > /dev/null; then bazel_locale=("LC_ALL=$LC_ALL"); fi
    # The build service's options come after every other option, before any `--`, so that the
    # --config=remote among them sets the jobs and the strategies (.bazelrc's build:remote). Without
    # them, the tests run with --jobs=8: tests that start together share this runner's four
    # processors, so they get fewer jobs than a build. build:remote also sets --keep_going, so the
    # caller's own --keep_going or --nokeep_going comes again after them.
    if [[ ${1-} == build || ${1-} == test ]] && [[ -n ${ci_bazel_remote[*]-} ]]; then
      local i private=$RUNNER_TEMP/build-service/raw again=()
      for ((i = 1; i < ${#argv[@]}; i++)); do
        if [[ ${argv[i]} == -- ]]; then break; fi
        case ${argv[i]} in -k | --keep_going | --keep_going=* | --nokeep_going) again+=("${argv[i]}") ;; esac
        # Bazel writes these options into each file it writes for the uploaded $BEP_DIR, so it writes the file
        # into build-service.sh's private directory instead, and build-service.sh publish moves it over redacted.
        case ${argv[i]} in
          "$BEP_DIR"/*) argv[i]=$private/${argv[i]#"$BEP_DIR"/} ;;
          --*="$BEP_DIR"/*) argv[i]=${argv[i]/"=$BEP_DIR/"/"=$private/"} ;;
          *) continue ;;
        esac
        mkdir -p -- "$(dirname -- "${argv[i]#*=}")" || return
      done
      argv=("${argv[@]:0:i}" "${ci_bazel_remote[@]}" "${again[@]}" "${argv[@]:i}")
    fi
    # Only timeout's own messages go through ci_bazel_said, so no text that Bazel prints can pass for one. They
    # are read in the C locale, and Bazel keeps the job's.
    # ci-disk-floor.py says why it stopped Bazel only after it signalled Bazel. It holds the pipe of those messages open
    # and writes nothing to it, so the wait for said_pid lasts until the watcher has ended too, and the step cannot end
    # while the reason is still to be written. The watcher ends when Bazel does. After a stop it gives Bazel's processes
    # GRACE seconds to end, and then gives up a reason that the log does not take within REPORT_WAIT seconds.
    # When a job is cancelled, the runner signals only the step's shell, and a shell runs a trap only after its
    # foreground command ends. So timeout runs in the background, and the trap passes the cancel to timeout
    # (ci_bazel_cancel), which passes it to Bazel's client, which cancels the server's command. Without that, the
    # command runs on after the step, and "Stop isolated test Docker" waits its 30 seconds for it.
    # A cancel that comes before timeout started is passed on right after it starts. It is passed on once:
    # `sent++` is one command, so a trap cannot run between its test and its set.
    # The trap stays until this command's status is saved.
    local said said_pid='' pid='' sent=0 traps
    traps=$(trap -p INT TERM)
    trap 'ci_bazel_cancelled=1; if [[ -n $pid ]] && ((sent++ == 0)); then ci_bazel_cancel "$pid"; fi' INT TERM
    if [[ -z ${ci_bazel_cancelled-} ]]; then
      exec {said}> >(ci_bazel_said)
      said_pid=$!
      {
        # shellcheck disable=SC2016 # the inner bash expands $1, $2 and $$, so $$ is the shell that becomes Bazel
        LC_ALL=C timeout --verbose --kill-after="${grace}s" "${remaining}s" \
          bash -c 'python3 -I "$1" "$$" "$2" >&3 3>&2 2>&1 < /dev/null & shift 2; exec env -u LC_ALL "$@" 2>&3 3>&-' bash \
          "$script_dir/ci-disk-floor.py" "$command" \
          "${bazel_locale[@]}" "$ci_bazel_binary" "${argv[@]}" 3>&2 2>&"$said" >&4 4>&- {said}>&- &
        pid=$!
      } 4>&1 || :
      exec {said}>&-
    fi
    if [[ -n $pid ]]; then
      if [[ -n ${ci_bazel_cancelled-} ]] && ((sent++ == 0)); then ci_bazel_cancel "$pid"; fi
      while kill -0 "$pid" 2> /dev/null; do wait "$pid" || :; done
      wait "$pid" || ended[0]=$?
    elif [[ -n $said_pid ]]; then
      ended[0]=1
    else
      ended[0]=130
    fi
    if [[ -n $said_pid ]]; then
      while kill -0 "$said_pid" 2> /dev/null; do wait "$said_pid" || :; done
      wait "$said_pid" || ended[1]=$?
    fi
    status=${ended[0]}
    printf '%s\n' "$status" > "$state/$command.exit" || unwritten=1
    # A stopped client (a timeout, Bazel's 8, a signal) can leave its server still writing the files, so
    # they stay private until snapshot_sizes has counted what the server wrote, and publish_events runs
    # after it. ci_bazel_held tells the rest of "Build and test": a later command in this shell, and the
    # record it saves before its last build, a child of this shell. It is in no file, so a full disk
    # cannot lose it, and the steps after "Build and test" do not see it.
    if [[ -z ${ci_bazel_remote[*]-} ]]; then
      :
    elif (( status == 8 || status == 124 || status >= 128 )); then
      export ci_bazel_held=1
    elif [[ -z ${ci_bazel_held-} ]] && ! bash "$script_dir/build-service.sh" publish "$BEP_DIR"; then
      echo '::error::build-service.sh could not publish every event file. The rest stay private.' >&2 || :
    fi
    trap - INT TERM
    eval "$traps"
    # 137 is also the status of a client that something else killed.
    if [[ $status == 124 ]] ||
      { [[ $status == 137 && ${ended[1]} != 0 ]] && (( SECONDS >= ci_bazel_deadline + grace )); }; then
      expired=1
      : > "$state/$command.expired" || :
    fi
  else
    status=124 expired=1
  fi
  if [[ -n $expired ]]; then ci_bazel_expired=1; fi
  case $status in 3[2346789] | 45) ci_bazel_outside=1 ;; esac
  if [[ -n $expired && $command != test ]]; then
    judged='with no tests judged'
    if [[ -e "$state/test.exit" ]]; then judged='after the tests had ended'; fi
    printf '::error::Bazel build budget expired %s (budget: %s s, elapsed: %s s).\n' \
      "$judged" "$((ci_bazel_deadline - ci_bazel_started))" "$((SECONDS - ci_bazel_started))" >&2 || :
  fi
  # After a cancel, the caller gets a status that starts no other command (ci.yaml's phase loop), and the record
  # keeps this command's own.
  if [[ -n ${ci_bazel_cancelled-} ]]; then
    case $status in 8 | 12[4-9] | 1[3-9]? | 2??) ;; *) return 130 ;; esac
  fi
  if [[ -n $unwritten ]] && (( status == 0 || status == 4 )); then return 1; fi
  return "$status"
}

# ci_bazel_exit ends the step with 124 when the budget ended a Bazel command or left one no time, so that the step's
# exit code says that the budget ran out: Bazel has no exit code 124. When a command ended with one of Bazel's codes for
# a failure outside the build (the infrastructure failures of its ExitCode.java), or the budget did not end, the step
# keeps the status given. It reads what ci_bazel_run noted in this shell, not a file that can be lost.
ci_bazel_exit() {
  if [[ -n $ci_bazel_expired && -z $ci_bazel_outside ]]; then exit 124; fi
  exit "$1"
}

phase_started() { [[ -e "$state/$1.timeout" || -e "$state/$1.exit" ]]; }

# snapshot_sizes saves each event file's size now ("Release report disk reserve"). Bazel can outlive
# "Build and test", and the clean-up after it can make Bazel report false failures, so the record of a
# stopped command counts only the events written before this moment (record_phase's --stopped-at). A
# file that a stopped command or a stopped "Build and test" left unpublished is still in build-service.sh's
# private directory. publish keeps every byte at its offset, so the private file's size bounds the published
# file the same way. A pull request's run takes this script from its base, and a base older than this
# function refuses `sizes`, so the workflow then takes the published files' sizes itself.
snapshot_sizes() {
  local events file
  for events in test-build bep go-work-sum-bep build; do
    file=$RUNNER_TEMP/build-service/raw/$events.json
    if [[ ! -f $file ]]; then file=$BEP_DIR/$events.json; fi
    stat -c %s -- "$file" 2> /dev/null > "$state/$events.size" || :
  done
}

# publish_events publishes what a stopped "Build and test" left in build-service.sh's private
# directory, so that the steps after it read the event files in $BEP_DIR.
publish_events() {
  if ! bash "$script_dir/build-service.sh" publish "$BEP_DIR"; then
    echo '::error::build-service.sh could not publish every event file. The rest stay private.' >&2
  fi
}

# check_records puts a checked copy of each file under $BEP_DIR into $checked_dir, the only directory that CI
# uploads (ci.yaml's and main-cache.yaml's record step, which runs it after `record`). A copy is checked when
# each form of the job's Actions identity request in it (the values of ACTIONS_ID_TOKEN_REQUEST_TOKEN and
# ACTIONS_ID_TOKEN_REQUEST_URL, which the runner gives each step of a job with `id-token: write`) is x's. No
# Bazel command gets them (ci_bazel_prepare, ci_bazel_run), so this finds them only where something else
# wrote them. Each value is replaced as it is and in the forms JSON writers give it (Bazel's event files escape
# = and & as \u003d and \u0026), with as many x's as the form has bytes, so the sizes and offsets that the
# records and the publish count keep.
# A file stays in $BEP_DIR, out of the upload, until its copy is checked: a check that fails, is stopped or
# never runs uploads no file that it did not check. The copy, not the file, goes up, so a process that writes
# to the file later, through a descriptor it held or one it opens, changes nothing in the upload. Only regular
# files are copied: the uploader follows links, so a link stays. In a job with the request, a zstd file (by its
# name, its first frame or a skippable frame first) goes up only when zstd decodes it to its end. It exits 1
# when it leaves a regular file out, and names each such file.
checked_dir=$RUNNER_TEMP/bazel-bep-checked
check_records() {
  mkdir -p -- "$BEP_DIR" "$state" || return
  mkdir -p -- "$checked_dir" || return
  python3 -I - "$BEP_DIR" "$checked_dir" "$state" <<'PY'
import errno
import mmap
import os
import shutil
import stat
import subprocess
import sys
import tempfile

root, public, state = sys.argv[1:]
ESCAPES = {'=': '003d', '&': '0026', '<': '003c', '>': '003e', "'": '0027'}
forms = set()
for name in 'ACTIONS_ID_TOKEN_REQUEST_TOKEN', 'ACTIONS_ID_TOKEN_REQUEST_URL':
    value = os.environ.get(name, '')
    for case in str.lower, str.upper:
        escaped = ''.join('\\u' + case(ESCAPES[c]) if c in ESCAPES else c for c in value)
        for form in value, escaped:
            forms |= {form, form.replace('/', '\\/')}
forms = sorted({form.encode() for form in forms if form}, key=len, reverse=True)
ZSTD = b'\x28\xb5\x2f\xfd'


def compressed(path, name):
    """Whether zstd reads the file as frames: it is not empty, and its name ends in .zst, or it starts with a zstd
    frame or with a skippable frame (magic 0x184D2A50 to 0x184D2A5F), which zstd passes over."""
    with open(path, 'rb') as file:
        head = file.read(4)
    skippable = len(head) == 4 and head[0] & 0xF0 == 0x50 and head[1:] == b'\x2a\x4d\x18'
    return bool(head) and (name.endswith('.zst') or head == ZSTD or skippable)


def holds_form(path):
    """Whether the bytes of the file at path, as they are, hold a form."""
    if not forms or os.path.getsize(path) == 0:
        return False
    with open(path, 'rb') as file, mmap.mmap(file.fileno(), 0, access=mmap.ACCESS_READ) as data:
        return any(data.find(form) >= 0 for form in forms)


def mask(path):
    """Makes each byte of each form in the file at path an x, in place, and returns how many it masked. Each
    occurrence is found in the bytes as they were, overlapping or inside another form's, so that masking one
    cannot hide the rest of another."""
    if not forms or os.path.getsize(path) == 0:
        return 0
    spans = []
    with open(path, 'r+b') as file, mmap.mmap(file.fileno(), 0) as data:
        for form in forms:
            start = data.find(form)
            while start >= 0:
                spans.append((start, start + len(form)))
                start = data.find(form, start + 1)
        for start, end in spans:
            data[start:end] = b'x' * (end - start)
    return len(spans)


def held(path):
    """Whether the zstd file at path (an execution log) holds a form, read as a stream, so that no copy of
    it takes the runner's disk. A file that zstd does not decode to its end raises: what comes after the
    error, a cut or a bad checksum, was not read."""
    keep, tail = max(map(len, forms)) - 1, b''
    with subprocess.Popen(['zstd', '-dqc', '--', path], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL) as unzip:
        for chunk in iter(lambda: unzip.stdout.read(1 << 22), b''):
            data = tail + chunk
            if any(form in data for form in forms):
                unzip.kill()
                return True
            tail = data[max(0, len(data) - keep):]
    if unzip.returncode:
        raise RuntimeError(f'zstd exited {unzip.returncode} before the end of the file')
    return False


def mask_compressed(path):
    """mask for a zstd file: rewritten, through a plain copy, when its decoded bytes or its own bytes (a skippable
    frame's) hold a form. The rewrite holds only the decoded bytes, masked."""
    if not forms or not (held(path) or holds_form(path)):
        return 0
    plain = tempfile.NamedTemporaryFile(dir=state, delete=False)
    with tempfile.NamedTemporaryFile(dir=state, delete=False) as out:
        pass
    try:
        with plain:
            subprocess.run(['zstd', '-dqc', '--', path], stdout=plain, stderr=subprocess.DEVNULL, check=True)
        count = mask(plain.name)
        subprocess.run(['zstd', '-qf', '-o', out.name, '--', plain.name], check=True)
        os.replace(out.name, path)
        return count
    finally:
        for leftover in plain.name, out.name:
            if os.path.exists(leftover):
                os.remove(leftover)


masked, unchecked, links = 0, 0, 0


def unreadable(error):
    """os.walk passes over a directory it cannot list: what it holds is left out, so the check fails."""
    global unchecked
    unchecked += 1
    relative = os.path.relpath(error.filename, root) if error.filename else root
    print(f'::error::{relative} is left out of the upload, since it could not be listed ({type(error).__name__}: '
          f'{error}).', file=sys.stderr)


for directory, folders, names in os.walk(root, onerror=unreadable):
    for folder in folders:
        if os.path.islink(os.path.join(directory, folder)):
            links += 1
        else:
            os.makedirs(os.path.join(public, os.path.relpath(os.path.join(directory, folder), root)), exist_ok=True)
    for name in sorted(names):
        path = os.path.join(directory, name)
        relative, copy = os.path.relpath(path, root), None
        try:
            try:
                fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
            except OSError as error:
                if error.errno != errno.ELOOP:
                    raise
                links += 1
                continue
            with os.fdopen(fd, 'rb') as source:
                if not stat.S_ISREG(os.fstat(source.fileno()).st_mode):
                    links += 1
                    continue
                with tempfile.NamedTemporaryFile(dir=state, delete=False) as out:
                    copy = out.name
                    shutil.copyfileobj(source, out)
            masked += mask_compressed(copy) if compressed(copy, name) else mask(copy)
            os.replace(copy, os.path.join(public, relative))
            copy = None
            try:
                os.remove(path)
            except OSError:
                pass
        except Exception as error:
            unchecked += 1
            print(f'::error::{relative} is left out of the upload, since it could not be checked ({type(error).__name__}: '
                  f'{error}).', file=sys.stderr)
        finally:
            if copy and os.path.exists(copy):
                os.remove(copy)
if masked:
    print(f'::error::The records named the Actions identity request {masked} time(s); each is now x\'s.', file=sys.stderr)
if links:
    print(f'::warning::{links} link(s) or special file(s) under {root} are left out of the upload.', file=sys.stderr)
sys.exit(1 if unchecked else 0)
PY
}

# record_phase writes the record of one Bazel command from its event file and its state.
record_phase() {
  local phase=$1 bep=$2 output=$3 producer=$4 run_id=$5 termination=not_started status='' events=$1 command=${1#test-}
  local args=(--producer "$producer" --run-id "$run_id" --head-sha "${TESTED_SHA:-${CI_TEST_HEAD:?}}")
  case $phase in
    test) events=bep ;;
    guard) events=go-work-sum-bep command=test ;;
  esac
  if [[ -s "$state/$phase.exit" ]]; then
    status=$(<"$state/$phase.exit")
    args+=(--exit-code "$status")
    case $status in
      8 | 12[4-9] | 1[3-9]? | 2??) termination=interrupted ;;
      *) termination=exited ;;
    esac
  elif phase_started "$phase" || [[ -s "$state/command" && $(<"$state/command") == "$phase" ]]; then
    termination=interrupted
  fi
  if [[ -e "$state/$phase.expired" ]]; then termination=timed_out; fi
  if [[ $termination != not_started ]]; then args+=(--command "$command" --phase "$phase"); fi
  if [[ $termination == timed_out || $termination == interrupted ]] && [[ -s "$state/$events.size" ]]; then
    args+=(--stopped-at "$(<"$state/$events.size")")
  fi
  if [[ -n ${LEGION_BASE_SHA:-} ]]; then args+=(--base-sha "$LEGION_BASE_SHA"); fi
  if [[ $phase == test && -f "$BEP_DIR/test-xml-index.json" ]]; then args+=(--xml-index "$BEP_DIR/test-xml-index.json"); fi
  if [[ $phase == test && -f "$BEP_DIR/ci-failed-targets-test-build.json" ]]; then
    args+=(--earlier "$BEP_DIR/ci-failed-targets-test-build.json")
  fi
  if [[ $phase == test && -f "$BEP_DIR/ci-failed-targets-guard.json" ]]; then
    args+=(--later "$BEP_DIR/ci-failed-targets-guard.json")
  fi
  if [[ -f $output ]]; then args+=(--saved "$output"); fi
  local record_status=0
  python3 "$script_dir/ci-failed-targets.py" "$bep" "$output" --termination "$termination" "${args[@]}" || record_status=$?
  if (( record_status != 0 )); then
    echo "::error::${output##*/} could not be written (exit $record_status)" >&2
  fi
  return "$record_status"
}

record() {
  local build_bep=$BEP_DIR/build.json test_bep=$BEP_DIR/bep.json status=0
  mkdir -p "$BEP_DIR"
  # After a build that let no test start, the one record and the one event file are the build's.
  if ! phase_started test && ! phase_started test-build && [[ -s "$state/command" && $(<"$state/command") == build ]]; then
    if [[ ! -f "$test_bep" && -f "$build_bep" ]]; then mv -- "$build_bep" "$test_bep"; fi
    record_phase build "$test_bep" "$BEP_DIR/ci-failed-targets.json" "$@"
    return
  fi
  if [[ -f "$BEP_DIR/test-build.json" || $(cat "$state/test-build.exit" 2> /dev/null || echo 0) != 0 ]]; then
    record_phase test-build "$BEP_DIR/test-build.json" "$BEP_DIR/ci-failed-targets-test-build.json" "$@" || status=$?
  fi
  if phase_started guard; then
    record_phase guard "$BEP_DIR/go-work-sum-bep.json" "$BEP_DIR/ci-failed-targets-guard.json" "$@" || status=$?
  fi
  record_phase test "$test_bep" "$BEP_DIR/ci-failed-targets.json" "$@" || status=$?
  record_phase build "$build_bep" "$BEP_DIR/ci-failed-targets-build.json" "$@" || status=$?
  return "$status"
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  case $#:${1-} in
    1:sizes) snapshot_sizes ;;
    1:publish) publish_events ;;
    3:record)
      # "Build and test" saves this record before its last build, as a child of its shell, and a stopped
      # command's files are held then (ci_bazel_held). Nothing is uploaded until check-records.
      if [[ -z ${ci_bazel_held-} ]]; then publish_events; fi
      record "$2" "$3"
      ;;
    1:check-records) check_records ;;
    *)
      echo 'usage: ci-build-and-test.sh sizes | publish | record <producer> <run-id> | check-records' >&2
      exit 2
      ;;
  esac
fi

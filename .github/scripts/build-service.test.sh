#!/usr/bin/env bash
# Tests build-service.sh and its use by ci-build-and-test.sh: the logged skip without the secret or
# an OIDC token, a sign-in that fails once both are there, the options and credential helper of a
# sign-in, where Bazel gets those options, how only redacted copies of Bazel's files reach what CI
# uploads, that Bazel never gets the OIDC request, the private endpoint and join values that
# BUILD_SERVICE_TAILNET adds, and which comparison bases ci.yaml lets Build and test sign in from.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/build-service.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export HOME=$work/home
mkdir "$HOME"

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

# curl as GitHub's token service, Google's STS and IAM Credentials, and Secret Manager answer it.
mkdir "$work/bin"
cat > "$work/bin/curl" << 'SH'
#!/usr/bin/env bash
url=${*: -1}
printf '%s\n' "$url" >> "$FAKE_CURL_LOG"
if [[ $* == *' -d @- '* ]]; then cat > /dev/null; fi
if [[ -n ${FAKE_CURL_FAIL:-} && $url == *"$FAKE_CURL_FAIL"* ]]; then exit 22; fi
secret() { printf '{"payload":{"data":"%s"}}\n' "$(printf '%s' "$1" | base64 -w0)"; }
case $url in
  https://token.github.test/*'&audience=%2F%2Fiam.googleapis.com%2Fprojects%2F1%2Fproviders%2Fp') echo '{"value":"github-token"}' ;;
  https://sts.googleapis.com/v1/token) echo '{"access_token":"federated-token"}' ;;
  *'/serviceAccounts/ci@private.test:generateAccessToken') echo '{"accessToken":"access-token"}' ;;
  *'/projects/private-project/secrets/build-service-buildbarn-endpoint/'*) secret grpcs://buildbarn.private.test:443 ;;
  *'/projects/private-project/secrets/build-service-audience/'*) secret private-audience ;;
  *'/projects/private-project/secrets/build-service-ca-certificate/'*) secret CERTIFICATE ;;
  *'/serviceAccounts/ci@private.test:generateIdToken') echo '{"token":"id-token"}' ;;
  *) echo "unexpected request: $url" >&2; exit 22 ;;
esac
SH
# bazel writes its arguments, the build service's options among them, into each event file and
# execution log it is given, as Bazel does. Like Bazel, it also writes its client's environment into
# each event file as --client_env options.
cat > "$work/bin/bazel" << 'SH'
#!/usr/bin/env bash
# A client that runs until something stops it (FAKE_BAZEL_RUNS) ignores SIGTERM until its files are written.
if [[ -n ${FAKE_BAZEL_RUNS-} ]]; then trap '' TERM; fi
printf '%s\n' "$@" > "$FAKE_BAZEL_ARGS"
mapfile -d '' client_env < <(env -0)
for arg; do
  case $arg in
    --build_event_json_file=*) jq -cn '{optionsParsed: {cmdLine: $ARGS.positional}}' --args -- "$@" \
      "${client_env[@]/#/--client_env=}" > "${arg#*=}" ;;
    --execution_log_compact_file=*) printf 'spawn %s\n' "$*" | zstd -qf -o "${arg#*=}" ;;
  esac
  # A server that goes on writing the event file through its descriptor after the client stopped:
  # once $FAKE_BAZEL_LATE.go exists, it adds an event and makes $FAKE_BAZEL_LATE.done.
  if [[ $arg == --build_event_json_file=* && -n ${FAKE_BAZEL_LATE-} ]]; then
    (exec 5>> "${arg#*=}"; until [[ -e $FAKE_BAZEL_LATE.go ]]; do sleep 0.1; done
      printf '%s\n' '{"before_stop":1}' >&5; : > "$FAKE_BAZEL_LATE.done") < /dev/null > /dev/null 2>&1 &
  fi
done
# Then it ends as Bazel's client ends a cancelled command. A SIGTERM that came while it ignored them is
# lost, and ci-disk-floor.py kills it after its grace period.
if [[ -n ${FAKE_BAZEL_RUNS-} ]]; then
  trap 'exit 8' TERM
  sleep 20 &
  wait $!
fi
exit "${FAKE_BAZEL_EXIT:-0}"
SH
# dig as the private network's resolver answers it, and sudo only as far as pinning a name for the runner.
cat > "$work/bin/dig" << 'SH'
#!/usr/bin/env bash
[[ -n ${FAKE_DIG_ROOT:-} ]] && { printf '%s\n' . 1.25; exit 0; }
[[ -n ${FAKE_DIG_FAIL:-} ]] && { printf '%s\n' 10.9.8.7; exit 7; }
[[ -z ${FAKE_DIG_EMPTY:-} && " $* " == *' @10.0.0.53 buildbarn.private.test A '* ]] && printf '%s\n' ';; comment' 10.9.8.7
exit 0
SH
cat > "$work/bin/sudo" << 'SH'
#!/usr/bin/env bash
[[ $* == 'tee -a /etc/hosts' ]] && cat >> "$FAKE_HOSTS"
SH
chmod +x "$work/bin/curl" "$work/bin/bazel" "$work/bin/dig" "$work/bin/sudo"

secret='{"provider": "projects/1/providers/p", "account": "ci@private.test", "project": "private-project",
  "image": "docker://registry.private.test/runner@sha256:0123"}'
tailnet='{"client": "private-client", "audience": "private.test/tailnet", "tag": "tag:ci", "resolver": "10.0.0.53"}'
oidc=(ACTIONS_ID_TOKEN_REQUEST_URL='https://token.github.test/token?api-version=2.0' ACTIONS_ID_TOKEN_REQUEST_TOKEN=request-token)
# ci-disk-floor.py stops no command here, except where a case sets a floor.
export CI_DISK_FLOOR_BYTES=0 CI_DISK_FLOOR_INODES_PERCENT=0
case_number=0

# Leaves the private network's resolver in the runner directory $1, as build-service.sh tailnet does.
leave_resolver() {
  install -d -m 700 "$1/build-service"
  printf '%s\n' 10.0.0.53 > "$1/build-service/resolver"
}
# Runs build-service.sh with the given environment in a runner directory of its own, which holds the
# resolver unless the case sets no_resolver.
run() {
  case_number=$((case_number + 1))
  runner="$work/runner-$case_number"
  mkdir "$runner"
  if [[ -z ${no_resolver-} ]]; then leave_resolver "$runner"; fi
  status=0
  env -u BUILD_SERVICE -u BUILD_SERVICE_TAILNET -u ACTIONS_ID_TOKEN_REQUEST_URL -u ACTIONS_ID_TOKEN_REQUEST_TOKEN \
    PATH="$work/bin:$PATH" RUNNER_TEMP="$runner" FAKE_CURL_LOG="$runner/requests" FAKE_HOSTS="$runner/hosts" "$@" \
    bash "$script" sign-in > "$runner/out" 2> "$runner/err" || status=$?
  out=$(< "$runner/out") err=$(< "$runner/err")
  requests=$(cat "$runner/requests" 2> /dev/null || true)
}

echo "Without the secret, the sign-in is skipped and says so:"
run
check "exits 0" "$(is "$status" 0)"
check "prints no option" "$(is "$out" '')"
check "says why" "$(contains "$err" 'Build service: skipped, since this run has no BUILD_SERVICE secret')"
check "sends no request" "$(is "$requests" '')"

echo "With the secret but no OIDC token, the sign-in is skipped and says so:"
run BUILD_SERVICE="$secret"
check "exits 0" "$(is "$status" 0)"
check "prints no option" "$(is "$out" '')"
check "says why" "$(contains "$err" 'Build service: skipped, since this job may not request an OIDC token')"
check "sends no request" "$(is "$requests" '')"

echo "With both, a sign-in that fails ends with an error:"
run BUILD_SERVICE="$secret" "${oidc[@]}" FAKE_CURL_FAIL=sts.googleapis.com
check "exits 1" "$(is "$status" 1)"
check "prints no option" "$(is "$out" '')"
check "reports the failure" "$(contains "$err" '::error::Build service: the sign-in failed')"
check "reached the token exchange" "$(contains "$requests" 'https://sts.googleapis.com/v1/token')"
check "is not taken for a skip" "$(is "$(contains "$err" skipped)" false)"

echo "With both, a secret without the image ends with an error:"
run BUILD_SERVICE='{"provider": "projects/1/providers/p", "account": "ci@private.test", "project": "private-project"}' "${oidc[@]}"
check "exits 1" "$(is "$status" 1)"
check "prints no option" "$(is "$out" '')"
check "reports the failure" "$(contains "$err" '::error::Build service: the sign-in failed')"
check "sends no request" "$(is "$requests" '')"

echo "A sign-in prints the build service's options and masks each private value:"
run BUILD_SERVICE="$secret" "${oidc[@]}"
check "exits 0" "$(is "$status" 0)"
want=$(printf '%s\n' --config=remote --remote_executor=grpcs://buildbarn.private.test:443 --remote_instance_name=rocq/legion-ci \
  "--tls_certificate=$runner/build-service/ca-certificate" "--credential_helper=buildbarn.private.test=$runner/build-service/helper" \
  --remote_default_exec_properties=container-image=docker://registry.private.test/runner@sha256:0123 \
  --build_event_json_file_path_conversion=false)
check "prints the options" "$(is "$out" "$want")"
for value in projects/1/providers/p ci@private.test private-project docker://registry.private.test/runner@sha256:0123 \
  github-token federated-token access-token grpcs://buildbarn.private.test:443 private-audience buildbarn.private.test id-token; do
  check "masks $value" "$(contains "$err" "^::add-mask::$value\$")"
done
check "says it signed in" "$(contains "$err" 'Build service: signed in')"
check "makes a private directory for Bazel's files" "$(is "$(stat -c %a "$runner/build-service/raw" 2> /dev/null)" 700)"
helper="$runner/build-service/helper"
check "its credential helper gives the ID token" \
  "$(is "$("$helper" get <<< '{"uri": "https://buildbarn.private.test"}')" '{"headers":{"Authorization":["Bearer id-token"]}}')"
helper_status=0
"$helper" other > /dev/null 2>&1 || helper_status=$?
check "its credential helper refuses another command" "$(is "$helper_status" 2)"
signed_in=$runner

echo "ci-build-and-test.sh adds the options after the others in each build and test:"
bazel_run() {
  leave_resolver "$1"
  env -u BUILD_SERVICE PATH="$work/bin:$PATH" RUNNER_TEMP="$1" BEP_DIR="$1/bazel-bep" FAKE_CURL_LOG="$1/requests" FAKE_HOSTS="$1/hosts" \
    FAKE_BAZEL_ARGS="$1/args" "${@:3}" bash -c 'source "$1"; ci_bazel_prepare 60; ci_bazel_run $2' \
    step "$script_dir/ci-build-and-test.sh" "$2" 2> /dev/null
  cat "$1/args"
}
remote=$(printf '%s\n' "$out")
# Signed in, each command starts with the startup option that gives Bazel's server its 8 GiB heap.
heap=--host_jvm_args=-Xmx8g
check "after --jobs in a test" "$(is "$(bazel_run "$work/bazel-1" 'test //:a --jobs=8' BUILD_SERVICE="$secret" "${oidc[@]}" \
  | sed "s|$work/bazel-1|$signed_in|g")" "$(printf '%s\ntest\n//:a\n--jobs=8\n%s' "$heap" "$remote")")"
check "before -- in a build" "$(is "$(bazel_run "$work/bazel-2" 'build --jobs=100 -- //:a' BUILD_SERVICE="$secret" "${oidc[@]}" \
  | sed "s|$work/bazel-2|$signed_in|g")" "$(printf '%s\nbuild\n--jobs=100\n%s\n--\n//:a' "$heap" "$remote")")"
check "the caller's --keep_going=0 again after them in a build" "$(is "$(bazel_run "$work/bazel-6" 'build --keep_going=0 -- //:a' \
  BUILD_SERVICE="$secret" "${oidc[@]}" | sed "s|$work/bazel-6|$signed_in|g")" "$(printf '%s\nbuild\n--keep_going=0\n%s\n--keep_going=0\n--\n//:a' "$heap" "$remote")")"
check "the caller's --nokeep_going again after them in a test" "$(is "$(bazel_run "$work/bazel-7" 'test --nokeep_going //:a' \
  BUILD_SERVICE="$secret" "${oidc[@]}" | sed "s|$work/bazel-7|$signed_in|g")" "$(printf '%s\ntest\n--nokeep_going\n//:a\n%s\n--nokeep_going' "$heap" "$remote")")"
# The keep_going and jobs that Bazel takes last, with --config=remote expanded from .bazelrc's build:remote.
canonical() {
  python3 -I - "$script_dir/../../.bazelrc" "$@" << 'PY'
import sys

remote = [flag for line in open(sys.argv[1]) if line.startswith('build:remote ') for flag in line.split()[1:]]
keep = jobs = None
for arg in sys.argv[2:]:
    if arg == '--':
        break
    for flag in remote if arg == '--config=remote' else [arg]:
        name, _, value = flag.partition('=')
        if flag in ('-k', '--keep_going'):
            keep = '1'
        elif flag == '--nokeep_going':
            keep = '0'
        elif name == '--keep_going':
            keep = {'true': '1', 'yes': '1', 'false': '0', 'no': '0'}.get(value, value)
        elif name == '--jobs':
            jobs = value
print(f'keep_going={keep} jobs={jobs}')
PY
}
canonical_run() {
  local -a args
  mapfile -t args < <(bazel_run "$1" "$2" BUILD_SERVICE="$secret" "${oidc[@]}")
  canonical "${args[@]}"
}
mapfile -t remote_options <<< "$remote"
check "control: build:remote alone would make a build go on after an error" \
  "$(is "$(canonical build --keep_going=0 "${remote_options[@]}" -- //:a)" 'keep_going=1 jobs=256')"
check "a pull request's build stops at its first error, with the service's jobs" \
  "$(is "$(canonical_run "$work/bazel-8" 'build --keep_going=0 -- //:a')" 'keep_going=0 jobs=256')"
check "the required tests stop at the first error, with the service's jobs" \
  "$(is "$(canonical_run "$work/bazel-9" 'test --nokeep_going --jobs=8 //:a')" 'keep_going=0 jobs=256')"
check "main's build goes on after an error" "$(is "$(canonical_run "$work/bazel-10" 'build --keep_going=1 -- //:a')" 'keep_going=1 jobs=256')"
check "only the heap in another command, so its server is the same" \
  "$(is "$(bazel_run "$work/bazel-3" 'info' BUILD_SERVICE="$secret" "${oidc[@]}")" "$(printf '%s\ninfo' "$heap")")"
check "none without the secret" "$(is "$(bazel_run "$work/bazel-4" 'test //:a --jobs=8')" "$(printf 'test\n//:a\n--jobs=8')")"
failed=0
leave_resolver "$work/bazel-5"
env PATH="$work/bin:$PATH" RUNNER_TEMP="$work/bazel-5" BEP_DIR="$work/bazel-5/bazel-bep" FAKE_CURL_LOG=/dev/null FAKE_HOSTS="$work/bazel-5/hosts" \
  BUILD_SERVICE="$secret" "${oidc[@]}" FAKE_CURL_FAIL=generateIdToken \
  bash -c 'set -e; source "$1"; ci_bazel_prepare 60; echo prepared' step "$script_dir/ci-build-and-test.sh" > "$work/bazel-5.out" 2>&1 || failed=$?
check "a failed sign-in stops the step" "$(is "$failed:$(grep -c prepared "$work/bazel-5.out" || true)" 1:0)"

real_zstd=$(command -v zstd)
real_mkdir=$(type -P mkdir)
real_install=$(type -P install)
mkdir "$work/stop" "$work/kill" "$work/broken" "$work/marker" "$work/raw"
# The publish stopped before it starts, as a step timeout or a missing interpreter would stop it.
printf '%s\n' '#!/usr/bin/env bash' 'if [[ ${1-} == -I && ${2-} == - ]]; then cat > /dev/null; exit 124; fi' \
  "exec '$(command -v python3)' \"\$@\"" > "$work/stop/python3"
# The publish killed while it decompresses an execution log.
printf '%s\n' '#!/usr/bin/env bash' 'if [[ ${1-} == -dqc ]]; then kill -KILL "$PPID"; sleep 1; fi' \
  "exec '$real_zstd' \"\$@\"" > "$work/kill/zstd"
# An execution log that zstd cannot read.
printf '%s\n' '#!/usr/bin/env bash' 'if [[ ${1-} == -dqc ]]; then exit 1; fi' "exec '$real_zstd' \"\$@\"" > "$work/broken/zstd"
# No directory beside the upload directory: an earlier build-service.sh set the raw files aside there.
printf '%s\n' '#!/usr/bin/env bash' 'if [[ ${*: -1} == "$RUNNER_TEMP/bazel-bep.marker" ]]; then exit 1; fi' \
  "exec '$real_mkdir' \"\$@\"" > "$work/marker/mkdir"
# No private directory for Bazel's files.
printf '%s\n' '#!/usr/bin/env bash' 'if [[ ${*: -1} == */build-service/raw ]]; then exit 1; fi' \
  "exec '$real_install' \"\$@\"" > "$work/raw/install"
chmod +x "$work/stop/python3" "$work/kill/zstd" "$work/broken/zstd" "$work/marker/mkdir" "$work/raw/install"

# Runs a test through ci-build-and-test.sh as "Build and test" runs it, signed in when $3 is the
# secret, with the commands in $2 first on PATH.
step_test() {
  mkdir -p "$1/home"
  if [[ -n $3 ]]; then leave_resolver "$1"; fi
  printf '%s\n' 'startup --host_jvm_args=-Xmx4g' > "$1/home/.bazelrc"
  env -u BUILD_SERVICE PATH="$2:$work/bin:$PATH" HOME="$1/home" RUNNER_TEMP="$1" BEP_DIR="$1/bazel-bep" FAKE_CURL_LOG=/dev/null FAKE_HOSTS="$1/hosts" \
    BUILD_SERVICE_TAILNET="$tailnet" FAKE_BAZEL_ARGS="$1/args" ${3:+BUILD_SERVICE="$3"} "${oidc[@]}" bash -c 'source "$1"; ci_bazel_prepare 60
      ci_bazel_run test //:a --build_event_json_file="$BEP_DIR/bep.json" --execution_log_compact_file="$BEP_DIR/test-exec.binpb.zst"' \
    step "$script_dir/ci-build-and-test.sh" > "$1/run.out" 2>&1 || :
}
# Runs the record step's command, with the commands in $2 first on PATH.
record() {
  env PATH="$2:$PATH" RUNNER_TEMP="$1" TESTED_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa \
    bash "$script_dir/ci-build-and-test.sh" record github-actions example/fixture/1/1/ci > "$1/record.out" 2>&1 || :
}
# How many files under $1, compressed or not, name a private value.
named() {
  local file count=0
  while IFS= read -r -d '' file; do
    if { "$real_zstd" -dqc -- "$file" 2> /dev/null || cat -- "$file"; } | grep -q 'private\.test'; then count=$((count + 1)); fi
  done < <(find "$1" -type f -print0 2> /dev/null)
  echo "$count"
}
# How many of Bazel's two files $1 holds.
inputs() {
  local count=0 file
  for file in bep.json test-exec.binpb.zst; do
    if [[ -e $1/$file ]]; then count=$((count + 1)); fi
  done
  echo "$count"
}

echo "Signed in, Bazel writes its files into a private directory, and only redacted copies reach the upload directory:"
run_dir=$work/signed
step_test "$run_dir" "$work/bin" "$secret"
check "Bazel gets the private directory in place of the upload directory" \
  "$(is "$(grep -c -x -F -e "--build_event_json_file=$run_dir/build-service/raw/bep.json" \
    -e "--execution_log_compact_file=$run_dir/build-service/raw/test-exec.binpb.zst" "$run_dir/args")" 2)"
check "the upload directory gets both files, and neither names a private value" \
  "$(is "$(named "$run_dir/bazel-bep"):$(inputs "$run_dir/bazel-bep")" 0:2)"
check "the event file is JSON and keeps the instance" \
  "$(is "$(jq -r '.optionsParsed.cmdLine[] | select(startswith("--remote_instance_name"))' "$run_dir/bazel-bep/bep.json")" --remote_instance_name=rocq/legion-ci)"
check "nothing stays in the private directory" "$(is "$(find "$run_dir/build-service/raw" -type f | wc -l)" 0)"
check "Bazel's server gets an 8 GiB heap from the startup option before the command" \
  "$(is "$(head -n 2 "$run_dir/args")" "$(printf '%s\ntest' "$heap")")"
check "the home rc keeps its heap, so the inventory's Bazel servers beside the step keep theirs" \
  "$(is "$(< "$run_dir/home/.bazelrc")" 'startup --host_jvm_args=-Xmx4g')"

echo "A publish stopped before it starts leaves Bazel's files private, and a later one finishes it:"
run_dir=$work/stopped
step_test "$run_dir" "$work/stop" "$secret"
check "control: Bazel's files name the private values" "$(is "$(named "$run_dir/build-service/raw"):$(inputs "$run_dir/build-service/raw")" 2:2)"
json_size=$(wc -c < "$run_dir/build-service/raw/bep.json" 2> /dev/null || echo none)
plain_size=$( (zstd -dqc "$run_dir/build-service/raw/test-exec.binpb.zst" 2> /dev/null || echo none) | wc -c)
check "the upload directory holds no file that names a private value" "$(is "$(named "$run_dir/bazel-bep")" 0)"
check "it holds neither of Bazel's files" "$(is "$(inputs "$run_dir/bazel-bep")" 0)"
check "it holds the stopped-publish notice" "$(is "$(test -s "$run_dir/bazel-bep/REDACTION-INCOMPLETE.txt" && echo yes)" yes)"
check "the step reports the stopped publish" "$(contains "$(< "$run_dir/run.out")" '::error::build-service.sh publish ended with status 124')"
record "$run_dir" "$work/stop"
check "a record step stopped the same way uploads no file that names a private value" \
  "$(is "$(named "$run_dir/bazel-bep"):$(inputs "$run_dir/bazel-bep")" 0:0)"
record "$run_dir" "$work/bin"
check "a record step that is not stopped publishes both, and neither names a private value" \
  "$(is "$(named "$run_dir/bazel-bep"):$(inputs "$run_dir/bazel-bep")" 0:2)"
check "the event file keeps its size" "$(is "$(wc -c < "$run_dir/bazel-bep/bep.json" 2> /dev/null || echo missing)" "$json_size")"
check "the execution log keeps its size" "$(is "$( (zstd -dqc "$run_dir/bazel-bep/test-exec.binpb.zst" 2> /dev/null || echo missing) | wc -c)" "$plain_size")"
check "the notice is gone" "$(is "$(test -e "$run_dir/bazel-bep/REDACTION-INCOMPLETE.txt" && echo yes)" '')"

echo "With no directory beside the upload directory, the record step uploads no file that names a private value:"
run_dir=$work/marker-run
step_test "$run_dir" "$work/marker" "$secret"
record "$run_dir" "$work/marker"
check "the upload directory holds no file that names a private value" "$(is "$(named "$run_dir/bazel-bep")" 0)"
check "it holds both of Bazel's files" "$(is "$(inputs "$run_dir/bazel-bep")" 2)"

echo "A publish killed midway keeps the file it did not finish private:"
run_dir=$work/killed
step_test "$run_dir" "$work/kill" "$secret"
check "the upload directory holds no file that names a private value" "$(is "$(named "$run_dir/bazel-bep")" 0)"
check "it holds the finished event file and the notice, not the execution log" \
  "$(is "$(LC_ALL=C ls "$run_dir/bazel-bep" | tr '\n' ' ')" 'REDACTION-INCOMPLETE.txt bep.json ')"
record "$run_dir" "$work/bin"
check "the record step finishes it" "$(is "$(named "$run_dir/bazel-bep"):$(inputs "$run_dir/bazel-bep"):$(test -e "$run_dir/bazel-bep/REDACTION-INCOMPLETE.txt" || echo gone)" 0:2:gone)"

echo "A file that publish cannot redact stays private and is named:"
run_dir=$work/unreadable
step_test "$run_dir" "$work/broken" "$secret"
check "the upload directory holds no file that names a private value" "$(is "$(named "$run_dir/bazel-bep")" 0)"
check "it holds the event file and the list of left-out files" \
  "$(is "$(LC_ALL=C ls "$run_dir/bazel-bep" | tr '\n' ' ')" 'REDACTION-FAILED.txt bep.json ')"
check "the list names the first failure" \
  "$(contains "$(< "$run_dir/bazel-bep/REDACTION-FAILED.txt")" '^test-exec.binpb.zst: zstd exited 1 decompressing')"
check "the step reports it" "$(contains "$(< "$run_dir/run.out")" '::error::build-service.sh left out 1 file(s) it could not redact')"
check "the execution log stays private" "$(is "$(inputs "$run_dir/build-service/raw")" 1)"

echo "A sign-in that cannot make the private directory stops the step before Bazel starts:"
run_dir=$work/no-private
step_test "$run_dir" "$work/raw" "$secret"
check "Bazel does not start" "$(is "$(test -e "$run_dir/args" && echo started)" '')"
check "the step reports the failed sign-in" "$(contains "$(< "$run_dir/run.out")" '::error::Build service: the sign-in failed')"

echo "A value inside another is masked with the whole of the other where a 4 MiB read ends inside it:"
run_dir=$work/boundary
mkdir -p "$run_dir/build-service/raw" "$run_dir/bazel-bep"
long=docker://registry.private.test/private-project/runner@sha256:0123 short=private-project
printf '%s\n' "$long" "$short" > "$run_dir/build-service/redact"
before=${long%%"$short"*}
# Bytes before the long value, so that the first 4 MiB read ends $1 bytes after the short value.
padded() { head -c $(((1 << 22) - ${#before} - ${#short} - $1)) /dev/zero | tr '\0' a; printf '%s\n' "$long"; }
padded 1 > "$run_dir/build-service/raw/bep.json"
padded 2 | zstd -qc > "$run_dir/build-service/raw/test-exec.binpb.zst"
json_size=$(wc -c < "$run_dir/build-service/raw/bep.json")
plain_size=$(zstd -dqc "$run_dir/build-service/raw/test-exec.binpb.zst" | wc -c)
check "control: both private files name a private value" "$(is "$(named "$run_dir/build-service/raw")" 2)"
boundary_status=0
RUNNER_TEMP="$run_dir" bash "$script" publish > /dev/null 2>&1 || boundary_status=$?
check "publish exits 0 with both files, and neither names a private value" \
  "$(is "$boundary_status:$(named "$run_dir/bazel-bep"):$(inputs "$run_dir/bazel-bep")" 0:0:2)"
check "they keep their sizes" "$(is "$(wc -c < "$run_dir/bazel-bep/bep.json"):$(zstd -dqc "$run_dir/bazel-bep/test-exec.binpb.zst" | wc -c)" \
  "$json_size:$plain_size")"

echo "An event file that a cut-off write ends inside a value is masked from its last line's start; a cut log stays private:"
run_dir=$work/cut
mkdir -p "$run_dir/build-service/raw" "$run_dir/bazel-bep"
printf '%s\n' "$long" "$short" > "$run_dir/build-service/redact"
printf '{"id":1}\n{"image":"%s' "${long:0:${#long}-8}" > "$run_dir/build-service/raw/bep.json"
whole=$(printf 'spawn %s\n' "$long" | zstd -qc | wc -c)
printf 'spawn %s\n' "$long" | zstd -qc | head -c $((whole - 6)) > "$run_dir/build-service/raw/test-exec.binpb.zst"
check "control: the cut event file names the private host, and zstd refuses the cut log" "$(is "$(
  grep -c registry.private.test "$run_dir/build-service/raw/bep.json"):$(
  zstd -dqc "$run_dir/build-service/raw/test-exec.binpb.zst" > /dev/null 2>&1 || echo refused)" 1:refused)"
cut_status=0
RUNNER_TEMP="$run_dir" bash "$script" publish > /dev/null 2>&1 || cut_status=$?
check "the event file names no private value and keeps its size and its whole first event" "$(is "$cut_status:$(
  named "$run_dir/bazel-bep"):$(wc -c < "$run_dir/bazel-bep/bep.json"):$(sed -n 1p "$run_dir/bazel-bep/bep.json")" \
  "3:0:$((19 + ${#long} - 8)):{\"id\":1}")"
check "the cut log stays private and is named" "$(is "$(inputs "$run_dir/build-service/raw"):$(
  grep -c '^test-exec.binpb.zst: zstd exited' "$run_dir/bazel-bep/REDACTION-FAILED.txt")" 1:1)"

echo "A whole execution log whose last byte is the first byte of a value is published unchanged:"
run_dir=$work/whole
mkdir -p "$run_dir/build-service/raw" "$run_dir/bazel-bep"
printf '%s\n' "$long" > "$run_dir/build-service/redact"
printf 'spawn\x80\xb1\x91d' > "$work/whole.bin"
zstd -qc "$work/whole.bin" > "$run_dir/build-service/raw/test-exec.binpb.zst"
whole_status=0
RUNNER_TEMP="$run_dir" bash "$script" publish > /dev/null 2>&1 || whole_status=$?
check "publish exits 0 and the log keeps every byte" "$(is "$whole_status:$(
  zstd -dqc "$run_dir/bazel-bep/test-exec.binpb.zst" | cmp - "$work/whole.bin" 2>&1 && echo same)" 0:same)"

echo "A stopped command's files stay private, so the size snapshot counts what Bazel's server wrote after it:"
for code in 8 124 137 143 0; do
  run_dir=$work/stopped-$code
  FAKE_BAZEL_EXIT=$code FAKE_BAZEL_LATE=$run_dir/server step_test "$run_dir" "$work/bin" "$secret"
  kept=$(inputs "$run_dir/build-service/raw")
  : > "$run_dir/server.go"
  for _ in {1..100}; do if [[ -e $run_dir/server.done ]]; then break; fi; sleep 0.1; done
  RUNNER_TEMP="$run_dir" bash "$script_dir/ci-build-and-test.sh" sizes
  RUNNER_TEMP="$run_dir" bash "$script_dir/ci-build-and-test.sh" publish > /dev/null 2>&1
  want=2:1 label="exit $code: both files stay private; the snapshot and the published file hold the later event"
  if [[ $code == 0 ]]; then
    want=0:0 label="control, exit 0: Bazel ended, so publish ran at once and an event written after it is lost"
  fi
  check "$label" "$(is "$(test -e "$run_dir/server.done" && echo written):$kept:$(< "$run_dir/ci-build-and-test/bep.size"):$(
    grep -c before_stop "$run_dir/bazel-bep/bep.json"):$(named "$run_dir/bazel-bep")" \
    "written:${want%:*}:$(wc -c < "$run_dir/bazel-bep/bep.json"):${want#*:}:0")"
done

echo "Signed in, the disk floor stops Bazel, which ran with the build service's options, and its files stay private until the snapshot:"
run_dir=$work/floor
CI_DISK_FLOOR_BYTES=$((1 << 62)) FAKE_BAZEL_RUNS=1 step_test "$run_dir" "$work/bin" "$secret"
check "ci-disk-floor.py stopped the command and said why" \
  "$(is "$(grep -c '^::error title=Runner disk below its floor::Bazel test was stopped' "$run_dir/run.out")" 1)"
check "Bazel got the build service's options and the private directory" "$(is "$(grep -cxE -- \
  "--remote_instance_name=rocq/legion-ci|--build_event_json_file=$run_dir/build-service/raw/bep.json" "$run_dir/args")" 2)"
check "the stop (8, or 137 after the grace period) keeps both files private" "$(is "$(
  grep -cxE '8|137' "$run_dir/ci-build-and-test/test.exit"):$(inputs "$run_dir/build-service/raw"):$(inputs "$run_dir/bazel-bep")" 1:2:0)"
RUNNER_TEMP="$run_dir" bash "$script_dir/ci-build-and-test.sh" sizes
RUNNER_TEMP="$run_dir" bash "$script_dir/ci-build-and-test.sh" publish > /dev/null 2>&1
check "after the snapshot, publish moves both over with no private value" \
  "$(is "$(inputs "$run_dir/bazel-bep"):$(< "$run_dir/ci-build-and-test/bep.size"):$(named "$run_dir/bazel-bep")" \
    "2:$(wc -c < "$run_dir/bazel-bep/bep.json"):0")"

echo "After a stopped command, neither the record that \"Build and test\" saves before its last build nor a later"
echo "command publishes, also where the stop's own state files cannot be written:"
for later in record build full-record full-build; do
  run_dir=$work/held-$later
  mkdir -p "$run_dir/ci-build-and-test"
  if [[ $later == full-* ]]; then
    for file in held test.exit; do ln -s "$run_dir/absent/$file" "$run_dir/ci-build-and-test/$file"; done
  fi
  # As in ci.yaml: the record is a child of the step's shell, and a later command runs in that shell.
  leave_resolver "$run_dir"
  env -u BUILD_SERVICE PATH="$work/bin:$PATH" RUNNER_TEMP="$run_dir" BEP_DIR="$run_dir/bazel-bep" FAKE_CURL_LOG=/dev/null FAKE_HOSTS="$run_dir/hosts" \
    FAKE_BAZEL_ARGS="$run_dir/args" BUILD_SERVICE="$secret" "${oidc[@]}" LATER="$later" \
    TESTED_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa bash -c 'source "$1"; ci_bazel_prepare 60
      FAKE_BAZEL_EXIT=8 FAKE_BAZEL_LATE=$RUNNER_TEMP/server ci_bazel_run test //:a --build_event_json_file="$BEP_DIR/bep.json" \
        --execution_log_compact_file="$BEP_DIR/test-exec.binpb.zst" || :
      if [[ $LATER == *record ]]; then bash "$1" record github-actions example/fixture/1/1/ci || :; fi
      if [[ $LATER == *build ]]; then ci_bazel_run build //:a --build_event_json_file="$BEP_DIR/build.json" || :; fi' \
    step "$script_dir/ci-build-and-test.sh" > "$run_dir/run.out" 2>&1 || :
  check "$later: the stopped command's files stay private" "$(is "$(inputs "$run_dir/build-service/raw")" 2)"
  : > "$run_dir/server.go"
  for _ in {1..100}; do if [[ -e $run_dir/server.done ]]; then break; fi; sleep 0.1; done
  RUNNER_TEMP="$run_dir" bash "$script_dir/ci-build-and-test.sh" sizes
  record "$run_dir" "$work/bin"
  check "$later: after the snapshot, the record step publishes them, and the event file holds the later event" "$(is "$(
    test -e "$run_dir/server.done" && echo written):$(< "$run_dir/ci-build-and-test/bep.size"):$(grep -c before_stop "$run_dir/bazel-bep/bep.json"):$(
    named "$run_dir/bazel-bep"):$(find "$run_dir/build-service/raw" -type f | wc -l)" \
    "written:$(wc -c < "$run_dir/bazel-bep/bep.json"):1:0:0")"
done

echo "Compressed bytes that Bazel adds after publish first looks at a file are not published as plain text:"
run_dir=$work/late
mkdir -p "$run_dir/build-service/raw" "$run_dir/bazel-bep" "$work/late"
printf '%s\n' registry.private.test > "$run_dir/build-service/redact"
: > "$run_dir/build-service/raw/test-exec.binpb.zst"
printf 'spawn --remote_default_exec_properties=container-image=docker://registry.private.test/runner\n' |
  zstd -qc > "$work/late/frame.zst"
# python3 runs publish with a hook: the first read of the execution log that ends early, at its end,
# appends the compressed frame, as Bazel's log writer does after it opened the file.
cat > "$work/late/hook.py" << 'PY'
import builtins
import os
import sys

script, sys.argv = sys.argv[1], ['-', *sys.argv[2:]]
with open(os.environ['LATE_FRAME'], 'rb') as frame:
    late_bytes = frame.read()
real_open, real_read, real_builtin_open = os.open, os.read, builtins.open
paths, added = {}, set()


def late(path, got, asked):
    if path.endswith('/raw/test-exec.binpb.zst') and path not in added and len(got) < asked:
        added.add(path)
        with real_builtin_open(path, 'ab') as log:
            log.write(late_bytes)
        with real_builtin_open(os.environ['LATE_MARK'], 'w') as mark:
            mark.write('added\n')


def os_open(path, *args, **kwargs):
    fd = real_open(path, *args, **kwargs)
    paths[fd] = os.fspath(path)
    return fd


def os_read(fd, size):
    got = real_read(fd, size)
    late(paths.get(fd, ''), got, size)
    return got


class Watched:
    def __init__(self, file, path):
        self.file, self.path = file, path

    def read(self, size=-1):
        got = self.file.read(size)
        late(self.path, got, size if size >= 0 else len(got) + 1)
        return got

    def __enter__(self):
        return self

    def __exit__(self, *details):
        return self.file.__exit__(*details)

    def __getattr__(self, name):
        return getattr(self.file, name)


def watched_open(path, mode='r', *args, **kwargs):
    file = real_builtin_open(path, mode, *args, **kwargs)
    return Watched(file, os.fspath(path)) if mode == 'rb' else file


os.open, os.read, builtins.open = os_open, os_read, watched_open
exec(compile(script, '<publish>', 'exec'), {'__name__': '__main__'})
PY
printf '%s\n' '#!/usr/bin/env bash' \
  "if [[ \${1-} == -I && \${2-} == - ]]; then shift 2; exec '$(command -v python3)' -I '$work/late/hook.py' \"\$(cat)\" \"\$@\"; fi" \
  "exec '$(command -v python3)' \"\$@\"" > "$work/late/python3"
chmod +x "$work/late/python3"
late_status=0
PATH="$work/late:$PATH" RUNNER_TEMP="$run_dir" LATE_FRAME="$work/late/frame.zst" LATE_MARK="$work/late/mark" \
  bash "$script" publish > "$run_dir/out" 2>&1 || late_status=$?
check "control: the hook added the frame while publish read the log" "$(is "$(cat "$work/late/mark" 2> /dev/null)" added)"
check "control: the frame names a private value" "$(is "$(zstd -dqc "$work/late/frame.zst" | grep -c 'private\.test')" 1)"
check "the upload directory holds no file that names a private value, and the log stays private" \
  "$(is "$late_status:$(named "$run_dir/bazel-bep"):$(inputs "$run_dir/build-service/raw")" 3:0:1)"
late_status=0
RUNNER_TEMP="$run_dir" bash "$script" publish > /dev/null 2>&1 || late_status=$?
check "a later publish publishes the whole log masked" \
  "$(is "$late_status:$(named "$run_dir/bazel-bep"):$(zstd -dqc "$run_dir/bazel-bep/test-exec.binpb.zst" | wc -c)" \
    "0:0:$(zstd -dqc "$work/late/frame.zst" | wc -c)")"

echo "An execution log shorter than a zstd header stays private, and a later publish finds it whole:"
for written in 0 2; do
  run_dir=$work/short-$written
  mkdir -p "$run_dir/build-service/raw" "$run_dir/bazel-bep"
  printf '%s\n' registry.private.test > "$run_dir/build-service/redact"
  head -c "$written" "$work/late/frame.zst" > "$run_dir/build-service/raw/test-exec.binpb.zst"
  short_status=0
  RUNNER_TEMP="$run_dir" bash "$script" publish > /dev/null 2>&1 || short_status=$?
  check "$written bytes: publish exits 3, keeps the log and names it" "$(is "$short_status:$(inputs "$run_dir/build-service/raw"):$(
    grep -c '^test-exec.binpb.zst: .*shorter than a zstd header' "$run_dir/bazel-bep/REDACTION-FAILED.txt" 2> /dev/null)" 3:1:1)"
  cp "$work/late/frame.zst" "$run_dir/build-service/raw/test-exec.binpb.zst"
  short_status=0
  RUNNER_TEMP="$run_dir" bash "$script" publish > /dev/null 2>&1 || short_status=$?
  check "$written bytes: the next publish publishes it masked and drops the notice" "$(is "$short_status:$(named "$run_dir/bazel-bep"):$(
    zstd -dqc "$run_dir/bazel-bep/test-exec.binpb.zst" | wc -c):$(test -e "$run_dir/bazel-bep/REDACTION-FAILED.txt" || echo gone)" \
    "0:0:$(zstd -dqc "$work/late/frame.zst" | wc -c):gone")"
done

echo "Without a sign-in, Bazel writes into the upload directory, and publish changes nothing:"
run_dir=$work/unsigned
step_test "$run_dir" "$work/bin" ''
check "Bazel writes both files into the upload directory" "$(is "$(inputs "$run_dir/bazel-bep")" 2)"
cp "$run_dir/bazel-bep/bep.json" "$work/unsigned-bep.json"
publish_status=0
RUNNER_TEMP="$run_dir" bash "$script" publish > /dev/null 2>&1 || publish_status=$?
check "publish exits 0" "$(is "$publish_status" 0)"
check "the event file is unchanged" "$(is "$(cmp -s "$work/unsigned-bep.json" "$run_dir/bazel-bep/bep.json" && echo same)" same)"
check "the home rc keeps its heap" "$(is "$(< "$run_dir/home/.bazelrc")" 'startup --host_jvm_args=-Xmx4g')"

echo "Signed in or not, Bazel gets neither the OIDC request nor a secret, so no uploaded event file holds them:"
mkdir "$work/oidc-control"
env "${oidc[@]}" BUILD_SERVICE="$secret" BUILD_SERVICE_TAILNET="$tailnet" FAKE_BAZEL_ARGS="$work/oidc-control/args" \
  "$work/bin/bazel" test //:a --build_event_json_file="$work/oidc-control/bep.json"
check "control: a Bazel run with them writes the token, the URL, BUILD_SERVICE_TAILNET and the private values into the event file" \
  "$(is "$(grep -c -e '=request-token"' "$work/oidc-control/bep.json" || true):$(
    grep -c token.github.test "$work/oidc-control/bep.json" || true):$(jq --arg entry "--client_env=BUILD_SERVICE_TAILNET=$tailnet" \
    '[.optionsParsed.cmdLine[] | select(. == $entry)] | length' "$work/oidc-control/bep.json"):$(named "$work/oidc-control")" 1:1:1:1)"
run_dir=$work/no-oidc
mkdir "$run_dir"
env -u ACTIONS_ID_TOKEN_REQUEST_URL -u ACTIONS_ID_TOKEN_REQUEST_TOKEN PATH="$work/bin:$PATH" RUNNER_TEMP="$run_dir" \
  BEP_DIR="$run_dir/bazel-bep" FAKE_CURL_LOG=/dev/null FAKE_BAZEL_ARGS="$run_dir/args" BUILD_SERVICE="$secret" BUILD_SERVICE_TAILNET="$tailnet" \
  bash -c 'source "$1"; ci_bazel_prepare 60; ci_bazel_run test //:a --build_event_json_file="$BEP_DIR/bep.json"' \
  step "$script_dir/ci-build-and-test.sh" > "$run_dir/run.out" 2>&1 || :
check "no-oidc: with the secret and no OIDC request, the skipped sign-in leaves the event file in the upload directory" \
  "$(is "$(test -s "$run_dir/bazel-bep/bep.json" && echo written)" written)"
for run_dir in "$work/signed" "$work/unsigned" "$work/no-oidc"; do
  check "${run_dir##*/}: the uploaded event file names neither the token, the URL nor a private value" \
    "$(is "$(grep -c -e request-token -e token.github.test -e private-client "$run_dir/bazel-bep/bep.json" || true):$(
      named "$run_dir/bazel-bep")" 0:0)"
  check "${run_dir##*/}: it holds the rest of Bazel's client environment" "$(is "$(jq -r \
    '.optionsParsed.cmdLine[] | select(startswith("--client_env=RUNNER_TEMP="))' "$run_dir/bazel-bep/bep.json")" "--client_env=RUNNER_TEMP=$run_dir")"
done

echo "With the resolver that tailnet leaves, a sign-in dials the private endpoint at the private resolver's address:"
run BUILD_SERVICE="$secret" FAKE_HOSTS="$work/hosts-private" "${oidc[@]}"
check "exits 0" "$(is "$status" 0)"
check "dials the private endpoint" "$(contains "$out" '^--remote_executor=grpcs://buildbarn.private.test:443$')"
check "gives its credential helper the private name" \
  "$(contains "$out" "^--credential_helper=buildbarn.private.test=$runner/build-service/helper\$")"
check "reads the private endpoint's secret" "$(contains "$requests" build-service-buildbarn-endpoint/)"
check "pins the private address for the runner" "$(is "$(cat "$work/hosts-private" 2> /dev/null)" '10.9.8.7 buildbarn.private.test')"
for value in 10.0.0.53 10.9.8.7 buildbarn.private.test; do
  check "masks $value" "$(contains "$err" "^::add-mask::$value\$")"
done
printf '{"error":"connect to 10.9.8.7:443 failed after asking 10.0.0.53"}\n' > "$runner/build-service/raw/bep.json"
check "control: the event file names the address and the resolver" "$(contains "$(< "$runner/build-service/raw/bep.json")" 10.9.8.7)"
publish_status=0
RUNNER_TEMP="$runner" bash "$script" publish "$runner/published" > /dev/null 2>&1 || publish_status=$?
check "publish exits 0" "$(is "$publish_status" 0)"
published=$(cat "$runner/published/bep.json" 2> /dev/null || true)
check "publishes the event file with neither the address nor the resolver" \
  "$(is "$(contains "$published" error):$(contains "$published" 10.9.8.7):$(contains "$published" 10.0.0.53)" true:false:false)"

echo "With the resolver that tailnet leaves, a resolver that gives no address ends the sign-in with an error:"
run BUILD_SERVICE="$secret" FAKE_HOSTS="$work/hosts-empty" FAKE_DIG_EMPTY=1 "${oidc[@]}"
check "exits 1" "$(is "$status" 1)"
check "prints no option" "$(is "$out" '')"
check "reports the failure" "$(contains "$err" '::error::Build service: the sign-in failed')"
check "pins nothing" "$(is "$(cat "$work/hosts-empty" 2> /dev/null || true)" '')"

echo "With the resolver that tailnet leaves, an answer with no IPv4 address, such as a CNAME to the root, ends the sign-in with an error:"
run BUILD_SERVICE="$secret" FAKE_HOSTS="$work/hosts-root" FAKE_DIG_ROOT=1 "${oidc[@]}"
check "exits 1" "$(is "$status" 1)"
check "prints no option" "$(is "$out" '')"
check "pins nothing" "$(is "$(cat "$work/hosts-root" 2> /dev/null || true)" '')"
check "lists nothing for redaction" "$(is "$(cat "$runner/build-service/redact" 2> /dev/null || true)" '')"

echo "With the resolver that tailnet leaves, a lookup that prints an address and then fails ends the sign-in with an error:"
run BUILD_SERVICE="$secret" FAKE_HOSTS="$work/hosts-fail" FAKE_DIG_FAIL=1 "${oidc[@]}"
check "exits 1" "$(is "$status" 1)"
check "prints no option" "$(is "$out" '')"
check "reports the failure" "$(contains "$err" '::error::Build service: the sign-in failed')"
check "pins nothing" "$(is "$(cat "$work/hosts-fail" 2> /dev/null || true)" '')"
echo "With no resolver that tailnet left, a sign-in ends with an error that names the missing secret, also with BUILD_SERVICE_TAILNET in its environment:"
for given in "" "BUILD_SERVICE_TAILNET=$tailnet"; do
  no_resolver=1 run BUILD_SERVICE="$secret" ${given:+"$given"} "${oidc[@]}"
  check "exits 1" "$(is "$status" 1)"
  check "prints no option" "$(is "$out" '')"
  check "names the missing secret" "$(contains "$err" '^::error::Build service: .*BUILD_SERVICE_TAILNET')"
  check "sends no request" "$(is "$requests" '')"
  check "pins nothing" "$(is "$(cat "$runner/hosts" 2> /dev/null || true)" '')"
done

echo "tailnet prints join=true and masks each value only when the run has BUILD_SERVICE_TAILNET and BUILD_SERVICE:"
tailnet_run() {
  status=0
  out=$(env -u BUILD_SERVICE_TAILNET -u BUILD_SERVICE RUNNER_TEMP="$work" "$@" bash "$script" tailnet 2> "$work/tailnet-err") || status=$?
  err=$(< "$work/tailnet-err")
}
tailnet_run
check "without it, exits 0" "$(is "$status" 0)"
check "without it, prints nothing" "$(is "$out" '')"
check "without it, says why" "$(contains "$err" 'no private network, since this run has no BUILD_SERVICE_TAILNET secret')"
tailnet_run BUILD_SERVICE_TAILNET="$tailnet"
check "without BUILD_SERVICE, exits 0" "$(is "$status" 0)"
check "without BUILD_SERVICE, prints nothing" "$(is "$out" '')"
check "without BUILD_SERVICE, says why" "$(contains "$err" 'no private network, since this run has no BUILD_SERVICE secret to sign in with')"
check "without BUILD_SERVICE, leaves no resolver" "$(is "$(test -e "$work/build-service/resolver" && echo left)" '')"
tailnet_run BUILD_SERVICE="$secret" BUILD_SERVICE_TAILNET="$tailnet"
check "with it, prints join=true" "$(is "$status:$out" 0:join=true)"
for value in private-client private.test/tailnet tag:ci 10.0.0.53; do
  check "masks $value" "$(contains "$err" "^::add-mask::$value\$")"
done
check "with it, leaves the resolver for the sign-in" "$(is "$(cat "$work/build-service/resolver" 2> /dev/null)" 10.0.0.53)"
check "keeps the resolver where only the runner's user reads it" "$(is "$(stat -c %a "$work/build-service")" 700)"
tailnet_run BUILD_SERVICE="$secret" BUILD_SERVICE_TAILNET='{"client": "private-client", "audience": "private.test/tailnet", "tag": "tag:ci"}'
check "without the resolver, fails" "$(is "$(is "$status" 0)" false)"
tailnet_run BUILD_SERVICE="$secret" BUILD_SERVICE_TAILNET='{"client": "private%25client", "audience": "private.test/tailnet\nsecond-line", "tag": "tag:ci",
  "resolver": "10.0.0.53"}'
check "encodes % and a line break in a mask as the runner decodes them" \
  "$(is "$(contains "$err" '^::add-mask::private%2525client$'):$(contains "$err" '^::add-mask::private.test/tailnet%0Asecond-line$')" true:true)"
check "prints no later line of a value outside its mask" "$(is "$(contains "$err" '^second-line$')" false)"

echo "ci.yaml lets Build and test sign in only from a comparison base whose build-service.sh reads the resolver:"
base_check=$(PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir/../workflows/ci.yaml" << 'PY'
import sys

import yaml

steps = yaml.safe_load(open(sys.argv[1]))["jobs"]["ci"]["steps"]
print(next(step["run"] for step in steps if step.get("name") == "Check whether the comparison base can sign in"))
PY
)
base_run() {
  : > "$work/base-env"
  status=0
  out=$(GITHUB_WORKSPACE="$1" GITHUB_ENV="$work/base-env" bash -e -c "$base_check" 2>&1) || status=$?
  base_env=$(< "$work/base-env")
}
mkdir -p "$work/new-base/.github/scripts" "$work/old-base/.github/scripts" "$work/no-base"
cp "$script" "$work/new-base/.github/scripts/build-service.sh"
grep -vF 'dir/resolver' "$script" > "$work/old-base/.github/scripts/build-service.sh"
base_run "$work/new-base"
check "a base with this build-service.sh signs in, with no notice" "$(is "$status:$base_env:$out" 0::)"
base_run "$work/old-base"
check "a base whose build-service.sh does not read the resolver builds on the runner" \
  "$(is "$status:$base_env" 0:LEGION_BASE_SIGNS_IN=false)"
check "says so in one notice" "$(contains "$out" "^::notice::Build service: the comparison base's build-service.sh cannot sign in")"
base_run "$work/no-base"
check "a base without build-service.sh builds on the runner" "$(is "$status:$base_env" 0:LEGION_BASE_SIGNS_IN=false)"

summary "build-service.sh signs in, skips with a reason, and publishes only redacted files"

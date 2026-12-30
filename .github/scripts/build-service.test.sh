#!/usr/bin/env bash
# Tests build-service.sh and its use by ci-build-and-test.sh: the logged skip without the secret or
# an OIDC token, a sign-in that fails once both are there, the options and credential helper of a
# sign-in, where Bazel gets those options, and how only redacted copies of Bazel's files reach what
# CI uploads.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/build-service.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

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
  *'/projects/private-project/secrets/build-service-endpoint/'*) secret grpcs://builds.private.test:443 ;;
  *'/projects/private-project/secrets/build-service-audience/'*) secret private-audience ;;
  *'/projects/private-project/secrets/build-service-ca-certificate/'*) secret CERTIFICATE ;;
  *'/serviceAccounts/ci@private.test:generateIdToken') echo '{"token":"id-token"}' ;;
  *) echo "unexpected request: $url" >&2; exit 22 ;;
esac
SH
# bazel writes its arguments, the build service's options among them, into each event file and
# execution log it is given, as Bazel does.
cat > "$work/bin/bazel" << 'SH'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$FAKE_BAZEL_ARGS"
for arg; do
  case $arg in
    --build_event_json_file=*) jq -cn '{optionsParsed: {cmdLine: $ARGS.positional}}' --args -- "$@" > "${arg#*=}" ;;
    --execution_log_compact_file=*) printf 'spawn %s\n' "$*" | zstd -qf -o "${arg#*=}" ;;
  esac
done
SH
chmod +x "$work/bin/curl" "$work/bin/bazel"

secret='{"provider": "projects/1/providers/p", "account": "ci@private.test", "project": "private-project",
  "image": "docker://registry.private.test/runner@sha256:0123"}'
oidc=(ACTIONS_ID_TOKEN_REQUEST_URL='https://token.github.test/token?api-version=2.0' ACTIONS_ID_TOKEN_REQUEST_TOKEN=request-token)
case_number=0

# Runs build-service.sh with the given environment in a runner directory of its own.
run() {
  case_number=$((case_number + 1))
  runner="$work/runner-$case_number"
  mkdir "$runner"
  status=0
  env -u BUILD_SERVICE -u ACTIONS_ID_TOKEN_REQUEST_URL -u ACTIONS_ID_TOKEN_REQUEST_TOKEN \
    PATH="$work/bin:$PATH" RUNNER_TEMP="$runner" FAKE_CURL_LOG="$runner/requests" "$@" \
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
want=$(printf '%s\n' --config=remote --remote_executor=grpcs://builds.private.test:443 --remote_instance_name=rocq/legion-ci \
  "--tls_certificate=$runner/build-service/ca-certificate" "--credential_helper=builds.private.test=$runner/build-service/helper" \
  --remote_default_exec_properties=container-image=docker://registry.private.test/runner@sha256:0123 \
  --build_event_json_file_path_conversion=false)
check "prints the options" "$(is "$out" "$want")"
for value in projects/1/providers/p ci@private.test private-project docker://registry.private.test/runner@sha256:0123 \
  github-token federated-token access-token grpcs://builds.private.test:443 private-audience builds.private.test id-token; do
  check "masks $value" "$(contains "$err" "^::add-mask::$value\$")"
done
check "says it signed in" "$(contains "$err" 'Build service: signed in')"
check "makes a private directory for Bazel's files" "$(is "$(stat -c %a "$runner/build-service/raw" 2> /dev/null)" 700)"
helper="$runner/build-service/helper"
check "its credential helper gives the ID token" \
  "$(is "$("$helper" get <<< '{"uri": "https://builds.private.test"}')" '{"headers":{"Authorization":["Bearer id-token"]}}')"
helper_status=0
"$helper" other > /dev/null 2>&1 || helper_status=$?
check "its credential helper refuses another command" "$(is "$helper_status" 2)"
signed_in=$runner

echo "ci-build-and-test.sh adds the options after the others in each build and test:"
bazel_run() {
  env -u BUILD_SERVICE PATH="$work/bin:$PATH" RUNNER_TEMP="$1" BEP_DIR="$1/bazel-bep" FAKE_CURL_LOG="$1/requests" \
    FAKE_BAZEL_ARGS="$1/args" "${@:3}" bash -c 'source "$1"; ci_bazel_prepare 60; ci_bazel_run $2' \
    step "$script_dir/ci-build-and-test.sh" "$2" 2> /dev/null
  cat "$1/args"
}
remote=$(printf '%s\n' "$out")
check "after --jobs in a test" "$(is "$(bazel_run "$work/bazel-1" 'test //:a --jobs=8' BUILD_SERVICE="$secret" "${oidc[@]}" \
  | sed "s|$work/bazel-1|$signed_in|g")" "$(printf 'test\n//:a\n--jobs=8\n%s' "$remote")")"
check "before -- in a build" "$(is "$(bazel_run "$work/bazel-2" 'build --jobs=100 -- //:a' BUILD_SERVICE="$secret" "${oidc[@]}" \
  | sed "s|$work/bazel-2|$signed_in|g")" "$(printf 'build\n--jobs=100\n%s\n--\n//:a' "$remote")")"
check "not in another command" "$(is "$(bazel_run "$work/bazel-3" 'info' BUILD_SERVICE="$secret" "${oidc[@]}")" info)"
check "none without the secret" "$(is "$(bazel_run "$work/bazel-4" 'test //:a --jobs=8')" "$(printf 'test\n//:a\n--jobs=8')")"
failed=0
env PATH="$work/bin:$PATH" RUNNER_TEMP="$work/bazel-5" BEP_DIR="$work/bazel-5/bazel-bep" FAKE_CURL_LOG=/dev/null \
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
  mkdir -p "$1"
  env -u BUILD_SERVICE PATH="$2:$work/bin:$PATH" RUNNER_TEMP="$1" BEP_DIR="$1/bazel-bep" FAKE_CURL_LOG=/dev/null \
    FAKE_BAZEL_ARGS="$1/args" ${3:+BUILD_SERVICE="$3"} "${oidc[@]}" bash -c 'source "$1"; ci_bazel_prepare 60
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

echo "Without a sign-in, Bazel writes into the upload directory, and publish changes nothing:"
run_dir=$work/unsigned
step_test "$run_dir" "$work/bin" ''
check "Bazel writes both files into the upload directory" "$(is "$(inputs "$run_dir/bazel-bep")" 2)"
cp "$run_dir/bazel-bep/bep.json" "$work/unsigned-bep.json"
publish_status=0
RUNNER_TEMP="$run_dir" bash "$script" publish > /dev/null 2>&1 || publish_status=$?
check "publish exits 0" "$(is "$publish_status" 0)"
check "the event file is unchanged" "$(is "$(cmp -s "$work/unsigned-bep.json" "$run_dir/bazel-bep/bep.json" && echo same)" same)"

summary "build-service.sh signs in, skips with a reason, and publishes only redacted files"

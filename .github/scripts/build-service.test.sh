#!/usr/bin/env bash
# Tests build-service.sh and its use by ci-build-and-test.sh: the logged skip without the secret or
# an OIDC token, a sign-in that fails once both are there, the options and credential helper of a
# sign-in, where Bazel gets those options, and the redaction of what CI uploads.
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
cat > "$work/bin/bazel" << 'SH'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$FAKE_BAZEL_ARGS"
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

echo "redact replaces each private value in what CI uploads:"
bep="$signed_in/bazel-bep"
mkdir -p "$bep/test-reports"
jq -c -n --arg options "$out" '{optionsParsed: {cmdLine: ($options | split("\n"))}}' > "$bep/bep.json"
printf 'spawn platform container-image=docker://registry.private.test/runner@sha256:0123 on builds.private.test\n' |
  zstd -q -o "$bep/test-exec.binpb.zst"
printf '<testsuites/>\n' > "$bep/test-reports/test.xml"
cp "$bep/test-reports/test.xml" "$work/test.xml"
plain_size=$(zstd -dqc "$bep/test-exec.binpb.zst" | wc -c)
json_size=$(wc -c < "$bep/bep.json")
leaks() { { cat "$bep/bep.json"; zstd -dqc "$bep/test-exec.binpb.zst"; } | grep -c -E 'private|providers/p' || true; }
check "control: the files name the private values" "$(is "$(leaks)" 2)"
redact_status=0
RUNNER_TEMP="$signed_in" bash "$script" redact > /dev/null 2>&1 || redact_status=$?
check "exits 0" "$(is "$redact_status" 0)"
check "no file names a private value" "$(is "$(leaks)" 0)"
check "the event file keeps its size and is JSON" "$(is "$(wc -c < "$bep/bep.json"):$(jq -e .optionsParsed > /dev/null < "$bep/bep.json" && echo json)" "$json_size:json")"
check "the execution log keeps its size" "$(is "$(zstd -dqc "$bep/test-exec.binpb.zst" | wc -c)" "$plain_size")"
check "the event file keeps the instance" "$(contains "$(< "$bep/bep.json")" 'rocq/legion-ci')"
check "a file without them is unchanged" "$(cmp -s "$work/test.xml" "$bep/test-reports/test.xml" && echo true || echo false)"
check "it leaves no raw or partial copy" "$(is "$(ls -d "$bep".* 2> /dev/null)" '')"

echo "Only finished, redacted files reach the upload directory that ci-build-and-test.sh record leaves:"
real_python=$(command -v python3)
real_zstd=$(command -v zstd)
mkdir "$work/shim" "$work/kill" "$work/broken"
# The redactor stopped before it starts, as a step timeout or a missing interpreter would stop it.
printf '%s\n' '#!/usr/bin/env bash' 'if [[ ${1-} == -I && ${2-} == - ]]; then cat > /dev/null; exit 124; fi' \
  "exec '$real_python' \"\$@\"" > "$work/shim/python3"
# The redactor killed while it decompresses an execution log.
printf '%s\n' '#!/usr/bin/env bash' 'if [[ $* == *-d* ]]; then kill -KILL "$PPID"; sleep 1; fi' \
  "exec '$real_zstd' \"\$@\"" > "$work/kill/zstd"
# An execution log that zstd cannot read.
printf '%s\n' '#!/usr/bin/env bash' 'if [[ $* == *-d* ]]; then exit 1; fi' "exec '$real_zstd' \"\$@\"" > "$work/broken/zstd"
chmod +x "$work/shim/python3" "$work/kill/zstd" "$work/broken/zstd"
fixture() {
  mkdir -p "$1/build-service" "$1/bazel-bep"
  printf 'builds.private.test\n' > "$1/build-service/redact"
  printf '{"optionsParsed":{"cmdLine":["--remote_executor=grpcs://builds.private.test:443"]}}\n' > "$1/bazel-bep/bep.json"
  printf 'spawn on builds.private.test\n' | "$real_zstd" -q -o "$1/bazel-bep/test-exec.binpb.zst"
}
# How many files of the upload directory, compressed or not, name the value.
named() {
  local file count=0
  while IFS= read -r -d '' file; do
    if { "$real_zstd" -dqc -- "$file" 2> /dev/null || cat -- "$file"; } | grep -q builds.private.test; then count=$((count + 1)); fi
  done < <(find "$1/bazel-bep" -type f -print0)
  echo "$count"
}
# How many of the two upload inputs the upload directory holds.
inputs() {
  local count=0 file
  for file in bep.json test-exec.binpb.zst; do
    if [[ -e $1/bazel-bep/$file ]]; then count=$((count + 1)); fi
  done
  echo "$count"
}
record() {
  local status=0
  env PATH="$2:$PATH" RUNNER_TEMP="$1" TESTED_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa \
    bash "$script_dir/ci-build-and-test.sh" record github-actions example/fixture/1/1/ci > "$1/record.out" 2>&1 || status=$?
  echo "$status"
}
fixture "$work/record-plain"
check "control: both upload inputs name the value before the record step" "$(is "$(named "$work/record-plain")" 2)"
record "$work/record-plain" "$work/bin" > /dev/null
check "control: an unstopped redaction keeps both upload inputs, and neither names the value" \
  "$(is "$(named "$work/record-plain"):$(inputs "$work/record-plain")" 0:2)"
fixture "$work/record-stopped"
record "$work/record-stopped" "$work/shim" > /dev/null
check "a redaction stopped before it starts uploads no file that names the value" "$(is "$(named "$work/record-stopped")" 0)"
check "it uploads the interrupted-redaction marker" "$(is "$(test -s "$work/record-stopped/bazel-bep/REDACTION-INCOMPLETE.txt" && echo yes)" yes)"
check "it uploads neither raw input" "$(is "$(inputs "$work/record-stopped")" 0)"
check "it reports the stopped redaction" "$(contains "$(< "$work/record-stopped/record.out")" '::error::build-service.sh: the redaction ended with status 124')"
fixture "$work/killed"
killed_status=0
env PATH="$work/kill:$PATH" RUNNER_TEMP="$work/killed" bash "$script" redact > /dev/null 2>&1 || killed_status=$?
check "a redaction killed midway exits non-zero" "$(is "$((killed_status != 0))" 1)"
check "it leaves only the marker to upload" "$(is "$(ls "$work/killed/bazel-bep")" REDACTION-INCOMPLETE.txt)"
check "a second call finishes it from the raw copy" \
  "$(RUNNER_TEMP="$work/killed" bash "$script" redact > /dev/null 2>&1 && is "$(named "$work/killed"):$(ls "$work/killed/bazel-bep" | wc -l)" 0:2)"
fixture "$work/unreadable"
unreadable_status=0
env PATH="$work/broken:$PATH" RUNNER_TEMP="$work/unreadable" bash "$script" redact > /dev/null 2> "$work/unreadable.err" || unreadable_status=$?
check "a file it cannot redact makes it exit 3" "$(is "$unreadable_status" 3)"
check "it leaves that file out and keeps the others, redacted" \
  "$(is "$(named "$work/unreadable"):$(LC_ALL=C ls "$work/unreadable/bazel-bep" | tr '\n' ' ')" '0:REDACTION-FAILED.txt bep.json ')"
check "it names the first failure" "$(contains "$(< "$work/unreadable/bazel-bep/REDACTION-FAILED.txt")" '^test-exec.binpb.zst: zstd exited 1 decompressing')"

echo "redact changes nothing after no sign-in:"
mkdir -p "$work/runner-unsigned/bazel-bep"
printf 'grpcs://builds.private.test:443\n' > "$work/runner-unsigned/bazel-bep/bep.json"
RUNNER_TEMP="$work/runner-unsigned" bash "$script" redact
check "the file is unchanged" "$(is "$(< "$work/runner-unsigned/bazel-bep/bep.json")" grpcs://builds.private.test:443)"

summary "build-service.sh signs in, skips with a reason, and redacts"

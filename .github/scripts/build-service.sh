#!/usr/bin/env bash
# Moves CI's Bazel actions to the operator's build service (bazel/remote/README.md).
#
#   build-service.sh sign-in        Prints the Bazel options that run the actions on the build
#                                   service. ci-build-and-test.sh adds them to each build and test.
#   build-service.sh publish [DIR]  Moves each event file and execution log that Bazel wrote into
#                                   the private $RUNNER_TEMP/build-service/raw over to DIR
#                                   ($RUNNER_TEMP/bazel-bep by default), each value that sign-in
#                                   listed replaced with x's.
#   build-service.sh tailnet        Masks the values of BUILD_SERVICE_TAILNET, leaves its resolver
#                                   in the private $RUNNER_TEMP/build-service for sign-in, and
#                                   prints join=true as a step output when the run has that secret
#                                   and BUILD_SERVICE, else nothing.
#
# CI uploads DIR as a public artifact, and Bazel writes its options into its event files and
# execution logs. So once this job signs in, ci-build-and-test.sh gives Bazel the private directory
# in place of DIR, and only a finished, redacted copy reaches DIR. A file that publish could not
# redact stays private and is named in DIR/REDACTION-FAILED.txt. A publish that stopped leaves
# DIR/REDACTION-INCOMPLETE.txt, and a later publish carries on from the private copies.
#
# sign-in prints nothing, says why on stderr, and exits 0 when this job may not sign in: the run has
# no BUILD_SERVICE secret (GitHub gives a fork's pull request none), or the job has no OIDC token (no
# `id-token: write`). The actions then run on this runner. When the job may sign in, a sign-in that
# fails, or that finds no resolver from tailnet, exits 1 with an error, so a broken sign-in cannot
# pass for a run on this runner.
#
# BUILD_SERVICE is JSON: the workload identity provider, the service account, the project that
# holds the build service's caller values, and the workers' image. Each names a private address,
# which no file of this public repository may name, so each is masked in the log as it is read.
#
# BUILD_SERVICE_TAILNET is JSON: the tailnet client and audience and tag that a step before "Build
# and test" joins the build service's private network with, and the private network's resolver.
# Only the steps before "Build and test" read it, since Bazel writes its whole environment into its
# event file, a public artifact. Sign-in asks the resolver that tailnet left for the endpoint's
# address and pins it for this runner, since the tailnet's own DNS gives that name no private address.
set -euo pipefail
shopt -s inherit_errexit

dir=${RUNNER_TEMP:?}/build-service

# The runner decodes %25, %0D and %0A in a command's value, so each is encoded first: the mask then
# matches the value itself, and no later line of a value is printed outside the command.
mask() {
  local value
  for value in "$@"; do
    value=${value//'%'/%25} value=${value//$'\r'/%0D} value=${value//$'\n'/%0A}
    printf '::add-mask::%s\n' "$value" >&2
  done
}

post() {
  if [[ -n ${2:-} ]]; then
    curl -fsS --retry 3 --max-time 30 -H 'Content-Type: application/json' -H @<(printf 'Authorization: Bearer %s' "$2") -d @- "$1"
  else
    curl -fsS --retry 3 --max-time 30 -H 'Content-Type: application/json' -d @- "$1"
  fi
}

sign_in() {
  if [[ -z ${BUILD_SERVICE:-} ]]; then
    echo 'Build service: skipped, since this run has no BUILD_SERVICE secret. The actions run on this runner.' >&2
    return 0
  fi
  if [[ -z ${ACTIONS_ID_TOKEN_REQUEST_URL:-} || -z ${ACTIONS_ID_TOKEN_REQUEST_TOKEN:-} ]]; then
    echo 'Build service: skipped, since this job may not request an OIDC token. The actions run on this runner.' >&2
    return 0
  fi
  if [[ ! -s $dir/resolver ]]; then
    echo '::error::Build service: no private network to sign in through, since "build-service.sh tailnet" left no resolver. A run with the BUILD_SERVICE secret also needs the BUILD_SERVICE_TAILNET secret.' >&2
    exit 1
  fi
  trap 'echo "::error::Build service: the sign-in failed (build-service.sh line $LINENO)." >&2; exit 1' ERR
  local key value provider account project image
  for key in provider account project image; do
    value=$(jq -er --arg key "$key" '.[$key] | strings | select(. != "")' <<< "$BUILD_SERVICE")
    mask "$value"
    printf -v "$key" '%s' "$value"
  done
  local audience github federated as access name endpoint host resolver address answers line
  # The provider's condition, in agent-infra where no pull request of this repository can edit it,
  # admits a GitHub-hosted job of any of this owner's repositories on a pull_request, push or
  # workflow_dispatch event, and only when the job names the build-service environment.
  audience=//iam.googleapis.com/$provider
  github=$(curl -fsS --retry 3 --max-time 30 -H @<(printf 'Authorization: Bearer %s' "$ACTIONS_ID_TOKEN_REQUEST_TOKEN") \
    "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=$(jq -rn --arg a "$audience" '$a | @uri')" | jq -er .value)
  mask "$github"
  federated=$(jq -n --arg a "$audience" --arg t "$github" '{audience: $a, subjectToken: $t,
      grantType: "urn:ietf:params:oauth:grant-type:token-exchange", scope: "https://www.googleapis.com/auth/cloud-platform",
      requestedTokenType: "urn:ietf:params:oauth:token-type:access_token", subjectTokenType: "urn:ietf:params:oauth:token-type:jwt"}' |
    post https://sts.googleapis.com/v1/token | jq -er .access_token)
  mask "$federated"
  as=https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/$account
  access=$(jq -n '{scope: ["https://www.googleapis.com/auth/cloud-platform"]}' | post "$as:generateAccessToken" "$federated" | jq -er .accessToken)
  mask "$access"
  for name in buildbarn-endpoint audience ca-certificate; do
    curl -fsS --retry 3 --max-time 30 -H @<(printf 'Authorization: Bearer %s' "$access") \
      "https://secretmanager.googleapis.com/v1/projects/$project/secrets/build-service-$name/versions/latest:access" |
      jq -er .payload.data | base64 -d > "$dir/$name"
  done
  endpoint=$(< "$dir/buildbarn-endpoint")
  mask "$endpoint" "$(< "$dir/audience")"
  [[ $endpoint =~ ^grpcs://([A-Za-z0-9.-]+)(:[0-9]+)?$ ]]
  host=${BASH_REMATCH[1]}
  mask "$host"
  resolver=$(< "$dir/resolver")
  mask "$resolver"
  # A failed lookup fails the sign-in. Only a dotted-quad answer passes: dig +short also prints
  # CNAME targets, and "." among them.
  answers=$(dig +short +time=5 +tries=3 "@$resolver" "$host" A)
  address=
  while read -r line; do
    if [[ $line =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]]; then address=$line && break; fi
  done <<< "$answers"
  [[ -n $address ]]
  mask "$address"
  printf '%s %s\n' "$address" "$host" | sudo tee -a /etc/hosts > /dev/null
  # The token lasts an hour, past the 60 minutes that "Build and test" may take.
  jq -n --rawfile a "$dir/audience" '{audience: ($a | rtrimstr("\n")), includeEmail: true}' |
    post "$as:generateIdToken" "$federated" | jq -er .token > "$dir/token"
  mask "$(< "$dir/token")"
  printf '%s\n' '#!/usr/bin/env bash' '[[ $1 == get ]] || exit 2' \
    "printf '{\"headers\":{\"Authorization\":[\"Bearer %s\"]}}\\n' \"\$(< '$dir/token')\"" > "$dir/helper"
  chmod 700 "$dir/helper"
  printf '%s\n' "$endpoint" "$host" "$image" "$account" "$provider" "$project" "$resolver" "$address" > "$dir/redact"
  install -d -m 700 "$dir/raw"
  echo 'Build service: signed in. The actions run on its workers.' >&2
  # The instance is not private: agent-infra's build-service admits this account on it alone.
  # The service announces ZSTD, so the transfers between the runner and the service are compressed. Bazel
  # downloads each test's test.log, the test's standard output, whatever --remote_download_regex says
  # (Bazel 8.9.0 RemoteExecutionService downloads every remote action's stdout and stderr), and those logs
  # are most of what a job downloads.
  printf '%s\n' --config=remote "--remote_executor=$endpoint" --remote_instance_name=rocq/legion-ci \
    "--tls_certificate=$dir/ca-certificate" "--credential_helper=$host=$dir/helper" \
    "--remote_default_exec_properties=container-image=$image" \
    --build_event_json_file_path_conversion=false --remote_cache_compression
}

publish() {
  local bep=${1:-$RUNNER_TEMP/bazel-bep} status=0
  bep=${bep%/}
  [[ -d $dir/raw ]] || return 0
  # Exits 0 when it moved every file and 3 when it left some out. Any other status leaves the files it
  # did not finish in $dir/raw.
  python3 -I - "$dir/redact" "$dir/raw" "$dir/partial" "$bep" <<'PY' || status=$?
import os
import subprocess
import sys

# Each byte of each value becomes an x, so the lengths that protocol buffers record stay right.
with open(sys.argv[1], 'rb') as listed:
    values = sorted({value for value in listed.read().split(b'\n') if value}, key=len, reverse=True)
raw, partial, public = sys.argv[2], sys.argv[3], sys.argv[4]
ZSTD = b'\x28\xb5\x2f\xfd'
CHUNK = 1 << 22
keep = max(map(len, values), default=1) - 1


def mask(data, held=()):
    """Returns data with each byte of each value's occurrences made an x, and the spans of those bytes.

    Every occurrence counts, overlapping or inside another value's, so no replacement of one value can
    hide the rest of another. held lists the spans at the start of data that earlier data covered."""
    spans = list(held)
    for value in values:
        start = data.find(value)
        while start >= 0:
            spans.append((start, start + len(value)))
            start = data.find(value, start + 1)
    out = bytearray(data)
    for start, end in spans:
        out[start:end] = b'x' * (end - start)
    return bytes(out), spans


def clean(data):
    return mask(data)[0]


def cut_off(data):
    """Where the last line of event text starts when a cut-off write left it without its newline.

    Bazel ends each JSON event with a newline. Only the last keep bytes can hold the start of a value that
    the cut left, and data holds at least those."""
    return len(data) if data.endswith(b'\n') else data.rfind(b'\n') + 1


def stream(read, write, text):
    """Copies read's bytes to write masked, until the first read that returns nothing.

    It holds back the last keep bytes as read, not masked, so that a value that starts in them is found
    whole with the next bytes; held carries the spans that already cover some of them. At the end of event
    text it also masks a last line that a cut-off write left. A cut execution log needs no such step: zstd
    refuses a frame that stops early."""
    tail, held = b'', []
    while True:
        chunk = read(CHUNK)
        data = tail + chunk
        masked, spans = mask(data, held)
        if not chunk:
            cut = cut_off(data) if text else len(data)
            write(masked[:cut] + b'x' * (len(data) - cut))
            return
        cut = max(len(data) - keep, 0)
        write(masked[:cut])
        tail = data[cut:]
        held = [(max(start, cut) - cut, end - cut) for start, end in spans if end > cut]


def redact(source, target):
    # One descriptor both tells a compressed file from a plain one and reads it, and the first end of
    # the file ends it. So bytes that Bazel adds after the first look cannot pass as plain text. An
    # execution log shorter than a zstd header is not finished, so it stays private for a later publish.
    fd = os.open(source, os.O_RDONLY)
    try:
        head = b''
        while len(head) < len(ZSTD):
            more = os.read(fd, len(ZSTD) - len(head))
            if not more:
                break
            head += more
        if len(head) < len(ZSTD) and source.endswith('.zst'):
            raise RuntimeError(f'{len(head)} bytes, shorter than a zstd header, so not finished')
        with open(target, 'wb') as out:
            if head != ZSTD:
                pending, ended = [head], len(head) < len(ZSTD)
                stream(lambda size: pending.pop() if pending else b'' if ended else os.read(fd, size), out.write, True)
            else:
                os.lseek(fd, 0, os.SEEK_SET)
                unzip = subprocess.Popen(['zstd', '-dqc'], stdin=fd, stdout=subprocess.PIPE)
                rezip = subprocess.Popen(['zstd', '-qc'], stdin=subprocess.PIPE, stdout=out)
                try:
                    stream(unzip.stdout.read, rezip.stdin.write, False)
                finally:
                    rezip.stdin.close()
                if unzip.wait() or rezip.wait():
                    raise RuntimeError(f'zstd exited {unzip.returncode} decompressing and {rezip.returncode} compressing')
    finally:
        os.close(fd)


failures = []
for root, _, names in os.walk(raw):
    for name in sorted(names):
        relative = os.path.relpath(os.path.join(root, name), raw)
        source, target = os.path.join(raw, relative), os.path.join(partial, relative)
        try:
            os.makedirs(os.path.dirname(target), exist_ok=True)
            redact(source, target)
            os.makedirs(os.path.dirname(os.path.join(public, relative)), exist_ok=True)
            # A rename on one file system: DIR gets the whole redacted file or none of it.
            os.replace(target, os.path.join(public, relative))
            os.remove(source)
        except Exception as error:
            if os.path.lexists(target):
                os.remove(target)
            failures.append(clean(f'{relative}: {error}'.encode()).decode(errors='replace'))
for note in 'REDACTION-INCOMPLETE.txt', 'REDACTION-FAILED.txt':
    if os.path.lexists(os.path.join(public, note)):
        os.remove(os.path.join(public, note))
if failures:
    os.makedirs(partial, exist_ok=True)
    os.makedirs(public, exist_ok=True)
    with open(os.path.join(partial, 'REDACTION-FAILED.txt'), 'w') as file:
        file.write('build-service.sh left out these files, which it could not redact, the first failure first:\n')
        file.write('\n'.join(failures) + '\n')
    os.replace(os.path.join(partial, 'REDACTION-FAILED.txt'), os.path.join(public, 'REDACTION-FAILED.txt'))
    print(f'::error::build-service.sh left out {len(failures)} file(s) it could not redact, first {failures[0]}', file=sys.stderr)
    sys.exit(3)
PY
  if [[ $status != 0 && $status != 3 ]]; then
    echo "::error::build-service.sh publish ended with status $status, so $bep lacks the event files it did not finish." >&2
    mkdir -p -- "$bep" && printf '%s\n' "build-service.sh publish ended with status $status at $(date -u +%FT%TZ)." \
      "The event files and execution logs it did not finish hold the build service's private names, so they are not here." \
      > "$bep/REDACTION-INCOMPLETE.txt" || :
  fi
  return "$status"
}

tailnet() {
  if [[ -z ${BUILD_SERVICE_TAILNET:-} ]]; then
    echo 'Build service: no private network, since this run has no BUILD_SERVICE_TAILNET secret.' >&2
    return 0
  fi
  if [[ -z ${BUILD_SERVICE:-} ]]; then
    echo 'Build service: no private network, since this run has no BUILD_SERVICE secret to sign in with.' >&2
    return 0
  fi
  local key value
  for key in client audience tag resolver; do
    value=$(jq -er --arg key "$key" '.[$key] | strings | select(. != "")' <<< "$BUILD_SERVICE_TAILNET")
    mask "$value"
  done
  install -d -m 700 "$dir"
  printf '%s\n' "$value" > "$dir/resolver"
  echo join=true
}

case ${1:-} in
  sign-in) sign_in ;;
  publish) publish "${2:-}" ;;
  tailnet) tailnet ;;
  *)
    echo 'usage: build-service.sh sign-in | build-service.sh publish [DIR] | build-service.sh tailnet' >&2
    exit 2
    ;;
esac

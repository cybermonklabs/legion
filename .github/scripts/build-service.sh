#!/usr/bin/env bash
# Moves CI's Bazel actions to the operator's build service (bazel/remote/README.md).
#
#   build-service.sh sign-in       Prints the Bazel options that run the actions on the build
#                                  service. ci-build-and-test.sh adds them to each build and test.
#   build-service.sh redact [DIR]  Replaces with x's, in each file under DIR ($RUNNER_TEMP/bazel-bep
#                                  by default), each value that sign-in listed. CI uploads that
#                                  directory as a public artifact, and Bazel writes its options into
#                                  its event files and execution logs. Until the redacted copy is
#                                  complete, DIR holds only REDACTION-INCOMPLETE.txt, so an
#                                  interrupted or failed redaction uploads no raw file. A file it
#                                  could not redact is left out and named in REDACTION-FAILED.txt.
#
# sign-in prints nothing, says why on stderr, and exits 0 when this job may not sign in: the run has
# no BUILD_SERVICE secret (GitHub gives a fork's pull request none), or the job has no OIDC token (no
# `id-token: write`). The actions then run on this runner. When the job may sign in, a sign-in that
# fails exits 1 with an error, so a broken sign-in cannot pass for a run on this runner.
#
# BUILD_SERVICE is JSON: the workload identity provider, the service account, the project that
# holds the build service's caller values, and the workers' image. Each names a private address,
# which no file of this public repository may name, so each is masked in the log as it is read.
set -euo pipefail
shopt -s inherit_errexit

dir=${RUNNER_TEMP:?}/build-service

mask() {
  local value
  for value in "$@"; do printf '::add-mask::%s\n' "$value" >&2; done
}

post() {
  curl -fsS --retry 3 --max-time 30 -H 'Content-Type: application/json' ${2:+-H "Authorization: Bearer $2"} -d @- "$1"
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
  trap 'echo "::error::Build service: the sign-in failed (build-service.sh line $LINENO)." >&2; exit 1' ERR
  local key value provider account project image
  for key in provider account project image; do
    value=$(jq -er --arg key "$key" '.[$key] | strings | select(. != "")' <<< "$BUILD_SERVICE")
    mask "$value"
    printf -v "$key" '%s' "$value"
  done
  local audience github federated as access name endpoint host
  # The provider's condition, in agent-infra where no pull request of this repository can edit it,
  # admits this repository's runs on GitHub-hosted runners.
  audience=//iam.googleapis.com/$provider
  github=$(curl -fsS --retry 3 --max-time 30 -H "Authorization: Bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" \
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
  install -d -m 700 "$dir"
  for name in endpoint audience ca-certificate; do
    curl -fsS --retry 3 --max-time 30 -H "Authorization: Bearer $access" \
      "https://secretmanager.googleapis.com/v1/projects/$project/secrets/build-service-$name/versions/latest:access" |
      jq -er .payload.data | base64 -d > "$dir/$name"
  done
  endpoint=$(< "$dir/endpoint")
  mask "$endpoint" "$(< "$dir/audience")"
  [[ $endpoint =~ ^grpcs://([A-Za-z0-9.-]+)(:[0-9]+)?$ ]]
  host=${BASH_REMATCH[1]}
  mask "$host"
  # The token lasts an hour, past the 60 minutes that "Build and test" may take.
  jq -n --rawfile a "$dir/audience" '{audience: ($a | rtrimstr("\n")), includeEmail: true}' |
    post "$as:generateIdToken" "$federated" | jq -er .token > "$dir/token"
  mask "$(< "$dir/token")"
  printf '%s\n' '#!/usr/bin/env bash' '[[ $1 == get ]] || exit 2' \
    "printf '{\"headers\":{\"Authorization\":[\"Bearer %s\"]}}\\n' \"\$(< '$dir/token')\"" > "$dir/helper"
  chmod 700 "$dir/helper"
  printf '%s\n' "$endpoint" "$host" "$image" "$account" "$provider" "$project" > "$dir/redact"
  echo 'Build service: signed in. The actions run on its workers.' >&2
  # The instance is not private: agent-infra's build-service admits this account on it alone.
  printf '%s\n' --config=remote "--remote_executor=$endpoint" --remote_instance_name=rocq/legion-ci \
    "--tls_certificate=$dir/ca-certificate" "--credential_helper=$host=$dir/helper" \
    "--remote_default_exec_properties=container-image=$image" \
    --build_event_json_file_path_conversion=false
}

redact() {
  local bep=${1:-$RUNNER_TEMP/bazel-bep} status=0
  bep=${bep%/}
  [[ -s $dir/redact ]] || return 0
  [[ -d $bep || -d $bep.raw ]] || return 0
  # A redaction that an earlier call left unfinished starts again from the raw copy it set aside.
  if [[ ! -d $bep.raw ]]; then
    rm -rf -- "$bep.marker"
    mkdir -- "$bep.marker"
    printf '%s\n' "build-service.sh redact began at $(date -u +%FT%TZ) and did not finish, so this artifact holds" \
      "none of the run's event files: Bazel wrote the build service's private names into them. The job log says why." \
      > "$bep.marker/REDACTION-INCOMPLETE.txt"
    mv -- "$bep" "$bep.raw"
    mv -- "$bep.marker" "$bep"
  fi
  rm -rf -- "$bep.redacted"
  # Exits 0 when it redacted every file and 3 when it left some out; any other status leaves $bep.redacted
  # incomplete, and $bep keeps only the marker.
  python3 -I - "$dir/redact" "$bep.raw" "$bep.redacted" <<'PY' || status=$?
import os
import subprocess
import sys

# Longest first, so that no shorter value cuts into a longer one first. Each byte becomes an x, so the
# lengths that protocol buffers record stay right.
with open(sys.argv[1], 'rb') as listed:
    values = sorted({value for value in listed.read().split(b'\n') if value}, key=len, reverse=True)
raw, redacted = sys.argv[2], sys.argv[3]
ZSTD = b'\x28\xb5\x2f\xfd'
CHUNK = 1 << 22
keep = max(map(len, values), default=1) - 1


def clean(data):
    for value in values:
        data = data.replace(value, b'x' * len(value))
    return data


def stream(read, write):
    """Copies read's bytes to write with each value replaced; holds back what could start a value."""
    changed, tail = False, b''
    while True:
        chunk = read(CHUNK)
        buffer = tail + chunk
        cleaned = clean(buffer)
        changed |= cleaned != buffer
        if not chunk:
            write(cleaned)
            return changed
        cut = max(len(cleaned) - keep, 0)
        write(cleaned[:cut])
        tail = cleaned[cut:]


def redact(source, target):
    with open(source, 'rb') as file:
        compressed = file.read(len(ZSTD)) == ZSTD
    with open(source, 'rb') as file, open(target, 'wb') as out:
        if not compressed:
            changed = stream(file.read, out.write)
        else:
            unzip = subprocess.Popen(['zstd', '-dqc'], stdin=file, stdout=subprocess.PIPE)
            rezip = subprocess.Popen(['zstd', '-qc'], stdin=subprocess.PIPE, stdout=out)
            try:
                changed = stream(unzip.stdout.read, rezip.stdin.write)
            finally:
                rezip.stdin.close()
            if unzip.wait() or rezip.wait():
                raise RuntimeError(f'zstd exited {unzip.returncode} decompressing and {rezip.returncode} compressing')
    if not changed:
        os.remove(target)
        os.link(source, target)


failures = []
for root, _, names in os.walk(raw):
    relative = os.path.relpath(root, raw)
    os.makedirs(os.path.join(redacted, relative), exist_ok=True)
    for name in sorted(names):
        target = os.path.join(redacted, relative, name)
        try:
            redact(os.path.join(root, name), target)
        except Exception as error:
            if os.path.lexists(target):
                os.remove(target)
            failures.append(clean(f'{os.path.normpath(os.path.join(relative, name))}: {error}'.encode()).decode(errors='replace'))
if failures:
    with open(os.path.join(redacted, 'REDACTION-FAILED.txt'), 'w') as file:
        file.write('build-service.sh left out these files, which it could not redact, the first failure first:\n')
        file.write('\n'.join(failures) + '\n')
    print(f'::error::build-service.sh left out {len(failures)} file(s) it could not redact, first {failures[0]}', file=sys.stderr)
    sys.exit(3)
PY
  if [[ $status != 0 && $status != 3 ]]; then
    echo "::error::build-service.sh: the redaction ended with status $status, so $bep holds only REDACTION-INCOMPLETE.txt." >&2
    return "$status"
  fi
  rm -rf -- "$bep"
  mv -- "$bep.redacted" "$bep"
  rm -rf -- "$bep.raw"
  return "$status"
}

case ${1:-} in
  sign-in) sign_in ;;
  redact) redact "${2:-}" ;;
  *)
    echo 'usage: build-service.sh sign-in | build-service.sh redact [DIR]' >&2
    exit 2
    ;;
esac

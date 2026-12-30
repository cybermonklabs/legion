#!/usr/bin/env bash
# Moves CI's Bazel actions to the operator's build service (bazel/remote/README.md).
#
#   build-service.sh sign-in       Prints the Bazel options that run the actions on the build
#                                  service. ci-build-and-test.sh adds them to each build and test.
#   build-service.sh redact [DIR]  Replaces with x's, in each file under DIR ($RUNNER_TEMP/bazel-bep
#                                  by default), each value that sign-in listed. CI uploads that
#                                  directory as a public artifact, and Bazel writes its options into
#                                  its event files and execution logs.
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
  [[ -s $dir/redact ]] || return 0
  python3 -I - "$dir/redact" "${1:-$RUNNER_TEMP/bazel-bep}" <<'PY'
import os
import subprocess
import sys

# Longest first, so that no shorter value cuts into a longer one first. Each byte becomes an x, so the
# lengths that protocol buffers record stay right.
with open(sys.argv[1], 'rb') as listed:
    values = sorted({value for value in listed.read().split(b'\n') if value}, key=len, reverse=True)
ZSTD = b'\x28\xb5\x2f\xfd'
for root, _, names in os.walk(sys.argv[2]):
    for name in names:
        path = os.path.join(root, name)
        try:
            with open(path, 'rb') as file:
                data = file.read()
            plain = subprocess.run(['zstd', '-dqc'], input=data, capture_output=True, check=True).stdout if data.startswith(ZSTD) else data
            redacted = plain
            for value in values:
                redacted = redacted.replace(value, b'x' * len(value))
            if redacted == plain:
                continue
            if data.startswith(ZSTD):
                redacted = subprocess.run(['zstd', '-qc'], input=redacted, capture_output=True, check=True).stdout
            with open(path + '.redacted', 'wb') as file:
                file.write(redacted)
            os.replace(path + '.redacted', path)
        except Exception as error:
            # A file that cannot be redacted must not reach the public artifact.
            for leftover in (path, path + '.redacted'):
                if os.path.exists(leftover):
                    os.remove(leftover)
            print(f'::warning::build-service.sh: removed {path}, which it could not redact: {error}', file=sys.stderr)
PY
}

case ${1:-} in
  sign-in) sign_in ;;
  redact) redact "${2:-}" ;;
  *)
    echo 'usage: build-service.sh sign-in | build-service.sh redact [DIR]' >&2
    exit 2
    ;;
esac

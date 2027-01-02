#!/usr/bin/env bash
set -euo pipefail
scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/worker-alias-probe.XXXXXXXX")
mkdir -p "$work"/{bin,home,.github/scripts,.github/workflows}
cd "$work"
cp "$scripts"/{repo-paths,release-push,release-registry-image}.sh .github/scripts/
cp "$scripts/../workflows/worker-image.yaml" .github/workflows/
yq -o=json '.jobs.worker_repair_check' "$scripts/../workflows/release.yaml" > probe.json
jq -e '
  .permissions == {contents:"read"} and
  ((.env // {}) | has("GH_TOKEN") or has("GITHUB_TOKEN") | not) and
  all(.steps[] | select(.id != "alias"); (.env // {}) | has("GH_TOKEN") or has("GITHUB_TOKEN") | not)
' probe.json >/dev/null
alias_step=$(jq -ce '.steps[] | select(.id == "alias")' probe.json)
jq -e '.env.PREVIOUS == "${{ fromJSON(needs.plan_and_reserve.outputs.plan).legion.previous }}"' <<< "$alias_step" >/dev/null
alias_body=$(jq -er '.run' <<< "$alias_step")
following_step=$(jq -ce '.steps[-1] | select(.run | endswith(" no-credential"))' probe.json)
jq -e '(.env // {}) | has("GH_TOKEN") | not' <<< "$following_step" >/dev/null
following_body=$(jq -er '.run' <<< "$following_step")
credential=$(jq -r '.env.GH_TOKEN // ""' <<< "$alias_step")
step_token=()
case $credential in
  '') ;;
  '${{ github.token }}') step_token=(GH_TOKEN=fixture-release-reader) ;;
  *) printf 'Unexpected worker probe credential expression\n' >&2; exit 1 ;;
esac

git init -q -b main
git remote add origin .
git add .github/workflows/worker-image.yaml
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm 'record protected worker signer'
git tag legion-v1.2.3
digest=sha256:$(printf '8%.0s' {1..64})
image=ghcr.io/example/project-worker
printf '%s\n' '## Worker image' '' "\`$image@$digest\`" > release-notes
jq -n --rawfile body release-notes --arg published "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  '{tag_name:"legion-v1.2.3",draft:false,prerelease:false,published_at:$published,body:$body,assets:[]}' > regular-release
cat > bin/docker <<'SH'
#!/bin/bash
set -eu
[[ $* == 'buildx imagetools inspect --format {{.Manifest.Digest}} ghcr.io/example/project-worker:1.2.3' ]]
if [[ $HELD == missing ]]; then
  echo "ERROR: ${!#}: not found" >&2
  exit 1
fi
printf '%s\n' "$HELD"
SH
cat > bin/gh <<'SH'
#!/bin/bash
set -eu
[[ $* == 'api repos/example/project/releases/tags/legion-v1.2.3' ]]
printf 'release lookup\n' >> calls
if [[ ${GH_TOKEN:-} != fixture-release-reader || -n ${GITHUB_TOKEN:-} ]]; then
  echo 'gh: this offline release lookup requires the workflow read credential' >&2
  exit 4
fi
case $RELEASE_METADATA in
  signed) cat regular-release ;;
  no-record) jq '.body=""' regular-release ;;
  unavailable) echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
  read-error) echo 'gh: Forbidden (HTTP 403)' >&2; exit 1 ;;
  prerelease) jq '.prerelease=true' regular-release ;;
  *) exit 2 ;;
esac
SH
cat > bin/skopeo <<'SH'
#!/bin/bash
printf '%s\n' "$*" >> writes
exit 2
SH
chmod +x bin/*

env_args=(PATH="$work/bin:$PATH" HOME="$work/home" GITHUB_REPOSITORY=example/project GITHUB_OUTPUT="$work/output"
  GIT_ALLOW_PROTOCOL=file GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1)
failed=0
check() {
  local name=$1 held=$2 metadata=$3 expected=$4 lookups=$5 status=0 output
  : > calls
  : > writes
  : > output
  env -u GH_TOKEN -u GITHUB_TOKEN "${env_args[@]}" "${step_token[@]}" PREVIOUS=1.2.3 \
    HELD="$held" RELEASE_METADATA="$metadata" bash -eo pipefail -c "$alias_body" > stdout 2> stderr || status=$?
  output=$(<output)
  printf '%s exit=%s result=%s lookups=%s\n' "$name" "$status" "${output:-none}" "$(wc -l < calls)"
  if [[ -s stderr ]]; then cat stderr >&2; fi
  if [[ $expected == refusal ]]; then
    [[ $status == 1 && -z $output ]] || failed=1
  else
    [[ $status == 0 && $output == "missing=$expected" ]] || failed=1
  fi
  [[ $(wc -l < calls) == "$lookups" && ! -s writes ]] || failed=1
}
check missing-signed missing signed true 1
check already-current "$digest" signed false 0
check no-worker-record missing no-record false 1
check metadata-unavailable missing unavailable refusal 1
check metadata-read-error missing read-error refusal 1
check prerelease missing prerelease refusal 1
env -u GH_TOKEN -u GITHUB_TOKEN "${env_args[@]}" bash -eo pipefail -c \
  'test -z "${GH_TOKEN+x}${GITHUB_TOKEN+x}"; exec bash -eo pipefail -c "$1"' probe "$following_body"
exit "$failed"

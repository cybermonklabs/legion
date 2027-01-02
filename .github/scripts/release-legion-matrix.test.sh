#!/usr/bin/env bash
set -euo pipefail
if [ "$#" -eq 0 ]; then
  for scenario in swapped genuine missing missing-origin wrong-origin wrong-run duplicate-id; do
    bash "$0" "$scenario"
  done
  exit
fi

scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
workspace=$(cd -- "$scripts/../.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-matrix.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
step() {
  awk -v wanted="$1" '
    $0 == "        id: " wanted || $0 == "      - id: " wanted { selected=1 }
    selected && /^        run: \|$/ { body=1; next }
    selected && !body && /^        run: / { print substr($0, 14); exit }
    body && /^      - / { exit }
    body && /^          / { print substr($0, 11) }
  ' "$workspace/.github/workflows/worker-image.yaml"
}
case $1 in
  swapped|genuine|missing|missing-origin|wrong-origin|wrong-run|duplicate-id) scenario=$1 ;;
  *) exit 2 ;;
esac
export GITHUB_WORKSPACE=$workspace GITHUB_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
export GITHUB_RUN_ID=42 GITHUB_RUN_ATTEMPT=2 RUNNER_TEMP=$work GITHUB_OUTPUT=$work/output
key=$(printf '%064d' 7)
export PLAN='{"legion_archive_key":"'"$key"'","legion_targets":["linux/amd64","linux/arm64"]}'
make_origin() {
  local target=$1 attempt=$2 id=$3 payload=$4 digest name
  digest=$(printf '%s' "$payload" | sha256sum)
  name="legion-assets-$key-$attempt-${target/\//-}.tar.gz"
  jq -cn --arg target "$target" --arg attempt "$attempt" --arg id "$id" --arg name "$name" \
    --arg digest "${digest%% *}" --arg key "$key" --arg source "$GITHUB_SHA" --arg run "$GITHUB_RUN_ID" \
    '{target:$target, attempt:$attempt, id:$id, name:$name, digest:$digest, key:$key, source:$source, run:$run}'
}
carried=$(make_origin linux/amd64 1 91 first)
retried=$(make_origin linux/arm64 2 92 second)
case $scenario in
  wrong-origin) retried=$(jq -c '.source = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"' <<< "$retried") ;;
  wrong-run) retried=$(jq -c '.run = "43"' <<< "$retried") ;;
  duplicate-id) retried=$(jq -c '.id = "91"' <<< "$retried") ;;
esac
export MATRIX_OUTPUTS
MATRIX_OUTPUTS=$(jq -cn --arg a "$carried" --arg b "$retried" '{linux_amd64:$a,linux_arm64:$b}')
if [[ $scenario == missing-origin ]]; then
  MATRIX_OUTPUTS=$(jq -c 'del(.linux_arm64)' <<< "$MATRIX_OUTPUTS")
fi
: > "$GITHUB_OUTPUT"
cd "$work"
prepare=$(step select_legion_assets)
if [[ -z $prepare ]]; then
  mkdir assets
  printf first > assets/legion-linux-amd64.tar.gz
  printf substituted > assets/legion-linux-arm64.tar.gz
  if bash -eo pipefail -c "$(step legion_assets)"; then
    printf 'The original signer accepted a substituted archive with the expected member name.\n' >&2
    exit 1
  fi
  exit 2
fi
status=0
bash -eo pipefail -c "$prepare" || status=$?
if [[ $scenario =~ ^(missing-origin|wrong-origin|wrong-run|duplicate-id)$ ]]; then
  printf 'Matrix scenario %s selection exit=%s\n' "$scenario" "$status"
  [[ $status != 0 && ! -s $GITHUB_OUTPUT && ! -e assets ]]
  shopt -s nullglob
  downloads=("$RUNNER_TEMP"/legion-archives.*)
  [[ ${#downloads[@]} == 0 ]]
  exit
fi
[[ $status == 0 ]]
[[ $(sed -n 's/^ids=//p' "$GITHUB_OUTPUT") == 91,92 ]]
export ARCHIVE_ORIGINS ARCHIVE_DOWNLOAD
ARCHIVE_ORIGINS=$(sed -n 's/^origins=//p' "$GITHUB_OUTPUT")
ARCHIVE_DOWNLOAD=$(sed -n 's/^directory=//p' "$GITHUB_OUTPUT")
for origin in "$carried" "$retried"; do
  name=$(jq -er .name <<< "$origin")
  mkdir "$ARCHIVE_DOWNLOAD/$name"
  content=second
  if [[ $origin == "$carried" ]]; then content=first
  elif [[ $scenario == swapped ]]; then content=substituted
  elif [[ $scenario == missing ]]; then continue
  fi
  printf '%s' "$content" > "$ARCHIVE_DOWNLOAD/$name/$name"
done
status=0
bash -eo pipefail -c "$(step legion_assets)" || status=$?
if [[ $scenario == genuine ]]; then
  [[ $status == 0 && $(<assets/legion-linux-amd64.tar.gz) == first && $(<assets/legion-linux-arm64.tar.gz) == second ]]
else
  [[ $status != 0 && ! -e assets ]]
fi
printf 'Matrix scenario %s exit=%s\n' "$scenario" "$status"

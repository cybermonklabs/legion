#!/usr/bin/env bash
set -euo pipefail
scenario=${1:-normal}
case $scenario in
  normal)
    for order in lost-post older-first newer-first; do bash "$0" "$order"; done ;;
  lost-post|older-first|newer-first) ;;
  *) exit 2 ;;
esac

scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
signer=$(yq -o=json '.jobs.publish_worker' "$scripts/../workflows/worker-image.yaml")
finish_step=$(jq -er '.steps[] | select(.id == "legion_finish") | .run' <<< "$signer")
serialized=$(jq -r '(.concurrency // {}) |
  (.group | strings | test("^[a-z0-9-]+$")) and .queue == "max" and .["cancel-in-progress"] == false' <<< "$signer")
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
cd "$work"
mkdir -p bin .github/scripts assets uploaded
cp "$scripts"/{release-create,release-current-source,release-registry-image,release-worker-draft,release-worker-tip}.sh .github/scripts/
git init -qb main
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm source --allow-empty
git remote add origin .
git tag legion-v1.2.3
source=$(git rev-parse HEAD)
checked_tip=$source
if [[ $scenario == older-first || $scenario == newer-first ]]; then
  git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm successor --allow-empty
  checked_tip=$(git rev-parse HEAD)
fi
image=ghcr.io/example/project-worker
digest=sha256:$(printf '8%.0s' {1..64})
printf 'Reviewed notes. R\303\251sum\303\251\n\n## Worker image\n\n`%s@%s`\n' "$image" "$digest" > notes
notes_sum=$(sha256sum < notes)
mkdir contents
printf 'Original archive bytes\n' > contents/README
for arch in amd64 arm64; do tar -czf "assets/legion-linux-$arch.tar.gz" -C contents README; done
(cd assets && sha256sum -- *.tar.gz > SHA256SUMS)

cat > bin/gh <<'SH'
#!/usr/bin/env bash
set -euo pipefail
endpoint=repos/example/project/releases
state=release.json
case "$*" in
  "api --method POST $endpoint --input "*)
    [[ ! -e $state ]]
    jq -ce --arg source "$GITHUB_SHA" '
      select(.draft == true and .prerelease == false and .tag_name == "legion-v1.2.3" and .target_commitish == $source) |
      . + {id:441,assets:[],published_at:null,
            upload_url:"https://uploads.github.com/repos/example/project/releases/441/assets{?name,label}"}
    ' "${!#}" > "$state"
    echo 'create 441' >> writes
    if [[ ${LOSE_DRAFT_RESPONSE:-} == true ]]; then exit 28; fi
    cat "$state" ;;
  "api --method PATCH $endpoint/441 --input "*)
    if jq -e '.draft == false' "${!#}" >/dev/null; then
      if [[ $ORDER == older-first ]]; then
        echo 'older passed final guard' >> writes
        newer-signer reserve
        if [[ $SERIALIZED == true ]]; then
          echo 'newer waiting' >> writes
        else
          newer-signer publish
        fi
      fi
      jq -e '.draft and (.assets | length) == 3' "$state" >/dev/null
      jq -cs '.[0] + .[1] + {published_at:"fixture-publication"}' "$state" "${!#}" > updated.json
      echo 'publish 441' >> writes
    else
      jq -e '.draft and .assets == []' "$state" >/dev/null
      jq -cs '.[0] + .[1]' "$state" "${!#}" > updated.json
      echo 'receipt 441' >> writes
    fi
    mv updated.json "$state"
    cat "$state" ;;
  "api $endpoint/441") cat "$state" ;;
  "api $endpoint/tags/legion-v1.2.3"*)
    if [[ -f $state ]] && jq -e '.draft == false' "$state" >/dev/null; then
      if [[ $# == 4 ]]; then jq -r "$4" "$state"; else cat "$state"; fi
    else printf 'gh: Not Found (HTTP 404)\n' >&2; exit 1; fi ;;
  "api $endpoint/tags/legion-v1.2.4"*)
    if [[ -f newer.json ]]; then jq -r "$4" newer.json
    else printf 'gh: Not Found (HTTP 404)\n' >&2; exit 1; fi ;;
  'api repos/example/project') echo '{"full_name":"example/project","permissions":{"push":true}}' ;;
  "api --paginate --slurp $endpoint?per_page=100")
    if [[ -f $state ]]; then jq -c '[[.]]' "$state"; else echo '[[]]'; fi ;;
  'attestation verify '*)
    [[ ${*:4} == "--repo example/project --cert-identity https://github.com/example/project/.github/workflows/worker-image.yaml@refs/heads/main --source-ref refs/heads/main --source-digest $GITHUB_SHA --signer-digest $GITHUB_SHA --deny-self-hosted-runners" ]]
    cmp -s "$3" attested.json ;;
  *) printf 'Unexpected GitHub call: %s\n' "$*" >&2; exit 65 ;;
esac
SH
cat > bin/newer-signer <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case $1 in
  reserve)
    git tag legion-v1.2.4 "$CHECKED_TIP"
    echo 'newer reserved' >> writes ;;
  publish)
    [[ ! -e newer.json && $(git rev-parse legion-v1.2.4) == "$CHECKED_TIP" ]]
    printf '{"tag_name":"legion-v1.2.4","draft":false,"prerelease":false}\n' > newer.json
    echo 'newer published' >> writes ;;
  *) exit 2 ;;
esac
SH
cat > bin/curl <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ ${!#} == 'https://uploads.github.com/repos/example/project/releases/441/assets?name='* ]]
name=${!#}
name=${name##*=}
[[ $name != "${FAIL_UPLOAD:-}" ]] || exit 22
[[ ! -e uploaded/$name ]]
cp "assets/$name" "uploaded/$name"
sum=$(sha256sum < "uploaded/$name")
jq -cn --arg name "$name" --arg hash "sha256:${sum%% *}" --argjson size "$(wc -c < "uploaded/$name")" \
  '{name:$name,digest:$hash,size:$size,state:"uploaded"}' > asset.json
jq -cs '.[0] | .assets += $asset' --slurpfile asset asset.json release.json > updated.json
mv updated.json release.json
printf 'upload 441 %s\n' "$name" >> writes
cat asset.json
SH
chmod +x bin/gh bin/curl bin/newer-signer
plan=$(jq -cn --arg source "$source" '
  {legion_targets:["linux/amd64","linux/arm64"],
   legion:{state:"reserved",tag:"legion-v1.2.3",tag_object:$source,previous:"0.0.0",notice_baseline:"initial"}}')
context=(PATH="$work/bin:$PATH" GIT_ALLOW_PROTOCOL=file GH_TOKEN=fixture GITHUB_REPOSITORY=example/project
  GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_WORKFLOW_REF=example/project/.github/workflows/release.yaml@refs/heads/main
  GITHUB_SHA="$source" GITHUB_RUN_ID=23 RUNNER_TEMP="$work" CHECKED_TIP="$checked_tip" WORKER_RELEASE_KEY="$source"
  WORKER_TAG_OBJECT="$source" RESERVATION_ATTEMPT=1 PREVIOUS=0.0.0 WORKER_IMAGE="$image" RELEASE_DIGEST="$digest" PLAN="$plan"
  BODY_DIGEST="${notes_sum%% *}" GITHUB_WORKSPACE="$work" DRAFT_ID=441 LEGION=1.2.3 ORDER="$scenario" SERIALIZED="$serialized")
run() { env "${context[@]}" GITHUB_RUN_ATTEMPT="$1" "${@:2}"; }
finish() { run "$1" bash -eo pipefail -c "$finish_step"; }

if [[ $scenario == lost-post ]]; then
  status=0
  LOSE_DRAFT_RESPONSE=true run 1 .github/scripts/release-create.sh --worker-draft legion-v1.2.3 notes assets/* > draft-output || status=$?
  [[ $status == 28 && ! -s draft-output && ! -e worker-draft-receipt.json ]]
  jq -e --rawfile notes notes '.id == 441 and .draft and .body == $notes and .assets == []' release.json >/dev/null
  status=0
  run 2 .github/scripts/release-create.sh --worker-draft legion-v1.2.3 notes assets/* > retry-output || status=$?
  [[ $status != 0 && ! -s retry-output && $(<writes) == 'create 441' ]]
  if finish 2; then echo 'Resumed an unproved draft after the create response was lost' >&2; exit 1; fi
  [[ $(<writes) == 'create 441' ]]
  printf 'The lost create response retained draft 441 without marking, uploading or publishing it.\n'
  exit
fi
if [[ $scenario == older-first || $scenario == newer-first ]]; then
  [[ $(run 1 .github/scripts/release-create.sh --worker-draft legion-v1.2.3 notes assets/*) == draft_id=441 ]]
  cp worker-draft-receipt.json attested.json
  if [[ $scenario == older-first ]]; then
    finish 1
    if [[ $serialized == true ]]; then run 1 newer-signer publish; fi
    cat writes
    jq -es 'length == 2 and all(.[]; .draft == false)' release.json newer.json >/dev/null
    [[ $(grep -E '^(older |newer |publish )' writes) == \
      $'older passed final guard\nnewer reserved\nnewer waiting\npublish 441\nnewer published' ]]
  else
    run 1 newer-signer reserve
    run 1 newer-signer publish
    if finish 1 > stale.log 2>&1; then echo 'Published an older draft after the newer release' >&2; exit 1; fi
    cat stale.log writes
    grep -Fq 'superseded by public release legion-v1.2.4' stale.log
    jq -e '.draft == true and .assets == []' release.json >/dev/null
    [[ $(<writes) == $'create 441\nreceipt 441\nnewer reserved\nnewer published' ]]
  fi
  exit
fi

printf 'Substituted release notes\n' > substituted-notes
if run 1 .github/scripts/release-create.sh --worker-draft legion-v1.2.3 substituted-notes assets/*; then
  jq -e --rawfile notes substituted-notes '.body | startswith($notes)' release.json >/dev/null
  printf '%s\n' 'The draft writer accepted notes whose bytes did not match the scanned body.' >&2
  exit 1
fi
[[ ! -e release.json && ! -e worker-draft-receipt.json && ! -e writes ]]
printf '%s\n' 'The draft writer refused substituted body bytes before POST.'

printf 'Malformed UTF-8: \377\n' > non-utf8-notes
invalid_sum=$(sha256sum < non-utf8-notes)
if run 1 env BODY_DIGEST="${invalid_sum%% *}" \
    .github/scripts/release-create.sh --worker-draft legion-v1.2.3 non-utf8-notes assets/*; then
  printf '%s\n' 'Draft creation accepted a body that JSON encoding changes.' >&2
  exit 1
fi
[[ ! -e release.json && ! -e worker-draft-receipt.json && ! -e writes ]]
printf '%s\n' 'The draft writer refused a body that JSON encoding changes before POST.'

[[ $(run 1 .github/scripts/release-create.sh --worker-draft legion-v1.2.3 notes assets/*) == draft_id=441 ]]
[[ $(<writes) == $'create 441\nreceipt 441' ]]
if finish 1; then echo 'Resumed without an attestation' >&2; exit 1; fi
[[ $(<writes) == $'create 441\nreceipt 441' ]]
jq -c '.release_id=442' worker-draft-receipt.json > attested.json
if finish 2; then echo 'Resumed a draft using an attestation for another ID' >&2; exit 1; fi
[[ $(<writes) == $'create 441\nreceipt 441' ]]
lose_attestation_response() {
  cp worker-draft-receipt.json attested.json
  return 28
}
status=0
lose_attestation_response || status=$?
[[ $status == 28 ]]
digest_sum=$(sha256sum < worker-draft-receipt.json)
[[ $(run 2 .github/scripts/release-worker-draft.sh verify legion-v1.2.3 441 23 2 "$source" "$source" 1 0.0.0 initial) == "${digest_sum%% *}" ]]
printf 'The exact attestation remained readable after the fixture dropped the response.\n'
if FAIL_UPLOAD=legion-linux-amd64.tar.gz finish 1; then echo 'Published after failed upload' >&2; exit 1; fi
[[ $(<writes) == $'create 441\nreceipt 441\nupload 441 SHA256SUMS' ]]
cp release.json interrupted.json
jq -c '.assets[0].digest = "sha256:changed"' interrupted.json > release.json
if finish 2; then echo 'Published changed original asset' >&2; exit 1; fi
[[ $(<writes) == $'create 441\nreceipt 441\nupload 441 SHA256SUMS' ]]
cp interrupted.json release.json
finish 2
cat writes
[[ $(<writes) == $'create 441\nreceipt 441\nupload 441 SHA256SUMS\nupload 441 legion-linux-amd64.tar.gz\nupload 441 legion-linux-arm64.tar.gz\npublish 441' ]]
jq -e --rawfile notes notes '.id == 441 and .draft == false and .body == $notes and (.assets | length == 3)' release.json >/dev/null
for path in assets/*; do cmp "$path" "uploaded/${path##*/}"; done

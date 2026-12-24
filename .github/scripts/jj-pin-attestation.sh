#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

base=${1:?usage: jj-pin-attestation.sh <base commit>}
cd "$(dirname "$0")/../.."

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh

manifest=.github/ci-tools.yaml
bundles=.github/ci-tools-attestations
trusted_root=$bundles/trusted-root.jsonl
rows=(jj jj-aarch64)

guarded() {
  local token status=0
  token=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
  echo "::stop-commands::$token" >&2
  "$@" || status=$?
  printf '\n::%s::\n' "$token" >&2
  return "$status"
}

first_line() {
  local line=''
  IFS= read -r line || true
  printf '%s\n' "${line//$'\r'/ }"
}

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
guarded git show "$base:$manifest" > "$scratch/base-ci-tools.yaml"

github_repo() {
  local row=$1 version field address
  version=$(ci_tools_field "$row" version) || return 1
  for field in primary mirror_from; do
    address=$(ci_tools_field "$row" "$field" 2>/dev/null) || continue
    [[ $address =~ ^https://github\.com/([A-Za-z0-9._-]+/[A-Za-z0-9._-]+)/releases/download/([^/]+)/[^/]+$ ]] || continue
    if [ "${BASH_REMATCH[2]}" != "v$version" ]; then
      echo "::error::jj-pin-attestation: $row: the row's $field names the tag ${BASH_REMATCH[2]}, and its version is $version, whose tag is v$version" >&2
      return 1
    fi
    printf '%s\n' "${BASH_REMATCH[1]}"
    return 0
  done
  echo "::error::jj-pin-attestation: $row: the row names no GitHub release asset in its primary or mirror_from, so it pins no github:<owner>/<repo>@<version>" >&2
  return 1
}

field_of() {
  ci_tools_field "$1" "$2" 2>/dev/null || true
}

# Every read of a row starts in this shell, never inside a command substitution: ci_tools__row
# keeps each row it parsed for the process that parsed it, and a substitution is a process of its
# own. The head's rows are read under the path ci_tools__manifest answers, so the reads after the
# pins find them kept.
head_manifest=$(ci_tools__manifest)
declare -A row_names=()

# pin_of <variable> <manifest> <row>: the pin that row of that manifest names, into <variable>,
# or "" where the manifest holds no such row.
pin_of() {
  local __variable=$1 file=$2 row=$3 repo version digest primary archive
  printf -v "$__variable" '%s' ''
  [ -n "${row_names[$file]+held}" ] || row_names[$file]=$(CI_TOOLS_MANIFEST=$file ci_tools_rows)
  grep -qxF -- "$row" <<<"${row_names[$file]}" || return 0
  CI_TOOLS_MANIFEST=$file ci_tools__row "$row" || return 1
  repo=$(CI_TOOLS_MANIFEST=$file github_repo "$row")
  version=$(CI_TOOLS_MANIFEST=$file ci_tools_field "$row" version)
  digest=$(CI_TOOLS_MANIFEST=$file ci_tools_digest "$row")
  primary=$(CI_TOOLS_MANIFEST=$file field_of "$row" primary)
  archive=$(CI_TOOLS_MANIFEST=$file field_of "$row" primary_digest)
  printf -v "$__variable" 'github:%s@%s, binary sha256 %s, archive %s sha256 %s' "$repo" "$version" "$digest" "$primary" "$archive"
}

changed=()
pins=()
for row in "${rows[@]}"; do
  pin_of head_pin "$head_manifest" "$row"
  [ -n "$head_pin" ] || {
    echo "::error::jj-pin-attestation: $manifest holds no $row row, which .github/actions/install-jj installs" >&2
    exit 1
  }
  pin_of base_pin "$scratch/base-ci-tools.yaml" "$row"
  pins+=("$row: $head_pin")
  [ "$base_pin" = "$head_pin" ] || changed+=("$row")
done

if [ "${#changed[@]}" -eq 0 ]; then
  echo "jj-pin-attestation: the jj pin did not change from $base, so no archive and no attestation is read"
  printf '  %s\n' "${pins[@]}"
  exit 0
fi

missing=0
for row in "${changed[@]}"; do
  ci_tools__row "$row"
  signer=$(field_of "$row" signer_workflow)
  from=$(field_of "$row" source_ref)
  if [[ ! $signer =~ ^\.github/workflows/[A-Za-z0-9._-]+$ ]]; then
    echo "::error::jj-pin-attestation: $row: the row's signer_workflow is '${signer}', and a changed pin's row names the path of the workflow that attests its releases, .github/workflows/<file>, so no archive and no attestation is read" >&2
    missing=1
  fi
  if [[ ! $from =~ ^refs/(heads|tags)/[A-Za-z0-9._/-]+$ ]]; then
    echo "::error::jj-pin-attestation: $row: the row's source_ref is '${from}', and a changed pin's row names the ref that workflow publishes from, refs/heads/<branch> or refs/tags/<tag>, so no archive and no attestation is read" >&2
    missing=1
  fi
done
[ "$missing" -eq 0 ] || exit 1
root=$scratch/trusted-root.jsonl
if ! git rev-parse --verify --quiet "$base:$trusted_root" > /dev/null; then
  echo "::error::jj-pin-attestation: the base commit $base holds no trusted root at $trusted_root, which gh verifies the committed attestations against with no network read: commit it in a change of its own, written by: gh attestation trusted-root > $trusted_root" >&2
  exit 1
fi
guarded git show "$base:$trusted_root" > "$root"

failed=0
for row in "${changed[@]}"; do
  repo=$(github_repo "$row")
  version=$(ci_tools_field "$row" version)
  tool="github:$repo@$version"
  workflow=$(field_of "$row" signer_workflow)
  ref=$(field_of "$row" source_ref)
  identity="https://github.com/$repo/$workflow@$ref"
  primary=$(ci_tools_field "$row" primary)
  asset=${primary##*/}
  archive="$scratch/$row/$asset"
  mkdir -p "$scratch/$row"
  echo "jj-pin-attestation: $row now pins $tool; reading its archive $asset, held to an attestation by $identity on $ref"
  if ! ci_tools_fetch_primary "$row" "$archive"; then
    echo "::error::jj-pin-attestation: $row: the archive of the release v$version of $repo could not be read and held to the row, so its attestation was not read" >&2
    failed=1
    continue
  fi
  read -r sha256 _ < <(sha256sum -- "$archive")
  bundle="$bundles/sha256-$sha256.jsonl"
  if [ ! -s "$bundle" ]; then
    echo "::error::jj-pin-attestation: $row: no attestation of $asset (sha256 $sha256), the archive of the release v$version of $repo, is committed: commit GitHub's attestations of it as $bundle with: b=\$(gh api repos/$repo/attestations/sha256:$sha256 --jq '.attestations[].bundle | tojson') && printf '%s\\n' \"\$b\" > $bundle. Where GitHub holds none, gh exits 1 and that writes nothing: the release has no attestation, so nothing proves which build made it, and a person decides whether CI takes this release" >&2
    failed=1
    continue
  fi
  verify_status=0
  answer=$(gh attestation verify "$archive" --bundle "$bundle" --custom-trusted-root "$root" --repo "$repo" --cert-identity "$identity" --source-ref "$ref" --deny-self-hosted-runners 2>&1) || verify_status=$?
  if [ "$verify_status" -eq 0 ]; then
    echo "jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) in $bundle verifies for $repo, made by $identity on $ref"
    continue
  fi
  failed=1
  second_status=0
  found=$(gh attestation verify "$archive" --bundle "$bundle" --custom-trusted-root "$root" --repo "$repo" --source-ref "$ref" --deny-self-hosted-runners --format json 2> "$scratch/second.err") || second_status=$?
  second=$(cat "$scratch/second.err")
  made_by=''
  if [ "$second_status" -eq 0 ]; then
    made_by=$(jq -r '[.[].verificationResult.signature.certificate.subjectAlternativeName] | unique | join(", ")' <<<"$found" | first_line || true)
  fi
  if [ "$second_status" -eq 0 ] && [[ $made_by != *"$identity"* ]]; then
    echo "::error::jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) verifies for $repo on $ref, but another workflow made it: its identity is ${made_by:-one gh does not name}, and this row holds it to $identity" >&2
  elif grep -q 'expected SourceRepositoryRef' <<<"$second"; then
    mismatch=$(grep -m 1 'expected SourceRepositoryRef' <<<"$second" | first_line)
    echo "::error::jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) was made by a run on another ref than $ref, which this row holds it to: $mismatch" >&2
  else
    last=$(grep -v '^[[:space:]]*$' <<<"$answer" | tail -n 1 | first_line || true)
    echo "::error::jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) in $bundle does not verify for $repo: gh attestation verify exited $verify_status: ${last:-and printed nothing}" >&2
  fi
done
exit "$failed"

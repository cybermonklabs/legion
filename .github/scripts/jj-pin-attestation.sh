#!/usr/bin/env bash
# The check //:jj_pin_attestation runs: where the jj or jj-aarch64 row of .github/ci-tools.yaml
# moved from the change base's, each moved archive must verify, offline, against the bundle the
# change commits for it and the trusted root the base holds, for the row's repository, signer
# workflow and source ref.
# JJ_PIN_BASE_STATE is the runfiles path of the state file of @jj_pin_base (bazel/change_base.bzl),
# which holds the base's manifest and trusted root. JJ_PIN_ARCHIVE_JJ and JJ_PIN_ARCHIVE_JJ_AARCH64
# are the runfiles paths of the archives the head's rows pin, which Bazel fetched and held to each
# row's primary_digest (ci_tools_primary_archive in bazel/ci_tools.bzl).
set -euo pipefail
shopt -s inherit_errexit

cd "$(dirname "$0")/../.."

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh

manifest=.github/ci-tools.yaml
CI_TOOLS_MANIFEST=$manifest
bundles=.github/ci-tools-attestations
trusted_root=$bundles/trusted-root.jsonl
rows=(jj jj-aarch64)
declare -A archives=([jj]=${JJ_PIN_ARCHIVE_JJ:-} [jj-aarch64]=${JJ_PIN_ARCHIVE_JJ_AARCH64:-})

state=${TEST_SRCDIR:-}/${JJ_PIN_BASE_STATE:-}
if [ -z "${TEST_SRCDIR:-}" ] || [ -z "${JJ_PIN_BASE_STATE:-}" ] || [ ! -f "$state" ]; then
  echo "::error::jj-pin-attestation: no change base state file at $state; run bazel test //:jj_pin_attestation" >&2
  exit 2
fi
base_root=${state%/*}
if [ "$(<"$base_root/paths")" != "$trusted_root"$'\n'"$manifest" ]; then
  echo "::error::jj-pin-attestation: @jj_pin_base reads other paths than $trusted_root and $manifest; set them in MODULE.bazel's jj_pin_base" >&2
  exit 2
fi
case $(<"$state") in
  base) ;;
  none)
    # The no-base fact names a head-only run, which holds no base pin to compare the head's with
    # and no base trusted root to verify against; the ci job always stages its base.
    echo "jj-pin-attestation: the run has no change base (CI_COMPARISON_KIND=none), so no jj pin is compared, and no archive and no attestation is read"
    exit 0
    ;;
  unset)
    echo "::error::jj-pin-attestation: @jj_pin_base's state is unset: no change base was staged, so no pin of the head's can be compared with the base's; a run stages one with LEGION_BASE_SHA and LEGION_BASE_SNAPSHOTS (bazel/change_base.bzl)" >&2
    exit 2
    ;;
  *)
    echo "::error::jj-pin-attestation: $state holds '$(<"$state")', and a change base's state is base, none or unset" >&2
    exit 2
    ;;
esac

# A refusal quotes one line of gh's words, each carriage return made a space, so nothing gh prints
# begins a line of its own in the job's log, where GitHub reads a line that starts with :: as a
# workflow command.
first_line() {
  local line=''
  IFS= read -r line || true
  printf '%s\n' "${line//$'\r'/ }"
}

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

declare -A row_names=()

pin_of() {
  local __variable=$1 CI_TOOLS_MANIFEST=$2 row=$3 repo version digest primary archive
  printf -v "$__variable" '%s' ''
  [ -n "${row_names[$CI_TOOLS_MANIFEST]+held}" ] || row_names[$CI_TOOLS_MANIFEST]=$(ci_tools_rows)
  grep -qxF -- "$row" <<<"${row_names[$CI_TOOLS_MANIFEST]}" || return 0
  ci_tools_row "$row"
  repo=$(github_repo "$row")
  version=$(ci_tools_field "$row" version)
  digest=$(ci_tools_digest "$row")
  primary=$(field_of "$row" primary)
  archive=$(field_of "$row" primary_digest)
  printf -v "$__variable" 'github:%s@%s, binary sha256 %s, archive %s sha256 %s' "$repo" "$version" "$digest" "$primary" "$archive"
}

changed=()
pins=()
for row in "${rows[@]}"; do
  pin_of head_pin "$manifest" "$row"
  [ -n "$head_pin" ] || {
    echo "::error::jj-pin-attestation: $manifest holds no $row row, which pins the jj the tests and the worker image run" >&2
    exit 1
  }
  pin_of base_pin "$base_root/files/$manifest" "$row"
  pins+=("$row: $head_pin")
  [ "$base_pin" = "$head_pin" ] || changed+=("$row")
done

if [ "${#changed[@]}" -eq 0 ]; then
  echo "jj-pin-attestation: the jj pin did not change from the change base's, so no archive and no attestation is read"
  printf '  %s\n' "${pins[@]}"
  exit 0
fi

missing=0
for row in "${changed[@]}"; do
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
root=$base_root/files/$trusted_root
if [ ! -s "$root" ]; then
  echo "::error::jj-pin-attestation: the change base holds no trusted root at $trusted_root, which gh verifies the committed attestations against with no network read: commit it in a change of its own, written by: gh attestation trusted-root > $trusted_root" >&2
  exit 1
fi

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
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
  archive=$TEST_SRCDIR/${archives[$row]}
  echo "jj-pin-attestation: $row now pins $tool; reading its archive $asset, held to an attestation by $identity on $ref"
  sha256=$(sha256sum < "$archive")
  sha256=${sha256%% *}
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

#!/usr/bin/env bash
# The provenance of a changed jj pin. .github/actions/install-jj fetches the jj the `jj` and
# `jj-aarch64` rows of .github/ci-tools.yaml pin by its release download address and holds it to
# the rows' digests, with no GitHub API read; this proves once, when a pin moves, that the new
# archive is one that the workflow publishing its repository's releases attested, in a run on the
# ref it publishes from (dispatch://INFRA-8091, R4).
#
# A row's pin is the release it names, github:<owner>/<repo>@<version> as pin_of below
# prints it, and the binary its `digest` holds. Where neither moved from the base commit in either
# row, it says so and reads nothing more: no archive and no attestation. Where one moved, the row
# must name `signer_workflow`, the path of that workflow in <owner>/<repo>, and `source_ref`, the
# ref its runs publish from; a changed row that names either not at all, or in another shape, fails
# before any read. Then it fetches the row's archive from the row's `primary`, the release download
# address, held to the row's `primary_digest` (ci_tools_fetch_primary), and verifies it against the
# attestations committed beside the pin, .github/ci-tools-attestations/sha256-<archive's sha256>.jsonl
# (GitHub's attestations of that archive, one bundle a line, as the error below says how to make):
#   gh attestation verify <archive> --bundle <that file> --repo <owner>/<repo> \
#     --cert-identity https://github.com/<owner>/<repo>/<signer_workflow>@<source_ref> \
#     --source-ref <source_ref> --deny-self-hosted-runners
# --cert-identity compares the certificate's whole SubjectAlternativeName, the workflow and the ref
# its run was on, where gh 2.98.0's --signer-workflow accepts any workflow whose path begins with
# the one named (dispatch://INFRA-8091/comment/70aab49c-fe9d-48df-b757-1f1e81ef02bb), and
# --source-ref is the ref the run was started on. A bundle is signed data: a changed one, or one of
# another archive, does not verify. A verification that fails is followed by one more of the same
# bundle, `--repo <owner>/<repo> --source-ref <source_ref> --deny-self-hosted-runners --format json`,
# which says why, so each failure names its cause, naming the row:
#   - an archive with no bundle committed: the message names the release and the command that
#     writes the bundle from GitHub's attestations API, and says that where GitHub holds none, a
#     person decides that release;
#   - an attestation that a run on another ref made: gh's own words name the ref it was made on;
#   - an attestation that another workflow made: the message names the identity the attestation
#     carries beside the one the row holds it to;
#   - an attestation that does not verify, and any other failure of the verification: the message
#     says the attestation does not verify, with gh's own last line;
#   - an archive the primary does not serve, or whose sha256 is not the row's `primary_digest`,
#     which the helper refuses in its own words.
# The fields a primary is read by (`primary`, `primary_digest`, `primary_member`) and the two that
# name its signer are no pin of their own: the archive they name is the release's, and the binary
# in it is the row's `digest`. So a row that only begins to name them for the release it already
# pinned reads nothing.
#
# The base is the commit the run is measured against, the targets job's base.txt
# (.github/ci-notes/ci-job-targets.md#the-comparison-base). That job has already fetched HEAD's
# and main's history without files (fetch-main-history.sh), so the checkout holds the base's
# commit, and where the base's manifest differs from HEAD's, reading it fetches it from origin.
# That read prints git's and the server's text inside a stop-commands block (guarded), so a line
# the server sent is text to the runner and never a workflow command.
# The step holds no GH_TOKEN: gh verifies a bundle the commit carries and asks GitHub's API
# nothing, and #10104's ci-route test requires that no step of the targets job sets GH_TOKEN. Over
# the network gh reads only the Sigstore and GitHub trusted roots (tuf-repo-cdn.sigstore.dev and
# tuf-repo.github.com), which no GitHub API rate limit governs.
# .github/scripts/testdata/jj-pin-attestation holds what gh answered for each shape this reads, with
# the command that captured it, and .github/scripts/jj-pin-attestation.test.sh is its harness.
#
# Usage: .github/scripts/jj-pin-attestation.sh <base commit>
# CI runs it in ci.yaml's targets job.
set -euo pipefail
shopt -s inherit_errexit

base=${1:?usage: jj-pin-attestation.sh <base commit>}
cd "$(dirname "$0")/../.."

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh

manifest=.github/ci-tools.yaml
bundles=.github/ci-tools-attestations
rows=(jj jj-aarch64)

# guarded <command…>: the command, with what it writes to standard error inside a stop-commands
# block whose token is new to this call, so the runner reads none of it as a workflow command.
guarded() {
  local token status=0
  token=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
  echo "::stop-commands::$token" >&2
  "$@" || status=$?
  # A line break first, so text the command left without one ends before the marker.
  printf '\n::%s::\n' "$token" >&2
  return "$status"
}

# first_line: the first line of standard input, each carriage return in it written as a space, so
# a line quoted into an ::error:: line cannot end it and start another the runner would read.
first_line() {
  local line=''
  IFS= read -r line || true
  printf '%s\n' "${line//$'\r'/ }"
}

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
# The checkout holds HEAD's files and no file of an older commit, so where the base's manifest
# differs from HEAD's, git show fetches it from origin.
guarded git show "$base:$manifest" > "$scratch/base-ci-tools.yaml"

# github_repo <row>: the <owner>/<repo> of that row's release, from the first of the row's `primary`
# and `mirror_from` that is a GitHub release-asset address, whose tag must be `v` and the row's
# version; the worker image's JJ_TOOL names jj by the same repository and version.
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

# pin_of <manifest> <row>: that row's pin in that manifest, `github:<owner>/<repo>@<version>` and
# the binary's sha256, or nothing where the manifest holds no row of that name.
pin_of() {
  local file=$1 row=$2 listed repo version digest
  listed=$(CI_TOOLS_MANIFEST=$file ci_tools_rows)
  grep -qxF -- "$row" <<<"$listed" || return 0
  repo=$(CI_TOOLS_MANIFEST=$file github_repo "$row")
  version=$(CI_TOOLS_MANIFEST=$file ci_tools_field "$row" version)
  digest=$(CI_TOOLS_MANIFEST=$file ci_tools_digest "$row")
  printf 'github:%s@%s, binary sha256 %s\n' "$repo" "$version" "$digest"
}

changed=()
pins=()
for row in "${rows[@]}"; do
  head_pin=$(pin_of "$manifest" "$row")
  [ -n "$head_pin" ] || {
    echo "::error::jj-pin-attestation: $manifest holds no $row row, which .github/actions/install-jj installs" >&2
    exit 1
  }
  base_pin=$(pin_of "$scratch/base-ci-tools.yaml" "$row")
  pins+=("$row: $head_pin")
  [ "$base_pin" = "$head_pin" ] || changed+=("$row")
done

if [ "${#changed[@]}" -eq 0 ]; then
  echo "jj-pin-attestation: the jj pin did not change from $base, so no archive and no attestation is read"
  printf '  %s\n' "${pins[@]}"
  exit 0
fi

# field_of <row> <field>: that field of the row, or nothing where the row names none.
field_of() {
  ci_tools_field "$1" "$2" 2>/dev/null || true
}

# The guard, before any read: each changed row names the workflow and the ref its attestation is
# held to, each in the one shape gh is handed.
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
  answer=$(gh attestation verify "$archive" --bundle "$bundle" --repo "$repo" --cert-identity "$identity" --source-ref "$ref" --deny-self-hosted-runners 2>&1) || verify_status=$?
  if [ "$verify_status" -eq 0 ]; then
    echo "jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) in $bundle verifies for $repo, made by $identity on $ref"
    continue
  fi
  failed=1
  # gh answers an attestation another workflow made in the words it answers one that does not
  # verify, so a second read of the same bundle, held to the repository and the ref alone, tells
  # them apart.
  second_status=0
  found=$(gh attestation verify "$archive" --bundle "$bundle" --repo "$repo" --source-ref "$ref" --deny-self-hosted-runners --format json 2> "$scratch/second.err") || second_status=$?
  second=$(cat "$scratch/second.err")
  made_by=''
  if [ "$second_status" -eq 0 ]; then
    made_by=$(jq -r '[.[].verificationResult.signature.certificate.subjectAlternativeName] | unique | join(", ")' <<<"$found" | first_line || true)
  fi
  # An attestation of the identity the row holds it to that the second read finds is one the first
  # read failed for another reason: gh's first answer says which.
  if [ "$second_status" -eq 0 ] && [[ $made_by != *"$identity"* ]]; then
    echo "::error::jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) verifies for $repo on $ref, but another workflow made it: its identity is ${made_by:-one gh does not name}, and this row holds it to $identity" >&2
  elif grep -q 'expected SourceRepositoryRef' <<<"$second"; then
    # gh's lines can carry the bundle's text, and a carriage return in one quoted below would end
    # the ::error:: line and start another the runner reads as a command, so none is kept.
    mismatch=$(grep -m 1 'expected SourceRepositoryRef' <<<"$second" | first_line)
    echo "::error::jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) was made by a run on another ref than $ref, which this row holds it to: $mismatch" >&2
  else
    last=$(grep -v '^[[:space:]]*$' <<<"$answer" | tail -n 1 | first_line || true)
    echo "::error::jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) in $bundle does not verify for $repo: gh attestation verify exited $verify_status: ${last:-and printed nothing}" >&2
  fi
done
exit "$failed"

#!/usr/bin/env bash
# The provenance of a changed jj pin. .github/actions/install-jj fetches the jj the `jj` and
# `jj-aarch64` rows of .github/ci-tools.yaml pin by its release download address and holds it to
# the rows' digests, with no GitHub API read; this proves once, when a pin moves, that the new
# archive is one that the workflow publishing its repository's releases attested, in a run on the
# ref it publishes from (dispatch://INFRA-8091, R4).
#
# A row's pin is the release it names, github:<owner>/<repo>@<version> as ci_tools_github_pin
# reads it, and the binary its `digest` holds. Where neither moved from the base commit in either
# row, it says so and reads nothing more: no archive and no attestation. Where one moved, the row
# must name `signer_workflow`, the path of that workflow in <owner>/<repo>, and `source_ref`, the
# ref its runs publish from; a changed row that names either not at all, or in another shape, fails
# before any read. Then it fetches the row's archive from the row's `primary`, the release download
# address, held to the row's `primary_digest` (ci_tools_fetch_primary), and runs
#   gh attestation verify <archive> --repo <owner>/<repo> \
#     --cert-identity https://github.com/<owner>/<repo>/<signer_workflow>@<source_ref> \
#     --source-ref <source_ref>
# --cert-identity compares the certificate's whole SubjectAlternativeName, the workflow and the ref
# its run was on, where gh 2.98.0's --signer-workflow accepts any workflow whose path begins with
# the one named (dispatch://INFRA-8091/comment/70aab49c-fe9d-48df-b757-1f1e81ef02bb), and
# --source-ref is the ref the run was started on. A read that fails is followed by one more,
# `--repo <owner>/<repo> --source-ref <source_ref> --format json`, which says why, so each failure
# names its cause, naming the row:
#   - a release with no attestation of that archive: GitHub's attestations API answers 404 for the
#     archive's digest, and the message names the release and says it has none, for a person to
#     decide that release;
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
# The base is CI_BASE_SHA, the commit the run is measured against
# (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against), which the step reads from the
# shard plan. The lint job checks out one commit deep, so where the checkout lacks the base it is
# fetched from origin without blobs, through fetch-depth-if-shallow.sh (one commit deep into a
# shallow checkout, whole into a full clone), and the manifest's one blob is fetched when it is
# read; both fetches run inside a stop-commands block (ci-log-guard.sh).
# gh reads GH_TOKEN, the job's token, and a read that token is refused fails the step.
# .github/scripts/testdata/jj-pin-attestation holds what gh answered for each shape this reads, with
# the command that captured it, and .github/scripts/jj-pin-attestation.test.sh is its harness.
#
# Usage: .github/scripts/jj-pin-attestation.sh <base commit>
# CI runs it in ci.yaml's lint job, in the matrix's `lint` entry alone.
set -euo pipefail
shopt -s inherit_errexit

base=${1:?usage: jj-pin-attestation.sh <base commit>}
cd "$(dirname "$0")/../.."

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
# shellcheck source=.github/scripts/ci-log-guard.sh
. .github/scripts/ci-log-guard.sh

manifest=.github/ci-tools.yaml
rows=(jj jj-aarch64)

if ! git cat-file -e "$base^{commit}" 2>/dev/null; then
  # git prints the server's remote: lines and error text: they stay text (ci-log-guard.sh).
  ci_log_guard .github/scripts/fetch-depth-if-shallow.sh --depth=1 --filter=blob:none --no-tags origin "$base"
fi
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
# A fetch without blobs leaves the manifest's blob for git show, which fetches it from origin.
ci_log_guard_stderr git show "$base:$manifest" > "$scratch/base-ci-tools.yaml"

# pin_of <manifest> <row>: that row's pin in that manifest, `github:<owner>/<repo>@<version>` and
# the binary's sha256, or nothing where the manifest holds no row of that name.
pin_of() {
  local file=$1 row=$2 listed tool digest
  listed=$(CI_TOOLS_MANIFEST=$file ci_tools_rows)
  grep -qxF -- "$row" <<<"$listed" || return 0
  tool=$(CI_TOOLS_MANIFEST=$file ci_tools_github_pin "$row")
  digest=$(CI_TOOLS_MANIFEST=$file ci_tools_digest "$row")
  printf '%s, binary sha256 %s\n' "$tool" "$digest"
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

# A 404 for the archive's digest from GitHub's attestations API: the release carries no attestation.
no_attestation() {
  grep -q 'HTTP 404: .*/attestations/sha256:' <<<"$1"
}

failed=0
for row in "${changed[@]}"; do
  tool=$(ci_tools_github_pin "$row")
  repo=${tool#github:}
  repo=${repo%@*}
  version=${tool##*@}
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
  verify_status=0
  answer=$(gh attestation verify "$archive" --repo "$repo" --cert-identity "$identity" --source-ref "$ref" 2>&1) || verify_status=$?
  if [ "$verify_status" -eq 0 ]; then
    echo "jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) verifies for $repo, made by $identity on $ref"
    continue
  fi
  failed=1
  if no_attestation "$answer"; then
    echo "::error::jj-pin-attestation: $row: the release v$version of $repo has no attestation: GitHub holds none for its archive $asset (sha256 $sha256), so nothing proves which build made it, and a person decides whether CI takes this release" >&2
    continue
  fi
  # gh answers an attestation another workflow made in the words it answers one that does not
  # verify, so a second read, held to the repository and the ref alone, tells them apart.
  second_status=0
  found=$(gh attestation verify "$archive" --repo "$repo" --source-ref "$ref" --format json 2> "$scratch/second.err") || second_status=$?
  second=$(cat "$scratch/second.err")
  if [ "$second_status" -eq 0 ]; then
    made_by=$(jq -r '[.[].verificationResult.signature.certificate.subjectAlternativeName] | unique | join(", ")' <<<"$found" || true)
    echo "::error::jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) verifies for $repo on $ref, but another workflow made it: its identity is ${made_by:-one gh does not name}, and this row holds it to $identity" >&2
  elif grep -q 'expected SourceRepositoryRef' <<<"$second"; then
    # gh's lines can carry the server's text, and a carriage return in one quoted below would end
    # the ::error:: line and start another the runner reads as a command, so none is kept.
    mismatch=$(grep -m 1 'expected SourceRepositoryRef' <<<"$second" | ci_log_first_line)
    echo "::error::jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) was made by a run on another ref than $ref, which this row holds it to: $mismatch" >&2
  else
    last=$(grep -v '^[[:space:]]*$' <<<"$answer" | tail -n 1 | ci_log_first_line || true)
    echo "::error::jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) does not verify for $repo: gh attestation verify exited $verify_status: ${last:-and printed nothing}" >&2
  fi
done
exit "$failed"

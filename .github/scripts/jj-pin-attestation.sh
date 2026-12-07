#!/usr/bin/env bash
# The provenance of a changed jj pin. .github/actions/install-jj fetches the jj the `jj` and
# `jj-aarch64` rows of .github/ci-tools.yaml pin by its release download address and holds it to
# the rows' digests, with no GitHub API read; this proves once, when a pin moves, that the new
# archive is one its repository's own build attested (dispatch://INFRA-8091, R4).
#
# A row's pin is the release it names, github:<owner>/<repo>@<version> as ci_tools_github_pin
# reads it, and the binary its `digest` holds. Where neither moved from the base commit in either
# row, it says so and reads nothing more: no archive and no attestation. Where one moved, it
# fetches that row's archive from the row's `primary`, the release download address, held to the
# row's `primary_digest` (ci_tools_fetch_primary), and runs
# `gh attestation verify <archive> --repo <owner>/<repo>` for the repository the pin names. It
# fails, naming the row, on:
#   - a release with no attestation of that archive: GitHub's attestations API answers 404 for the
#     archive's digest, and the message names the release and says it has none, for a person to
#     decide that release;
#   - an attestation that does not verify, and any other failure of the verification: the message
#     says the attestation does not verify, with gh's own last line;
#   - an archive the primary does not serve, or whose sha256 is not the row's `primary_digest`,
#     which the helper refuses in its own words.
# The fields a primary is read by (`primary`, `primary_digest`, `primary_member`) are no pin of
# their own: the archive they name is the release's, and the binary in it is the row's `digest`.
# So a row that only begins to name the primary of the release it already pinned reads nothing.
#
# The base is CI_BASE_SHA, the commit the run is measured against
# (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against), which the step reads from the
# shard plan. The lint job checks out one commit deep, so where the checkout lacks the base it is
# fetched from origin, one commit deep and without blobs, and the manifest's one blob is read then.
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

manifest=.github/ci-tools.yaml
rows=(jj jj-aarch64)

if ! git cat-file -e "$base^{commit}" 2>/dev/null; then
  git fetch --no-tags --depth=1 --filter=blob:none origin "$base"
fi
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
git show "$base:$manifest" > "$scratch/base-ci-tools.yaml"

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

failed=0
for row in "${changed[@]}"; do
  tool=$(ci_tools_github_pin "$row")
  repo=${tool#github:}
  repo=${repo%@*}
  version=${tool##*@}
  primary=$(ci_tools_field "$row" primary)
  asset=${primary##*/}
  archive="$scratch/$row/$asset"
  mkdir -p "$scratch/$row"
  echo "jj-pin-attestation: $row now pins $tool; reading its archive $asset"
  if ! ci_tools_fetch_primary "$row" "$archive"; then
    echo "::error::jj-pin-attestation: $row: the archive of the release v$version of $repo could not be read and held to the row, so its attestation was not read" >&2
    failed=1
    continue
  fi
  read -r sha256 _ < <(sha256sum -- "$archive")
  status=0
  answer=$(gh attestation verify "$archive" --repo "$repo" 2>&1) || status=$?
  if [ "$status" -eq 0 ]; then
    echo "jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) verifies for $repo"
  elif grep -q 'HTTP 404: .*/attestations/sha256:' <<<"$answer"; then
    echo "::error::jj-pin-attestation: $row: the release v$version of $repo has no attestation: GitHub holds none for its archive $asset (sha256 $sha256), so nothing proves which build made it, and a person decides whether CI takes this release" >&2
    failed=1
  else
    last=$(grep -v '^[[:space:]]*$' <<<"$answer" | tail -n 1 || true)
    echo "::error::jj-pin-attestation: $row: the attestation of $asset (sha256 $sha256) does not verify for $repo: gh attestation verify exited $status: ${last:-and printed nothing}" >&2
    failed=1
  fi
done
exit "$failed"

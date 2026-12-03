#!/usr/bin/env bash
# .github/scripts/kind-image-join.sh
#
# Joins the worker image's five parts, worker-image.tar.part-0 to -4, that the kind job's image job
# split its archive into (.github/actions/kind/image), into worker-image.tar in the directory a
# kind leg downloaded them to, in the order of their names, each part deleted once appended, and
# checks the joined archive against the sum the image job wrote beside its digest
# (worker-image.tar.sha256): the archive's own sha256 against the sum file's first field, whatever
# file name the sum file gives. A part that is missing, or a sixth, fails before anything is joined,
# naming the part; a sum file that is missing, or whose first field is no sha256, fails naming it,
# and so does a joined archive that does not match it, which is deleted.
#
# Run from the directory that holds the parts: <checkout>/.github/scripts/kind-image-join.sh
# CI runs it in ci.yaml's kind job, and its test in ci.yaml's test job.
set -euo pipefail

parts=(worker-image.tar.part-{0..4})
fail() {
  echo "::error::$*" >&2
  exit 1
}

for part in "${parts[@]}"; do
  [[ -f $part ]] || fail "$part is missing: the image job uploads five parts, the artifacts kind-image-worker-image-0 to -4, and the leg downloaded no ${part##*.}"
done
for found in worker-image.tar.part-*; do
  for part in "${parts[@]}"; do
    [[ $found == "$part" ]] && continue 2
  done
  fail "$found is no part of the five, ${parts[0]} to ${parts[-1]}"
done
[[ -f worker-image.tar.sha256 ]] || fail "worker-image.tar.sha256 is missing: the image job writes the archive's sum beside its digest, in the artifact kind-image-worker-image-0"
read -r want _ <worker-image.tar.sha256 || true
[[ ${want:-} =~ ^[0-9a-f]{64}$ ]] || fail "worker-image.tar.sha256 holds no sha256 as its first field ($(head -c 200 worker-image.tar.sha256))"
[[ ! -e worker-image.tar ]] || fail "worker-image.tar is here already, so the parts would be appended to it"

# Each part is appended to the archive and deleted only once its append succeeded, so the disk
# never holds the image twice; the archive is hashed once it is whole, so the image is read twice:
# from the parts to write the archive, and from the archive to hash it. A failed cat, rm or
# sha256sum ends the join and deletes the archive, so no partial archive is left: the part whose
# cat or rm failed stays, as does every later part.
trap 'rm -f worker-image.tar' EXIT
for part in "${parts[@]}"; do
  cat "$part" >>worker-image.tar
  rm "$part"
done
got=$(sha256sum worker-image.tar)
trap - EXIT
got=${got%% *}
if [[ $got != "$want" ]]; then
  rm -f worker-image.tar
  fail "the joined worker-image.tar does not match worker-image.tar.sha256: its sha256 is $got, the sum file's is $want; a part changed between the image job and this leg"
fi
echo "joined worker-image.tar from its ${#parts[@]} parts; its sha256 matches worker-image.tar.sha256"

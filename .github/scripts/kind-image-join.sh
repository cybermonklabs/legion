#!/usr/bin/env bash
# .github/scripts/kind-image-join.sh
#
# Joins the worker image's five parts, worker-image.tar.part-0 to -4, that the kind job's image job
# split its archive into (.github/actions/kind/image), into worker-image.tar in the directory a
# kind leg downloaded them to, in the order of their names, each part deleted once appended, and
# checks the joined archive against the sum the image job wrote beside its digest
# (worker-image.tar.sha256). A part that is missing, or a sixth, fails before anything is joined,
# naming the part; a sum file that is missing fails naming it, and so does a joined archive that
# does not match it, which is deleted.
#
# Run from the directory that holds the parts: <checkout>/.github/scripts/kind-image-join.sh
# CI runs it in ci.yaml's kind job, and its test in ci.yaml's test job.
set -euo pipefail

parts=5
fail() {
  echo "::error::$*" >&2
  exit 1
}

for ((n = 0; n < parts; n++)); do
  [[ -f worker-image.tar.part-$n ]] || fail "worker-image.tar.part-$n is missing: the image job uploads five parts, the artifacts kind-image-worker-image-0 to -4, and the leg downloaded no part $n"
done
for found in worker-image.tar.part-*; do
  [[ $found =~ ^worker-image\.tar\.part-[0-4]$ ]] || fail "$found is no part of the five, worker-image.tar.part-0 to -4"
done
[[ -f worker-image.tar.sha256 ]] || fail "worker-image.tar.sha256 is missing: the image job writes the archive's sum beside its digest, in the artifact kind-image-worker-image-0"
[[ ! -e worker-image.tar ]] || fail "worker-image.tar is here already, so the parts would be appended to it"

for ((n = 0; n < parts; n++)); do
  cat "worker-image.tar.part-$n" >>worker-image.tar
  rm "worker-image.tar.part-$n"
done
if ! sha256sum --check --strict --status worker-image.tar.sha256; then
  rm -f worker-image.tar
  fail "the joined worker-image.tar does not match worker-image.tar.sha256 ($(cat worker-image.tar.sha256)): a part changed between the image job and this leg"
fi
echo "joined worker-image.tar from its $parts parts; it matches worker-image.tar.sha256"

#!/usr/bin/env bash
# The worker image that worker-image.yaml builds at H, read in the `worker-image` job after the
# `worker-image-build` job's .github/scripts/dispatch-worker-image.sh waited for that build. This
# job's token reads contents alone; it is the MISE_GITHUB_TOKEN the container's mise calls get.
# The image's tag is derived from H as worker-image.yaml derives it (`sha-` and H's first twelve
# hex digits, under the name .github/scripts/repo-paths.sh gives), the pulled image is pinned by
# its RepoDigest, its OCI revision label must be H, and in-image.sh then runs c-mise-calls in a
# container of that digest as the image's own user, with a writable copy of the checkout of H.
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/proof-pr7766/lib.sh
. "$here/lib.sh"

H=${PROOF_H:?} M=${PROOF_M:?}
proof_init worker-image
[ "$(git rev-parse HEAD)" = "$H" ] || { echo "::error::the checkout is not H"; exit 1; }
image=$(.github/scripts/repo-paths.sh worker_image)
tag=$image:sha-${H:0:12}
record "image tag" "$tag"

docker pull -q "$tag"
docker inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$tag" >"$PROOF_OUT/repo-digests.raw.log"
strip_ansi <"$PROOF_OUT/repo-digests.raw.log" >"$PROOF_OUT/repo-digests.log"
ref=$(grep -F "$image@sha256:" "$PROOF_OUT/repo-digests.log" | head -n 1)
[ -n "$ref" ]
docker pull -q "$ref"
record "image digest reference" "$ref"
echo "ref=$ref" >>"$GITHUB_OUTPUT"

case_begin image-revision c-mise-calls "the pulled image, pinned by its digest, was built at H"
observe -- docker inspect --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}' "$ref"
expect_exit 0
expect_true "its org.opencontainers.image.revision is H" test "$(cat "$CASE_LOG")" = "$H"
case_end

case_begin image-mise-entrypoint c-mise "mise --version in a container of the image"
observe -- docker run --rm --entrypoint mise "$ref" --version
expect_exit 0
expect_regex '^2026\.12\.4 linux-x64'
case_end

# A copy of the checkout of H, with M's commit for main's rig.sh, owned by the image's user so
# that a call may write mise.lock, as mise 2026.8.12 does.
git fetch -q --no-tags --depth=1 origin "$M"
work=$RUNNER_TEMP/image-work
rm -rf "$work"
mkdir -p "$work/out"
cp -a . "$work/legion"
sudo chown -R 1000:1000 "$work/legion" "$work/out"
docker run --rm --entrypoint bash --user 1000:1000 \
  -v "$work/legion:/work/legion" -v "$here:/proof:ro" -v "$work/out:/out" \
  -e PROOF_H="$H" -e PROOF_M="$M" -e PROOF_OUT_ROOT=/out -e MISE_GITHUB_TOKEN \
  -w /work/legion "$ref" /proof/in-image.sh || status=$?
sudo chown -R "$(id -u):$(id -g)" "$work/out"
cp -R "$work/out/." "$PROOF_OUT_ROOT/"
proof_finish
exit "${status:-0}"

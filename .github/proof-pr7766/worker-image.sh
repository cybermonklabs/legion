#!/usr/bin/env bash
# worker-image-build waits for H's existing build helper; this job resolves its exact-head tag.
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$here/lib.sh"
H=${PROOF_H:?} M=${PROOF_M:?}
proof_init worker-image
[ "$(git rev-parse HEAD)" = "$H" ]
[ "$(git -C "$here" rev-parse HEAD)" = "${PROOF_COMMIT:?}" ]
[ "$PROOF_COMMIT" != "$H" ]
[ "$(uname -m)" = x86_64 ]
record "delivery H" "$H"
record "proof commit" "$PROOF_COMMIT"
record "control M" "$M"
record "runner architecture" "$(uname -m)"
image=$(.github/scripts/repo-paths.sh worker_image)
tag=$image:sha-${H:0:12}
record "exact-head image tag" "$tag"
docker pull -q "$tag" >"$PROOF_OUT/docker-pull.raw.log" 2>&1
ref=$(docker image inspect --format '{{json .RepoDigests}}' "$tag" | jq -er --arg image "$image" '
  [.[] | select(startswith($image + "@sha256:"))] |
  if length == 1 then .[0] else error("expected exactly one worker RepoDigest") end')
[[ $ref =~ @sha256:[0-9a-f]{64}$ ]]
record "image digest reference" "$ref"
architecture=$(docker image inspect --format '{{.Architecture}}' "$ref")
case_begin image-revision c-mise-calls "the reused image's OCI revision is exact H"
observe -- docker inspect --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}' "$ref"
expect_exit 0
expect_true "the image revision is H" test "$(cat "$CASE_LOG")" = "$H"
expect_true "the image is native amd64" test "$architecture" = amd64
case_end
# A failed identity check must not run even the entrypoint of the wrong image.
if [ "$OBSERVED_EXIT" != 0 ] || [ "$(cat "$CASE_LOG")" != "$H" ] || [ "$architecture" != amd64 ]; then
  proof_finish
  exit 1
fi
case_begin image-mise-entrypoint c-mise "the image's own mise is 2026.12.4"
observe -- docker run --rm --cpus 2 --memory 4g --entrypoint mise "$ref" --version
expect_exit 0
expect_regex '^2026\.12\.4 linux-x64'
case_end
git fetch -q --no-tags --depth=1 origin "$M"
work=$(mktemp -d "${RUNNER_TEMP:?}/pr7766-image-work.XXXXXXXX")
mkdir -p "$work/out" "$work/temp"
cp -a . "$work/legion"
sudo chown -R 1000:1000 "$work"
docker run --rm --cpus 2 --memory 6g --entrypoint bash --user 1000:1000 \
  -v "$work/legion:/work/legion" -v "$here:/proof:ro" -v "$work/out:/out" -v "$work/temp:/scratch" \
  -e PROOF_H="$H" -e PROOF_M="$M" -e PROOF_OUT_ROOT=/out -e PROOF_WORK_ROOT=/scratch/proof-work \
  -e CI -e TMPDIR=/scratch -e MISE_GITHUB_TOKEN \
  -w /work/legion "$ref" /proof/in-image.sh || status=$?
sudo chown "$(id -u):$(id -g)" "$work"
sudo chown -R "$(id -u):$(id -g)" "$work/out"
# in-image.sh keeps installs, caches and owned fixture trees in /scratch, never /out.
cp -R "$work/out/." "$PROOF_OUT_ROOT/"
proof_finish
exit "${status:-0}"

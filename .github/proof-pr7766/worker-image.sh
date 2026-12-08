#!/usr/bin/env bash
# The existing worker-image.yaml workflow_dispatch at H supplies this digest; no image is rebuilt.
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
. "$here/lib.sh"
H=${PROOF_H:?} M=${PROOF_M:?}
proof_init worker-image
[ "$(git rev-parse HEAD)" = "$H" ]
image=$(.github/scripts/repo-paths.sh worker_image)
ref=$image@sha256:f4b5183095348a73a03da83d56d77f23fb57cc76fcd2fbdbb34f79f9578c0920
record "build workflow_dispatch" "https://github.com/cybermonklabs/legion/actions/runs/48005663548"
record "image digest reference" "$ref"
docker pull -q "$ref"
case_begin image-revision c-mise-calls "the reused image's OCI revision is exact H"
observe -- docker inspect --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}' "$ref"
expect_exit 0
expect_true "the image revision is H" test "$(cat "$CASE_LOG")" = "$H"
case_end
[ "$(cat "$CASE_LOG")" = "$H" ] || exit 1
case_begin image-mise-entrypoint c-mise "the image's own mise is 2026.12.4"
observe -- docker run --rm --cpus 2 --memory 4g --entrypoint mise "$ref" --version
expect_exit 0
expect_regex '^2026\.12\.4 linux-x64'
case_end
git fetch -q --no-tags --depth=1 origin "$M"
work=$RUNNER_TEMP/image-work
mkdir -p "$work/out" "$work/temp"
cp -a . "$work/legion"
sudo chown -R 1000:1000 "$work"
docker run --rm --cpus 2 --memory 6g --entrypoint bash --user 1000:1000 \
  -v "$work/legion:/work/legion" -v "$here:/proof:ro" -v "$work/out:/out" -v "$work/temp:/scratch" \
  -e PROOF_H="$H" -e PROOF_M="$M" -e PROOF_OUT_ROOT=/out -e TMPDIR=/scratch -e MISE_GITHUB_TOKEN \
  -w /work/legion "$ref" -c 'bash /proof/in-image.sh && bash /proof/inherited-ignore.sh' || status=$?
sudo tar -C "$work/out" -cf - . | tar -C "$PROOF_OUT_ROOT" -xf -
proof_finish
exit "${status:-0}"

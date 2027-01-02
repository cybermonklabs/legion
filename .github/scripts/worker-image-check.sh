#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 1 ]]; then
	echo "usage: worker-image-check.sh OCI_ARCHIVE" >&2
	exit 2
fi
archive=$1
image="legion-worker-check:${GITHUB_SHA:-local}"
check="$PWD/packages/daemon/docker/tool-namespace-check.py"

skopeo copy "oci-archive:$archive" "docker-daemon:$image"

# INFRA-6812 R12: the label that the engine gate and the consumer count read is the engine this image computes.
label=$(docker image inspect --format '{{ index .Config.Labels "dev.legion.codegraph-engine-hash" }}' "$image")
if ! computed=$(docker run --rm --network none --entrypoint /opt/codegraph/bin/codegraph-base "$image" engine --hash); then
	echo "worker image check: codegraph-base engine failed in the image (an engine setting its source reads is not classified?)" >&2
	exit 1
fi
if ! [[ $label =~ ^[0-9a-f]{64}$ && $label == "$computed" ]]; then
	echo "worker image check: label dev.legion.codegraph-engine-hash is '$label'; the image's CodeGraph engine is '$computed'" >&2
	exit 1
fi
echo "worker image check: CodeGraph engine $computed, the same as the image's label"

sandbox=(
	run --rm --network none --user 1000:1000
	--security-opt no-new-privileges
	--security-opt seccomp=unconfined
	--security-opt apparmor=linux-sandbox
	--security-opt systempaths=unconfined
	--volume "$check:/tool-namespace-check.py:ro"
)
python=(--entrypoint /usr/bin/python3 "$image" /tool-namespace-check.py)

silent=$(mktemp -d)
trap 'rm -rf "$silent"' EXIT
marker="worker image check: silent legion-toolwrap started as UID"
printf '#!/bin/sh\necho "%s $(id -u)" >&2\nexec sleep 600\n' "$marker" >"$silent/legion-toolwrap"
chmod 755 "$silent" "$silent/legion-toolwrap"
stat -c 'worker image check: silent fixture %n owner %u:%g mode %a' "$silent" "$silent/legion-toolwrap"
started=$SECONDS
if planted=$(timeout 120 docker "${sandbox[@]}" --volume "$silent:/silent:ro" \
	--env PATH=/silent:/usr/local/bin:/usr/bin:/bin --env TOOL_NAMESPACE_PHASE_SECONDS=5 "${python[@]}" 2>&1); then
	echo "worker image check: the shutdown check passed with a wrapper that never answers" >&2
	exit 1
fi
if ! grep -Fxq "$marker 1000" <<<"$planted"; then
	printf 'worker image check: the silent wrapper did not start as UID 1000 from /silent:\n%s\n' "$planted" >&2
	exit 1
fi
if ! grep -Fq "tool shutdown check: no ready line within 5 s" <<<"$planted"; then
	printf 'worker image check: a silent wrapper failed the check for another reason:\n%s\n' "$planted" >&2
	exit 1
fi
echo "worker image check: a silent wrapper fails the check by its phase deadline after $((SECONDS - started)) s"

docker "${sandbox[@]}" "${python[@]}"

#!/usr/bin/env bash
# The key each plugin's release pack reads its version from under --stamp, the stamp_version_key of
# //packages/pi-envoy:release and of //packages/pi-legion:release, is the key the worker image's
# release status command writes that plugin's version under: the one carrying PI_ENVOY_VERSION for
# pi-envoy, and PI_LEGION_VERSION for pi-legion, the plugin pair the release resolved.
# packages/daemon/image/status/status-release.sh runs as a release build runs it, from the root of
# a scratch tree of this test's own, beside stubs of the two scripts it runs first, with a value of
# its own for each version; each value's key is then the key that target names.
#
# Usage: release-keys.test.sh <keys> <status-release.sh>, each an rlocation path; <keys> holds a
# line of each target's label and its stamp_version_key (stamp_version_keys.bzl).
set -uo pipefail

keys=$TEST_SRCDIR/$1
status=$TEST_SRCDIR/$2
root=$(mktemp -d "${TEST_TMPDIR:-/tmp}/release-keys.XXXXXX")
trap 'rm -rf "$root"' EXIT
failures=0

mkdir -p "$root/packages/daemon/image/status" "$root/bazel/image" "$root/scripts"
cp "$status" "$root/packages/daemon/image/status/status-release.sh"
printf '#!/usr/bin/env bash\necho STABLE_LEGION_COMMIT 0123456789abcdef0123456789abcdef01234567\n' \
  > "$root/bazel/image/status-release.sh"
printf '#!/usr/bin/env bash\necho v1:20261101000000\n' > "$root/scripts/daemon-contract-order.sh"

if ! lines=$(env -i PATH=/usr/bin:/bin PI_ENVOY_VERSION=9.9.1-envoy PI_LEGION_VERSION=9.9.2-legion \
  IMAGE_VERSION_LABEL=v9.9.9 bash "$root/packages/daemon/image/status/status-release.sh"); then
  echo "FAIL: status-release.sh failed"
  exit 1
fi

# key <value>: the one key of the status lines whose value is <value>.
key() {
  awk -v value="$1" 'index($0, " ") && substr($0, index($0, " ") + 1) == value { print substr($0, 1, index($0, " ") - 1) }' <<< "$lines"
}

for pair in //packages/pi-envoy:release=9.9.1-envoy //packages/pi-legion:release=9.9.2-legion; do
  label=${pair%%=*} value=${pair#*=}
  want=$(key "$value")
  got=$(awk -v label="$label" '$1 == label { print $2 }' "$keys")
  if [ -z "$want" ] || [ "$(wc -l <<< "$want")" -ne 1 ]; then
    echo "FAIL: status-release.sh writes ${value} under one key; it wrote: ${want:-none}"
    failures=$((failures + 1))
  elif [ "$got" != "$want" ]; then
    echo "FAIL: $label reads its version from '$got', and status-release.sh writes it under $want"
    failures=$((failures + 1))
  else
    echo "ok: $label reads its version from $got, the key status-release.sh writes it under"
  fi
done

exit $((failures > 0))

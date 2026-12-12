#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
root="$work/repo"
mkdir -p "$root/.github/scripts" "$root/packages/daemon" "$root/scripts"
cp "$script_dir/go-release-notices.sh" "$root/.github/scripts/"
cat > "$root/.github/scripts/release-push.sh" <<'SH'
#!/bin/sh
[ "$1" = legion-targets ] && printf '%s\n' linux/amd64
SH
cat > "$root/.github/scripts/release-build-legion.sh" <<'SH'
#!/bin/sh
printf '%s %s\n' "$1" "$2" >> "$CALLS"
[ "${FAIL_LINKD-}" != 1 ] || [ "$1" != linkd ]
SH
cat > "$root/scripts/go-third-party-notices.sh" <<'SH'
#!/bin/sh
out=$1
shift
printf '%s\n' "$*" > "$PACKAGES"
printf 'notice\n' > "$out"
SH
chmod +x "$root/.github/scripts/"*.sh "$root/scripts/go-third-party-notices.sh"
printf '{"envoy":[]}\n' > "$root/.github/go-release-targets.json"
printf '{"agent-secrets-client":[]}\n' > "$root/.github/agent-secrets-client-targets.json"
printf '{"envoy-infra":[]}\n' > "$root/.github/envoy-infra-targets.json"

set +e
CALLS="$work/calls" PACKAGES="$work/packages" "$root/.github/scripts/go-release-notices.sh" "$work/notices" >"$work/output" 2>&1
status=$?
set -e
check "checks both links" "$(is "$status|$(cat "$work/calls")" $'0|link linux/amd64\nlinkd linux/amd64')"
check "notices include both commands" "$(is "$(cat "$work/packages")" './cmd/legion ./cmd/legiond')"

rm -f "$work/calls" "$work/packages"
set +e
CALLS="$work/calls" PACKAGES="$work/packages" FAIL_LINKD=1 "$root/.github/scripts/go-release-notices.sh" "$work/failed" >"$work/output" 2>&1
status=$?
set -e
check "daemon link failure stops the wrapper" "$([ "$status" -ne 0 ] && [ ! -e "$work/packages" ] && echo true || echo false)"
summary "go-release-notices.sh"

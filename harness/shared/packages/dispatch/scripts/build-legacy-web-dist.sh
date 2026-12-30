#!/usr/bin/env bash
set -euo pipefail
commit=03f954138111f057bddf7dec881eeadbc4a57966
bun_version=1.4.4
[[ $(bun --version) == "$bun_version" ]] ||
  { echo "build-legacy-web-dist.sh: Bun $bun_version built the checked-in archive; this Bun is $(bun --version)" >&2; exit 1; }
root=$(cd "$(dirname "$0")/../../.." && pwd)
work=$(mktemp -d)
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
git init -q --bare "$work/repo"
git -C "$work/repo" fetch -q --depth=1 https://github.com/cybermonklabs/legion.git "$commit"
mkdir -p "$work/bin"
for name in bun bunx node; do ln -s "$(command -v bun)" "$work/bin/$name"; done
PATH="$work/bin:$PATH" DO_NOT_TRACK=1 NO_COLOR=1 \
  "$root/packages/envoy/scripts/build-dispatch-build.sh" --commit "$commit" --web-only --repo "$work/repo" --out "$work/build"
find "$work/build/web" -name '*.map' -delete
rm -rf "$work/build/web/source-maps"
tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -C "$work/build" -cf - web COMMIT |
  gzip -n -9 > "$root/packages/dispatch/legacy-web-dist.tgz"
cd "$root/packages/dispatch"
sha256sum --check legacy-web-dist.sha256.txt

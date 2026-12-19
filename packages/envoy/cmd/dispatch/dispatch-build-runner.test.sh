#!/usr/bin/env bash
# Exercise the public runner: a prepared build with a runfiles pin that points to a real checkout,
# not a runfiles copy; and builds and tools the target holds, which read no pin and no checkout.
set -euo pipefail
runner=$PWD/packages/envoy/scripts/dispatch-build-test.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/dispatch-runner.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
unset "${!GIT_@}"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
mkdir -p "$work/repo/packages/envoy/scripts" "$work/runfiles/_main" "$work/tmp"
git -C "$work/repo" init -q
git -C "$work/repo" -c user.name=fixture -c user.email=fixture@example.invalid commit -q --allow-empty -m fixture
printf 'fixture\n' > "$work/repo/.bazelversion"
cat > "$work/repo/packages/envoy/scripts/dispatch-build-prepare.sh" <<'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
[ "$1" = prepare ] && [ "$2" = previous ]
git -C "$(dirname "$0")/../../.." rev-parse --verify HEAD >/dev/null
mkdir -p "$3"
git -C "$(dirname "$0")/../../.." rev-parse HEAD > "$3/COMMIT"
SCRIPT
cat > "$work/wrapper" <<'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
[ "$1" = inner ] && [ "$2" = -test.run ] && [ "$3" = '^TestExample$' ]
[ "$(cat "$DISPATCH_PREVIOUS_BUILD/COMMIT")" = "$EXPECTED_HEAD" ]
SCRIPT
chmod +x "$work/repo/packages/envoy/scripts/dispatch-build-prepare.sh" "$work/wrapper"
export TEST_SRCDIR="$work/runfiles" TEST_TMPDIR="$work/tmp"
export EXPECTED_HEAD
EXPECTED_HEAD=$(git -C "$work/repo" rev-parse HEAD)
run() { bash "$runner" --build DISPATCH_PREVIOUS_BUILD=previous --wrapper "$work/wrapper" --test TestExample inner; }
# No pin and a copied pin must both fail instead of treating the runfiles tree as a checkout.
if run >"$work/missing.out" 2>&1; then echo 'missing pin accepted' >&2; exit 1; fi
cp "$work/repo/.bazelversion" "$work/runfiles/_main/.bazelversion"
grep -qF 'missing .bazelversion runfile' "$work/missing.out"
if run >"$work/copy.out" 2>&1; then echo 'runfiles copy accepted as a checkout' >&2; exit 1; fi
rm "$work/runfiles/_main/.bazelversion"
grep -qF 'not a git checkout' "$work/copy.out"
ln -s "$work/repo/.bazelversion" "$work/runfiles/_main/.bazelversion"
run
# The builds no target prepares any more (base, retry-rollback, same) are a usage error.
for gone in base retry-rollback same; do
  if bash "$runner" --build "DISPATCH_PREVIOUS_BUILD=$gone" --wrapper "$work/wrapper" --test TestExample inner >"$work/gone.out" 2>&1; then
    echo "--build of $gone accepted" >&2
    exit 1
  fi
  grep -qF 'usage: dispatch-build-test.sh' "$work/gone.out"
done

# A held build reads no checkout: with no pin at all, --declare names the runfile by its absolute
# path, and --tool puts the held executable first on PATH under its own name.
mkdir -p "$work/held/_main/build" "$work/held/tools" "$work/held-tmp"
printf 'held\n' > "$work/held/_main/build/COMMIT"
printf '#!/bin/sh\necho held bun\n' > "$work/held/tools/bun"
chmod +x "$work/held/tools/bun"
cat > "$work/held-wrapper" <<'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
[ "$1" = inner ] && [ "$2" = -test.run ] && [ "$3" = '^TestExample$' ]
[ "$DISPATCH_PREVIOUS_BUILD" = "$TEST_SRCDIR/_main/build" ]
[ "$(cat "$DISPATCH_PREVIOUS_BUILD/COMMIT")" = held ]
[ "$(command -v bun)" = "$TEST_TMPDIR/bin/bun" ]
[ "$(bun)" = 'held bun' ]
SCRIPT
chmod +x "$work/held-wrapper"
held() { TEST_SRCDIR="$work/held" TEST_TMPDIR="$work/held-tmp" bash "$runner" --declare "DISPATCH_PREVIOUS_BUILD=$1" --tool tools/bun --wrapper "$work/held-wrapper" --test TestExample inner; }
held _main/build
# A declared runfile the runfiles do not hold fails, naming it, before the inner runs.
if held _main/absent >"$work/absent.out" 2>&1; then echo 'a missing declared runfile accepted' >&2; exit 1; fi
grep -qF 'DISPATCH_PREVIOUS_BUILD names _main/absent, which the runfiles do not hold' "$work/absent.out"

# A held base release reads no checkout either: --base-build links its server as base-dispatch in
# the TMPDIR the inner gets, where baseRelease reads it.
mkdir -p "$work/held/_main/base" "$work/base-tmp"
printf '#!/bin/sh\necho base server\n' > "$work/held/_main/base/envoy-dispatch"
chmod +x "$work/held/_main/base/envoy-dispatch"
cat > "$work/base-wrapper" <<'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
[ "$TMPDIR" = "$TEST_TMPDIR/tmp" ]
[ "$("$TMPDIR/base-dispatch")" = 'base server' ]
SCRIPT
chmod +x "$work/base-wrapper"
based() { TEST_SRCDIR="$work/held" TEST_TMPDIR="$work/base-tmp" bash "$runner" "$@" --wrapper "$work/base-wrapper" --test TestExample inner; }
based --base-build _main/base
# A base release with no server fails, naming it, before the inner runs.
if based --base-build _main/build >"$work/no-server.out" 2>&1; then echo 'a base build with no server accepted' >&2; exit 1; fi
grep -qF 'the base build _main/build holds no executable envoy-dispatch' "$work/no-server.out"

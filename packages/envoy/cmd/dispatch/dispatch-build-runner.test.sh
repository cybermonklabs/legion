#!/usr/bin/env bash
# Exercise the public runner: builds and tools the target holds, which read no checkout.
set -euo pipefail
runner=$PWD/packages/envoy/scripts/dispatch-build-test.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/dispatch-runner.XXXXXX")
trap 'rm -rf -- "$work"' EXIT

# --declare names the runfile by its absolute path, and --tool puts the held executable first on
# PATH under its own name.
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

# --commit runs the inner only where the declared build is a build of the commit its runfile holds;
# any other commit, no full sha, an absent runfile or no COMMIT stops the test before the inner runs.
asked=0123456789abcdef0123456789abcdef01234567
other=89abcdef0123456789abcdef0123456789abcdef
mkdir -p "$work/held/_main/release" "$work/held/_main/uncommitted" "$work/commit-tmp"
printf '%s\n' "$asked" > "$work/held/_main/release/COMMIT"
cat > "$work/commit-wrapper" <<'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
touch "$TEST_TMPDIR/inner-ran"
SCRIPT
chmod +x "$work/commit-wrapper"
# committed <commit the runfile holds, or - for no runfile>: the runner over the build $build.
committed() {
  rm -f "$work/commit-tmp/inner-ran" "$work/held/_main/wanted"
  [ "$1" = - ] || printf '%s\n' "$1" > "$work/held/_main/wanted"
  TEST_SRCDIR="$work/held" TEST_TMPDIR="$work/commit-tmp" bash "$runner" --declare "DISPATCH_PREVIOUS_BUILD=$build" \
    --commit DISPATCH_PREVIOUS_BUILD=_main/wanted --wrapper "$work/commit-wrapper" --test TestExample inner
}
refused() {
  if committed "$2" >"$work/commit.out" 2>&1; then echo "--commit accepted: $1" >&2; exit 1; fi
  [ ! -e "$work/commit-tmp/inner-ran" ] || { echo "the inner ran: $1" >&2; exit 1; }
  grep -qF -- "$1" "$work/commit.out" || { cat "$work/commit.out" >&2; exit 1; }
}
build=_main/release
committed "$asked"
[ -e "$work/commit-tmp/inner-ran" ]
refused "DISPATCH_PREVIOUS_BUILD is a build of $asked, not of $other, the commit _main/wanted holds" "$other"
refused '_main/wanted reads "", not the full sha' ''
refused '_main/wanted reads "legion-envoy-v40.7.0", not the full sha' legion-envoy-v40.7.0
refused '--commit names _main/wanted for DISPATCH_PREVIOUS_BUILD, which the runfiles do not hold' -
build=_main/uncommitted
refused "DISPATCH_PREVIOUS_BUILD ($work/held/_main/uncommitted) holds no COMMIT" "$asked"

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

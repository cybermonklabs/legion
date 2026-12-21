#!/usr/bin/env bash
# Exercise the public runner with a runfiles pin that points to a real checkout, not a runfiles copy.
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
[ "$1" = prepare ] && { [ "$2" = same ] || [ "$2" = pre-step ]; }
git -C "$(dirname "$0")/../../.." rev-parse --verify HEAD >/dev/null
mkdir -p "$3"
git -C "$(dirname "$0")/../../.." rev-parse HEAD > "$3/COMMIT"
printf '%s\n' "$2" > "$3/BUILD"
SCRIPT
# The inner reads the build from the variable the run names, as a twobuild row reads its own.
cat > "$work/wrapper" <<'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
[ "$1" = inner ] && [ "$2" = -test.run ] && [ "$3" = '^TestExample$' ]
build=${!EXPECTED_VARIABLE}
[ "$(cat "$build/COMMIT")" = "$EXPECTED_HEAD" ] && [ "$(cat "$build/BUILD")" = "$EXPECTED_BUILD" ]
SCRIPT
chmod +x "$work/repo/packages/envoy/scripts/dispatch-build-prepare.sh" "$work/wrapper"
export TEST_SRCDIR="$work/runfiles" TEST_TMPDIR="$work/tmp"
export EXPECTED_HEAD EXPECTED_VARIABLE=DISPATCH_PREVIOUS_BUILD EXPECTED_BUILD=same
EXPECTED_HEAD=$(git -C "$work/repo" rev-parse HEAD)
run() { bash "$runner" --build "$EXPECTED_VARIABLE=$EXPECTED_BUILD" --wrapper "$work/wrapper" --test TestExample inner; }
# No pin and a copied pin must both fail instead of treating the runfiles tree as a checkout.
if run >"$work/missing.out" 2>&1; then echo 'missing pin accepted' >&2; exit 1; fi
cp "$work/repo/.bazelversion" "$work/runfiles/_main/.bazelversion"
grep -qF 'missing .bazelversion runfile' "$work/missing.out"
if run >"$work/copy.out" 2>&1; then echo 'runfiles copy accepted as a checkout' >&2; exit 1; fi
rm "$work/runfiles/_main/.bazelversion"
grep -qF 'not a git checkout' "$work/copy.out"
ln -s "$work/repo/.bazelversion" "$work/runfiles/_main/.bazelversion"
run
# The pre-step build, which a one-test target prepares alone: the runner admits it and hands the
# inner DISPATCH_PRE_STEP_BUILD.
EXPECTED_VARIABLE=DISPATCH_PRE_STEP_BUILD
EXPECTED_BUILD=pre-step
run

#!/usr/bin/env bash
# The wrapper must borrow real checkout objects, fetch a missing base, and fail closed on bad input.
set -euo pipefail
script=$PWD/packages/dispatch/scripts/check-clones-ci.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/clone-checkout.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
unset "${!GIT_@}"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
mkdir -p "$work/checkout" "$work/remote" "$work/runfiles/_main" "$work/bin"
git -C "$work/checkout" init -q
git -C "$work/checkout" -c user.name=fixture -c user.email=fixture@example.invalid commit -q --allow-empty -m checkout
own=$(git -C "$work/checkout" rev-parse HEAD)
printf 'fixture\n' > "$work/checkout/.bazelversion"
git -C "$work/remote" init -q
git -C "$work/remote" -c user.name=fixture -c user.email=fixture@example.invalid commit -q --allow-empty -m remote
remote=$(git -C "$work/remote" rev-parse HEAD)
git -C "$work/checkout" remote add origin "$work/remote"
cat > "$work/bin/bun" <<'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
[ "$#" -eq 4 ] && [ "$1" = run ] && [ "$2" = check:clones ] && [ "$3" = --base ] && [ "$4" = "$EXPECTED_BASE" ]
git cat-file -e "$EXPECTED_BASE^{commit}"
printf 'called\n' > "$CALLED"
SCRIPT
chmod +x "$work/bin/bun"
export PATH="$work/bin:$PATH" TEST_SRCDIR="$work/runfiles" CALLED="$work/called"
make_copy() {
  mkdir -p "$work/copy/packages/dispatch/scripts"
  cp "$script" "$work/copy/packages/dispatch/scripts/check-clones-ci.sh"
  git -C "$work/copy" init -q
}
make_copy
run() { LEGION_BASE_SHA=$1 EXPECTED_BASE=$1 bash "$work/copy/packages/dispatch/scripts/check-clones-ci.sh"; }
if run "$own" >"$work/missing.out" 2>&1; then echo 'missing pin accepted' >&2; exit 1; fi
cp "$work/checkout/.bazelversion" "$work/runfiles/_main/.bazelversion"
if run "$own" >"$work/copy.out" 2>&1; then echo 'runfiles copy accepted as a checkout' >&2; exit 1; fi
rm "$work/runfiles/_main/.bazelversion"
grep -qF 'missing .bazelversion runfile' "$work/missing.out"
ln -s "$work/checkout/.bazelversion" "$work/runfiles/_main/.bazelversion"
run "$own"
grep -qF 'not a git checkout' "$work/copy.out"
[ -f "$CALLED" ] || { echo 'clone scan did not run on checkout base' >&2; exit 1; }
rm "$CALLED"
git -C "$work/checkout" worktree add -q --detach "$work/linked" HEAD
printf 'fixture\n' > "$work/linked/.bazelversion"
rm "$work/runfiles/_main/.bazelversion"
ln -s "$work/linked/.bazelversion" "$work/runfiles/_main/.bazelversion"
run "$own"
[ -f "$CALLED" ] || { echo 'clone scan did not run on linked worktree base' >&2; exit 1; }
rm "$CALLED"
run "$remote"
[ -f "$CALLED" ] || { echo 'clone scan did not run on fetched base' >&2; exit 1; }
rm "$CALLED"
if run 0000000000000000000000000000000000000000 >"$work/unknown.out" 2>&1; then echo 'unknown base accepted' >&2; exit 1; fi
[ ! -e "$CALLED" ] || { echo 'clone scan ran without its base' >&2; exit 1; }

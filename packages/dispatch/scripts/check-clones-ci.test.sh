#!/usr/bin/env bash
# The wrapper must borrow the checkout's objects, let the scan read a base file the checkout holds
# no copy of, refuse a base the checkout does not hold, and fail closed on bad input.
#
# The checkout of the fixture is the one a test leg runs in: a clone one commit deep, as
# actions/checkout leaves it, with the real .github/scripts/fetch-main-history.sh run in it, as the
# leg's history step does. That leaves the base commit in the checkout and no copy of the base's
# clone baseline, which the scan reads with `git cat-file blob <base>:<path>`, so the copy reads it
# only where the wrapper gave the copy the checkout's origin as its promisor remote.
#
# Run from the workspace root: bash packages/dispatch/scripts/check-clones-ci.test.sh
set -euo pipefail
script=$PWD/packages/dispatch/scripts/check-clones-ci.sh
history=$PWD/.github/scripts/fetch-main-history.sh
[ -x "$history" ] || { echo "no history step script at $history" >&2; exit 1; }
baseline=packages/dispatch/web/scripts/jscpd-baseline.json
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/clone-checkout.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
unset "${!GIT_@}"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
mkdir -p "$work/runfiles/_main" "$work/bin"

# The origin the checkout is made from. GitHub serves a filtered fetch and any commit reachable
# from a ref by its sha; a local repository serves both only when it is told to.
commit_fixture() {
  git -C "$work/origin" add -A
  git -C "$work/origin" -c user.name=fixture -c user.email=fixture@example.invalid commit -q -m "$1"
}
git -c init.defaultBranch=main init -q "$work/origin"
git -C "$work/origin" config uploadpack.allowFilter true
git -C "$work/origin" config uploadpack.allowReachableSHA1InWant true
mkdir -p "$work/origin/$(dirname "$baseline")"
printf '{"version": 1, "fingerprints": {"ffffffffffffffff": 1}}\n' > "$work/origin/$baseline"
commit_fixture base
printf '{"version": 1, "fingerprints": {}}\n' > "$work/origin/$baseline"
commit_fixture head
# A commit on a branch of its own: the history step fetches HEAD's history and main's, so the
# checkout never holds it.
git -C "$work/origin" checkout -q -b side
printf 'side\n' > "$work/origin/side.txt"
commit_fixture side
git -C "$work/origin" checkout -q main
unfetched=$(git -C "$work/origin" rev-parse side)

git clone -q --depth=1 --no-tags --single-branch --branch main "file://$work/origin" "$work/checkout"
# The history step's own pkill and pgrep, after a fetch that does not complete, would kill every
# git process of the machine the harness runs on (fetch-main-history.test.sh), so stand-ins that
# find no process come first on its PATH.
mkdir "$work/history-stubs"
for tool in pkill pgrep; do
  printf '#!/usr/bin/env bash\nexit 1\n' > "$work/history-stubs/$tool"
  chmod +x "$work/history-stubs/$tool"
done
(cd "$work/checkout" && PATH="$work/history-stubs:$PATH" "$history") > /dev/null
printf 'fixture\n' > "$work/checkout/.bazelversion"
base=$(git -C "$work/checkout" rev-parse HEAD^)
base_file=$(git -C "$work/origin" rev-parse "$base:$baseline")
# The control for every read below: the checkout holds the base commit and no copy of its
# baseline, so a scan that reads that file read it through the copy's own promisor remote.
GIT_NO_LAZY_FETCH=1 git -C "$work/checkout" cat-file -e "$base^{commit}" ||
  { echo 'the checkout lacks the base commit, so this fixture proves nothing' >&2; exit 1; }
if GIT_NO_LAZY_FETCH=1 git -C "$work/checkout" cat-file -e "$base_file" 2> /dev/null; then
  echo 'the checkout holds the base baseline, so this fixture proves nothing' >&2
  exit 1
fi

# The scan the wrapper runs, which reads the base's clone baseline out of git as clone-gate.ts does.
cat > "$work/bin/bun" <<'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
[ "$#" -eq 4 ] && [ "$1" = run ] && [ "$2" = check:clones ] && [ "$3" = --base ] && [ "$4" = "$EXPECTED_BASE" ]
git cat-file -e "$EXPECTED_BASE^{commit}"
git cat-file blob "$EXPECTED_BASE:$BASELINE" > "$CALLED"
SCRIPT
chmod +x "$work/bin/bun"
export PATH="$work/bin:$PATH" TEST_SRCDIR="$work/runfiles" CALLED="$work/called" BASELINE="$baseline"
make_copy() {
  mkdir -p "$work/copy/packages/dispatch/scripts"
  cp "$script" "$work/copy/packages/dispatch/scripts/check-clones-ci.sh"
  git -C "$work/copy" init -q
}
make_copy
run() { LEGION_BASE_SHA=$1 EXPECTED_BASE=$1 bash "$work/copy/packages/dispatch/scripts/check-clones-ci.sh"; }
if run "$base" >"$work/missing.out" 2>&1; then echo 'missing pin accepted' >&2; exit 1; fi
cp "$work/checkout/.bazelversion" "$work/runfiles/_main/.bazelversion"
if run "$base" >"$work/copy.out" 2>&1; then echo 'runfiles copy accepted as a checkout' >&2; exit 1; fi
rm "$work/runfiles/_main/.bazelversion"
grep -qF 'missing .bazelversion runfile' "$work/missing.out"
ln -s "$work/checkout/.bazelversion" "$work/runfiles/_main/.bazelversion"
run "$base"
grep -qF 'not a git checkout' "$work/copy.out"
grep -qF '"ffffffffffffffff": 1' "$CALLED" ||
  { echo 'the scan did not read the base baseline the checkout holds no copy of' >&2; exit 1; }
if GIT_NO_LAZY_FETCH=1 git -C "$work/checkout" cat-file -e "$base_file" 2> /dev/null; then
  echo 'the copy fetched the base baseline into the checkout' >&2
  exit 1
fi
rm "$CALLED"
git -C "$work/checkout" worktree add -q --detach "$work/linked" HEAD
printf 'fixture\n' > "$work/linked/.bazelversion"
rm "$work/runfiles/_main/.bazelversion"
ln -s "$work/linked/.bazelversion" "$work/runfiles/_main/.bazelversion"
run "$base"
[ -f "$CALLED" ] || { echo 'clone scan did not run on linked worktree base' >&2; exit 1; }
rm "$CALLED"
# A base the checkout does not hold is the fault of the step that fetches the history, which the
# wrapper names rather than fetching the commit itself.
for absent in "$unfetched" 0000000000000000000000000000000000000000; do
  if run "$absent" >"$work/unknown.out" 2>&1; then echo "base $absent accepted" >&2; exit 1; fi
  grep -qF "LEGION_BASE_SHA ($absent) names no commit the checkout holds" "$work/unknown.out"
  grep -qF '.github/scripts/fetch-main-history.sh' "$work/unknown.out"
  [ ! -e "$CALLED" ] || { echo 'clone scan ran without its base' >&2; exit 1; }
done

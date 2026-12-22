#!/usr/bin/env bash
# The wrapper must make the copy a repository of its own and hand the gate the change base's
# baseline from the declared change-base repository, as a commit of that repository holding the
# file alone (or none, where the base has none), with the copy's index left empty; run the gate with
# the no-base fact and no base under `none`; and fail closed, running no gate, on no base named, a
# repository of another path, a head without the baseline, and a state it does not know.
set -euo pipefail
script=$PWD/packages/dispatch/scripts/check-clones-ci.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/clone-base.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
unset "${!GIT_@}" CI_COMPARISON_KIND
# No git command of the test or the wrapper finds a repository above the scratch directory.
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_CEILING_DIRECTORIES=$work
baseline=packages/dispatch/web/scripts/jscpd-baseline.json
failures=0
cases=0
problem() {
  echo "FAIL: $*" >&2
  failures=$((failures + 1))
}

# The copy: the wrapper and the head's baseline, and no repository, as the runner copies them.
copy=$work/copy
mkdir -p "$copy/packages/dispatch/scripts" "$copy/packages/dispatch/web/scripts"
cp "$script" "$copy/packages/dispatch/scripts/check-clones-ci.sh"
printf '{"version": 1, "fingerprints": {"head": 1}}\n' > "$copy/$baseline"

# The stand-in Bun: records its arguments, its directory, the no-base fact, the repository it runs
# in and the files that repository's index tracks and leaves untracked under the package and, for a
# --base, the paths the base's tree holds and its baseline's bytes.
mkdir -p "$work/bin"
cat > "$work/bin/bun" << 'SCRIPT'
#!/usr/bin/env bash
set -euo pipefail
{
  echo "args: $*"
  echo "dir: $PWD"
  echo "kind: ${CI_COMPARISON_KIND-unset}"
  echo "toplevel: $(git rev-parse --show-toplevel)"
  echo "tracked: $(git ls-files --cached | wc -l)"
  echo "untracked: $(git ls-files --others --exclude-standard | sort | paste -sd ' ')"
  if [ "${3:-}" = --base ]; then
    echo "paths: $(git ls-tree -r --name-only --full-tree "$4" | paste -sd ' ')"
    if git cat-file -e "$4:$BASELINE" 2> /dev/null; then
      echo "baseline: $(git cat-file blob "$4:$BASELINE")"
    fi
  fi
} > "$CALLED"
SCRIPT
chmod +x "$work/bin/bun"
export PATH="$work/bin:$PATH" TEST_SRCDIR="$work/runfiles" CALLED="$work/called" BASELINE="$baseline"
export CHANGE_BASE_STATE=repo/state
repo=$TEST_SRCDIR/repo

# repository <state> [<path read>] [<base's baseline>]: the change-base repository the run reads.
repository() {
  rm -rf -- "$repo"
  mkdir -p "$repo"
  printf '%s\n' "$1" > "$repo/state"
  printf '%s\n' "${2:-$baseline}" > "$repo/paths"
  if [ -n "${3:-}" ]; then
    mkdir -p "$(dirname "$repo/files/${2:-$baseline}")"
    printf '%s\n' "$3" > "$repo/files/${2:-$baseline}"
  fi
}

# run <name> <want status>: the wrapper in the copy, its status held to the one wanted.
run() {
  cases=$((cases + 1))
  rm -f -- "$CALLED"
  local status=0
  bash "$copy/packages/dispatch/scripts/check-clones-ci.sh" > "$work/out" 2>&1 || status=$?
  if [ "$status" != "$2" ]; then
    problem "$1: exit $status, want $2"
    sed 's/^/  /' "$work/out" >&2
  fi
  [ -z "$(git -C "$copy" ls-files --stage 2> /dev/null)" ] || problem "$1: the copy's index holds an entry"
}

# called <name> <line>: the stand-in Bun ran and recorded the line.
called() {
  if [ ! -f "$CALLED" ]; then
    problem "$1: the gate did not run"
  elif ! grep -qxF -- "$2" "$CALLED"; then
    problem "$1: the gate's run did not record \"$2\":"
    sed 's/^/  /' "$CALLED" >&2
  fi
}

not_called() {
  [ ! -e "$CALLED" ] || problem "$1: the gate ran"
}

repository base "$baseline" '{"version": 1, "fingerprints": {"base": 1}}'
run "a base with a baseline" 0
called "a base with a baseline" "dir: $copy/packages/dispatch"
called "a base with a baseline" "kind: unset"
called "a base with a baseline" "toplevel: $copy"
called "a base with a baseline" "tracked: 0"
called "a base with a baseline" "untracked: scripts/check-clones-ci.sh web/scripts/jscpd-baseline.json"
called "a base with a baseline" "paths: $baseline"
called "a base with a baseline" 'baseline: {"version": 1, "fingerprints": {"base": 1}}'
grep -q '^args: run check:clones --base [0-9a-f]\{40\}$' "$CALLED" ||
  problem "a base with a baseline: the gate was not handed one --base commit: $(head -1 "$CALLED")"
first=$(sed -n 's/^args: run check:clones --base //p' "$CALLED")
run "the same base again" 0
called "the same base again" "args: run check:clones --base $first"

repository base
run "a base without a baseline" 0
called "a base without a baseline" "paths: "
grep -q '^baseline:' "$CALLED" && problem "a base without a baseline: its commit holds a baseline"

repository none
run "the no-base fact" 0
called "the no-base fact" "args: run check:clones"
called "the no-base fact" "kind: none"
called "the no-base fact" "toplevel: $copy"

repository unset
run "no base named" 2
not_called "no base named"
grep -qF 'LEGION_BASE_SHA is unset' "$work/out" || problem "no base named: the failure does not name LEGION_BASE_SHA"

repository base packages/dispatch/web/scripts/other.json '{"version": 1, "fingerprints": {}}'
run "a repository of another path" 2
not_called "a repository of another path"
grep -qF "MODULE.bazel's dispatch_clone_base" "$work/out" || problem "a repository of another path: the failure does not name the repository"

repository base "$baseline" '{"version": 1, "fingerprints": {}}'
mv "$copy/$baseline" "$work/moved.json"
run "a head without the baseline" 2
not_called "a head without the baseline"
mv "$work/moved.json" "$copy/$baseline"

repository something
run "an unknown state" 2
not_called "an unknown state"

unset CHANGE_BASE_STATE
run "no state named" 2
not_called "no state named"

[ "$cases" -gt 0 ] || { echo "UNKNOWN: no case ran" >&2; exit 1; }
echo "check-clones-ci.test.sh: $cases runs, $failures problems"
[ "$failures" -eq 0 ]

#!/usr/bin/env bash
# Harness for .github/actions/dispatch-builds-restore/resolve.sh: it runs the script in a tree of
# its own whose packages/envoy/scripts/dispatch-build-prepare.sh is a stand-in that resolves each
# build to a commit naming it, or refuses the builds REFUSE names, as the real script refuses an
# interim pin or a pin line not yet written.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../../scripts/test-lib.sh"

tree="$work/tree"
mkdir -p "$tree/.github/actions/dispatch-builds-restore" "$tree/packages/envoy/scripts" "$work/runner"
cp "$script_dir/resolve.sh" "$tree/.github/actions/dispatch-builds-restore/"
cat >"$tree/packages/envoy/scripts/dispatch-build-prepare.sh" <<'SH'
#!/usr/bin/env bash
[ "$1" = resolve ] || exit 9
for refused in ${REFUSE:-}; do
  if [ "$2" = "$refused" ]; then
    echo "dispatch-build-prepare: the stand-in refuses $2" >&2
    exit 1
  fi
done
printf 'commit-of-%s\n' "$2"
SH
chmod +x "$tree/packages/envoy/scripts/dispatch-build-prepare.sh"

# run_resolve [<refused build>...]: runs resolve.sh with those builds refused; sets status, out
# (its standard output and error), output (its $GITHUB_OUTPUT) and env (its $GITHUB_ENV).
run_resolve() {
  : >"$work/output"
  : >"$work/env"
  status=0
  out=$(REFUSE="$*" GITHUB_OUTPUT="$work/output" GITHUB_ENV="$work/env" RUNNER_TEMP="$work/runner" \
    bash "$tree/.github/actions/dispatch-builds-restore/resolve.sh" 2>&1) || status=$?
  output=$(<"$work/output")
  env=$(<"$work/env")
}

all="previous=commit-of-previous
first-rollout=commit-of-first-rollout
release-one-base=commit-of-release-one-base
release-one-listener=commit-of-release-one-listener
release-one-daemon=commit-of-release-one-daemon"
cache="DISPATCH_BUILD_CACHE=$work/runner/dispatch-previous:$work/runner/dispatch-first-rollout:$work/runner/dispatch-release-one-base:$work/runner/dispatch-release-one-listener:$work/runner/dispatch-release-one-daemon"

echo "case: every build resolves"
run_resolve
check "exits 0" "$(is "$status" 0)"
check "writes each build's commit" "$(is "$output" "$all")"
check "names each build's directory in DISPATCH_BUILD_CACHE" "$(is "$env" "$cache")"
check "gives no notice" "$(is "$(contains "$out" '::notice::')" false)"

echo "case: a refused release-one resolve writes no key and a notice naming the build"
run_resolve release-one-daemon
check "exits 0, so the leg's other steps run" "$(is "$status" 0)"
check "writes no release-one-daemon line" "$(is "$(contains "$output" '^release-one-daemon=')" false)"
check "writes every other build's commit" \
  "$(is "$output" "$(grep -v '^release-one-daemon=' <<<"$all")")"
check "gives a notice naming release-one-daemon" "$(contains "$out" '^::notice::.*release-one-daemon')"
check "still names every directory in DISPATCH_BUILD_CACHE" "$(is "$env" "$cache")"

echo "case: the three release-one resolves refused"
run_resolve release-one-base release-one-listener release-one-daemon
check "exits 0" "$(is "$status" 0)"
check "writes previous and first-rollout alone" "$(is "$output" "$(head -n 2 <<<"$all")")"
check "gives a notice for each" "$(is "$(grep -c '^::notice::' <<<"$out")" 3)"

for build in previous first-rollout; do
  echo "case: a refused $build resolve writes its line with no commit, as the step before the action did"
  run_resolve "$build"
  check "exits 0" "$(is "$status" 0)"
  check "writes $build= with an empty value" "$(contains "$output" "^$build=\$")"
  check "gives no notice" "$(is "$(contains "$out" '::notice::')" false)"
  check "writes every other build's commit" "$(is "$(grep -v "^$build=" <<<"$output")" "$(grep -v "^$build=" <<<"$all")")"
done

summary "dispatch-builds-restore resolve.sh"

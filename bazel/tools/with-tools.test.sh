#!/usr/bin/env bash
# Harness for bazel/tools/with-tools.sh's choice of Go build cache, and the one line it writes to
# the test's log naming that choice: a fixture runfiles tree with a module proxy, and a stand-in
# wrapped test that prints the GOCACHE and GOFLAGS it was given.
#
# Run from anywhere: bash bazel/tools/with-tools.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

runfiles="$work/runfiles"
mkdir -p "$runfiles/_main/proxy/example.com/m/@v" "$runfiles/_main/stand-in"
: >"$runfiles/_main/proxy.root"
echo v1.0.0 >"$runfiles/_main/proxy/example.com/m/@v/list"
cat >"$runfiles/_main/stand-in/wrapped" <<'SH'
#!/usr/bin/env bash
printf 'GOCACHE=%s\nGOFLAGS=%s\n' "${GOCACHE-<unset>}" "${GOFLAGS-<unset>}"
SH
chmod +x "$runfiles/_main/stand-in/wrapped"

# run <test tmpdir> <environment assignment>...: with-tools.sh in a clean environment, as Bazel
# starts it, with the wrapped test and the runfiles above. Both streams are kept, since Bazel
# writes both to the test's log.
run() {
  local tmp=$1
  shift
  mkdir -p "$tmp"
  env -i PATH="$PATH" TEST_SRCDIR="$runfiles" TEST_TMPDIR="$tmp" \
    LEGION_WRAPPED_TEST=_main/stand-in/wrapped "$@" \
    bash "$script_dir/with-tools.sh" 2>&1
}

proxy=(LEGION_GO_MODULE_PROXY=_main/proxy.root LEGION_TOOL_FILES=LEGION_GO_MODULE_PROXY)

out=$(run "$work/t1" "${proxy[@]}" LEGION_GO_BUILD_CACHE=job GOCACHE="$work/job-cache")
check "go_modules with LEGION_GO_BUILD_CACHE=job keeps the job's GOCACHE" \
  "$(contains "$out" "^GOCACHE=$work/job-cache\$")"
check "go_modules with LEGION_GO_BUILD_CACHE=job builds with -trimpath -count=1" \
  "$(contains "$out" '^GOFLAGS=-modcacherw -trimpath -count=1$')"
check "go_modules with LEGION_GO_BUILD_CACHE=job logs the job's cache" \
  "$(contains "$out" "^with-tools.sh: Go build cache job $work/job-cache\$")"

out=$(run "$work/t2" "${proxy[@]}" GOCACHE="$work/job-cache")
check "go_modules alone puts GOCACHE under TEST_TMPDIR" \
  "$(contains "$out" "^GOCACHE=$work/t2/go/cache\$")"
check "go_modules alone adds no -trimpath" "$(contains "$out" '^GOFLAGS=-modcacherw$')"
check "go_modules alone logs the private cache" \
  "$(contains "$out" "^with-tools.sh: Go build cache private $work/t2/go/cache\$")"

out=$(run "$work/t3" "${proxy[@]}" LEGION_GO_BUILD_CACHE=job)
check "LEGION_GO_BUILD_CACHE=job with no job GOCACHE puts GOCACHE under TEST_TMPDIR" \
  "$(contains "$out" "^GOCACHE=$work/t3/go/cache\$")"
check "LEGION_GO_BUILD_CACHE=job with no job GOCACHE adds no -trimpath" \
  "$(contains "$out" '^GOFLAGS=-modcacherw$')"

# The daily run's uncached half passes --test_env=GOCACHE=, an empty value rather than none.
out=$(run "$work/t5" "${proxy[@]}" LEGION_GO_BUILD_CACHE=job GOCACHE=)
check "LEGION_GO_BUILD_CACHE=job with an empty GOCACHE puts GOCACHE under TEST_TMPDIR" \
  "$(contains "$out" "^GOCACHE=$work/t5/go/cache\$")"
check "LEGION_GO_BUILD_CACHE=job with an empty GOCACHE logs the private cache" \
  "$(contains "$out" "^with-tools.sh: Go build cache private $work/t5/go/cache\$")"

out=$(run "$work/t4" GOCACHE="$work/job-cache")
check "without go_modules the job's GOCACHE stays" "$(contains "$out" "^GOCACHE=$work/job-cache\$")"
check "without go_modules GOFLAGS is untouched" "$(contains "$out" '^GOFLAGS=<unset>$')"
check "without go_modules no Go build cache line is logged" \
  "$(if grep -q '^with-tools.sh: Go build cache' <<<"$out"; then echo false; else echo true; fi)"

summary "with-tools.sh's Go build cache choice"

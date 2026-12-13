#!/usr/bin/env bash
# The program of a with_tools_test (bazel/tools/defs.bzl): resolve tool_attributes' runfiles, then
# replace this process with the wrapped test, LEGION_WRAPPED_TEST, run with this target's args.
set -euo pipefail

runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-}}
resolve() {
  if [ -z "$runfiles" ] || [ ! -e "$runfiles/$1" ]; then
    echo "with-tools.sh: no runfile $1 under ${runfiles:-an unset runfiles directory}" >&2
    exit 2
  fi
  printf '%s/%s' "$runfiles" "$1"
}

if [ -n "${LEGION_TOOL_PATH:-}" ]; then
  read -ra tools <<<"$LEGION_TOOL_PATH"
  first=
  for tool in "${tools[@]}"; do
    file=$(resolve "$tool")
    first+="${file%/*}:"
    # A host GOROOT from --test_env must not redirect the declared SDK's go.
    if [ "${file##*/}" = go ]; then
      real=$(readlink -f "$file")
      export GOROOT=${real%/bin/go}
    fi
  done
  export PATH="$first$PATH"
fi
for variable in ${LEGION_TOOL_FILES:-}; do
  file=$(resolve "${!variable}")
  export "$variable=$file"
done
for variable in ${LEGION_TOOL_DIRS:-}; do
  file=$(resolve "${!variable}")
  export "$variable=${file%/*}"
done

if [ -n "${LEGION_GO_MODULE_PROXY:-}" ]; then
  # go_modules: the declared closure beside proxy.root is the go command's only module source, a
  # GOPRIVATE module's included, with no network fallback. Bazel's fetch checked its bytes against
  # go.sum or the checksum database. The module cache is this test's own and writable, so the
  # job's module cache is never read; so is the build cache, but for a target that sets
  # LEGION_GO_BUILD_CACHE=job, which reads the job's.
  proxy="${LEGION_GO_MODULE_PROXY%/*}/proxy"
  export GOPROXY="file://$proxy" GONOPROXY=none GOSUMDB=off
  export GOMODCACHE="${TEST_TMPDIR:?go_modules needs TEST_TMPDIR}/go/mod"
  export GOFLAGS="${GOFLAGS:+$GOFLAGS }-modcacherw" GOTOOLCHAIN=local
  if [ "${LEGION_GO_BUILD_CACHE:-}" = job ] && [ -n "${GOCACHE:-}" ]; then
    # A target that sets LEGION_GO_BUILD_CACHE=job reads the build cache its job restored, which
    # --test_env=GOCACHE passes in. The go command keys each entry by a hash of its inputs, so the
    # cache changes the time and not the result. -trimpath keys a module package by its path and
    # version rather than its directory, so the job's fill, built with -trimpath from another
    # module cache, matches this test's own; -count=1 runs every nested go test.
    export GOFLAGS="$GOFLAGS -trimpath -count=1"
    go_build_cache=job
  else
    export GOCACHE="$TEST_TMPDIR/go/cache"
    go_build_cache=private
  fi
  # One line of the test's log names the build cache this run used, which the daily run's
  # record reads for each half: its uncached half passes an empty GOCACHE, so a job-cache target
  # takes the private one there.
  echo "with-tools.sh: Go build cache $go_build_cache $GOCACHE" >&2
  # A go command that sets GOPROXY=off itself (legion-carry's build in
  # tools/moves/internal/carry/split_test.go, .github/scripts/go_build_tags.py's listing) reads
  # its module cache's download directory and nothing else. That directory gets every file of the
  # closure, each a link to the declared one, in real writable directories where the go command
  # takes its lock files, so such a command still finds every module and extracts it into this
  # test's own GOMODCACHE.
  mkdir -p "$GOMODCACHE/cache/download"
  cp -rs "$proxy/." "$GOMODCACHE/cache/download/"
  chmod -R u+w "$GOMODCACHE/cache/download"
fi

if [[ " ${LEGION_TOOL_DIRS:-} " == *" BUN_INSTALL_CACHE_DIR "* ]]; then
  # carry_typescript: Bun 1.4.4 refuses a read-only cache directory, and when it copies a package
  # out of its cache it skips each symbolic link, which is what every file of a runfiles tree is.
  # So the declared cache is copied, its links followed, into a writable directory of this test's
  # own, which BUN_INSTALL_CACHE_DIR then names; an install from it reads no registry.
  cache="${TEST_TMPDIR:?carry_typescript needs TEST_TMPDIR}/bun-install-cache"
  mkdir -p "$cache"
  cp -rL "$BUN_INSTALL_CACHE_DIR/." "$cache/"
  chmod -R u+w "$cache"
  export BUN_INSTALL_CACHE_DIR="$cache"
fi

if [ -n "${LEGION_BUN_CHECKOUT_INSTALL:-}" ]; then
  # The checkout this test reads: runfiles link its files, .bazelrc among them. The same
  # publisher a workflow step runs as `bazel run //bazel/tools:publish_bun_checkout` publishes
  # missing members and verifies an existing install before the test runs.
  root=$(dirname "$(readlink -f "$runfiles/_main/.bazelrc")")
  bash "${LEGION_BUN_CHECKOUT_TOOL:?bun_checkout names its publisher in LEGION_BUN_CHECKOUT_TOOL}" \
    publish "$LEGION_BUN_CHECKOUT_INSTALL" "$root"
fi

# exec keeps this process's environment (XML_OUTPUT_FILE, the test.log on standard output and
# --test_env's variables) and its working directory, so the wrapped test runs as Bazel would run it.
wrapped=$(resolve "${LEGION_WRAPPED_TEST:?with_tools_test names the wrapped test in LEGION_WRAPPED_TEST}")
exec "$wrapped" "$@"

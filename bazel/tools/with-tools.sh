#!/usr/bin/env bash
# Resolve tool_attributes' runfiles, then replace this process with the test.
# Only a suite's own flags select this wrapper; tests without tool env pass through.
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
  # go.sum or the checksum database. The module and build caches are this test's own and
  # writable, so the job's caches are never read.
  export GOPROXY="file://${LEGION_GO_MODULE_PROXY%/*}/proxy" GONOPROXY=none GOSUMDB=off
  export GOMODCACHE="${TEST_TMPDIR:?go_modules needs TEST_TMPDIR}/go/mod" GOCACHE="$TEST_TMPDIR/go/cache"
  export GOFLAGS="${GOFLAGS:+$GOFLAGS }-modcacherw" GOTOOLCHAIN=local
fi

if [ -n "${LEGION_BUN_CHECKOUT_INSTALL:-}" ]; then
  # The checkout this test reads: runfiles link its files, .bazelrc among them. The same
  # publisher a workflow step runs as `bazel run //bazel/tools:publish_bun_checkout` publishes
  # missing members and verifies an existing install before the test runs.
  root=$(dirname "$(readlink -f "$runfiles/_main/.bazelrc")")
  bash "${LEGION_BUN_CHECKOUT_TOOL:?bun_checkout names its publisher in LEGION_BUN_CHECKOUT_TOOL}" \
    publish "$LEGION_BUN_CHECKOUT_INSTALL" "$root"
fi

exec "$@"

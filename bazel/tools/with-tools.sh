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

if [ -n "${LEGION_GO_PROXY:-}" ]; then
  # The go tool's one module source, the declared tree of bazel/go/module_proxy.bzl, whose bytes
  # are the ones go.sum pins (so no checksum database is asked), and caches of this test's own:
  # a host GOMODCACHE, GOCACHE, GOPATH, GOPROXY, GOFLAGS, GOWORK or go env file, and a go.mod that
  # asks for another toolchain, reach nothing. GOWORK is reset to finding the go.work above the
  # working directory, which a test may still name itself.
  tmp=${TEST_TMPDIR:?the go tool runs under bazel test, which sets TEST_TMPDIR}/go
  export GOPROXY="file://$LEGION_GO_PROXY" GOSUMDB=off GONOSUMDB='' GONOPROXY='' GOPRIVATE='' \
    GOINSECURE='' GOENV=off GOWORK='' GOTOOLCHAIN=local GOFLAGS=-modcacherw \
    GOMODCACHE="$tmp/modcache" GOCACHE="$tmp/cache" GOPATH="$tmp/path"
  mkdir -p "$GOMODCACHE" "$GOCACHE" "$GOPATH"
fi

if [ -n "${LEGION_BUN_CHECKOUT_INSTALL:-}" ]; then
  # The checkout this test reads: runfiles link its files, .bazelversion among them. The same
  # publisher a workflow step runs as `bazel run //bazel/tools:publish_bun_checkout` publishes
  # missing members and verifies an existing install before the test runs. Where this test may not
  # write beside the checkout, as in linux-sandbox, which mounts it read-only unless it lies under
  # the client's TMPDIR, it verifies alone: its lock writes nothing, and a missing member is
  # refused, naming that command.
  pins=$(readlink -e "$runfiles/_main/.bazelversion") || { echo "with-tools.sh: no .bazelversion runfile; the target holds //:bazel_pins" >&2; exit 2; }
  root=$(dirname "$pins")
  bash "${LEGION_BUN_CHECKOUT_TOOL:?bun_checkout names its publisher in LEGION_BUN_CHECKOUT_TOOL}" \
    publish "$LEGION_BUN_CHECKOUT_INSTALL" "$root"
fi

# exec keeps this process's environment (XML_OUTPUT_FILE, the test.log on standard output and
# --test_env's variables) and its working directory, so the wrapped test runs as Bazel would run it.
wrapped=$(resolve "${LEGION_WRAPPED_TEST:?with_tools_test names the wrapped test in LEGION_WRAPPED_TEST}")
exec "$wrapped" "$@"

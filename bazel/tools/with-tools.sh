#!/usr/bin/env bash
# The program of a with_tools_test (bazel/tools/defs.bzl): resolve tool_attributes' runfiles, load
# a requires-docker test's images, then replace this process with the wrapped test,
# LEGION_WRAPPED_TEST, run with this target's args.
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
  # missing members and verifies an existing install before the test runs.
  pins=$(readlink -e "$runfiles/_main/.bazelversion") || { echo "with-tools.sh: no .bazelversion runfile; the target holds //:bazel_pins" >&2; exit 2; }
  root=$(dirname "$pins")
  bash "${LEGION_BUN_CHECKOUT_TOOL:?bun_checkout names its publisher in LEGION_BUN_CHECKOUT_TOOL}" \
    publish "$LEGION_BUN_CHECKOUT_INSTALL" "$root"
fi

if [ -n "${LEGION_TEST_IMAGES:-}" ]; then
  # A requires-docker test (bazel/sh/defs.bzl): CI's runner gives it a Docker of its own, which
  # cannot pull, and a cgroup whose only route out is loopback
  # (.github/actions/setup-bazel/test-docker.sh). In CI a test with neither fails here rather than
  # reach the job's own Docker or the internet. The test joins that cgroup before it runs, so the
  # containers it starts, and every process it starts, are in it too.
  if [ -n "${LEGION_TEST_DOCKER_HOST:-}" ]; then
    export DOCKER_HOST=$LEGION_TEST_DOCKER_HOST
    procs="/sys/fs/cgroup${LEGION_TEST_NET_CGROUP:?the setup of the test Docker names the closed cgroup in LEGION_TEST_NET_CGROUP}/cgroup.procs"
    if ! echo $$ > "$procs"; then
      echo "with-tools.sh: this test could not join $procs, so its network is not closed" >&2
      exit 2
    fi
  elif [ "${CI:-}" = true ]; then
    echo "with-tools.sh: a requires-docker test in CI runs on the test Docker setup-bazel starts, and this job names none (LEGION_TEST_DOCKER_HOST)" >&2
    exit 2
  fi
  export RUNFILES_DIR=$runfiles
  for image in $LEGION_TEST_IMAGES; do
    "$(resolve "$image")" >&2
  done
fi

# exec keeps this process's environment (XML_OUTPUT_FILE, the test.log on standard output and
# --test_env's variables) and its working directory, so the wrapped test runs as Bazel would run it.
wrapped=$(resolve "${LEGION_WRAPPED_TEST:?with_tools_test names the wrapped test in LEGION_WRAPPED_TEST}")
exec "$wrapped" "$@"

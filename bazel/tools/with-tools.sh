#!/usr/bin/env bash
# The program of a with_tools_test (bazel/tools/defs.bzl): resolve tool_attributes' runfiles, load
# a requires-docker test's images, then replace this process with the wrapped test,
# LEGION_WRAPPED_TEST, run with this target's args; under LEGION_RACE_MEMORY, a target's memory
# cap (race_memory_limit_kb), replace it with race_memory.py running the wrapped test.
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

if [ "${LEGION_SOURCE_TREE:-}" = tracked ]; then
  # The source_tree_tracked tool: //:tracked_tree, every file of the tree made a git repository of
  # the paths the checkout tracks by one action (bazel/tracked_tree.bzl), which the test reads in
  # place, read-only, as LEGION_TEST_CHECKOUT. tracked-tree.sh check fails here, before the test,
  # where the tree as the test sees it holds a link (git grep reads none) or lacks a tracked file.
  # A sandbox can stage the tree as a directory of links, one to each of its files, which git grep
  # would pass over: the tree is the directory that holds the file its index links to.
  index=$(readlink -f "${LEGION_TRACKED_TREE:?source_tree_tracked names the tree in LEGION_TRACKED_TREE}/.git/index")
  tree=${index%/.git/index}
  bash "${LEGION_TRACKED_TREE_TOOL:?source_tree_tracked names its program in LEGION_TRACKED_TREE_TOOL}" check "$tree"
  # The tree is an output, which need not be owned by the user the test runs as.
  export LEGION_TEST_CHECKOUT=$tree GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=safe.directory GIT_CONFIG_VALUE_0=$tree
elif [ -n "${LEGION_SOURCE_TREE:-}" ]; then
  # The source_tree tool: the files this target declares, copied out of the runfiles' main tree as
  # real files (links dereferenced, as bazel/sh/harness.sh copies a harness's tree), the tree a go
  # command builds, lists or vets in place of the live checkout. testcheckout.Find and
  # bazel/sh/checkout.sh read LEGION_TEST_CHECKOUT; a copy of the test binary the test starts
  # inherits it. A file the target does not declare is not in the tree.
  tree=${TEST_TMPDIR:?the source tree is copied under bazel test, which sets TEST_TMPDIR}/checkout
  mkdir -p "$tree"
  cp -RL "$runfiles/_main/." "$tree/"
  export LEGION_TEST_CHECKOUT=$tree
  if [ "$LEGION_SOURCE_TREE" = git ]; then
    # The source_tree_git tool: the same tree as a git repository of one commit, made with a fixed
    # author, committer and date, so its id is a function of the declared files alone. A test that
    # stamps a build with `git rev-parse HEAD` of the checkout, or reads its status, reads this
    # commit; the history a test of other commits needs is not in it. node_modules, which
    # bun_checkout publishes below, is excluded.
    (
      cd "$tree"
      export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_AUTHOR_NAME=source-tree \
        GIT_AUTHOR_EMAIL=source-tree@example.invalid GIT_COMMITTER_NAME=source-tree \
        GIT_COMMITTER_EMAIL=source-tree@example.invalid GIT_AUTHOR_DATE='2000-01-01T00:00:00Z' \
        GIT_COMMITTER_DATE='2000-01-01T00:00:00Z'
      git init -q -b main .
      mkdir -p .git/info
      printf 'node_modules/\n' >> .git/info/exclude
      git add -A
      git commit -q --no-verify -m 'the declared files'
    ) || { echo "with-tools.sh: could not make the source tree a git repository" >&2; exit 2; }
  fi
fi

if [ -n "${LEGION_BUN_CHECKOUT_INSTALL:-}" ]; then
  # The checkout this test reads: the source tree above where the target names source_tree, else
  # the one its runfiles link to (.bazelversion among them). The same publisher a workflow step
  # runs as `bazel run //bazel/tools:publish_bun_checkout` publishes missing members and verifies
  # an existing install before the test runs.
  if [ -n "${LEGION_TEST_CHECKOUT:-}" ]; then
    root=$LEGION_TEST_CHECKOUT
  else
    pins=$(readlink -e "$runfiles/_main/.bazelversion") || { echo "with-tools.sh: no .bazelversion runfile; the target holds //:bazel_pins" >&2; exit 2; }
    root=$(dirname "$pins")
  fi
  bash "${LEGION_BUN_CHECKOUT_TOOL:?bun_checkout names its publisher in LEGION_BUN_CHECKOUT_TOOL}" \
    publish "$LEGION_BUN_CHECKOUT_INSTALL" "$root"
fi

if [ -n "${LEGION_TEST_IMAGES:-}" ]; then
  # A requires-docker test (bazel/sh/defs.bzl): CI's runner gives it a Docker of its own, which
  # cannot pull, and a cgroup whose network the runner closes but to that Docker's containers and,
  # on loopback, the TCP ports of the local port range, where Docker publishes them
  # (.github/actions/setup-bazel/test-docker.sh says what else listens there). In CI a test with
  # neither fails here rather than reach the job's own Docker or the internet. The test
  # joins that cgroup before it loads its images and runs, so every process it starts is in it
  # too; the containers it starts are the daemon's, which that script's rules close.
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
if [ -n "${LEGION_RACE_MEMORY:-}" ]; then
  # The runfile resolves into the checkout's bazel/tools, which no target declares and which python3
  # would put first on sys.path. -I drops the script's directory, the user site and python3's
  # reading of PYTHON* variables, and -S the site directories, so the sampler imports only the
  # standard library; the test it runs still gets this whole environment.
  exec python3 -I -S -B "$(resolve "$LEGION_RACE_MEMORY")" "$wrapped" "$@"
fi
exec "$wrapped" "$@"

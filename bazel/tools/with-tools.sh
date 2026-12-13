#!/usr/bin/env bash
# The program of with_tools_test: resolve declared tools and replace this process with the
# executable named by LEGION_WRAPPED_TEST, with this target's arguments.
set -euo pipefail

runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-}}
resolve() {
  if [ -z "$runfiles" ] || [ ! -e "$runfiles/$1" ]; then
    echo "with-tools.sh: no runfile $1 under ${runfiles:-an unset runfiles directory}" >&2
    exit 2
  fi
  printf '%s/%s' "$runfiles" "$1"
}

declared_go=false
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
      declared_go=true
    fi
  done
  export PATH="$first$PATH"
fi
for variable in ${LEGION_TOOL_FILES:-}; do
  file=$(resolve "${!variable}")
  export "$variable=$file"
done
go_workspace_proxy=
for variable in ${LEGION_TOOL_DIRS:-}; do
  file=$(resolve "${!variable}")
  export "$variable=${file%/*}"
  if [ "$variable" = LEGION_GO_WORKSPACE_PROXY ]; then
    go_workspace_proxy=${file%/*}
  fi
done
if [ -n "${LEGION_OMP_RELEASES:-}" ]; then
  SKILL_SCENARIOS_OMP_RELEASES=$(python3 -c \
    'from pathlib import Path; import sys; print(Path(sys.argv[1]).absolute().as_uri())' "$LEGION_OMP_RELEASES")
  export SKILL_SCENARIOS_OMP_RELEASES
fi
if [ -n "${LEGION_CHECKOUT_STATE_TOOL:-}" ]; then
  root=$(dirname "$(readlink -f "$runfiles/_main/.bazelrc")")
  "$LEGION_CHECKOUT_STATE_TOOL" checkout --root "$root" --verify
fi

if [ -n "$go_workspace_proxy" ]; then
  [ "$declared_go" = true ] || { echo "with-tools.sh: go_workspace requires the declared Go SDK" >&2; exit 2; }
  [ -n "${TEST_TMPDIR:-}" ] || { echo "with-tools.sh: go_workspace requires TEST_TMPDIR" >&2; exit 2; }
  if [ "${LEGION_STALL_DIAGNOSTIC:-false}" = true ] && [ "${TEST_TARGET:-}" = '//packages/envoy-client:bun_test_comment_mention' ]; then
    export LEGION_STALL_OUTER_GOCACHE="${GOCACHE:-}" LEGION_STALL_OUTER_GOMODCACHE="${GOMODCACHE:-}"
    export LEGION_STALL_CACHE_BRANCH=retained
  fi
  # Never reuse an ambient module cache. Each invocation populates its writable
  # cache solely from declared protocol runfiles, outside any real checkout.
  go_state=$(mktemp -d "$TEST_TMPDIR/go-workspace.XXXXXX")
  export GOMODCACHE="$go_state/modcache" GOPATH="$go_state/gopath"
  export GO111MODULE=on GOENV=off GOTOOLCHAIN=local GOSUMDB=off
  export GOPRIVATE='' GONOPROXY='' GONOSUMDB=''
  export GOPROXY="file://$go_workspace_proxy"
  # Search from the command's own directory. A worktree/overlay command must
  # load its own workspace, not the checkout used to materialize this proxy.
  export GOWORK=
  # An existing writable action cache is derived state, not module authority.
  if [ -z "${GOCACHE:-}" ] || [ ! -d "$GOCACHE" ] || [ ! -w "$GOCACHE" ]; then
    export GOCACHE="$go_state/buildcache"
    if [ "${LEGION_STALL_DIAGNOSTIC:-false}" = true ] && [ "${TEST_TARGET:-}" = '//packages/envoy-client:bun_test_comment_mention' ]; then
      export LEGION_STALL_CACHE_BRANCH=private_fallback
    fi
  fi
fi

if [ -n "${LEGION_BUN_CHECKOUT_INSTALL:-}" ]; then
  # The checkout this test reads: runfiles link its files, .bazelrc among them. The same
  # publisher a workflow step runs as `bazel run //bazel/tools:publish_bun_checkout` publishes
  # missing members and verifies an existing install before the test runs.
  root=$(dirname "$(readlink -f "$runfiles/_main/.bazelrc")")
  bash "${LEGION_BUN_CHECKOUT_TOOL:?bun_checkout names its publisher in LEGION_BUN_CHECKOUT_TOOL}" \
    publish "$LEGION_BUN_CHECKOUT_INSTALL" "$root"
fi

# exec preserves XML_OUTPUT_FILE, standard output and the working directory.
wrapped=$(resolve "${LEGION_WRAPPED_TEST:?with_tools_test names the wrapped test in LEGION_WRAPPED_TEST}")
unset LEGION_WRAPPED_TEST
exec "$wrapped" "$@"

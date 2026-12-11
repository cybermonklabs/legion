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

if [ -n "$go_workspace_proxy" ]; then
  [ "$declared_go" = true ] || { echo "with-tools.sh: go_workspace requires the declared Go SDK" >&2; exit 2; }
  [ -n "${TEST_TMPDIR:-}" ] || { echo "with-tools.sh: go_workspace requires TEST_TMPDIR" >&2; exit 2; }
  # Never reuse an ambient module cache. Each invocation populates its writable
  # cache solely from declared protocol runfiles, outside any real checkout.
  go_state=$(mktemp -d "$TEST_TMPDIR/go-workspace.XXXXXX")
  export GOMODCACHE="$go_state/modcache" GOPATH="$go_state/gopath"
  export GO111MODULE=on GOENV=off GOTOOLCHAIN=local GOSUMDB=off
  export GOPRIVATE= GONOPROXY= GONOSUMDB=
  export GOPROXY="file://$go_workspace_proxy"
  # Search from the command's own directory. A worktree/overlay command must
  # load its own workspace, not the checkout used to materialize this proxy.
  export GOWORK=
  # An existing writable action cache is derived state, not module authority.
  if [ -z "${GOCACHE:-}" ] || [ ! -d "$GOCACHE" ] || [ ! -w "$GOCACHE" ]; then
    export GOCACHE="$go_state/buildcache"
  fi
fi

if [ -n "${LEGION_BUN_CHECKOUT_INSTALL:-}" ]; then
  root=$(dirname "$(readlink -f "$runfiles/_main/.bazelrc")")
  deps=$(dirname "$(readlink -f "$LEGION_BUN_CHECKOUT_INSTALL")")
  mapfile -t members < "$deps/members.txt"
  # Serialize publication and verification, never overwrite an existing install.
  # Keep generated paths outside the checkout so source walks cannot read them.
  lock=$(printf '%s' "$root" | sha256sum)
  exec 9>"$root/../.bun-checkout-${lock%% *}.lock"
  flock 9
  while IFS= read -r workspace; do
    [ -n "$workspace" ] || continue
    expected=false
    for member in "${members[@]}"; do
      [ "$member" != "$workspace/node_modules" ] || expected=true
    done
    if [ "$expected" = false ] &&
      { [ -e "$root/$workspace/node_modules" ] || [ -L "$root/$workspace/node_modules" ]; }; then
      echo "with-tools.sh: undeclared dependency install at $root/$workspace/node_modules; refusing to run and leaving it untouched" >&2
      exit 2
    fi
  done < "$deps/workspaces.txt"
  missing=false
  had_existing=false
  for member in "${members[@]}"; do
    if [ ! -e "$root/$member" ] && [ ! -L "$root/$member" ]; then
      missing=true
    else
      had_existing=true
    fi
  done
  if [ "$missing" = true ]; then
    staged=$(mktemp -d "$root/../.bun-checkout.XXXXXX")
    trap 'rm -rf -- "$staged"' EXIT
    LC_ALL=C TAR_OPTIONS= tar -xpf "$LEGION_BUN_CHECKOUT_INSTALL" -C "$staged"
    for member in "${members[@]}"; do
      if [ ! -e "$root/$member" ] && [ ! -L "$root/$member" ]; then
        mv -T -- "$staged/$member" "$root/$member"
      fi
    done
    rm -rf -- "$staged"
    trap - EXIT
  fi
  if [ "$had_existing" = true ]; then
    # A marker cannot prove an existing install's contents. Re-archive all declared
    # trees with the repository rule's canonical metadata, including extra entries,
    # symlinks, modes and file bytes. A stale or modified install is never executed.
    actual=$(LC_ALL=C TAR_OPTIONS= tar --sort=name --format=gnu --mtime=@0 --owner=0 --group=0 --numeric-owner \
      -cf - -C "$root" -- "${members[@]}" | sha256sum)
    read -r expected < "$deps/install.sha256"
    if [ "${actual%% *}" != "$expected" ]; then
      echo "with-tools.sh: checkout node_modules differ from the declared Bun install; refusing to run and leaving existing files untouched. Use a clean checkout or move your install aside." >&2
      exit 2
    fi
  fi
  exec 9>&-
fi

exec "$@"

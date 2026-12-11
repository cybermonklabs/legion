#!/usr/bin/env bash
# The declared Bun install, @bun_checkout: the one form of its archive, and its one publisher.
#
#   bun-checkout.sh archive DIR OUT MEMBER...
#     Writes the trees MEMBER... of DIR to OUT ("-" for stdout) in the canonical form. The
#     repository rule (repositories.bzl) makes install.tar with it, and publish verifies an
#     existing install with it, so the two cannot drift.
#
#   bun-checkout.sh publish INSTALL [ROOT]
#     Publishes @bun_checkout's INSTALL (its install.tar, beside members.txt, workspaces.txt and
#     install.sha256) into the checkout ROOT. ROOT defaults to the checkout `bazel run` was called
#     from, and INSTALL may be a runfiles path, so a workflow step publishes with
#       bazel run //bazel/tools:publish_bun_checkout
#     and with-tools.sh calls the same function before it runs a test that declares bun_checkout.
#     Under one lock per checkout it refuses a workspace node_modules that no member declares,
#     moves into place only the members that are missing (it never replaces one), and, where any
#     member was already there, re-archives every member in the canonical form and refuses a
#     digest other than install.sha256. It exits 2 on a refusal and changes nothing it refuses.
set -euo pipefail

archive() {
  local dir=$1 out=$2
  shift 2
  LC_ALL=C TAR_OPTIONS= tar --sort=name --format=gnu --mtime=@0 --owner=0 --group=0 --numeric-owner \
    -cf "$out" -C "$dir" -- "$@"
}

refuse() {
  echo "bun-checkout.sh: $*" >&2
  exit 2
}

publish() {
  local install=$1 root=${2:-${BUILD_WORKSPACE_DIRECTORY:-}}
  [ -n "$root" ] || refuse "publish needs ROOT, or a checkout that bazel run names in BUILD_WORKSPACE_DIRECTORY"
  if [ ! -e "$install" ]; then
    local runfiles=${RUNFILES_DIR:-}
    if [ -z "$runfiles" ]; then
      if [ -d "$0.runfiles" ]; then runfiles=$0.runfiles; else runfiles=$PWD/..; fi
    fi
    install=$runfiles/$install
  fi
  [ -f "$install" ] || refuse "no install archive at $install"
  root=$(cd "$root" && pwd -P)
  local deps
  deps=$(dirname "$(readlink -f "$install")")
  local members=()
  mapfile -t members < "$deps/members.txt"

  # Serialize publication and verification per checkout. The lock and the staging directory sit
  # beside the checkout, so no walk of its sources reads them.
  local lock
  lock=$(printf '%s' "$root" | sha256sum)
  exec 9>"$root/../.bun-checkout-${lock%% *}.lock"
  flock 9

  local workspace member expected
  while IFS= read -r workspace; do
    [ -n "$workspace" ] || continue
    expected=false
    for member in "${members[@]}"; do
      [ "$member" != "$workspace/node_modules" ] || expected=true
    done
    if [ "$expected" = false ] &&
      { [ -e "$root/$workspace/node_modules" ] || [ -L "$root/$workspace/node_modules" ]; }; then
      refuse "undeclared dependency install at $root/$workspace/node_modules; refusing to run and leaving it untouched"
    fi
  done < "$deps/workspaces.txt"

  local missing=() existing=false
  for member in "${members[@]}"; do
    if [ ! -e "$root/$member" ] && [ ! -L "$root/$member" ]; then
      missing+=("$member")
    else
      existing=true
    fi
  done
  if [ "${#missing[@]}" -gt 0 ]; then
    local staged
    staged=$(mktemp -d "$root/../.bun-checkout.XXXXXX")
    trap 'rm -rf -- "$staged"' EXIT
    LC_ALL=C TAR_OPTIONS= tar -xpf "$install" -C "$staged"
    for member in "${missing[@]}"; do
      mv -T -- "$staged/$member" "$root/$member"
    done
    rm -rf -- "$staged"
    trap - EXIT
    echo "bun-checkout.sh: published ${#missing[@]} of ${#members[@]} member(s) of the declared Bun install into $root" >&2
  fi
  if [ "$existing" = true ]; then
    # A marker cannot prove an existing install's contents. Re-archive every declared tree in the
    # canonical form, extra entries, links, modes and bytes included; a stale or modified install
    # is never executed.
    local actual digest
    actual=$(archive "$root" - "${members[@]}" | sha256sum)
    read -r digest < "$deps/install.sha256"
    if [ "${actual%% *}" != "$digest" ]; then
      refuse "checkout node_modules differ from the declared Bun install; refusing to run and leaving existing files untouched. Use a clean checkout or move your install aside."
    fi
    echo "bun-checkout.sh: verified the existing install in $root against install.sha256 ${digest:0:12}" >&2
  fi
  exec 9>&-
}

case "${1:-}" in
  archive)
    shift
    [ "$#" -ge 3 ] || refuse "usage: bun-checkout.sh archive DIR OUT MEMBER..."
    archive "$@"
    ;;
  publish)
    shift
    [ "$#" -ge 1 ] && [ "$#" -le 2 ] || refuse "usage: bun-checkout.sh publish INSTALL [ROOT]"
    publish "$@"
    ;;
  *)
    refuse "usage: bun-checkout.sh archive DIR OUT MEMBER... | publish INSTALL [ROOT]"
    ;;
esac

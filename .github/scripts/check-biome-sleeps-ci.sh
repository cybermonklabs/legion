#!/usr/bin/env bash
# The test //.github/scripts:check_biome_sleeps (families/tree_checks.bzl): check-biome-sleeps.sh
# over the files the target declares, in the sandbox, with the list at the change base. Before this
# runs, with-tools.sh has copied those files to LEGION_TEST_CHECKOUT, made them a git repository of
# one commit (the source_tree_git tool) and published the declared Bun install into it (the
# bun_checkout tool), whose Biome and TypeScript the check runs. The list at the change base is the
# repository @biome_sleep_base (bazel/change_base.bzl), whose state file BIOME_SLEEP_BASE_STATE
# names as a runfiles path; this script hands the check its absolute path.
#
# The check runs in a copy of that tree in a directory of its own under /tmp, not in place. Biome
# 2.5.15 force-ignores each path that has a component named .cache, .git, .hg, .netlify, .output,
# .svn, .yarn, .timestamp, .turbo, .vercel or .DS_Store, above the project's root too: its
# is_force_ignored (crates/biome_service/src/projects.rs) matches DEFAULT_SCANNER_IGNORE_ENTRIES
# (crates/biome_configuration/src/lib.rs) against every component of the absolute path. Below
# Bazel's output base, ~/.cache/bazel, its scanner then loads no nested configuration, and Biome
# lints packages/claude-envoy and packages/test-fixtures with the root's, whose plugin override
# leaves them out; the policy's canaries in those two packages fail such a run. Biome reads the
# working directory's real path, so a link from /tmp to the tree does not help. Under linux-sandbox
# /tmp is the action's own; this script removes the copy when it ends.
#
# The copy holds the declared files and the git repository; each node_modules directory of the
# install is a link to the one bun_checkout published, not a copy of its 1.5 GB: Biome runs only
# the plugin and syntax rules here, which read no dependency, and skips node_modules by name, and
# Bun imports TypeScript through the root's link. In the copy, the index then takes every declared
# file, a file a .gitignore matches too: each is a file the checkout tracks, and the policy reads
# `git ls-files` as the tracked files, where source_tree_git's `git add -A` leaves out the ignored
# ones.
set -euo pipefail

fail() {
  echo "check-biome-sleeps-ci.sh: $*" >&2
  exit 2
}
[ -n "${LEGION_TEST_CHECKOUT:-}" ] ||
  fail "LEGION_TEST_CHECKOUT is unset: the script runs as the check_biome_sleeps target, whose tools name source_tree_git"
[ -n "${BIOME_SLEEP_BASE_STATE:-}" ] ||
  fail "BIOME_SLEEP_BASE_STATE must name @biome_sleep_base's state file, as a runfiles path"
state=${TEST_SRCDIR:?the script runs under bazel test, which sets TEST_SRCDIR}/$BIOME_SLEEP_BASE_STATE
[ -f "$state" ] || fail "@biome_sleep_base's state file $state is missing"

tree=$(mktemp -d /tmp/check-biome-sleeps.XXXXXX)
trap 'rm -rf -- "$tree"' EXIT
tar -C "$LEGION_TEST_CHECKOUT" --exclude=node_modules -cf - . | tar -C "$tree" -xf -
while IFS= read -r -d '' modules; do
  link=$tree/${modules#"$LEGION_TEST_CHECKOUT"/}
  mkdir -p "$(dirname "$link")"
  ln -s "$modules" "$link"
done < <(find "$LEGION_TEST_CHECKOUT" -name node_modules -prune -print0)
[ -L "$tree/node_modules" ] || fail "the source tree at $LEGION_TEST_CHECKOUT holds no node_modules: the target's tools name bun_checkout, which publishes the declared Bun install there"
git -C "$tree" add --force --all -- . ':(exclude,glob)**/node_modules' ':(exclude,glob)**/node_modules/**'

BIOME_SLEEP_BASE_STATE=$state "$tree/.github/scripts/check-biome-sleeps.sh"

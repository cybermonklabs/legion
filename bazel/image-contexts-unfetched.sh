#!/usr/bin/env bash
# image-contexts-unfetched.sh: fails when this checkout's Bazel output base holds a context
# repository of the worker image, a repository whose name is worker_<kind>_<name> with a kind of
# packages/daemon/docker/contexts.bzl (base, debs, fetch, src, gomod, npm, bun or pip). Only the
# image leg reads those repositories, through the remote cache's downloader: every whole-graph
# query of the graph checks and the targets job leaves the targets tagged image-inputs out, and the
# shared repository-cache fill analyses none of them (bazel/oci/defs.bzl;
# .github/ci-notes/ci-job-targets.md#the-graph-checks). A context repository in this output base
# means a target that reaches one lacks the tag, or a query of this job loaded a tagged target.
#
# It runs `bazel info output_base` and lists the entries of <output base>/external that are
# directories or symbolic links, each a repository Bazel fetched (a file there is Bazel's marker of
# one, and counts for nothing).
#   - It prints one ::error:: line for each entry whose name is a context repository's, its
#     canonical name ending in +worker_<kind>_<name> or ~worker_<kind>_<name>, and exits 1.
#   - It prints UNKNOWN and exits 1 when the directory is missing or holds no repository at all:
#     an output base that fetched nothing cannot say whether this job would have fetched one.
#   - It names the failure and exits 1 when `bazel info` fails.
#   - Otherwise it prints `image contexts unfetched: <N> repositories in <dir>, none a context's`
#     and exits 0.
#
# Usage: bazel/image-contexts-unfetched.sh. Run it from the checkout whose output base it reads.
# BAZEL names the Bazel command (default: bazel).
set -uo pipefail

bazel=${BAZEL:-bazel}
base=$("$bazel" info output_base) || {
  echo "::error::bazel info output_base failed, so this reading cannot say whether a context repository was fetched"
  exit 1
}
dir=$base/external
context='(^|[+~])worker_(base|debs|fetch|src|gomod|npm|bun|pip)_[a-z0-9_]+$'
count=0 fetched=0
if [ -d "$dir" ]; then
  for entry in "$dir"/* "$dir"/.[!.]*; do
    [ -d "$entry" ] || [ -L "$entry" ] || continue
    count=$((count + 1))
    name=${entry##*/}
    if [[ $name =~ $context ]]; then
      echo "::error::$entry: a context repository was fetched in this output base; a target that reaches it lacks the image-inputs tag, or a query of this job loaded an image-inputs target (bazel/oci/defs.bzl, I5)"
      fetched=$((fetched + 1))
    fi
  done
fi
if [ "$count" -eq 0 ]; then
  echo "UNKNOWN: $dir holds no repository, so this reading cannot say whether a context repository was fetched"
  exit 1
fi
[ "$fetched" -eq 0 ] || exit 1
echo "image contexts unfetched: $count repositories in $dir, none a context's"

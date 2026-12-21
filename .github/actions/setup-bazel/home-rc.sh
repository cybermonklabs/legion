#!/usr/bin/env bash
# Writes the ~/.bazelrc of setup-bazel's job, which every Bazel command of the job reads, and the
# downloader config it names, then prints that config's path. The action runs it once Bazel is
# installed; downloader-config.test.sh runs it into a fixture home and drives the pinned Bazel with
# what it wrote.
#
# No later step's Bazel command passes --nohome_rc or --ignore_all_rc_files, so each reads it: a
# test leg's tests and builds, `bazel run` steps, .github/scripts/ci-targets/targets.py's queries,
# and bazel-diff's `info`, `query` and `mod` in .github/scripts/ci-targets/impacted.sh's worktree
# of the base commit. Its first line holds a repository cache at /tmp/legion-bazel/repository-cache:
# one fixed path outside the runner's work directory, which a `container:` job's steps see as the
# same string as a bare job's, so a container job restores what a fill on a bare runner saved
# (.github/ci-notes/ci-caches.md#why-the-caches-are-at-tmplegion-bazel says why). It also names a
# downloader config, which fetches the rules_jvm_external 6.3 archive from mirror.bazel.build first
# and from its GitHub release URL second.
#
# Usage: HOME=<home> RUNNER_TEMP=<absolute directory> [REPO_CONTENTS=true|name] bash .github/actions/setup-bazel/home-rc.sh
set -euo pipefail

config="${RUNNER_TEMP:?RUNNER_TEMP must name the temporary directory of the job}/bazel-downloader.cfg"
# Bazel resolves a relative --downloader_config against each command's workspace, and
# .github/scripts/ci-targets/impacted.sh hashes the base commit in a worktree of its own.
case "$config" in
  /*) ;;
  *)
    echo "home-rc: RUNNER_TEMP must be an absolute path, not $RUNNER_TEMP" >&2
    exit 1
    ;;
esac

# The rules_jvm_external 6.3 archive from mirror.bazel.build first and from its GitHub release URL
# second; the module's integrity holds the bytes of either. A replacement names no scheme, so Bazel
# gives it the URL's own (UrlRewriter.prefixWithProtocol, Bazel 8.9.0): https for the registry's
# URL, and plain http for the stand-in proxy of downloader-config.test.sh.
# why: .github/ci-notes/ci-caches.md#the-downloader-config
cat > "$config" << 'CFG'
rewrite (github\.com/bazelbuild/rules_jvm_external/releases/download/6\.3/rules_jvm_external-6\.3\.tar\.gz) mirror.bazel.build/$1
rewrite (github\.com/bazelbuild/rules_jvm_external/releases/download/6\.3/rules_jvm_external-6\.3\.tar\.gz) $1
CFG

# `common` applies an option to each command that takes it (Bazel 8), so a query uses both as a
# build does, with or without --config=ci. The repository cache is under /tmp, not $RUNNER_TEMP:
# the runner gives a container job's steps $RUNNER_TEMP as /__w/_temp, and the action's restore
# hashes the cache's path into the entry's version, so a path under it would miss in a container
# every entry a bare fill saved (.github/ci-notes/ci-caches.md#why-the-caches-are-at-tmplegion-bazel).
# With REPO_CONTENTS=true or name (setup-bazel's repo-contents input), a repo contents cache beside
# it holds each fetched repository whose rule calls itself reproducible (gazelle's go_repository and
# its tools among them), so the job links what the fill fetched instead of running gazelle again on
# every Go module. Any other job names an empty path, which turns the cache off, so it stays off
# when Bazel 9 turns it on by default (at <repository cache>/contents). The path under /tmp needs
# Bazel 8.8.0 or later in 8.x, or 9.2.0 or later in 9.x, which mount it into linux-sandbox's private
# /tmp (bazelbuild/bazel#29649). Bazel finds an entry by the rule's attributes and the values of the
# variables the rule declares: gazelle's go_repository_tools declares GOCACHE and GOPATH, reads them
# only under GO_REPOSITORY_USE_HOST_CACHE=1, which no job sets, and export-go-env sets GOCACHE where
# the fill sets none. The two --repo_env lines give the repository rules of every job and of the
# fill one value of each, so a job finds the fill's entry; they reach no action or test.
# Cache lookups can wait in parallel; keep the default local CPU and RAM scheduling budgets.
# why: .github/ci-notes/ci-caches.md#how-many-actions-bazel-runs-at-once
{
  echo "common --repository_cache=/tmp/legion-bazel/repository-cache"
  case ${REPO_CONTENTS:-false} in
    true | name) echo "common --repo_contents_cache=/tmp/legion-bazel/repo-contents" ;;
    *) echo "common --repo_contents_cache=" ;;
  esac
  echo "common --repo_env=GOCACHE="
  echo "common --repo_env=GOPATH="
  echo "common --downloader_config=$config"
  echo "common --jobs=64"
} > "$HOME/.bazelrc"
echo "$config"

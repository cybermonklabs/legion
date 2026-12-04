#!/usr/bin/env bash
# Fails when a download in one of two Go workspaces needs a checksum that neither that
# workspace's go.work.sum nor the go.sum files of the modules it uses hold. The two are the root
# workspace (go.work at the repository root) and the workspace of packages/envoy
# (packages/envoy/go.work). The array `workspaces` below names them.
#
# Why: the worker image's go mod download (the go-modules stage of
# packages/daemon/docker/worker.Dockerfile) died on 2026-11-24 after 864 s on
# `stream error INTERNAL_ERROR` asking sum.golang.org for two modules (job 138667218057).
# A workspace download asks the checksum database only for a hash no committed file holds.
# With every hash committed, the download needs only the module proxy.
# packages/envoy has a workspace of its own (.github/ci-notes/ci.md, "The envoy module's own
# workspace"). So every go command run there in workspace mode reads packages/envoy/go.work.sum:
# CI's envoy jobs, the release builds of envoy-listener and agent-secrets, and the issue pods'
# checks among them.
# A hash no committed file holds sends each of those commands that needs it to sum.golang.org.
# Go then writes the hash into packages/envoy/go.work.sum.
# This check does not cover downloads that read neither go.work.sum: go install pkg@version
# outside a module (the go-licenses install in scripts/go-third-party-notices.sh, whose database
# request failed the listener image's job 138687314598), module-mode downloads such as the listener
# image's go mod download and the GOWORK=off builds that .github/scripts/build-envoy-command.sh
# runs in packages/envoy for the architecture-check and spec-check actions, or packages/envoy/infra
# with its own go.work.
#
# Each workspace is checked in a copy of its own. A workspace that fails does not stop the check
# of the next one, so one run names every missing hash. The check exits 1 if either fails.
#
# Resolve each workspace's pinned toolchain once with go env GOROOT under its go.work. An older
# Go can switch here and verify the toolchain against the checksum database, as a build does.
# Every later command for that workspace uses that toolchain's Go with GOTOOLCHAIN=local.
#
# Copy the workspace's go.work and go.work.sum, and each used module's go.mod and go.sum, at the
# same paths relative to the repository root, so local replacements still resolve. A use path
# must stay inside its workspace. Run go mod download all in the copy with GOSUMDB=off, so the
# module download asks the checksum database for nothing. That download retries through
# .github/scripts/ci-retry.sh at 180 s an attempt, the bound .github/ci-budgets.md's Retries note
# gives a go mod download. Go writes any missing content hashes and the go.mod hashes of versions
# it reads, even ones it does not select. Compare the workspace's go.work.sum in the checkout and
# the copy: it is the only checksum file a workspace download writes. Unverified hashes stay in
# the copy, even if a kill prevents its cleanup.
set -euo pipefail
# shellcheck source=.github/scripts/ci-retry.sh
source "$(dirname "$0")/ci-retry.sh"

cd "$(dirname "${BASH_SOURCE[0]}")/../.."

# The workspaces this check covers, each named by the directory that holds its go.work.
workspaces=(. packages/envoy)

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT

# copy_inputs and compare_workspace_sum read the locals of check_workspace, which calls them:
# base, work, sum, name, at, tmp and copy.
copy_inputs() {
  local use dir
  jq -j '.Use[]? | .DiskPath + "\u0000"' "$tmp/work.json" > "$tmp/uses" || return
  cp -- "$work" "$copy/$work" || return
  if [[ -e "$sum" ]]; then
    cp -- "$sum" "$copy/$sum" || return
  fi
  while IFS= read -r -d '' use; do
    if [[ "$use" = /* || "/$use/" = */../* ]]; then
      printf '::error file=%s::use path must stay inside %s: %s\n' "$work" "$name" "$use" >&2
      return 1
    fi
    dir=$base${use#./}
    mkdir -p -- "$copy/$dir" && cp -- "./$dir/go.mod" "$copy/$dir/go.mod" || return
    if [[ -e "$dir/go.sum" ]]; then
      cp -- "./$dir/go.sum" "$copy/$dir/go.sum" || return
    fi
  done < "$tmp/uses"
}

compare_workspace_sum() {
  if [[ -e "$sum" && -e "$copy/$sum" ]]; then
    if cmp -s -- "$sum" "$copy/$sum"; then
      return 0
    elif [[ $? -ne 1 ]]; then
      printf '::error file=%s::Could not compare %s in the checkout and in the copy of %s.\n' "$sum" "$sum" "$name" >&2
      return 1
    fi
  elif [[ ! -e "$sum" && ! -e "$copy/$sum" ]]; then
    return 0
  fi

  if [[ -e "$sum" ]]; then
    LC_ALL=C sort -- "$sum"
  fi > "$tmp/before" || return
  if [[ -e "$copy/$sum" ]]; then
    LC_ALL=C sort -- "$copy/$sum"
  fi > "$tmp/after" || return
  LC_ALL=C comm -13 "$tmp/before" "$tmp/after" > "$tmp/added" || return
  if [[ -s "$tmp/added" ]]; then
    local count
    count=$(wc -l < "$tmp/added") || return
    printf '::error file=%s::no committed file holds %d of the checksums a download in %s needs, so that download asks sum.golang.org for each of them and fails when that request fails. Run `go mod download all` %s with the checksum database on, and commit what it writes. The lines:\n' "$sum" "$count" "$name" "$at" >&2
    printf '%s:\n' "$sum" >&2
    sed 's/^/  /' "$tmp/added" >&2
  else
    printf '::error file=%s::Go rewrote %s in the copy of %s without adding a checksum line. Run `go mod download all` %s with the checksum database on, and commit what it writes.\n' "$sum" "$sum" "$name" "$at" >&2
  fi
  return 1
}

# check_workspace <dir>: check the workspace whose go.work is in <dir>, in a copy of its own.
# The caller tests its status, so errexit is off in here and every step returns its own failure.
check_workspace() {
  local base name at work sum tmp copy goroot
  if [[ "$1" = . ]]; then
    base='' name='the root workspace' at='at the repository root'
  else
    base="$1/" name="the workspace of $1" at="in $1"
  fi
  work="${base}go.work" sum="${base}go.work.sum"
  tmp=$(mktemp -d "$scratch/workspace.XXXXXX") || return
  copy="$tmp/workspace"
  mkdir -p -- "$copy/$base" || return

  {
    goroot=$(GOWORK="$PWD/$work" go env GOROOT) &&
      GOTOOLCHAIN=local "$goroot/bin/go" work edit -json "$work" > "$tmp/work.json" &&
      copy_inputs &&
      (cd "$copy/$base" && GOWORK="$copy/$work" GOSUMDB=off GOTOOLCHAIN=local \
        retry_fetch "the modules of $name, in a copy" 180 -- "$goroot/bin/go" mod download all >&2)
  } 2> "$tmp/check.err" || {
    printf '::error file=%s::Could not download %s in a copy, so this check says nothing about the checksums committed in %s:\n' "$sum" "$name" "$sum" >&2
    cat -- "$tmp/check.err" >&2
    return 1
  }

  compare_workspace_sum || return
  printf 'no checksum is missing: go mod download all in a copy of %s added nothing to %s\n' "$name" "$sum"
}

failed=0
for workspace in "${workspaces[@]}"; do
  check_workspace "$workspace" || failed=1
done
exit "$failed"

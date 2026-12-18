#!/usr/bin/env bash
# Fails when a download in the root Go workspace needs a checksum that neither go.work.sum
# nor the go.sum files of the modules it uses hold, when the go.mod of a module go.work uses
# does not hold the versions the workspace resolves, and when a used module that commits a go.sum
# is not tidy with no workspace: go mod tidy would change its go.mod or go.sum.
#
# Why the checksums: the worker image's go mod download (the go-modules stage of
# packages/daemon/docker/worker.Dockerfile) once died after 864 s on `stream error INTERNAL_ERROR`
# asking sum.golang.org for two modules.
# A workspace download asks the checksum database only for a hash no committed file holds.
# With every hash committed, the download needs only the module proxy.
# This part does not cover downloads that do not read the root go.work.sum: a tool's build from its
# own module outside the workspace (each module under tools/pinned, such as the one
# scripts/go-third-party-notices.sh builds go-licenses from, whose go.sum holds every checksum that
# build reads), or module-mode downloads such as the listener image's go mod
# download, the GOWORK=off builds that .github/scripts/build-envoy-command.sh runs in
# packages/envoy for the architecture-check and spec-check actions, the heldport wrapper
# image's build of packages/envoy/infra, and the listener image's envoy-infra build, in a workspace
# of packages/envoy/infra and packages/envoy alone that holds no go.work.sum (`go work init . ..` in
# packages/envoy/docker/Dockerfile).
#
# Why each module's go.sum: those module-mode builds read one module's go.mod and go.sum alone,
# and with -mod=readonly a hash missing there, such as a raised version's go.mod hash, fails them
# with "missing go.sum entry". A workspace download also reads go.work.sum and the other modules'
# go.sum files, so the part above does not see that hash missing. So in each used module that
# commits a go.sum, go mod tidy -diff runs with no workspace (GOWORK=off) in the copy, and any
# change it would make fails the check, with the diff.
#
# Why the go.mod files: Bazel builds and tests every Go target at the one resolution of the root
# workspace (MODULE.bazel's go_deps reads go.work), but the builds that ship resolve from one
# module's go.mod, or two: the envoy server image (packages/envoy/docker/Dockerfile), whose
# envoy-infra build resolves from the go.mod files of packages/envoy/infra and packages/envoy in a
# workspace of the two alone, the GOWORK=off builds of build-envoy-command.sh, the heldport wrapper
# image's build of packages/envoy/infra, and the worker image's go-modules stage, which drops
# packages/envoy/infra from its go.work. A
# `go get` in one module raises that module's go.mod alone, and a new import can take
# a package from a module that only another module's go.mod requires: Bazel would then test
# versions that no shipped build links. go work sync writes into each module's go.mod the version
# the workspace selects of every module that provides that module a package, so it changes no
# go.mod while each holds the workspace's resolution.
#
# Resolve the pinned toolchain once with go env GOROOT. An older Go can switch here and verify
# the toolchain against the checksum database, as a build does. Every later command uses that
# toolchain's Go with GOTOOLCHAIN=local.
#
# Copy go.work, go.work.sum, and each used module's go.mod and go.sum at the same relative paths
# so local replacements still resolve, and link every other file of each used module into the
# copy (cp -s): go work sync reads a module's packages to learn which modules provide them, and
# with no source it would change nothing. Run go mod download all in the copy with GOSUMDB=off,
# so the module download asks the checksum database for nothing. Go writes any missing content
# hashes and the go.mod hashes of versions it reads, even ones it does not select. Compare
# go.work.sum in the checkout and the copy: it is the only checksum file a workspace download
# writes. Then run go work sync in the copy, with GOSUMDB=off since it writes the go.sum of each
# module whose go.mod it changes. It loads each module's own graph, with no workspace, which can
# name versions the workspace's graph never reaches, so it fetches the go.mod of those from the
# same proxy. It runs with a build cache of its own in the scratch directory: it reads each
# package through Go's module index, which it writes to the build cache, and where that write
# fails (a read-only GOCACHE, as Bazel's sandbox mounts the caller's) the package does not load,
# no error is printed, and the sync changes nothing. Compare each used module's go.mod in the
# checkout and the copy. Unverified hashes and synced files stay in the copy, even if a kill
# prevents its cleanup.
# Before go work sync, go mod tidy -diff runs in each used module of the copy that holds a go.sum,
# with GOWORK=off and the sync's build cache, for the same reason.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
copy="$scratch/workspace"
mkdir -- "$copy"

# The used modules' directories, relative to the repository's root, as go.work names them.
uses=()

copy_inputs() {
  local dir other
  jq -j '.Use[]? | .DiskPath + "\u0000"' "$scratch/work.json" > "$scratch/uses" || return
  while IFS= read -r -d '' dir; do
    if [[ "$dir" = /* || "/$dir/" = */../* ]]; then
      printf '::error file=go.work::use path must stay inside the root workspace: %s\n' "$dir" >&2
      return 1
    fi
    uses+=("${dir#./}")
  done < "$scratch/uses"
  cp -- go.work "$copy/go.work" || return
  if [[ -e go.work.sum ]]; then
    cp -- go.work.sum "$copy/go.work.sum" || return
  fi
  # Link first, then copy: a module inside another used module (packages/envoy/infra) is linked
  # with that module, and the go.mod and go.sum of each used module, the files Go writes, then
  # replace their links with copies, so no write reaches the checkout.
  for dir in "${uses[@]}"; do
    for other in "${uses[@]}"; do
      if [[ "$other" != "$dir" && ("$other" = . || "$dir" = "$other"/*) ]]; then
        continue 2
      fi
    done
    mkdir -p -- "$copy/$dir" && cp -RsT -- "$PWD/$dir" "$copy/$dir" || return
  done
  for dir in "${uses[@]}"; do
    cp --remove-destination -- "./$dir/go.mod" "$copy/$dir/go.mod" || return
    if [[ -e "$dir/go.sum" ]]; then
      cp --remove-destination -- "./$dir/go.sum" "$copy/$dir/go.sum" || return
    fi
  done
}

{
  goroot=$(GOWORK="$PWD/go.work" go env GOROOT) &&
    GOTOOLCHAIN=local "$goroot/bin/go" work edit -json go.work > "$scratch/work.json" &&
    copy_inputs &&
    (cd "$copy" && GOWORK="$copy/go.work" GOSUMDB=off GOTOOLCHAIN=local "$goroot/bin/go" mod download all >&2)
} 2> "$scratch/check.err" || {
  echo '::error::Could not download the root workspace in a copy, so this check says nothing about the committed checksums:' >&2
  cat -- "$scratch/check.err" >&2
  exit 1
}

compare_workspace_sum() {
  if [[ -e go.work.sum && -e "$copy/go.work.sum" ]]; then
    if cmp -s -- go.work.sum "$copy/go.work.sum"; then
      return 0
    elif [[ $? -ne 1 ]]; then
      echo '::error file=go.work.sum::Could not compare the checksum files.' >&2
      return 1
    fi
  elif [[ ! -e go.work.sum && ! -e "$copy/go.work.sum" ]]; then
    return 0
  fi

  if [[ -e go.work.sum ]]; then
    LC_ALL=C sort -- go.work.sum
  fi > "$scratch/before"
  if [[ -e "$copy/go.work.sum" ]]; then
    LC_ALL=C sort -- "$copy/go.work.sum"
  fi > "$scratch/after"
  LC_ALL=C comm -13 "$scratch/before" "$scratch/after" > "$scratch/added"
  if [[ -s "$scratch/added" ]]; then
    local count
    count=$(wc -l < "$scratch/added")
    printf '::error file=go.work.sum::no committed file holds %d of the checksums a download in the root workspace needs, so that download asks sum.golang.org for each of them and fails when that request fails. Run `go mod download all` at the repository root with the checksum database on, and commit what it writes. The lines:\n' "$count" >&2
    printf 'go.work.sum:\n' >&2
    sed 's/^/  /' "$scratch/added" >&2
  else
    echo '::error file=go.work.sum::Go rewrote go.work.sum in the copy without adding a checksum line. Run `go mod download all` at the repository root with the checksum database on, and commit what it writes.' >&2
  fi
  return 1
}

# compare_module_files: name each used module's go.mod that go work sync changed in the copy,
# with the diff.
compare_module_files() {
  local dir result=0
  for dir in "${uses[@]}"; do
    cmp -s -- "$dir/go.mod" "$copy/$dir/go.mod" && continue
    if [[ $? -ne 1 ]]; then
      printf '::error file=%s/go.mod::Could not compare the go.mod with its copy.\n' "$dir" >&2
      result=1
      continue
    fi
    printf '::error file=%s/go.mod::go work sync in a copy of the root workspace changed this go.mod, so it does not hold the versions the workspace resolves. Bazel tests the module at those versions, and a build of it with no workspace (an image, a GOWORK=off build) links the versions this go.mod names. Run `go work sync` at the repository root and commit what it writes. The diff:\n' "$dir" >&2
    diff -u --label "$dir/go.mod (committed)" --label "$dir/go.mod (after go work sync)" \
      -- "$dir/go.mod" "$copy/$dir/go.mod" | sed 's/^/  /' >&2 || true
    result=1
  done
  return "$result"
}

# compare_module_sums: in each used module that commits a go.sum, run go mod tidy -diff with no
# workspace in the copy, and name each module it would change, with the diff. It counts those
# modules in tidied.
tidied=0
compare_module_sums() {
  local dir result=0 code
  for dir in "${uses[@]}"; do
    [[ -e "$dir/go.sum" ]] || continue
    tidied=$((tidied + 1))
    code=0
    (cd "$copy/$dir" && GOWORK=off GOCACHE="$scratch/gocache" GOSUMDB=off GOTOOLCHAIN=local "$goroot/bin/go" mod tidy -diff) \
      > "$scratch/tidy.diff" 2> "$scratch/tidy.err" || code=$?
    if ((code == 0)); then
      continue
    fi
    result=1
    if [[ ! -s "$scratch/tidy.diff" ]]; then
      printf '::error file=%s/go.sum::Could not run go mod tidy -diff with no workspace in the copy, so this check says nothing about this go.sum:\n' "$dir" >&2
      sed 's/^/  /' "$scratch/tidy.err" >&2
      continue
    fi
    printf '::error file=%s/go.sum::go mod tidy with no workspace would change this module'"'"'s go.mod or go.sum, so a build of the module alone (an image, a GOWORK=off build) can fail with "missing go.sum entry". Run `GOWORK=off go mod tidy` in %s and commit what it writes. The diff:\n' "$dir" "$dir" >&2
    sed 's/^/  /' "$scratch/tidy.diff" >&2
  done
  return "$result"
}

status=0
compare_workspace_sum || status=1
compare_module_sums || status=1

if ! (cd "$copy" && GOWORK="$copy/go.work" GOCACHE="$scratch/gocache" GOSUMDB=off GOTOOLCHAIN=local "$goroot/bin/go" work sync) > "$scratch/sync.err" 2>&1; then
  echo '::error::Could not run go work sync in the copy of the root workspace, so this check says nothing about the go.mod files:' >&2
  cat -- "$scratch/sync.err" >&2
  exit 1
fi
compare_module_files || status=1

if ((status != 0)); then
  exit 1
fi
printf 'no checksum is missing: go mod download all in a copy of the root workspace added nothing to go.work.sum\n'
printf 'each go.mod holds the workspace resolution: go work sync in the copy changed no go.mod\n'
if ((tidied == 0)); then
  printf 'no used module commits a go.sum, so no module was tidied with no workspace\n'
else
  printf 'each used module that commits a go.sum, %d of them, is tidy with no workspace: go mod tidy -diff in the copy changed nothing\n' "$tidied"
fi

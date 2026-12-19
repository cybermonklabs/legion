#!/usr/bin/env bash
# The relock workflow's job (.github/workflows/relock.yaml), over every relock entry of this
# directory, <entry>.json (tools/bazelci/cmd/relock-verify/entry.go says what one holds):
#
# 1. relock-verify relocks every entry at one snapshot, <snapshot> (next, committed or a date), and
#    keeps the new lock only once its signed indexes bind every locked file; it writes each
#    entry's rows record, <entry>.rows.json, into <upload>.
# 2. Each entry's refresh step runs uncached (--nocache_test_results; the job holds no remote
#    cache), since a cached result regenerates nothing. It is a test that writes each output path
#    it regenerates under its undeclared outputs, at that path under its package; a run that
#    exits 0 or 3 (a test that failed on a difference it regenerated) counts, and each listed path
#    it wrote replaces the checkout's. A file it wrote outside its listed paths is refused.
# 3. `bazel mod deps --lockfile_mode=error` reads the lock's consistency, as build:ci does.
# 4. When the checkout changed, each entry's lock files and refresh outputs go into <upload> at
#    their paths, beside the rows records and snapshot.txt, the run's snapshot: the layout
#    `release-push.sh relock-tree` reads. Any other tracked file the run changed, but MODULE.bazel
#    and the rows files, which relock-tree writes itself from the snapshot and the records, is
#    refused.
#
# Stdout holds `snapshot=<date>` and `relocked=true|false`, which the workflow appends to
# $GITHUB_OUTPUT; every other line goes to stderr. A directory with no entry relocks nothing,
# runs no Bazel and prints `snapshot=` and `relocked=false`. Under `committed` nothing is
# uploaded, and a refresh output that changed is refused, since the committed state must
# reproduce.
#
# RELOCK_VERIFY names the relock-verify binary to run; unset, the script builds
# //tools/bazelci/cmd/relock-verify.
#
# Usage: bazel/image/relock/relock.sh <snapshot> <upload>
set -euo pipefail
shopt -s inherit_errexit nullglob

fail() {
  echo "::error::relock: $1" >&2
  exit 1
}

[ $# -eq 2 ] || fail "usage: bazel/image/relock/relock.sh <snapshot> <upload>"
snapshot=$1
upload=$2
cd "$(dirname -- "${BASH_SOURCE[0]}")/../../.."

entries=(bazel/image/relock/*.json)
if [ ${#entries[@]} -eq 0 ]; then
  echo "relock: bazel/image/relock holds no entry, so nothing is relocked" >&2
  printf 'snapshot=\nrelocked=false\n'
  exit 0
fi
[ -z "$(git status --porcelain --untracked-files=no)" ] || fail "the checkout has changes of its own before the relock"
mkdir -p "$upload"
upload=$(cd -- "$upload" && pwd -P)
[ -z "$(find "$upload" -mindepth 1 -print -quit)" ] || fail "the upload directory $upload is not empty"

if [ -z "${RELOCK_VERIFY:-}" ]; then
  bazel build //tools/bazelci/cmd/relock-verify >&2
  # cquery names the binary under the execution root: bazel/rc/common.bazelrc's --symlink_prefix=/
  # leaves no bazel-out link in the checkout.
  built=$(bazel cquery --output=files //tools/bazelci/cmd/relock-verify)
  execroot=$(bazel info execution_root)
  RELOCK_VERIFY=$(mktemp -d)/relock-verify
  cp -- "$execroot/$built" "$RELOCK_VERIFY"
fi

said=$("$RELOCK_VERIFY" --snapshot "$snapshot" --record-dir "$upload" "${entries[@]}")
date=${said#snapshot=}

# The paths the run may change: each entry's lock files and refresh outputs, and MODULE.bazel and
# the rows files, whose marked lines and rows relock-verify wrote.
locks=() outputs=() written=(MODULE.bazel)
for entry in "${entries[@]}"; do
  mapfile -t found < <(jq -r '.lock_files[]' "$entry")
  locks+=("${found[@]}")
  rows=$(jq -r '.rows.file // empty' "$entry")
  [ -z "$rows" ] || written+=("$rows")
  test=$(jq -r '.refresh.test // empty' "$entry")
  [ -n "$test" ] || continue
  mapfile -t listed < <(jq -r '.refresh.outputs[]' "$entry")
  outputs+=("${listed[@]}")
  package=${test#//}
  package=${package%%:*}
  status=0
  bazel test --nocache_test_results --lockfile_mode=error --nozip_undeclared_test_outputs -- "$test" >&2 || status=$?
  [ "$status" = 0 ] || [ "$status" = 3 ] || fail "the refresh step $test of $entry did not run to its result (bazel exited $status)"
  testlogs=$(bazel info bazel-testlogs)
  regenerated=$testlogs/$package/${test#*:}/test.outputs
  [ -d "$regenerated" ] || continue
  while IFS= read -r -d '' file; do
    path=${package:+$package/}${file#"$regenerated"/}
    [ ! -L "$file" ] && [ -f "$file" ] || fail "the refresh step $test of $entry wrote $path, which is no regular file"
    inside=false
    for out in "${listed[@]}"; do
      [[ $path != "$out" && $path != "$out"/* ]] || inside=true
    done
    "$inside" || fail "the refresh step $test of $entry wrote $path, outside its listed paths ${listed[*]}"
  done < <(find "$regenerated" -mindepth 1 ! -type d -print0)
  for out in "${listed[@]}"; do
    from=$regenerated/${out#"$package"/}
    [ -e "$from" ] || continue
    rm -rf -- "$out"
    mkdir -p -- "$(dirname -- "$out")"
    cp -R -- "$from" "$out"
  done
done

bazel mod deps --lockfile_mode=error >&2

# What the run changed: every tracked file, and every file under a refresh output.
changed=()
while IFS= read -r -d '' line; do
  changed+=("${line:3}")
done < <(git status --porcelain=v1 -z --untracked-files=no)
if [ ${#outputs[@]} -gt 0 ]; then
  while IFS= read -r -d '' line; do
    changed+=("${line:3}")
  done < <(git status --porcelain=v1 -z --untracked-files=all -- "${outputs[@]}")
fi
for path in "${changed[@]}"; do
  inside=false
  for allowed in "${locks[@]}" "${written[@]}"; do
    [ "$path" != "$allowed" ] || inside=true
  done
  for out in "${outputs[@]}"; do
    [[ $path != "$out" && $path != "$out"/* ]] || inside=true
  done
  "$inside" || fail "the relock changed $path, which no relock entry lists"
done

if [ ${#changed[@]} -eq 0 ]; then
  echo "relock: nothing changed at the snapshot ${date:-each entry holds}" >&2
  find "$upload" -mindepth 1 -delete
  printf 'snapshot=%s\nrelocked=false\n' "$date"
  exit 0
fi
[ -n "$date" ] || fail "at the committed snapshot the run changed ${changed[*]}, so the committed state does not reproduce"
for path in "${locks[@]}" "${outputs[@]}"; do
  [ -e "$path" ] || continue
  mkdir -p -- "$upload/$(dirname -- "$path")"
  cp -R -- "$path" "$upload/$path"
done
printf '%s\n' "$date" > "$upload/snapshot.txt"
printf 'snapshot=%s\nrelocked=true\n' "$date"

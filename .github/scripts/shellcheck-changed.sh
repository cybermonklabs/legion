#!/usr/bin/env bash
# ShellCheck at error severity over every shell-class file a change adds or edits, the half of the
# lint job's pooled step "Check the daemon API contract ...; then every shell file the change adds
# or edits with ShellCheck at error severity" after its contract check, as a script its Bazel
# target runs (//.github/scripts:shellcheck_changed, through .github/scripts/with-legion-base.sh,
# which sets BASE).
#
# The files are the tracked files whose .gitattributes quality-class is shell that the diff from
# BASE to HEAD adds or edits; every such file when that diff changes .gitattributes, which decides
# the class, or this script or the image pin below, which decide the check. The lint step read its
# own workflow file as the second; this script holds what that step held.
#
# The image is the copy of the actionlint image that .github/ci-images.yaml pins, which holds
# ShellCheck 0.11.0: `tools/quality/internal/tools/shellcheck.go#ShellCheckImage`, the one
# reference the quality report runs ShellCheck from, so the gate and the report run one ShellCheck
# and .github/scripts/check-ci-images.sh holds the pin where it reads it.
#
# One ShellCheck process per file, 1 CPU each. A file of 400 KiB or more runs alone, capped at the
# machine's available memory less 1 GiB; the rest run 32 to a container, capped at 4 GiB each, as
# many at once as the available memory holds and no more than the CPUs.
#
# Fails when ShellCheck reports an error in a file or exits otherwise (with xargs's status, or the
# first run's), and exits 2 when BASE is unset, the shell class lists no tracked file, or the pin
# cannot be read.
#
# Run in the checkout: BASE=<commit> .github/scripts/shellcheck-changed.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

self=.github/scripts/shellcheck-changed.sh
pin=tools/quality/internal/tools/shellcheck.go

if [ -z "${BASE:-}" ]; then
  echo "::error file=$self::ShellCheck has no base: run it through .github/scripts/with-legion-base.sh, which sets BASE from LEGION_BASE_SHA" >&2
  exit 2
fi
[ -n "$(git ls-files ':(attr:quality-class=shell)')" ] || { echo "::error file=.gitattributes::UNKNOWN: the shell class lists no tracked file, so ShellCheck would read nothing" >&2; exit 2; }
image=$(sed -n 's/^const ShellCheckImage = "\([^"]*\)"$/\1/p' "$pin")
# Either spelling of the package's host names it (ci_images.canonical_reference).
named=$(PYTHONDONTWRITEBYTECODE=1 python3 -c 'import sys; sys.path.insert(0, sys.argv[1]); from ci_images import canonical_reference; print(canonical_reference(sys.argv[2]))' .github/scripts "$image")
[[ $named =~ ^ghcr\.io/cybermonklabs/legion/ci@sha256:[0-9a-f]{64}$ ]] || { echo "::error file=$pin::this check reads the ShellCheck image from the line const ShellCheckImage = \"ghcr.io/cybermonklabs/legion/ci@sha256:<digest>\" of this file, and found '$image'" >&2; exit 2; }

# shellcheck disable=SC2016 # the container's sh expands these
check='for f; do shellcheck --norc --severity=error --format=gcc -- "$f" || { s=$?; [ "$s" = 1 ] || echo "::error file=$f::ShellCheck exited $s on this file"; r=1; }; done; exit "${r:-0}"'

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

scope=(diff -z --name-only --no-renames --diff-filter=d "$BASE" HEAD)
[ -z "$(git diff --name-only "$BASE" HEAD -- .gitattributes "$self" "$pin")" ] || scope=(ls-files -z)
git "${scope[@]}" -- ':(attr:quality-class=shell)' > "$work/shell-files"
echo "ShellCheck reads $(tr -cd '\0' < "$work/shell-files" | wc -c) shell-class files"
: > "$work/alone"
: > "$work/together"
while IFS=$'\t' read -r -d '' size f; do
  printf '%s\0' "$f" >> "$work/$( [ "$size" -ge 409600 ] && echo alone || echo together )"
done < <(du -0b --files0-from="$work/shell-files")
read -r jobs cap < <(awk '/^MemAvailable:/ {j = int($2 / 4194304); c = int($2 / 1048576) - 1; print (j < 1 ? 1 : j), (c < 4 ? 4 : c)}' /proc/meminfo)
jobs=$(( jobs > $(nproc) ? $(nproc) : jobs ))
sc=(docker run --rm --cpus 1 --mount "type=bind,src=$PWD,dst=/repo" -w /repo --entrypoint sh)
a=0
xargs -0 -r -n 1 -a "$work/alone" "${sc[@]}" --memory "${cap}g" --memory-swap "${cap}g" "$image" -c "$check" sh || a=$?
xargs -0 -r -n 32 -P "$jobs" -a "$work/together" "${sc[@]}" --memory 4g --memory-swap 4g "$image" -c "$check" sh
exit "$a"

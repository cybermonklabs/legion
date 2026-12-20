#!/usr/bin/env bash
# ShellCheck at error severity over every shell-class file a change adds or edits, as a script its
# Bazel target runs (//.github/scripts:shellcheck_changed, in a test leg of ci.yaml, through
# .github/scripts/with-legion-base.sh, which sets BASE).
#
# The files are the tracked files whose .gitattributes quality-class is shell that the diff from
# BASE to HEAD adds or edits; every such file when that diff changes .gitattributes, which decides
# the class, or this script or the image pin below, which decide the check.
#
# The image is the copy of the actionlint image that .github/ci-images.yaml pins, which holds
# ShellCheck 0.11.0: `tools/quality/internal/tools/shellcheck.go#ShellCheckImage`, the one
# reference the quality report runs ShellCheck from, so the gate and the report run one ShellCheck
# and .github/scripts/check-ci-images.sh holds the pin where it reads it.
#
# One container checks the selected files: one ShellCheck process per file, the largest file first,
# as many at once as the machine has CPUs, so the longest files start first and the small ones fill
# the CPUs beside them; the Bazel target reserves a leg runner's four CPUs for it (cpu:4). No
# selected file runs no container. Each process may map 4 GiB (ulimit -v), a limit on each process
# and not on the container: ShellCheck's runtime fits its heap in that and exits 251, "out of
# memory", for a file that needs more. The largest peak over the whole tree was 1.4 GiB resident,
# for .github/scripts/go_cpu_record.test.sh, since deleted (/usr/bin/time over each file,
# 2026-12-15).
#
# Fails with xargs's status 123 when ShellCheck reports an error in a file or exits otherwise, which
# also prints an ::error line naming the file; with docker's status when the container cannot run;
# and exits 2 when BASE is unset, the shell class lists no tracked file, or the pin cannot be read.
#
# Run in the checkout: BASE=<commit> .github/scripts/shellcheck-changed.sh
set -euo pipefail
# shellcheck source=.github/scripts/ci-log-command.sh
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh"

cd "$(dirname "$0")/../.."

self=.github/scripts/shellcheck-changed.sh
pin=tools/quality/internal/tools/shellcheck.go

if [ -z "${BASE:-}" ]; then
  printf '%s' 'ShellCheck has no base: run it through .github/scripts/with-legion-base.sh, which sets BASE from LEGION_BASE_SHA' |
    ci_log_command error "file=$self" || exit "$?"
  exit 2
fi
[ -n "$(git ls-files ':(attr:quality-class=shell)')" ] || { printf '%s' 'UNKNOWN: the shell class lists no tracked file, so ShellCheck would read nothing' | ci_log_command error file=.gitattributes || exit "$?"; exit 2; }
image=$(sed -n 's/^const ShellCheckImage = "\([^"]*\)"$/\1/p' "$pin")
# Either spelling of the package's host names it (ci_images.canonical_reference).
named=$(PYTHONDONTWRITEBYTECODE=1 python3 -c 'import sys; sys.path.insert(0, sys.argv[1]); from ci_images import canonical_reference; print(canonical_reference(sys.argv[2]))' .github/scripts "$image")
[[ $named =~ ^ghcr\.io/cybermonklabs/legion/ci@sha256:[0-9a-f]{64}$ ]] || { printf 'this check reads the ShellCheck image from the line const ShellCheckImage = "ghcr.io/cybermonklabs/legion/ci@sha256:<digest>" of this file, and found %s' "'$image'" | ci_log_command error "file=$pin" || exit "$?"; exit 2; }

# Extended analysis stays on: SC2218 needs its control flow (checkUseBeforeDefinition in
# ShellCheck 0.11.0's src/ShellCheck/Analytics.hs).
# shellcheck disable=SC2016 # the container's sh expands these
check='shellcheck --norc --severity=error --format=gcc -- "$1" || {
  s=$?
  if [ "$s" != 1 ]; then
    printf "%s\0" "$1" "$s" > "/ci-shellcheck-results/$$" || exit "$?"
    printf "%s\0" "$$" > /ci-shellcheck-ready || exit "$?"
  fi
  exit 1
}'

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/results"
mkfifo "$work/ready"
# Keep both ends open while Docker starts and until its last result has been read.
exec 8<>"$work/ready"
report_exits() {
  local result file check_status status=0
  while IFS= read -r -d '' result; do
    [ -n "$result" ] || break
    if ! { IFS= read -r -d '' file && IFS= read -r -d '' check_status; } < "$work/results/$result"; then
      status=1
      continue
    fi
    if [ "$status" -eq 0 ]; then
      printf 'ShellCheck exited %s on this file' "$check_status" |
        ci_log_command error "file=$file" || status=$?
    fi
  done < "$work/ready"
  return "$status"
}

scope=(diff -z --name-only --no-renames --diff-filter=d "$BASE" HEAD)
[ -z "$(git diff --name-only "$BASE" HEAD -- .gitattributes "$self" "$pin")" ] || scope=(ls-files -z)
git "${scope[@]}" -- ':(attr:quality-class=shell)' > "$work/shell-files"
echo "ShellCheck reads $(tr -cd '\0' < "$work/shell-files" | wc -c) shell-class files"
# Largest first: du prints "size<tab>name", sort orders by the leading number, cut keeps the name.
du -0b --files0-from="$work/shell-files" | sort -z -nr | cut -z -f2- > "$work/by-size"
[ -s "$work/by-size" ] || exit 0
# shellcheck disable=SC2016 # the container's sh expands these
run='ulimit -v 4194304 && exec xargs -0 -r -n 1 -P "$1" sh -c "$2" sh'
report_exits &
reporter=$!
status=0
docker run --rm -i --mount "type=bind,src=$PWD,dst=/repo" \
  --mount "type=bind,src=$work/results,dst=/ci-shellcheck-results" \
  --mount "type=bind,src=$work/ready,dst=/ci-shellcheck-ready" \
  -w /repo --entrypoint sh "$image" -c "$run" sh "$(nproc)" "$check" < "$work/by-size" || status=$?
printf '\0' >&8
report_status=0
wait "$reporter" || report_status=$?
exec 8>&-
[ "$report_status" -eq 0 ] || exit "$report_status"
exit "$status"

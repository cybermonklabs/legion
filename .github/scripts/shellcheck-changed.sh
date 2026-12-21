#!/usr/bin/env bash
# ShellCheck at error severity over every shell-class file a change adds or edits, as ci.yaml's
# pr-title job runs it on a pull request that is not a draft and its Bazel target runs it in a test
# leg (//.github/scripts:shellcheck_changed), each through .github/scripts/with-legion-base.sh,
# which sets BASE.
#
# The files are the tracked files whose .gitattributes quality-class is shell that the diff from
# BASE to HEAD adds or edits; every such file when that diff changes .gitattributes, which decides
# the class, or this script or the version pin below, which decide the check.
#
# ShellCheck is the program named shellcheck first on PATH: the Bazel target declares it
# (bazel/tools/defs.bzl's tool of that name) and the pr-title job installs it
# (.github/actions/install-shellcheck), each the release .github/ci-tools.yaml's shellcheck rows
# pin, so no host program answers. It must print the version
# `tools/quality/internal/tools/shellcheck.go#shellcheckVersion` names, the one the quality report
# holds its own ShellCheck to, so the gate and the report run one ShellCheck release, and a new
# release reaches the gate only with a change to that line, which checks every shell file.
#
# One ShellCheck process per selected file, the largest file first, at most four at once (jobs
# below), so the longest files start first and the small ones fill the CPUs beside them. Four is
# what the Bazel target reserves (cpu:4); a machine with more CPUs would otherwise start more of the
# largest files together than their memory was measured for. Each process may map 4 GiB
# (ulimit -v): ShellCheck's runtime fits its heap in that and exits 251, "out of memory", for a
# file that needs more. The largest peak over the whole tree was 1.4 GiB resident (/usr/bin/time
# over each file, 2026-12-15).
#
# Fails with xargs's status 123 when ShellCheck reports an error in a file or exits otherwise, which
# also prints an ::error line naming the file; and exits 2 when BASE is unset, the shell class lists
# no tracked file, the version pin cannot be read, no shellcheck is on PATH, or it is not the pinned
# version.
#
# Run in the checkout, with that ShellCheck first on PATH:
#   BASE=<commit> .github/scripts/shellcheck-changed.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

self=.github/scripts/shellcheck-changed.sh
pin=tools/quality/internal/tools/shellcheck.go
# The processes run at once: the CPUs the Bazel target reserves (tree_checks.bzl, cpu:4).
jobs=4

if [ -z "${BASE:-}" ]; then
  echo "::error file=$self::ShellCheck has no base: run it through .github/scripts/with-legion-base.sh, which sets BASE from LEGION_BASE_SHA" >&2
  exit 2
fi
[ -n "$(git ls-files ':(attr:quality-class=shell)')" ] || { echo "::error file=.gitattributes::UNKNOWN: the shell class lists no tracked file, so ShellCheck would read nothing" >&2; exit 2; }
version=$(sed -n 's/^const shellcheckVersion = "\([^"]*\)"$/\1/p' "$pin")
[ -n "$version" ] || { echo "::error file=$pin::this check reads the ShellCheck version from the line const shellcheckVersion = \"<version>\" of this file, and found none" >&2; exit 2; }
# ShellCheck prepends the options of SHELLCHECK_OPTS to its command line, and --norc leaves them
# on: an `-e SC2068` there hides that error. Each call below is its own command line alone,
# whoever runs this.
unset SHELLCHECK_OPTS
shellcheck=$(command -v shellcheck) || { echo "::error file=$self::no shellcheck on PATH: the Bazel target //.github/scripts:shellcheck_changed declares ShellCheck $version" >&2; exit 2; }
found=$("$shellcheck" --version 2>&1 | sed -n 's/^version: //p') || found=
[ "$found" = "$version" ] || { echo "::error file=$pin::the shellcheck on PATH ($shellcheck) is version '$found', and this file pins $version: move .github/ci-tools.yaml's shellcheck rows and this line together" >&2; exit 2; }
echo "ShellCheck $found: $shellcheck"

# The ::error line escapes the file property's %, : and , as GitHub reads them. Extended analysis
# stays on although it is most of ShellCheck's time and memory: SC2218, an error, needs its control
# flow (checkUseBeforeDefinition in ShellCheck 0.11.0's src/ShellCheck/Analytics.hs).
# shellcheck disable=SC2016 # the bash xargs starts expands these
check='shellcheck --norc --severity=error --format=gcc -- "$1" || {
  s=$?
  f=${1//%/%25}
  f=${f//:/%3A}
  [ "$s" = 1 ] || echo "::error file=${f//,/%2C}::ShellCheck exited $s on this file"
  exit 1
}'

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

scope=(diff -z --name-only --no-renames --diff-filter=d "$BASE" HEAD)
[ -z "$(git diff --name-only --no-renames "$BASE" HEAD -- .gitattributes "$self" "$pin")" ] || scope=(ls-files -z)
git "${scope[@]}" -- ':(attr:quality-class=shell)' > "$work/shell-files"
echo "ShellCheck reads $(tr -cd '\0' < "$work/shell-files" | wc -c) shell-class files"
# Largest first: du prints "size<tab>name", sort orders by the leading number, cut keeps the name.
du -0b --files0-from="$work/shell-files" | sort -z -nr | cut -z -f2- > "$work/by-size"
[ -s "$work/by-size" ] || exit 0
# The subshell keeps the limit on xargs and the processes it starts, off the rest of this script.
(ulimit -v 4194304 && exec xargs -0 -r -n 1 -P "$jobs" bash -c "$check" bash) < "$work/by-size"

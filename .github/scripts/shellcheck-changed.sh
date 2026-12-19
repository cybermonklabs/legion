#!/usr/bin/env bash
# ShellCheck at error severity over every shell-class file a change adds or edits, as a script its
# Bazel target runs (//.github/scripts:shellcheck_changed, in a test leg of ci.yaml, through
# .github/scripts/with-legion-base.sh, which sets BASE).
#
# The files are the tracked files whose .gitattributes quality-class is shell that the diff from
# BASE to HEAD adds or edits; every such file when that diff changes .gitattributes, which decides
# the class, or this script or the ShellCheck it runs, which decide the check.
#
# The ShellCheck is the one on PATH: the target's shellcheck tool (bazel/tools/defs.bzl), the
# release the shellcheck and shellcheck-aarch64 rows of .github/ci-tools.yaml pin, 0.11.0, which
# the actionlint image's ShellCheck is too. Those rows are its pin: where either differs between
# BASE and HEAD, the change moved the ShellCheck, and the whole class is read again. The rows are
# read with PyYAML (the target's pyyaml tool) from each commit's .github/ci-tools.yaml, as git holds
# it.
#
# One ShellCheck process per file, the largest file first, as many at once as the machine has
# CPUs, so the longest files start first and the small ones fill the CPUs beside them; the Bazel
# target reserves a leg runner's four CPUs for it (cpu:4). Each process may map 4 GiB (ulimit -v):
# ShellCheck's runtime fits its heap in that and exits 251, "out of memory", for a file that needs
# more. The largest peak over the whole tree was 1.4 GiB resident, for
# .github/scripts/go_cpu_record.test.sh, since deleted (/usr/bin/time over each file, 2026-12-15).
#
# Fails with xargs's status 123 when ShellCheck reports an error in a file or exits otherwise, which
# also prints an ::error line naming the file; and exits 2 when BASE is unset, the shell class lists
# no tracked file, no ShellCheck is on PATH, or the pin cannot be read at either commit.
#
# Run in the checkout, with ShellCheck 0.11.0 and PyYAML: BASE=<commit> .github/scripts/shellcheck-changed.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

self=.github/scripts/shellcheck-changed.sh
pin=.github/ci-tools.yaml

if [ -z "${BASE:-}" ]; then
  echo "::error file=$self::ShellCheck has no base: run it through .github/scripts/with-legion-base.sh, which sets BASE from the change base" >&2
  exit 2
fi
[ -n "$(git ls-files ':(attr:quality-class=shell)')" ] || { echo "::error file=.gitattributes::UNKNOWN: the shell class lists no tracked file, so ShellCheck would read nothing" >&2; exit 2; }
command -v shellcheck > /dev/null || { echo "::error file=$self::no shellcheck on PATH: the target's shellcheck tool puts the release $pin pins there" >&2; exit 2; }

# rows <commit>: the shellcheck rows of the pin at the commit, as one JSON line.
rows() {
  git show "$1:$pin" | PYTHONDONTWRITEBYTECODE=1 python3 -c '
import json, sys, yaml
document = yaml.safe_load(sys.stdin)
tools = document.get("tools") if isinstance(document, dict) else None
if not isinstance(tools, list):
    sys.exit(f"{sys.argv[1]} holds no list of tools at {sys.argv[2]}")
found = [row for row in tools if isinstance(row, dict) and row.get("name") in ("shellcheck", "shellcheck-aarch64")]
print(json.dumps(sorted(found, key=lambda row: row["name"]), sort_keys=True))
' "$pin" "$1"
}
base_rows=$(rows "$BASE") || { echo "::error file=$pin::could not read the ShellCheck rows of $pin at the base" >&2; exit 2; }
head_rows=$(rows HEAD) || { echo "::error file=$pin::could not read the ShellCheck rows of $pin at HEAD" >&2; exit 2; }
[ "$head_rows" != '[]' ] || { echo "::error file=$pin::$pin holds no shellcheck row at HEAD, and that row pins the ShellCheck this check runs" >&2; exit 2; }

# The ::error line escapes the file property's %, : and , as GitHub reads them, with bash's
# ${var//pattern/text}, which the runner's sh (dash) does not have. Extended analysis stays on
# although it is most of ShellCheck's time and memory: SC2218, an error, needs its control flow
# (checkUseBeforeDefinition in ShellCheck 0.11.0's src/ShellCheck/Analytics.hs).
# shellcheck disable=SC2016 # bash expands these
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
if [ -n "$(git diff --name-only --no-renames "$BASE" HEAD -- .gitattributes "$self")" ] || [ "$base_rows" != "$head_rows" ]; then
  scope=(ls-files -z)
fi
git "${scope[@]}" -- ':(attr:quality-class=shell)' > "$work/shell-files"
echo "ShellCheck $(shellcheck --version | sed -n 's/^version: //p') reads $(tr -cd '\0' < "$work/shell-files" | wc -c) shell-class files"
# Largest first: du prints "size<tab>name", sort orders by the leading number, cut keeps the name.
du -0b --files0-from="$work/shell-files" | sort -z -nr | cut -z -f2- > "$work/by-size"
[ -s "$work/by-size" ] || exit 0
# shellcheck disable=SC2016 # bash expands these
run='ulimit -v 4194304 && exec xargs -0 -r -n 1 -P "$1" bash -c "$2" bash'
bash -c "$run" bash "$(nproc)" "$check" < "$work/by-size"

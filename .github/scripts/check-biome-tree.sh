#!/usr/bin/env bash
# The lint job's Biome step: `biome check .` over the whole tree, run with the Biome that bun.lock
# pins, with Biome's own output and exit status, a failure for each file that Biome skips for
# its size, and the policy of the sleep rule.
#
# Biome reads nothing of a file at or above files.maxSize. It prints a diagnostic ("The size of the
# file is ..., which exceeds the configured maximum of ...") and still exits 0: an info up to Biome
# 2.4.11, a warning from 2.4.12 (biomejs/biome#9980), and this step runs without
# --error-on-warnings. So a file that grew past the limit dropped out of the check, and the step
# stayed green.
#
# Biome decides which limit applies to a file: biome.json's, an override's, or Biome's default of
# 1 MiB under a nested configuration that extends nothing, which --files-max-size does not change.
# So this script reads the size diagnostics of the run itself. It shows every diagnostic
# (--max-diagnostics=none), since by default Biome prints only the first 20, and turns colours off
# so that the lines it reads are plain text.
#
# The run's diagnostics include those of the sleep rule, .github/biome/no-test-sleep.grit, a Biome
# plugin the configurations run on each test file outside packages/dispatch/e2e and
# packages/dispatch/web/src that is not on the Bun list, .github/biome/bun-sleep-allowlist.json:
# each real-clock sleep there is an error with its file and line. After the run, whatever its
# status, check-biome-tree-sleeps.ts checks what would keep the rule from a test file, or the list
# from only getting shorter, and says which it found: a missing matcher, list or
# packages/dispatch/biome/fixed-waits.json, a list entry that is not valid or names a path outside
# the list's initial seed, a configuration whose canary, a test file of the run's own that holds
# one sleep, the plugin does not report (Biome 2.5.15 can skip a plugin, or fail to run it, and
# still exit 0), a test file Biome does not read or no plugin override runs on, a "!" entry the
# list does not hold, a comment that suppresses the rule, a listed file with no sleep left, and a
# key the list at the base lacks.
#
# Exits with Biome's status when Biome fails, after naming any file it skipped. Otherwise exits 1
# when Biome skipped one or more files for their size, each named in a GitHub annotation, or when
# the sleep policy is broken. Exits 2 when the run cannot show what Biome read: node_modules holds
# no Biome, Biome printed no summary or a summary of no file checked, or it printed a size
# diagnostic that this script cannot match to a file; and when the sleep policy cannot be read,
# which a tree whose matcher, list and configuration references are all gone is. A run that read
# nothing is never reported clean.
#
# Run from anywhere, after `bun install`: .github/scripts/check-biome-tree.sh
# CI runs it in ci.yaml's lint job, and its tests (check-biome-tree.test.sh) in ci.yaml's test job.
set -euo pipefail

cd "$(dirname "$0")/../.."

# The Biome that bun.lock pins, which is what `bunx biome` runs after `bun install`. Without the
# install, `bunx biome` would fetch whatever npm serves under that name.
biome=node_modules/.bin/biome
if [ ! -x "$biome" ]; then
  echo "check-biome-tree: $biome is missing, so this check cannot run the Biome bun.lock pins; run bun install first" >&2
  exit 2
fi

log=$(mktemp)
trap 'rm -f "$log"' EXIT

set +e
"$biome" check . --colors=off --max-diagnostics=none 2>&1 | tee "$log"
biome_status=${PIPESTATUS[0]}
set -e

# Each size diagnostic is a header line `<path> check`, which a rule of `━` follows, and then, as
# its first non-blank line, `  <mark> The size of the file is ..., which exceeds the configured
# maximum of ...`, where the mark is the severity's: `i` for the info of Biome 2.4.11, `!` for the
# warning of the pinned 2.5.15 (.github/ci-notes/ci.md#why-biome-is-pinned). Biome 2.5.15
# prints the summary before the diagnostics, which this loop does not depend on. The rule and the
# mark are matched as any text, since bash reads `━` byte by byte outside a UTF-8 locale.
skipped=()
messages=()
pending=""
# What the run says of the tree beside Biome's own status: 1 for a file Biome skipped for its size,
# 2 where this check cannot tell what Biome read.
tree_status=0
while IFS= read -r line; do
  if [[ "$line" =~ ^([^ ].*)\ check(\ .*)?$ ]]; then
    pending=${BASH_REMATCH[1]}
    continue
  fi
  [ -n "${line// /}" ] || continue
  if [[ "$line" =~ ^\ \ [^\ ]+\ (The\ size\ of\ the\ file\ is\ .*exceeds\ the\ configured\ maximum.*)$ ]]; then
    if [ -z "$pending" ]; then
      echo "check-biome-tree: Biome printed a size diagnostic with no file header before it, so this check cannot name the file Biome skipped: ${BASH_REMATCH[1]}" >&2
      tree_status=2
      break
    fi
    skipped+=("$pending")
    messages+=("${BASH_REMATCH[1]}")
  fi
  pending=""
done < "$log"

# escape_message <text>: text as a workflow command's message, escaped as ci_filter_coverage.py's
# escape_annotation_message does: %, CR and LF, and the `##[` a legacy runner command starts with.
escape_message() {
  local text=${1//'%'/%25}
  text=${text//$'\r'/%0D}
  text=${text//$'\n'/%0A}
  printf '%s' "${text//'##['/%23%23%5B}"
}

# escape_property <text>: text as a workflow command's property value, as ci_filter_coverage.py's
# escape_property writes it: escaped as a message is, and its ":" and "," too, since the runner
# ends the properties at `::` and splits them on `,`.
escape_property() {
  local text
  text=$(escape_message "$1")
  text=${text//:/%3A}
  printf '%s' "${text//,/%2C}"
}

for i in "${!skipped[@]}"; do
  path=${skipped[$i]}
  echo "::error file=$(escape_property "$path")::$(escape_message "$path: Biome reads none of this file and still exits 0. ${messages[$i]} Split the file, or raise files.maxSize in the Biome configuration that applies to it.")"
done

if [ "$tree_status" -eq 0 ] && [ "$biome_status" -eq 0 ]; then
  if [ "${#skipped[@]}" -gt 0 ]; then
    echo "check-biome-tree: Biome skipped ${#skipped[@]} file(s) for their size"
    tree_status=1
  # Biome's summary line, `Checked <n> file(s) in <time>.`, is the record that the run read the tree.
  elif ! checked=$(grep -oE '^Checked [0-9]+ files? in ' "$log"); then
    echo "check-biome-tree: Biome printed no summary line, so this check cannot tell what it read" >&2
    tree_status=2
  elif [[ "$checked" =~ ^Checked\ 0\  ]]; then
    echo "check-biome-tree: Biome checked no file, so this check has nothing to call clean" >&2
    tree_status=2
  else
    echo "check-biome-tree: Biome skipped no file for its size"
  fi
fi

# The sleep policy runs whatever the run above found, so that one run names every fault. It reads
# none of that run's output: it runs Biome itself for each output it needs.
if command -v bun > /dev/null; then
  set +e
  bun .github/scripts/check-biome-tree-sleeps.ts
  policy_status=$?
  set -e
else
  echo "check-biome-tree: bun is not on PATH, so the sleep policy cannot be read" >&2
  policy_status=2
fi

# A size diagnostic this check cannot match to a file exits 2; otherwise Biome's own status wins
# when Biome failed, and else the worse of the tree's and the policy's, 2 before 1. A status of the
# policy's other than 0 and 1, which only a crash of bun prints, reads as 2.
if [ "$biome_status" -ne 0 ] && [ "$tree_status" -ne 2 ]; then
  exit "$biome_status"
fi
case $policy_status in
  0 | 1) ;;
  *) policy_status=2 ;;
esac
if [ "$policy_status" -gt "$tree_status" ]; then
  exit "$policy_status"
fi
exit "$tree_status"

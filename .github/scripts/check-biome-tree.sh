#!/usr/bin/env bash
# The Biome check of the whole tree, `biome check .`, run with the Biome that bun.lock
# pins, with Biome's own output and exit status, and a failure for each file that Biome skips for
# its size.
#
# Biome reads nothing of a file at or above files.maxSize. It prints a diagnostic ("The size of the
# file is ..., which exceeds the configured maximum of ...") and still exits 0: an info up to Biome
# 2.4.11, a warning from 2.4.12 (biomejs/biome#9980), and this check runs without
# --error-on-warnings. So a file that grew past the limit dropped out of the check, and the check
# stayed green.
#
# Biome decides which limit applies to a file: biome.json's, an override's, or Biome's default of
# 1 MiB under a nested configuration that extends nothing, which --files-max-size does not change.
# So this script reads the size diagnostics of the run itself. It shows every diagnostic
# (--max-diagnostics=none), since by default Biome prints only the first 20, and turns colours off
# so that the lines it reads are plain text.
#
# Exits with Biome's status when Biome fails, after naming any file it skipped. Otherwise exits 1
# when Biome skipped one or more files for their size, each named in a GitHub annotation. Exits 2
# when the run cannot show what Biome read: node_modules holds no Biome, Biome printed no summary or
# a summary of no file checked, or it printed a size diagnostic that this script cannot match to a
# file. A run that read nothing is never reported clean.
#
# With --design and LEGION_BASE_SHA, the design plugins of biome.design.jsonc then lint the Dispatch
# web and Proof Editor files changed since that base. A plugin finding fails the check only on a
# line the change adds or changes (a line of a `git diff -U0` hunk against the base); Biome still
# prints each finding on a line the change does not touch, and those do not fail (INFRA-8370).
#
# Run from anywhere, after `bun install`: .github/scripts/check-biome-tree.sh
# CI runs it as a step of ci.yaml's pr-title job on a pull request that is not a draft, and as the
# test target //.github/scripts:check_biome_tree, which is external, so a merge group, the train and
# the daily run run it and a pull request's legs leave it out; its tests (check-biome-tree.test.sh)
# run as //.github/scripts:check_biome_tree_test in a leg of a test job of ci.yaml.
set -euo pipefail

cd "$(dirname "$0")/../.."

design=false
design_base=
design_changed_only=false
case ${1:-} in
  --design)
    design=true
    shift
    if [[ ${CI_COMPARISON_KIND+x} ]]; then
      if [[ $CI_COMPARISON_KIND != none || -n ${LEGION_BASE_SHA:-} ]]; then
        echo "check-biome-tree: design lint requires a comparison base or CI_COMPARISON_KIND=none, not both" >&2
        exit 2
      fi
    else
      if [[ -z ${LEGION_BASE_SHA:-} ]]; then
        echo "check-biome-tree: design lint requires LEGION_BASE_SHA (CI writes it to base.txt)" >&2
        exit 2
      fi
      if ! design_base=$(GIT_NO_LAZY_FETCH=1 git rev-parse --verify --end-of-options "$LEGION_BASE_SHA^{commit}" 2>/dev/null) ||
        ! GIT_NO_LAZY_FETCH=1 git cat-file -e "$design_base^{commit}" 2>/dev/null; then
        echo "check-biome-tree: design lint base $LEGION_BASE_SHA names no commit this checkout holds" >&2
        exit 2
      fi
      if ! GIT_NO_LAZY_FETCH=1 git merge-base --is-ancestor "$design_base" HEAD; then
        echo "check-biome-tree: design lint base $design_base must be an ancestor of HEAD" >&2
        exit 2
      fi
    fi
    design_changed_only=true
    ;;
esac
if [[ $# != 0 ]]; then
  echo "usage: check-biome-tree.sh [--design]" >&2
  exit 2
fi

# The Biome that bun.lock pins, which is what `bunx biome` runs after `bun install`. Without the
# install, `bunx biome` would fetch whatever npm serves under that name.
biome=node_modules/.bin/biome
if [ ! -x "$biome" ]; then
  echo "check-biome-tree: $biome is missing, so this check cannot run the Biome bun.lock pins; run bun install first" >&2
  exit 2
fi

log=$(mktemp)
trap 'rm -f "$log"' EXIT

# --skip=plugin: the sleep rule's plugin (.github/biome/no-test-sleep.grit) runs in its own target,
# //.github/scripts:check_biome_sleeps (check-biome-sleeps.sh), which reserves the runner's CPUs for
# it; here it would multiply this check's time by about eight.
set +e
"$biome" check . --skip=plugin --colors=off --max-diagnostics=none 2>&1 | tee "$log"
biome_status=${PIPESTATUS[0]}
set -e

# Each size diagnostic is a header line `<path> check`, which a rule of `━` follows, and then, as
# its first non-blank line, `  <mark> The size of the file is ..., which exceeds the configured
# maximum of ...`, where the mark is the severity's: `i` for the info of Biome 2.4.11, `!` for the
# warning of the pinned 2.5.15. Biome 2.5.15
# prints the summary before the diagnostics, which this loop does not depend on. The rule and the
# mark are matched as any text, since bash reads `━` byte by byte outside a UTF-8 locale.
skipped=()
messages=()
pending=""
while IFS= read -r line; do
  if [[ "$line" =~ ^([^ ].*)\ check(\ .*)?$ ]]; then
    pending=${BASH_REMATCH[1]}
    continue
  fi
  [ -n "${line// /}" ] || continue
  if [[ "$line" =~ ^\ \ [^\ ]+\ (The\ size\ of\ the\ file\ is\ .*exceeds\ the\ configured\ maximum.*)$ ]]; then
    if [ -z "$pending" ]; then
      echo "check-biome-tree: Biome printed a size diagnostic with no file header before it, so this check cannot name the file Biome skipped: ${BASH_REMATCH[1]}" >&2
      exit 2
    fi
    skipped+=("$pending")
    messages+=("${BASH_REMATCH[1]}")
  fi
  pending=""
done < "$log"

# escape_message <text>: text as a workflow command's message, escaped as check-workflow-files.sh's
# escape_message does: %, CR and LF, and the `##[` a legacy runner command starts with.
escape_message() {
  local text=${1//'%'/%25}
  text=${text//$'\r'/%0D}
  text=${text//$'\n'/%0A}
  printf '%s' "${text//'##['/%23%23%5B}"
}

# escape_property <text>: text as a workflow command's property value, as check-workflow-files.sh's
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

if [ "$biome_status" -ne 0 ]; then
  exit "$biome_status"
fi
if [ "${#skipped[@]}" -gt 0 ]; then
  echo "check-biome-tree: Biome skipped ${#skipped[@]} file(s) for their size"
  exit 1
fi
# Biome's summary line, `Checked <n> file(s) in <time>.`, is the record that the run read the tree.
if ! checked=$(grep -oE '^Checked [0-9]+ files? in ' "$log"); then
  echo "check-biome-tree: Biome printed no summary line, so this check cannot tell what it read" >&2
  exit 2
fi
if [[ "$checked" =~ ^Checked\ 0\  ]]; then
  echo "check-biome-tree: Biome checked no file, so this check has nothing to call clean" >&2
  exit 2
fi
echo "check-biome-tree: Biome skipped no file for its size"

if ! "$design"; then
  exit 0
fi
if "$design_changed_only" && [[ -z $design_base ]]; then
  echo "check-biome-tree: design lint not applicable (base=none, files=0)"
  exit 0
fi

design_biome=scripts/node_modules/@biomejs/biome/bin/biome
if [[ ! -x $design_biome ]]; then
  echo "check-biome-tree: $design_biome is missing; run bun install first" >&2
  exit 2
fi

design_paths=(.)
declare -A design_lines=()
if "$design_changed_only"; then
  GIT_NO_LAZY_FETCH=1 git diff --name-only -z --no-renames --diff-filter=ACMT "$design_base" HEAD \
    -- packages/dispatch/web/src packages/proof-editor/src > "$log" || {
    diff_status=$?
    echo "check-biome-tree: could not list changed design files from base $design_base (git diff exited $diff_status)" >&2
    exit 2
  }
  mapfile -d '' -t design_paths < "$log"
  if [[ ${#design_paths[@]} -eq 0 ]]; then
    echo "check-biome-tree: design lint not applicable (base=$design_base, files=0)"
    exit 0
  fi
  # The lines this change adds or changes: the new side of each hunk of `git diff -U0`. A design
  # finding fails only on such a line (INFRA-8370). A finding on a line the change does not touch
  # is the migration owners' work: Biome still prints it, and it does not fail this check. The
  # checkout is a partial clone (fetch-main-history.sh), so the first diff fetches the base's
  # files in one batch; then each file is read alone, so that git never quotes its path.
  literal=()
  for path in "${design_paths[@]}"; do
    literal+=(":(literal)$path")
  done
  git diff -U0 --no-renames --no-ext-diff --no-color "$design_base" HEAD -- "${literal[@]}" > /dev/null || {
    diff_status=$?
    echo "check-biome-tree: could not read the changed lines of the design files from base $design_base (git diff exited $diff_status)" >&2
    exit 2
  }
  for path in "${design_paths[@]}"; do
    hunks=$(git diff -U0 --no-renames --no-ext-diff --no-color "$design_base" HEAD -- ":(literal)$path") || {
      diff_status=$?
      echo "check-biome-tree: could not read the changed lines of $path from base $design_base (git diff exited $diff_status)" >&2
      exit 2
    }
    while IFS= read -r hunk; do
      [[ $hunk =~ ^@@\ -[0-9]+(,[0-9]+)?\ \+([0-9]+)(,([0-9]+))?\ @@ ]] || continue
      first=${BASH_REMATCH[2]}
      count=${BASH_REMATCH[4]:-1}
      for ((n = first; n < first + count; n++)); do
        design_lines["$path:$n"]=1
      done
    done <<< "$hunks"
  done
fi

design_status=0
"$design_biome" lint --config-path=biome.design.jsonc --only=plugin --colors=off \
  --max-diagnostics=none --no-errors-on-unmatched --error-on-warnings \
  -- "${design_paths[@]}" 2>&1 | tee "$log" || design_status=$?
checked=$(grep -E '^Checked [0-9]+ files? in ' "$log") || checked=
if [[ $checked =~ ^Checked\ ([0-9]+)\ files?\ in\  ]]; then
  files=${BASH_REMATCH[1]}
  if [[ $files == 0 && $design_status == 0 ]]; then
    echo "check-biome-tree: design lint not applicable (base=${design_base:-none}, files=0)"
  else
    echo "check-biome-tree: design lint base=${design_base:-none}, files=$files"
  fi
else
  echo "check-biome-tree: design lint base=${design_base:-none}, files=unknown" >&2
  if [[ $design_status == 0 ]]; then
    exit 2
  fi
fi
if [[ $design_status == 0 ]] || ! "$design_changed_only"; then
  exit "$design_status"
fi

# Biome failed. It passes only where each finding that fails it (an error, or a warning under
# --error-on-warnings) is a plugin finding on a line this change does not add or change. Each
# diagnostic starts with a header line `<path>:<line>:<column> <category>`, and the first line
# after it that is not blank starts with the severity's mark: `i` for an info, `!` for a warning,
# and `×` for an error. Biome counts the errors and the warnings in its summary lines
# `Found <n> errors.` and `Found <n> warnings.`. Where those counts are not exactly the findings
# this loop can set aside, Biome's status stands.
reported=0
while IFS= read -r line; do
  if [[ $line =~ ^Found\ ([0-9]+)\ (errors?|warnings?)\.$ ]]; then
    reported=$((reported + BASH_REMATCH[1]))
  fi
done < "$log"
set_aside=0
on_changed=()
header=""
while IFS= read -r line; do
  if [[ -n $header ]]; then
    [[ -n ${line// /} ]] || continue
    if [[ $line != "  i "* ]]; then
      if [[ -n ${design_lines[$header]+x} ]]; then
        on_changed+=("$header")
      else
        set_aside=$((set_aside + 1))
      fi
    fi
    header=""
  elif [[ $line =~ ^([^[:space:]].*):([0-9]+):[0-9]+\ plugin( |$) ]]; then
    header="${BASH_REMATCH[1]}:${BASH_REMATCH[2]}"
  fi
done < "$log"
for finding in "${on_changed[@]}"; do
  echo "check-biome-tree: design lint fails on $finding, a line this change adds or changes"
done
echo "check-biome-tree: design lint: ${#on_changed[@]} finding(s) on lines this change adds or changes, $set_aside on lines it does not touch"
if [[ $set_aside -gt 0 && $set_aside == "$reported" ]]; then
  echo "check-biome-tree: design lint passes: each finding is on a line this change does not touch (INFRA-8370)"
  exit 0
fi
exit "$design_status"

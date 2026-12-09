#!/usr/bin/env bash
# Read this runner's mise row and validate the requested tools before any installation.
set -euo pipefail
# The tools beside mise, in the order they install, each named as its x86_64 row is.
# `rows` takes every one, and a list of their names takes those it names, each once, in
# this order whatever the list's.
table="conftest oras jv"
takes="none, rows, or a whitespace-separated list of the tools $table"
case "$TOOLS" in
  none) wanted=" " ;;
  rows) wanted=" $table " ;;
  *)
    # The list's words, split on blanks alone: `set -f` keeps a word from expanding as a
    # glob, and each word is held whole to the table, so a version, a flag or any other
    # word is refused here and never reaches mise.
    set -f
    # shellcheck disable=SC2206 # the input is a whitespace-separated list, split on purpose
    names=($TOOLS)
    set +f
    if [ "${#names[@]}" -eq 0 ]; then
      echo "::error::install-mise: tools is empty or blank, and this action takes $takes" >&2
      exit 1
    fi
    wanted=" "
    for name in "${names[@]}"; do
      case "$name" in
        none | rows)
          echo "::error::install-mise: tools holds the word $name in a value that is not $name alone, and $name is a value of its own; this action takes $takes" >&2
          exit 1
          ;;
      esac
      case " $table " in
        *" $name "*) wanted+="$name " ;;
        *)
          echo "::error::install-mise: tools names '$name', which is no tool of this action, whose list takes each tool's bare name with no version or flag; this action takes $takes" >&2
          exit 1
          ;;
      esac
    done
    ;;
esac
if ! command -v mise > /dev/null 2>&1; then
  echo "::error::install-mise: mise is required on PATH; the caller must supply the declared mise client" >&2
  exit 1
fi
machine=$(uname -m)
case "$machine" in
  x86_64) suffix="" ;;
  aarch64 | arm64) suffix=-aarch64 ;;
  *)
    echo "this action installs the x86_64 and aarch64 builds alone, and .github/ci-tools.yaml holds no row for a $machine runner" >&2
    exit 1
    ;;
esac
row=mise$suffix
# This machine's rows of the tools asked for, in the table's order.
tool_rows=""
for tool in $table; do
  case "$wanted" in
    *" $tool "*) tool_rows+="${tool_rows:+ }$tool$suffix" ;;
  esac
done
# shellcheck source=.github/scripts/ci-tools.sh
. "$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh"
# This first read runs in this shell, so the row it caches serves the two reads after it,
# each in a command substitution of its own; where it refuses, the step ends on its refusal.
ci_tools_field "$row" version > /dev/null
version=$(ci_tools_field "$row" version)
digest=$(ci_tools_digest "$row")
# Block mise's GitHub API requests, and route release downloads through the same
# loopback seam that ci_tools_fetch uses when the caller supplies one.
replacements=$(jq -cn --arg base "${CI_TOOLS_GITHUB_BASE:-}" '
  {"regex:^https://api\\.github\\.com/": "http://127.0.0.1:9/"}
  + if $base == "" then {} else
      {"regex:^https://github\\.com/": (($base | sub("/+$"; "")) + "/")}
    end
')
{
  printf 'row=%s\n' "$row"
  printf 'version=%s\n' "$version"
  printf 'digest=%s\n' "$digest"
  printf 'tool_rows=%s\n' "$tool_rows"
  printf 'url_replacements=%s\n' "$replacements"
} >> "$GITHUB_OUTPUT"

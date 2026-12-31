#!/usr/bin/env bash
set -euo pipefail

[[ $# -eq 2 ]] || { echo 'usage: release-carry-legion-cli.sh <plugin> <package dir>' >&2; exit 2; }
plugin=$1 directory=$2
root=$(cd -- "$(dirname -- "$0")/../.." && pwd -P)
expect=${RUNNER_TEMP:?}/legion-cli-carry/$plugin
fail() { echo "::error::$plugin: $*" >&2; exit 1; }

version=$(jq -er '.legion_cli.resolved_version' <<< "${PLAN:?}")
rm -rf "$expect"
mkdir -p "$expect"
printf '%s\n' "$version" > "$expect/version"
[[ -n $version ]] || exit 0
case $(jq -er .legion_cli.state <<< "$PLAN") in
  reserved) jq -nj --argjson sums "${SUMS:-null}" '$sums | strings' > "$expect/SHA256SUMS" ;;
  skipped) jq -rj '.legion_cli.sums | strings' <<< "$PLAN" > "$expect/SHA256SUMS" ;;
  *) fail "the plan neither releases nor resolves the Legion CLI $version" ;;
esac
[[ -s $expect/SHA256SUMS ]] || fail "this run has no SHA256SUMS of the Legion CLI $version"
jq -r '.bin | type' "$directory/package.json" > "$expect/bin-type"
bun "$root/packages/legion-cli/carry.ts" "$plugin" "$directory" --version "$version" --sums "$expect/SHA256SUMS"

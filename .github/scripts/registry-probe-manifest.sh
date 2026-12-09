#!/usr/bin/env bash
# A controlled registry run copies changie's whole public, pinned release tarball.
# No executable from the probe is run. Reusing a whole asset keeps both consumers'
# digest contract unchanged; the run ID and attempt give only its tag a new name.
set -euo pipefail

if [ "$#" -ne 3 ] || [[ ! $1 =~ ^[0-9]+$ ]] || [[ ! $2 =~ ^[0-9]+$ ]]; then
  printf 'usage: registry-probe-manifest.sh <numeric run id> <numeric run attempt> <new output>\n' >&2
  exit 1
fi
out=$3
if [ -e "$out" ] || [ -L "$out" ]; then
  printf 'registry probe output already exists: %s\n' "$out" >&2
  exit 1
fi
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# The fetch helper, for the one mapping of a machine to its ORAS row the copier reads too.
# shellcheck source=.github/scripts/ci-tools.sh
. "$script_dir/ci-tools.sh"
if ! bootstrap=$(ci_tools_oras_row); then
  printf 'registry probe requires x86_64 or aarch64\n' >&2
  exit 1
fi
# The check above refuses any path that is there, a FIFO among them, which noclobber would open;
# noclobber refuses a regular file that appears between that check and the open. Any other
# failure of the open is the shell's own, which it prints.
set -o noclobber
if ! { exec 3>"$out"; }; then
  if [ -e "$out" ] || [ -L "$out" ]; then
    printf 'registry probe output already exists: %s\n' "$out" >&2
  else
    printf 'registry probe cannot create its output %s, for the reason the line above gives\n' "$out" >&2
  fi
  exit 1
fi
# JSON is also YAML and preserves the canonical fields without a second parser.
# Only the fixture bootstrap's second source changes, so it cannot write a tag.
if "${CI_TOOLS_CONFTEST:-conftest}" parse --parser yaml "$script_dir/../ci-tools.yaml" |
  jq -e --arg name "probe-$1-$2" --arg bootstrap "$bootstrap" '
    def row($name): [.tools[] | select(.name == $name)] |
      if length == 1 then .[0] else error("expected one canonical row: " + $name) end;
    {registry: .registry, tools: [
      (row("changie") | .name = $name),
      (row($bootstrap) | .second_source = "github-release" |
        .second_url = .primary | .second_member = .primary_member |
        del(.mirror_from, .mirror_member))
    ]}
  ' >&3; then
  exit 0
else
  status=$?
  rm -f -- "$out"
  exit "$status"
fi

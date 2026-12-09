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
case "$(uname -m)" in
  x86_64) bootstrap=oras ;;
  aarch64 | arm64) bootstrap=oras-aarch64 ;;
  *) printf 'registry probe requires x86_64 or aarch64\n' >&2; exit 1 ;;
esac
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# JSON is also YAML and preserves the canonical fields without a second parser.
# Only the fixture bootstrap's second source changes, so it cannot write a tag.
set -o noclobber
if ! { exec 3>"$out"; }; then
  printf 'registry probe output already exists: %s\n' "$out" >&2
  exit 1
fi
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

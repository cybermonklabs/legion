#!/usr/bin/env bash
# Run a recapture command that pmdoc's attribute-encoding capture records, at its own revision:
# "Run this command in a copy of the revision to capture, with the existing fixture." The copy is
# a git archive of the revision; where it has no harness, the harness and
# testdata/browser-attributes.json are copied in from <harness-rev>, as for the base capture.
#
# Usage: run-recapture.sh <repo> <code-rev> <harness-rev|own> <fixture.json> <out.json> <base> <rows> <reason>
#   <code-rev>      the revision the recapture command names
#   <harness-rev>   where the harness comes from, or `own` for the revision's own
#   <fixture.json>  the existing capture the command updates; it is copied, never written
#   <base> <rows> <reason>  PMDOC_CAPTURE_BASE, PMDOC_CAPTURE_ROWS and PMDOC_CAPTURE_REASON as recorded
# Needs git, go and sha256sum. Prints the inputs' SHA-256 and the output's.
set -euo pipefail

[ $# -eq 8 ] && [ -n "$7" ] || { sed -n '7,12p' "$0" >&2; exit 2; }
repo=$1 harness_rev=$3 fixture=$4 out=$5 base=$6 rows=$7 reason=$8
code=$(git -C "$repo" rev-parse --verify "$2^{commit}")
pmdoc=packages/envoy/internal/dispatch/pmdoc
copy=$(mktemp -d "${TMPDIR:-/tmp}/run-recapture.XXXXXX")
trap 'rm -rf -- "$copy"' EXIT

git -C "$repo" archive "$code" go.work go.work.sum packages/envoy packages/daemon/go.mod packages/daemon/go.sum |
  tar -x -C "$copy"
if [ "$harness_rev" != own ]; then
  harness_rev=$(git -C "$repo" rev-parse --verify "$harness_rev^{commit}")
  git -C "$repo" show "$harness_rev:$pmdoc/attribute_encodings_test.go" > "$copy/$pmdoc/attribute_encodings_test.go"
  git -C "$repo" show "$harness_rev:$pmdoc/testdata/browser-attributes.json" > "$copy/$pmdoc/testdata/browser-attributes.json"
fi
[ -f "$copy/$pmdoc/attribute_encodings_test.go" ] || { echo "run-recapture.sh: $code has no harness; name a <harness-rev>" >&2; exit 2; }
cp -- "$fixture" "$copy/$pmdoc/testdata/attribute-encodings.json"

echo "code $code"
echo "harness ${harness_rev} $(sha256sum < "$copy/$pmdoc/attribute_encodings_test.go" | cut -d' ' -f1)"
echo "fixture $(basename "$fixture") $(sha256sum < "$fixture" | cut -d' ' -f1)"
echo "PMDOC_CAPTURE_BASE=$base PMDOC_CAPTURE_ROWS=$rows PMDOC_CAPTURE_REASON=$reason"
(cd "$copy/packages/envoy" &&
  GOWORK=off PMDOC_CAPTURE_BASE=$base PMDOC_CAPTURE_ROWS=$rows PMDOC_CAPTURE_REASON=$reason \
    PMDOC_CAPTURE_ENCODINGS="$PWD/internal/dispatch/pmdoc/testdata/attribute-encodings.json" \
    go test -count=1 -run '^TestEveryAttributeEncodingIsTheBases$' ./internal/dispatch/pmdoc/)
cp -- "$copy/$pmdoc/testdata/attribute-encodings.json" "$out"
echo "output $(sha256sum < "$out" | cut -d' ' -f1) $out"

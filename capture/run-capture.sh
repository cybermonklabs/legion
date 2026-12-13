#!/usr/bin/env bash
# Run pmdoc's attribute-encoding capture (TestEveryAttributeEncodingIsTheBases) at a revision
# that lacks its harness, by the route its fixture documents: "Run this command in a git-archive
# copy of the base commit." The harness and browser-attributes.json, which that revision may lack,
# are copied in from named revisions; every other input is the revision's own.
#
# Usage: run-capture.sh <repo> <code-rev> <harness-rev> <browser-attributes-rev> <out.json> [fixtures.json]
#   <repo>                    a clone of cybermonklabs/legion that holds the three revisions
#   <code-rev>                the revision whose code reads and writes; also PMDOC_CAPTURE_BASE
#   <harness-rev>             the revision whose attribute_encodings_test.go runs
#   <browser-attributes-rev>  the revision whose testdata/browser-attributes.json is the input
#   <out.json>                where the capture is written; the committed fixture is never touched
#   [fixtures.json]           a testdata/fixtures.json to read in place of <code-rev>'s own
# With RUN_CAPTURE_PATCH naming a patch, the copy has it applied (`patch -p1`) before the run, and
# PMDOC_CAPTURE_BASE is <code-rev>+<the patch's name>.
# Needs git, go, patch and sha256sum. Prints the SHA-256 of each copied input and of the output.
set -euo pipefail

[ $# -ge 5 ] && [ $# -le 6 ] || { sed -n '6,15p' "$0" >&2; exit 2; }
repo=$1 out=$5 fixtures=${6:-} patch_file=${RUN_CAPTURE_PATCH:+$(realpath "$RUN_CAPTURE_PATCH")}
code=$(git -C "$repo" rev-parse --verify "$2^{commit}")
harness=$(git -C "$repo" rev-parse --verify "$3^{commit}")
browser=$(git -C "$repo" rev-parse --verify "$4^{commit}")
pmdoc=packages/envoy/internal/dispatch/pmdoc
copy=$(mktemp -d "${TMPDIR:-/tmp}/run-capture.XXXXXX")
trap 'rm -rf -- "$copy"' EXIT

git -C "$repo" archive "$code" go.work go.work.sum packages/envoy packages/daemon/go.mod packages/daemon/go.sum |
  tar -x -C "$copy"
git -C "$repo" show "$harness:$pmdoc/attribute_encodings_test.go" > "$copy/$pmdoc/attribute_encodings_test.go"
git -C "$repo" show "$browser:$pmdoc/testdata/browser-attributes.json" > "$copy/$pmdoc/testdata/browser-attributes.json"
[ -z "$fixtures" ] || cp -- "$fixtures" "$copy/$pmdoc/testdata/fixtures.json"
[ -z "$patch_file" ] || (cd "$copy" && patch -s -p1 < "$patch_file")
base=$code${patch_file:++$(basename "$patch_file")}

echo "code $code"
echo "patch ${patch_file:+$(basename "$patch_file") $(sha256sum < "$patch_file" | cut -d' ' -f1)}"
echo "harness $harness $(sha256sum < "$copy/$pmdoc/attribute_encodings_test.go" | cut -d' ' -f1)"
echo "browser-attributes $browser $(sha256sum < "$copy/$pmdoc/testdata/browser-attributes.json" | cut -d' ' -f1)"
echo "fixtures.json ${fixtures:-$code} $(sha256sum < "$copy/$pmdoc/testdata/fixtures.json" | cut -d' ' -f1)"

(cd "$copy/packages/envoy" &&
  PMDOC_CAPTURE_BASE=$base PMDOC_CAPTURE_ENCODINGS="$PWD/internal/dispatch/pmdoc/testdata/attribute-encodings.json" \
    go test -count=1 -run '^TestEveryAttributeEncodingIsTheBases$' ./internal/dispatch/pmdoc/)
cp -- "$copy/$pmdoc/testdata/attribute-encodings.json" "$out"
echo "output $(sha256sum < "$out" | cut -d' ' -f1) $out"

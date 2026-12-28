#!/usr/bin/env bash
# rules_go's own nogo drops a finding behind //nolint and passes on no file that the build leaves out.
# patches/rules_go-nogo-no-nolint.patch, -vet-files.patch and -read-file.patch change that, as go vet does.
set -euo pipefail
dir=${1:?usage: nogo-patches.test.sh <nogo findings directory>}
[ -d "$dir" ] || { echo "nogo-patches: $dir is no directory of nogo findings" >&2; exit 1; }
log=$(cat "$dir/nogo.log" 2>/dev/null || true)
printf 'nogo found:\n%s\n' "${log:-nothing}"

status=0
expect() {
  grep -q -E "(^|/)testdata/nogotest/$2:[0-9]+: .* \($3\)\$" <<<"$log" || { echo "FAIL: nogo does not report $1" >&2; status=1; }
}
expect 'the Printf behind //nolint:printf' 'nolint.go:6' printf
expect 'the Printf behind //nolint' 'nolint.go:7' printf
expect 'the //go:debug in a Go file that the build leaves out' 'left_out_darwin.go:1' directive
expect 'the //go:debug in an assembly file that the build leaves out' 'left_out_darwin.s:1' directive
exit "$status"

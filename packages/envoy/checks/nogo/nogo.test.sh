#!/usr/bin/env bash
# //bazel/go:nogo reports what go vet reports, which the patches to rules_go in patches/ keep true:
# a finding behind //nolint, and one in a file that the build leaves out.
set -euo pipefail
dir=${1:?usage: nogo.test.sh <nogo findings directory>}
planted=packages/envoy/checks/nogo/testdata/planted

[ -d "$dir" ] || { echo "nogo: $dir is no directory of nogo findings" >&2; exit 1; }
log=$(cat "$dir/nogo.log" 2>/dev/null || true)
echo "nogo's log of the planted package:"
printf '%s\n' "${log:-(none: nogo found nothing)}"

failed=0
want() {
  if grep -q -E "(^|/)$planted/$2" <<<"$log"; then
    echo "  PASS: $1"
  else
    echo "  FAIL: $1"
    failed=1
  fi
}
want "a wrong verb is reported" 'printf\.go:6:[0-9]+: .*Printf'
want "a wrong verb behind //nolint:printf is reported" 'printf\.go:7:[0-9]+: .*Printf'
want "a wrong verb behind //nolint is reported" 'printf\.go:8:[0-9]+: .*Printf'
want "a //go:debug line in a file for darwin is reported" 'debug_darwin\.go:1:[0-9]+: .*go:debug'
exit "$failed"

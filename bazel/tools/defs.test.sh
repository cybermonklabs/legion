#!/usr/bin/env bash
set -euo pipefail

root=${TEST_SRCDIR:?}/_main
host=${TEST_TMPDIR:?}/host
mkdir "$host"
cat >"$host/tar" <<'EOF'
#!/bin/sh
printf 'host tar ran\n'
EOF
chmod +x "$host/tar"

[ "$(PATH="$host:/usr/bin:/bin" tar --version)" = 'host tar ran' ]
status=0
output=$(PATH="/__legion_ci__:$host:/usr/bin:/bin" bash "$root/bazel/sh/test-path.sh" /bin/bash -c 'tar --version' 2>&1) || status=$?
if [ "$status" != 127 ] || [[ $output != 'tar: declare this tool in the Bazel test'* ]]; then
  printf 'expected the undeclared tar refusal (127), got %s: %s\n' "$status" "$output" >&2
  exit 1
fi

case $(command -v tar) in
  "$TEST_SRCDIR"/*) ;;
  *)
    echo 'declared tar did not resolve to a runfile' >&2
    exit 1
    ;;
esac
printf 'archive payload\n' >"$TEST_TMPDIR/payload"
tar -C "$TEST_TMPDIR" -cf "$TEST_TMPDIR/check.tar" payload
[ "$(tar -xOf "$TEST_TMPDIR/check.tar" payload)" = 'archive payload' ]

bunx=$(command -v bunx) || {
  echo 'declared Bun did not provide bunx' >&2
  exit 1
}
case "$bunx" in
  "$TEST_SRCDIR"/*) ;;
  *)
    echo 'declared bunx did not resolve to a runfile' >&2
    exit 1
    ;;
esac
[ "$(readlink -f -- "$bunx")" = "$(readlink -f -- "$(command -v bun)")" ]
bunx --help >/dev/null

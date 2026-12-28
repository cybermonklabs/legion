#!/usr/bin/env bash
set -euo pipefail
trap 'printf "defs_test: line %s exited %s: %s\n" "$LINENO" "$?" "$BASH_COMMAND" >&2' ERR

fail() {
  printf 'defs_test: %s\n' "$1" >&2
  exit 1
}

root=${TEST_SRCDIR:?}/_main
host=${TEST_TMPDIR:?}/host
mkdir "$host"
cat >"$host/tar" <<'EOF'
#!/bin/sh
printf 'host tar ran\n'
EOF
chmod +x "$host/tar"

host_tar=$(PATH="$host:/usr/bin:/bin" tar --version)
[ "$host_tar" = 'host tar ran' ] || fail "refusal check: the host tar stub did not run, so the refusal would prove nothing; tar --version printed: $host_tar"
status=0
output=$(PATH="/__legion_ci__:$host:/usr/bin:/bin" bash "$root/bazel/sh/test-path.sh" /bin/bash -c 'tar --version' 2>&1) || status=$?
if [ "$status" != 127 ] || [[ $output != 'tar: declare this tool in the Bazel test'* ]]; then
  fail "refusal check: expected test-path.sh to refuse the undeclared tar (127), got $status: $output"
fi

declared_tar=$(command -v tar) || fail 'declared tar check: no tar on PATH'
case $declared_tar in
  "$TEST_SRCDIR"/*) ;;
  *) fail "declared tar check: tar is $declared_tar, not a runfile under $TEST_SRCDIR" ;;
esac
printf 'archive payload\n' >"$TEST_TMPDIR/payload"
tar -C "$TEST_TMPDIR" -cf "$TEST_TMPDIR/check.tar" payload || fail 'declared tar check: tar did not write the archive'
payload=$(tar -xOf "$TEST_TMPDIR/check.tar" payload) || fail 'declared tar check: tar did not read the archive back'
[ "$payload" = 'archive payload' ] || fail "declared tar check: the archive gave back: $payload"

bunx=$(command -v bunx) || fail 'declared bunx check: the declared Bun put no bunx on PATH'
case $bunx in
  "$TEST_SRCDIR"/*) ;;
  *) fail "declared bunx check: bunx is $bunx, not a runfile under $TEST_SRCDIR" ;;
esac
bun=$(command -v bun) || fail 'declared bunx check: no bun on PATH'
# @bun//:bunx is a symlink to bun. Remote execution sends a symlinked source file as a copy of
# its target, so there bunx is a file of its own, and only its bytes show it is the declared bun.
cmp -s -- "$bunx" "$bun" || fail "declared bunx check: $bunx is not the declared bun, $bun"
bunx --help >/dev/null || fail 'declared bunx check: bunx --help failed'

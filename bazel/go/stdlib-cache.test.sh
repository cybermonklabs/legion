#!/usr/bin/env bash
set -euo pipefail

cd "$TEST_TMPDIR"
go mod init example.org/fixture
printf 'package fixture\nimport "testing"\nfunc TestFixture(test *testing.T) {}\n' > fixture_test.go

cat > record-vet <<'EOF'
#!/bin/sh
set -eu
if [ "${1##*/}" = vet ] && [ -n "${TOOLEXEC_IMPORTPATH:-}" ]; then
  printf '%s\n' "${TOOLEXEC_IMPORTPATH%% *}" >> "$TEST_TMPDIR/vetted"
fi
exec "$@"
EOF
chmod +x record-vet
: > vetted
go test -c -o /dev/null -toolexec "$PWD/record-vet" .
printf 'example.org/fixture\n' > expected
diff -u expected vetted

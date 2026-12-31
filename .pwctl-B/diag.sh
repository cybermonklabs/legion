#!/usr/bin/env bash
# Diagnostic run of two sandbox tests with logging edits: bash .pwctl-B/diag.sh
set -u
out=$(mktemp -d "${TMPDIR:-/tmp}/pwdiag.XXXXXX") || exit 2
printf 'PWD %s head=%s\n' "$(date -u +%H:%M:%SZ)" "$(git rev-parse HEAD)"
(cd packages/daemon && go test ./internal/runtime/sandbox -count=1 -v -timeout 10m \
	-run '^(TestCarriedScopedCodexIssueWaitsForTheDestinationCacheBeforeRelabel|TestAnOrphanRootKeepsTheSandboxItsOldTreeLeft)$' >"$out/diag.log" 2>&1)
printf 'PWD %s go test exit=%s\n' "$(date -u +%H:%M:%SZ)" "$?"
grep -E 'DIAG|--- (FAIL|PASS)|_test\.go:[0-9]+: |^(ok|FAIL|panic)' "$out/diag.log" | cut -c1-1500 | sed 's/^/PWD | /'

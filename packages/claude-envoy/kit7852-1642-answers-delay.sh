#!/usr/bin/env bash
# INFRA-7852 found row 1642, control of mode 2 (scratch commit only, never merged; the same bytes
# at the base and the head). package.json's test:alone runs this file in place of its five files:
# answers-claude.test.ts's startup row alone, with a `bun` first on PATH that starts the plugin's
# answers hook (`bun <plugin>/dist/session-hook.js answers`) 6 s late, past the 5 s `timeout`
# hooks/hooks.json gives it, as a starved Bun start-up does. Every other bun command passes
# straight through. The test hands Claude Code its own PATH (setUp), so the hook Claude Code
# starts finds this bun. Bun hands the target's JUnit flags to a script's last command, so they
# arrive here as "$@" and go to bun test.
set -uo pipefail
DELAY_S=6
real=$(command -v bun)
shim=$(mktemp -d)
cat >"$shim/bun" <<EOF
#!/usr/bin/env bash
if [ "\${2:-}" = answers ] && [ "\${1##*/}" = session-hook.js ]; then
	echo "kit7852-1642: the answers hook starts $DELAY_S s late" >&2
	sleep $DELAY_S
fi
exec "$real" "\$@"
EOF
chmod +x "$shim/bun"
PATH="$shim:$PATH" bun test --timeout=150000 --preload @legion/test-fixtures/row-deadline \
	-t 'startup: the first Messages request' tests/answers-claude.test.ts "$@"
code=$?
# The target fails when the command leaves anything in its own TMPDIR (--tmpdir-left-empty).
rm -rf "$shim"
exit "$code"

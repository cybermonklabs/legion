#!/usr/bin/env bash
# INFRA-7852 found row 1642, control of mode 1 (scratch commit only, never merged; the same bytes
# at the base and the head). package.json's test:alone runs this file in place of its five files:
# answers-claude.test.ts's startup row alone, with Claude Code's own process (LEGION_TEST_CLAUDE)
# held to ON_MS of every PERIOD_MS of wall time: a fixed cap on the process alone, set by
# SIGSTOP and SIGCONT, since the build pod's cgroup tree is read-only (no cpu.max of its own). What
# Claude Code starts (its hooks, its MCP server) is not stopped, so the hooks' own bounds, which
# mode 2's control covers, do not decide this run. README.md says why ON_MS/PERIOD_MS puts the
# base's run past its 60 s spawn timeout and the head's inside the row's deadline. Bun hands the
# target's JUnit flags to a script's last command, so they arrive here as "$@" and go to bun test.
set -uo pipefail
ON_MS=${KIT_ON_MS:-16}
PERIOD_MS=1000
on=$(printf '0.%03d' "$ON_MS")
off=$(printf '0.%03d' "$((PERIOD_MS - ON_MS))")
wrap=$(mktemp -d)
cat >"$wrap/claude" <<EOF
#!/usr/bin/env bash
"$LEGION_TEST_CLAUDE" "\$@" &
pid=\$!
# Bun's spawn timeout sends SIGTERM to this wrapper: Claude Code gets it, running.
trap 'kill -CONT \$pid 2>/dev/null; kill -TERM \$pid 2>/dev/null' TERM
(
	while kill -STOP \$pid 2>/dev/null; do
		sleep $off
		kill -CONT \$pid 2>/dev/null || break
		sleep $on
	done
) &
duty=\$!
while :; do
	wait \$pid
	code=\$?
	kill -0 \$pid 2>/dev/null || break
done
kill \$duty 2>/dev/null
wait \$duty 2>/dev/null
exit \$code
EOF
chmod +x "$wrap/claude"
echo "kit7852-1642: Claude Code's own process runs $ON_MS ms of every $PERIOD_MS ms"
LEGION_TEST_CLAUDE="$wrap/claude" bun test --timeout=150000 \
	--preload @legion/test-fixtures/row-deadline -t 'startup: the first Messages request' \
	tests/answers-claude.test.ts "$@"
code=$?
# The target fails when the command leaves anything in its own TMPDIR (--tmpdir-left-empty).
rm -rf "$wrap"
exit "$code"

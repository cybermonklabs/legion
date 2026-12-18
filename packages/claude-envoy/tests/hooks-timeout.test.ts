import { expect, test } from "bun:test"
import codexHooks from "../codex/hooks/hooks.json" with { type: "json" }
import hooks from "../hooks/hooks.json" with { type: "json" }
import { LONGEST_DEVICE_LOGIN_HOLD_MS } from "./device-login-hooks"

// The open-asks and dispatch-first hooks resolve Dispatch before they write anything, and a `!`
// dispatch.token runs for up to 10 s (envoy-client's COMMAND_TIMEOUT_MS) in that hook's own
// process, after Bun has started. A host's `timeout` is in seconds; a hook it kills first loses
// the open-asks summary or the dispatch-first context silently, so each of those outlasts the
// command with room for start-up: 20 s. The stop-open-asks hook resolves Dispatch the same way and
// then reads the open asks under the read's 3 s (OPEN_ASKS_TIMEOUT_MS), so the 10 s command, that
// read and Bun's start-up fit in the same 20 s: a turn's end killed before it prints would lose the
// reminder silently. Codex's session-start hook records the thread under a 3 s gate and then
// resolves Dispatch and reads the open asks as open-asks does, in the same 20 s.
//
// Those three, and open-asks, read Dispatch in their own process, so their own trade may refresh
// this machine's device login, and one still holding the login's lock once its output is out runs
// until the lock is let go (`endOnceWritten`): a host that kills it first, as both do at the
// timeout (Codex sends SIGKILL to the hook's process group and drops its output), would cut a
// refresh that spent the login's refresh token. So each gets the lock's longest hold on top of its
// 20 s: LONGEST_DEVICE_LOGIN_HOLD_MS, 60 s, the trade's 30 s attempt and a refresh of two 15 s
// sends after it.
//
// The answers hook prints and exits within its own bound, under 1 s from its start
// (`ANSWERS_BY_MS`, then `ANSWERS_SETTLE_MS`, in hooks/session-hook.ts): a token command and a
// device login's trade run in a detached refresher process it stops waiting for, so it gets the
// short bound, room for a slow start-up only. The session-title hook resolves nothing and makes no
// network call while Claude Code blocks the prompt on it, so it gets the short bound too, and a
// bundle of its own. Codex's session-end hook only marks the thread ended. The arguments are pinned
// whole here, since which file each hook runs is half of what this row guards.
const RESOLVES_S = 20
const TRADES_S = RESOLVES_S + LONGEST_DEVICE_LOGIN_HOLD_MS / 1000

test("each Claude Code hook runs its own bundle, with the timeout its work needs: 80 s for the hooks whose own trade can hold the device-login lock, 20 s for dispatch-first, 5 s for answers and session-title", () => {
  expect(TRADES_S).toBe(80)
  const commands = Object.values(hooks.hooks).flatMap((matchers) =>
    matchers.flatMap((matcher) => matcher.hooks.map((hook) => [hook.args, hook.timeout])),
  )
  const bundle = (name: string) => `\${CLAUDE_PLUGIN_ROOT}/dist/${name}.js`
  expect(commands).toEqual([
    [[bundle("session-hook"), "open-asks"], TRADES_S],
    [[bundle("session-hook"), "dispatch-first"], RESOLVES_S],
    [[bundle("session-hook"), "answers"], 5],
    [[bundle("session-hook"), "dispatch-first"], RESOLVES_S],
    [[bundle("session-hook"), "answers"], 5],
    [[bundle("session-title-hook")], 5],
    [[bundle("session-hook"), "stop-open-asks"], TRADES_S],
  ])
})

test("each Codex hook runs its own bundle, with the timeout its work needs: 80 s for the hooks whose own trade can hold the device-login lock", () => {
  const commands = Object.values(codexHooks.hooks).flatMap((matchers) =>
    matchers.flatMap((matcher) => matcher.hooks.map((hook) => [hook.command, hook.timeout])),
  )
  const bundle = (name: string) => `bun "\${PLUGIN_ROOT}/dist/${name}.js"`
  expect(commands).toEqual([
    [`${bundle("codex-hook")} session-start`, TRADES_S],
    [`${bundle("session-hook")} dispatch-first --host codex`, RESOLVES_S],
    [`${bundle("session-hook")} answers --host codex`, 5],
    [`${bundle("codex-hook")} session-end`, 3],
    [bundle("codex-tool-hook"), 10],
    [`${bundle("session-hook")} stop-open-asks --host codex`, TRADES_S],
  ])
})

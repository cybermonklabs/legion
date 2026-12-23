import { expect, test } from "bun:test"
import codexHooks from "../codex/hooks/hooks.json" with { type: "json" }
import hooks from "../hooks/hooks.json" with { type: "json" }

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
// If this test fails because it is brittle, delete it.
test("each hook runs its own bundle, with the timeout its work needs: 20 s for the hooks that run a token command, 5 s for answers and session-title", () => {
||||||| 31582146
// The open-asks and dispatch-first hooks resolve Dispatch before they write anything, and a `!`
// dispatch.token runs for up to 10 s (envoy-client's COMMAND_TIMEOUT_MS) in that hook's own
// process, after Bun has started. Claude Code's `timeout` is in seconds; a hook it kills first loses
// the open-asks summary or the dispatch-first context silently, so each of those outlasts the
// command with room for start-up. The stop-open-asks hook resolves Dispatch the same way and then
// reads the open asks under the read's 3 s (OPEN_ASKS_TIMEOUT_MS), so the 10 s command, that read
// and Bun's start-up fit in the same 20 s: a turn's end killed before it prints would lose the
// reminder silently. A read with this machine's device login is the detached reader's
// (hooks/detached-reader.ts), which these hooks wait on within the same read bound. The answers hook
// prints and exits within its own bound, under 1 s from its start (`ANSWERS_BY_MS`, then
// `ANSWERS_SETTLE_MS`, in hooks/session-hook.ts: a token command and a device login's trade run in
// the reader, which it stops waiting for), so it gets the short bound, room for a slow start-up
// only. The session-title hook resolves nothing and makes no network call while Claude Code blocks
// the prompt on it, so it gets the short bound too, and a bundle of its own: the arguments are
// pinned whole here, since which file each hook runs is half of what this row guards.
test("each hook runs its own bundle, with the timeout its work needs: 20 s for the hooks that run a token command, 5 s for answers and session-title", () => {
=======
// The open-asks and dispatch-first hooks resolve Dispatch before they write anything, and a `!`
// dispatch.token runs for up to 10 s (envoy-client's COMMAND_TIMEOUT_MS) in that hook's own
// process, after Bun has started. Claude Code's `timeout` is in seconds; a hook it kills first loses
// the open-asks summary or the dispatch-first context silently, so each of those outlasts the
// command with room for start-up. The stop-open-asks hook resolves Dispatch the same way and then
// reads the open asks under the read's 3 s (OPEN_ASKS_TIMEOUT_MS), so the 10 s command, that read
// and Bun's start-up fit in the same 20 s: a turn's end killed before it prints would lose the
// reminder silently. A read with this machine's device login is the detached reader's
// (hooks/detached-reader.ts), which these hooks wait on within the same read bound. The answers hook
// prints and exits within its own bound, under 1 s from its start (`ANSWERS_BY_MS`, then
// `ANSWERS_SETTLE_MS`, in hooks/session-hook.ts: a token command and a device login's trade run in
// the reader, which it stops waiting for), and when Bun's start-up alone takes longer it prints
// `ANSWERS_LEAST_WAIT_MS` after its own code begins, so the list still reaches the session. Its
// `timeout` is the 20 s of the hooks beside it at SessionStart and SubagentStart all the same: the
// `timeout` counts Bun's start-up of the hook, which on a starved host takes seconds, and a hook
// cancelled before it exits loses its list. Where Bun starts it later than the hooks beside it,
// the session waits for it, up to 20 s. The session-title hook resolves nothing and makes
// no network call while Claude Code blocks the prompt on it, so it gets the short bound, and a
// bundle of its own: the arguments are pinned whole here, since which file each hook runs is half
// of what this row guards.
test("each hook runs its own bundle, with the timeout its work needs: 20 s for the SessionStart, SubagentStart and Stop hooks, 5 s for session-title", () => {
>>>>>>> f18118e6
  const commands = Object.values(hooks.hooks).flatMap((matchers) =>
    matchers.flatMap((matcher) => matcher.hooks.map((hook) => [hook.args, hook.timeout])),
  )
  const bundle = (name: string) => `\${CLAUDE_PLUGIN_ROOT}/dist/${name}.js`
  expect(commands).toEqual([
    [[bundle("session-hook"), "open-asks"], 20],
    [[bundle("session-hook"), "dispatch-first"], 20],
    [[bundle("session-hook"), "answers"], 20],
    [[bundle("session-hook"), "dispatch-first"], 20],
    [[bundle("session-hook"), "answers"], 20],
    [[bundle("session-title-hook")], 5],
    [[bundle("session-hook"), "stop-open-asks"], 20],
  ])
})

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
// If this test fails because it is brittle, delete it.
||||||| 31582146
// Codex's session-start hook records the thread under a 3 s gate and then resolves Dispatch and
// reads the open asks as open-asks does, so it gets open-asks' 20 s; its session-end hook only
// marks the thread ended, and its tool hook reads the session's inbox from files.
=======
// Codex's session-start hook records the thread under a 3 s gate and then resolves Dispatch and
// reads the open asks as open-asks does, so it gets open-asks' 20 s; its session-end hook only
// marks the thread ended, and its tool hook reads the session's inbox from files. Its answers hook
// gets the 20 s of the two SessionStart hooks beside it for the reason above: Codex's `timeout`
// counts Bun's start-up too.
>>>>>>> f18118e6
test("each Codex hook runs its own bundle, with the timeout its work needs", () => {
  const commands = Object.values(codexHooks.hooks).flatMap((matchers) =>
    matchers.flatMap((matcher) => matcher.hooks.map((hook) => [hook.command, hook.timeout])),
  )
  const bundle = (name: string) => `bun "\${PLUGIN_ROOT}/dist/${name}.js"`
  expect(commands).toEqual([
    [`${bundle("codex-hook")} session-start`, 20],
    [`${bundle("session-hook")} dispatch-first --host codex`, 20],
    [`${bundle("session-hook")} answers --host codex`, 20],
    [`${bundle("codex-hook")} session-end`, 3],
    [bundle("codex-tool-hook"), 10],
    [`${bundle("session-hook")} stop-open-asks --host codex`, 20],
  ])
})

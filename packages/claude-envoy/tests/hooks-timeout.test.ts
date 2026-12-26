import { expect, test } from "bun:test"
import codexHooks from "../codex/hooks/hooks.json" with { type: "json" }
import hooks from "../hooks/hooks.json" with { type: "json" }

// If this test fails because it is brittle, delete it.
test("each hook runs its own bundle, with the timeout its work needs: 20 s for the SessionStart, SubagentStart, PreToolUse and Stop hooks, 5 s for session-title", () => {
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
    [[bundle("session-hook"), "no-native-ask"], 20],
    [[bundle("session-title-hook")], 5],
    [[bundle("session-hook"), "stop-open-asks"], 20],
  ])
})

// If this test fails because it is brittle, delete it.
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
    [`${bundle("session-hook")} no-native-ask --host codex`, 20],
    [bundle("codex-tool-hook"), 10],
    [`${bundle("session-hook")} stop-open-asks --host codex`, 20],
  ])
})

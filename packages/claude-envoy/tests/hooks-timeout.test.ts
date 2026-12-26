import { expect, test } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { runningBunFirst } from "@legion/test-fixtures/bun-child-environment"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import codexHooks from "../codex/hooks/hooks.json" with { type: "json" }
import hooks from "../hooks/hooks.json" with { type: "json" }

const makeScratch = temporaryDirectories("codex-hook-launch", { root: bunModuleRoot() })

// If this test fails because it is brittle, delete it.
test("each hook runs its own bundle, with the timeout its work needs: 20 s for the SessionStart, SubagentStart and Stop hooks, 5 s for session-title", () => {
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

test("Codex hooks run in the checkout with their own bundles and deadlines, without loading checkout Bun settings", async () => {
  const root = makeScratch()
  const plugin = join(root, "plugin with spaces")
  const checkout = join(root, "checkout")
  await mkdir(join(plugin, "dist"), { recursive: true })
  await mkdir(checkout)
  await writeFile(join(checkout, ".env"), "CODEX_HOOK_TEST_ENV=loaded\n")
  await writeFile(join(checkout, "bunfig.toml"), 'preload = ["./preload.js"]\n')
  await writeFile(join(checkout, "preload.js"), 'process.env.CODEX_HOOK_TEST_PRELOAD = "loaded"\n')
  for (const bundle of ["codex-hook", "session-hook", "codex-tool-hook"]) {
    await writeFile(join(plugin, "dist", `${bundle}.js`), `
      const { CODEX_HOOK_TEST_ENV, CODEX_HOOK_TEST_PRELOAD } = process.env
      console.log(JSON.stringify({
        cwd: process.cwd(),
        launch: [${JSON.stringify(bundle)}, process.argv.slice(2), CODEX_HOOK_TEST_ENV ?? null, CODEX_HOOK_TEST_PRELOAD ?? null],
      }))
    `)
  }
  const { CODEX_HOOK_TEST_ENV: _env, CODEX_HOOK_TEST_PRELOAD: _preload, ...env } = process.env
  async function run(command: string) {
    const child = Bun.spawn(["sh", "-c", command], {
      cwd: checkout,
      env: { ...env, PATH: runningBunFirst(), PLUGIN_ROOT: plugin },
      stdout: "pipe",
      stderr: "pipe",
    })
    const [code, stdout, stderr] = await Promise.all([
      child.exited, new Response(child.stdout).text(), new Response(child.stderr).text(),
    ])
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" })
    const { cwd, launch } = JSON.parse(stdout) as { cwd: string; launch: unknown }
    expect(cwd).toBe(checkout)
    return launch
  }
  expect(await run('bun "${PLUGIN_ROOT}/dist/codex-hook.js"')).toEqual(["codex-hook", [], "loaded", "loaded"])
  const launches: Record<string, (readonly [number, unknown])[]> = {}
  for (const [event, matchers] of Object.entries(codexHooks.hooks)) {
    const eventLaunches: (readonly [number, unknown])[] = []
    for (const { hooks: commands } of matchers) {
      for (const { command, timeout } of commands) {
        eventLaunches.push([timeout, await run(command)])
      }
    }
    launches[event] = eventLaunches
  }
  expect(launches).toEqual({
    SessionStart: [
      [20, ["codex-hook", ["session-start"], null, null]],
      [20, ["session-hook", ["dispatch-first", "--host", "codex"], null, null]],
      [20, ["session-hook", ["answers", "--host", "codex"], null, null]],
    ],
    SessionEnd: [[3, ["codex-hook", ["session-end"], null, null]]],
    PostToolUse: [[10, ["codex-tool-hook", [], null, null]]],
    Stop: [[20, ["session-hook", ["stop-open-asks", "--host", "codex"], null, null]]],
  })
})

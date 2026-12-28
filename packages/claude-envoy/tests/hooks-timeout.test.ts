import { expect, test } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { runningBunFirst } from "@legion/test-fixtures/bun-child-environment"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import codexHooks from "../codex/hooks/hooks.json" with { type: "json" }
import { SESSION_END_HOOK_TIMEOUT_MS } from "../hooks/codex-hook-bounds"
import hooks from "../hooks/hooks.json" with { type: "json" }
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const makeScratch = temporaryDirectories("codex-hook-launch", { root: bunModuleRoot() })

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

type HookLaunch = {
  bundle: string
  args: string[]
  checkoutEnv: string | null
  checkoutPreload: string | null
}

test("Codex hooks run in the checkout with their own bundles and deadlines, without loading checkout Bun settings", async () => {
  const root = makeScratch()
  const plugin = join(root, "plugin with spaces")
  const checkout = join(root, "checkout")
  const home = join(root, "home")
  await mkdir(join(plugin, "dist"), { recursive: true })
  await Promise.all([mkdir(checkout), mkdir(home)])
  await writeFile(join(checkout, ".env"), "CODEX_HOOK_TEST_ENV=loaded\n")
  await writeFile(join(checkout, "bunfig.toml"), 'preload = ["./preload.js"]\n')
  await writeFile(join(checkout, "preload.js"), 'process.env.CODEX_HOOK_TEST_PRELOAD = "loaded"\n')
  for (const bundle of ["codex-hook", "session-hook", "codex-tool-hook"]) {
    await writeFile(join(plugin, "dist", `${bundle}.js`), `
      const { CODEX_HOOK_TEST_ENV, CODEX_HOOK_TEST_PRELOAD } = process.env
      console.log(JSON.stringify({
        cwd: process.cwd(),
        bundle: ${JSON.stringify(bundle)},
        args: process.argv.slice(2),
        checkoutEnv: CODEX_HOOK_TEST_ENV ?? null,
        checkoutPreload: CODEX_HOOK_TEST_PRELOAD ?? null,
      }))
    `)
  }
  async function run(command: string): Promise<HookLaunch> {
    const child = Bun.spawn(["/bin/sh", "-c", command], {
      cwd: checkout,
      env: {
        HOME: home,
        XDG_CONFIG_HOME: join(home, ".config"),
        PATH: runningBunFirst(),
        PLUGIN_ROOT: plugin,
        ...NO_TRANSPILER_CACHE,
      },
      stdout: "pipe",
      stderr: "pipe",
    })
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ])
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" })
    const { cwd, ...launch } = JSON.parse(stdout) as HookLaunch & { cwd: string }
    expect(cwd).toBe(checkout)
    return launch
  }
  expect(await run('bun "${PLUGIN_ROOT}/dist/codex-hook.js"')).toEqual({
    bundle: "codex-hook",
    args: [],
    checkoutEnv: "loaded",
    checkoutPreload: "loaded",
  })
  const launches: Record<string, (HookLaunch & { timeout: number })[]> = {}
  for (const [event, matchers] of Object.entries(codexHooks.hooks)) {
    const eventLaunches = []
    for (const { hooks: commands } of matchers) {
      for (const { command, timeout, type } of commands) {
        expect(type).toBe("command")
        const launch = await run(command)
        eventLaunches.push({ timeout, ...launch })
      }
    }
    launches[event] = eventLaunches
  }
  const isolated = { checkoutEnv: null, checkoutPreload: null }
  expect(SESSION_END_HOOK_TIMEOUT_MS).toBe(3_000)
  expect(launches).toEqual({
    SessionStart: [
      { timeout: 20, bundle: "codex-hook", args: ["session-start"], ...isolated },
      { timeout: 20, bundle: "session-hook", args: ["dispatch-first", "--host", "codex"], ...isolated },
      { timeout: 20, bundle: "session-hook", args: ["answers", "--host", "codex"], ...isolated },
    ],
    SessionEnd: [{ timeout: 3, bundle: "codex-hook", args: ["session-end"], ...isolated }],
    PostToolUse: [{ timeout: 10, bundle: "codex-tool-hook", args: [], ...isolated }],
    UserPromptSubmit: [{ timeout: 10, bundle: "codex-tool-hook", args: [], ...isolated }],
    Stop: [
      { timeout: 20, bundle: "session-hook", args: ["stop-open-asks", "--host", "codex"], ...isolated },
    ],
  })
})

test("each Codex hook runs its own bundle, with the timeout its work needs", () => {
  const commands = Object.values(codexHooks.hooks).flatMap((matchers) =>
    matchers.flatMap((matcher) => matcher.hooks.map((hook) => [hook.command, hook.timeout])),
  )
  const bundle = (name: string) =>
    `bun --no-env-file --config=/dev/null "\${PLUGIN_ROOT}/dist/${name}.js"`
  expect(commands).toEqual([
    [`${bundle("codex-hook")} session-start`, 20],
    [`${bundle("session-hook")} dispatch-first --host codex`, 20],
    [`${bundle("session-hook")} answers --host codex`, 20],
    [`${bundle("codex-hook")} session-end`, 3],
    [bundle("codex-tool-hook"), 10],
    [bundle("codex-tool-hook"), 10],
    [`${bundle("session-hook")} stop-open-asks --host codex`, 20],
  ])
})

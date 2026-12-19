import { afterEach, beforeAll, expect, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { mkdirSync } from "node:fs"
import { join, resolve } from "node:path"
import { writingRulesCompactions } from "@legion/envoy-client/dispatch-session-state"
import {
  RULES_MARKER,
  rulesCliChild,
  writingRulesEnvironment,
  writingRulesStandin,
} from "@legion/envoy-client/test/writing-rules"
import { type Cleanup, messageStream, serveStandin } from "@legion/pi-shared/test/omp-harness"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { claudeStreamSession } from "./claude-stream"

const claude = process.env["LEGION_TEST_CLAUDE"]
const onActions = process.env["GITHUB_ACTIONS"] === "true"
const skipped = claude === undefined && !onActions
const released = process.env["LEGION_TEST_CLAUDE_PLUGIN_DIR"]
const builtPlugin = temporaryDirectory("written-rules-claude-plugin")
const makeRoot = temporaryDirectories("written-rules-claude")
const cleanup: Cleanup = []
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step()
})
beforeAll(async () => {
  if (skipped || released !== undefined) return
  // This is the program the real-host check drives, built only when that check runs.
  const child = Bun.spawn([process.execPath, "scripts/build.ts", "--out", builtPlugin], {
    cwd: resolve(import.meta.dir, ".."),
    stdout: "pipe",
    stderr: "pipe",
  })
  const outcome = Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ])
  try {
    const [code, stdout, stderr] = await settled("the candidate Claude plugin to build", outcome)
    if (code !== 0) throw new Error(`plugin build failed (${code}): ${stdout}\n${stderr}`)
  } finally {
    if (child.exitCode === null) child.kill("SIGKILL")
    await child.exited
  }
})

test.skipIf(skipped)(
  "a real Claude /compact restores exactly one written-rules refusal for the CLI's overridden session",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const root = makeRoot(),
      session = randomUUID(),
      override = `rules-${session}`
    const dispatch = writingRulesStandin(),
      server = dispatch.serve()
    cleanup.push(async () => {
      server.stop()
    })
    let modelCalls = 0
    const { base } = serveStandin(cleanup, (url) => {
      if (url.pathname.endsWith("/messages")) {
        modelCalls++
        return new Response(
          messageStream(
            [{ type: "text", text: "The conversation covered deployment and rollback." }],
            `rules-${modelCalls}`,
          ),
          { headers: { "content-type": "text/event-stream" } },
        )
      }
      return Response.json({ data: [] })
    })
    const home = join(root, "home"),
      config = join(root, "claude"),
      work = join(root, "work")
    for (const dir of [home, config, work]) mkdirSync(dir, { recursive: true })
    const env = writingRulesEnvironment(root, server.url, {
      HOME: home,
      ENVOY_SESSION_ID: override,
      CLAUDE_CODE_SESSION_ID: session,
      DISPATCH_HOST: "claude",
      CLAUDE_CONFIG_DIR: config,
      ANTHROPIC_BASE_URL: base,
      ANTHROPIC_API_KEY: `sk-ant-${fixtureSecret("api")}`,
      CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: "1",
    })
    const host = claudeStreamSession(
      { work, env },
      [
        claude,
        "--plugin-dir",
        released ?? builtPlugin,
        "--permission-mode",
        "bypassPermissions",
        "-p",
        "--input-format",
        "stream-json",
        "--output-format",
        "stream-json",
        "--verbose",
        "--replay-user-messages",
        "--session-id",
        session,
      ],
      cleanup,
    )
    await host.turn("Discuss the deployment.")
    await host.turn("Discuss the rollback.")
    const first = await rulesCliChild(root, server.url, {
      DISPATCH_HOST: "claude",
      CLAUDE_CODE_SESSION_ID: session,
      ENVOY_SESSION_ID: override,
    })
    expect(first.code).toBe(1)
    expect(first.stdout).toContain(RULES_MARKER)
    expect(
      (
        await rulesCliChild(root, server.url, {
          DISPATCH_HOST: "claude",
          CLAUDE_CODE_SESSION_ID: session,
          ENVOY_SESSION_ID: override,
        })
      ).code,
    ).toBe(0)
    const before = modelCalls
    await host.turn("/compact")
    expect(modelCalls).toBeGreaterThan(before)
    await until(
      "Claude's completed compaction hook to append for the overridden CLI session",
      () => writingRulesCompactions(join(root, "state", "sessions", override)) === 1,
    )
    const next = await rulesCliChild(root, server.url, {
      DISPATCH_HOST: "claude",
      CLAUDE_CODE_SESSION_ID: session,
      ENVOY_SESSION_ID: override,
    })
    expect(next.code).toBe(1)
    expect(next.stdout).toContain(RULES_MARKER)
    expect(
      (
        await rulesCliChild(root, server.url, {
          DISPATCH_HOST: "claude",
          CLAUDE_CODE_SESSION_ID: session,
          ENVOY_SESSION_ID: override,
        })
      ).code,
    ).toBe(0)
    expect(dispatch.posted()).toHaveLength(2)
    expect(dispatch.asked("/api/v1/writing-rules")).toHaveLength(2)
    expect(writingRulesCompactions(join(root, "state", "sessions", session))).toBe(0)
  },
)

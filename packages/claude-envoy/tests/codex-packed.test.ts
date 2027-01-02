import { afterAll, beforeAll, expect, test } from "bun:test"
import { mkdir, mkdtemp, readdir, readFile, rm, stat, symlink, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { dirname, join, resolve } from "node:path"
import {
  stubDeviceLoginBroker,
  writeDeviceLoginFile,
} from "@legion/cipher-client/test/device-logins"
import type { OpenAsk, OpenAsksResponse } from "@legion/contracts"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { settled } from "@legion/test-fixtures/wait"
import { codexInboxDirectory, putInbox, takenBy } from "../src/codex/codex-inbox"
import { codexServerReceived } from "../src/codex/codex-standby"
import { THREAD } from "./codex-native-session"
import { codexConversations } from "./codex-record-fixture"
import { readerDone } from "./device-login-hooks"
import { FakeNatsServer } from "./fake-nats-server"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")
const openConversation = codexConversations()

type Run = { readonly exitCode: number; readonly stdout: string; readonly stderr: string }

async function run(
  command: string[],
  cwd: string,
  env: Record<string, string | undefined> = process.env,
): Promise<Run> {
  const child = Bun.spawn(command, { cwd, env, stdout: "pipe", stderr: "pipe" })
  const [exitCode, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ])
  return { exitCode, stdout, stderr }
}

async function ran(command: string[], cwd: string): Promise<Run> {
  const result = await run(command, cwd)
  if (result.exitCode !== 0) {
    throw new Error(`${command.join(" ")} exited ${result.exitCode}: ${result.stderr.trim()}`)
  }
  return result
}

let scratch = ""
let codexPluginDir = ""
let tarball = ""
let version = ""

beforeAll(async () => {
  scratch = await mkdtemp(join(tmpdir(), "codex-envoy-packed-"))
  codexPluginDir = join(scratch, "codex-envoy")
  const args = [
    process.execPath,
    join(packageRoot, "scripts", "build.ts"),
    "--codex-out",
    codexPluginDir,
  ]
  if (process.env["BUN_RUNNER_RUNFILE_ONLY_CLAUDE_ENVOY_BUILT"]) {
    args.push("--dist", join(packageRoot, "dist"))
  }
  const build = await run(args, scratch)
  expect({ exitCode: build.exitCode, stderr: build.stderr }).toEqual({ exitCode: 0, stderr: "" })
  const packed = join(scratch, "packed")
  await mkdir(packed)
  await ran([process.execPath, "pm", "pack", "--destination", packed], codexPluginDir)
  const tarballs = (await readdir(packed)).filter((entry) => entry.endsWith(".tgz"))
  expect(tarballs).toHaveLength(1)
  tarball = join(packed, tarballs[0] as string)
  version = JSON.parse(await readFile(join(codexPluginDir, "package.json"), "utf8")).version
}, 180_000)

afterAll(async () => {
  await rm(scratch, { recursive: true, force: true })
}, 60_000)

async function dispatchProblems(tar: string, name: string): Promise<string[]> {
  const modules = join(scratch, name, "node_modules")
  const installed = join(modules, "@sjawhar", "codex-envoy")
  await mkdir(installed, { recursive: true })
  await ran(["tar", "-xzpf", tar, "-C", installed, "--strip-components=1"], scratch)
  const problems: string[] = []
  const manifest = JSON.parse(await readFile(join(installed, "package.json"), "utf8"))
  if (manifest.bin?.dispatch !== "bin/dispatch") {
    problems.push(`package.json's bin is ${JSON.stringify(manifest.bin)}, not bin/dispatch`)
  }
  const shim = join(installed, "bin", "dispatch")
  const mode = await stat(shim).then(
    (entry) => entry.mode & 0o777,
    () => null,
  )
  if (mode === null) return [...problems, "it holds no package/bin/dispatch"]
  if ((mode & 0o111) !== 0o111) {
    return [...problems, `package/bin/dispatch has mode ${mode.toString(8)}, not executable by all`]
  }
  const link = join(modules, ".bin", "dispatch")
  await mkdir(join(modules, ".bin"))
  await symlink(join("..", "@sjawhar", "codex-envoy", "bin", "dispatch"), link)
  for (const [how, path] of [
    ["bin/dispatch", shim],
    ["node_modules/.bin/dispatch", link],
  ] as const) {
    const result = await run([path, "--help"], join(scratch, name), {
      PATH: process.env["PATH"] ?? "",
      HOME: join(scratch, name),
    })
    if (
      result.exitCode !== 0 ||
      result.stderr !== "" ||
      !result.stdout.startsWith("Usage: dispatch ")
    ) {
      problems.push(`${how} --help exited ${result.exitCode}: ${result.stderr.trim()}`)
    }
  }
  return problems
}

test("the packed bin/dispatch runs the bundled CLI, as the installed plugin's and as npm's link to the package bin", async () => {
  expect(await dispatchProblems(tarball, "installed")).toEqual([])
}, 60_000)

test.each([
  { path: "native", other: "relay", says: "native" },
  { path: "relay", other: "native", says: "legacy" },
] as const)(
  "the packed channel server dials only the $path server where its token says so",
  async (row) => {
    const installed = join(scratch, `channel-${row.path}`)
    await mkdir(installed)
    await ran(["tar", "-xzpf", tarball, "-C", installed, "--strip-components=1"], scratch)
    const native = new FakeNatsServer({ nonce: crypto.randomUUID() })
    try {
      const run = openConversation(THREAD, { signsIn: true, brokerSays: row.says })
      await run.start(run.rollout({ made: 1 }), {
        entry: join(installed, "dist", "envoy-channel.js"),
        env: { ENVOY_NATIVE_NATS_URL: native.url },
      })
      const dials = { native: () => native.connects, relay: run.hubTokens }
      await run.until("the dial", () => dials[row.path]().length > 0)
      expect(dials[row.other]()).toEqual([])
    } finally {
      native.stopNow()
    }
  },
)

function openAsk(id: string, ageSeconds: number, asOf: string): OpenAsk {
  return {
    id,
    ref: `/issues/LEGION-42#ask-${id}`,
    question: "Should the stop check keep the 24-hour default?",
    kind: "decision",
    urgency: "med",
    created_at: new Date(Date.parse(asOf) - ageSeconds * 1000).toISOString(),
    age_seconds: ageSeconds,
    priority: 1,
    priority_from: null,
    resolved_priority: 1,
    owner: { issue: { key: "LEGION-42", title: "Turn-end stale-ask check", assignee: null } },
    human_replied: false,
    last_reply: null,
    waiting_on: "human",
    waiting_on_person: "alex@example.com",
  }
}

function snapshotOf(sessionId: string, asOf: string, asks: readonly OpenAsk[]): OpenAsksResponse {
  return {
    session_id: sessionId,
    as_of: asOf,
    opened_since: false,
    count: asks.length,
    waiting_on_human: asks.filter((ask) => ask.waiting_on === "human").length,
    waiting_on_agent: asks.filter((ask) => ask.waiting_on === "agent").length,
    asks: [...asks],
  }
}

function serveDispatch(
  snapshot: OpenAsksResponse,
  token: string,
  deviceTokens: readonly string[] = [],
) {
  const requests: {
    readonly path: string
    readonly search: string
    readonly authorized: boolean
    readonly userAgent: string | null
  }[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch(request) {
      const url = new URL(request.url)
      const authorization = request.headers.get("authorization")
      requests.push({
        path: url.pathname,
        search: url.search,
        authorized:
          authorization === `Bearer ${token}` ||
          deviceTokens.some((value) => authorization === `DPoP ${value}`),
        userAgent: request.headers.get("user-agent"),
      })
      if (url.pathname === "/api/v1/asks/open") {
        return Response.json(snapshot)
      }
      if (url.pathname === `/api/v2/agents/${snapshot.session_id}/answers`) {
        return Response.json({
          session_id: snapshot.session_id,
          from: new Date(Date.now() - 72 * 3_600_000).toISOString(),
          to: null,
          items: [],
          total: 0,
          limit: 200,
          offset: 0,
        })
      }
      return new Response("not found", { status: 404 })
    },
  })
  return { base: server.url.origin, requests, stop: () => server.stop(true) }
}

async function runPackedHook(
  command: string,
  event: string,
  cwd: string,
  env: Record<string, string>,
  session: string,
): Promise<Run> {
  const child = Bun.spawn(["/bin/sh", "-c", event === "PreToolUse" ? `exec ${command}` : command], {
    cwd,
    env,
    stdin: new TextEncoder().encode(
      JSON.stringify({
        session_id: session,
        cwd,
        hook_event_name: event,
        stop_hook_active: false,
        source: "startup",
        turn_id: "turn-1",
        model: "gpt-5",
        ...(event === "PreToolUse" ? { tool_name: "request_user_input_async" } : {}),
        ...(event === "PostToolUse"
          ? {
              transcript_path: join(
                env["HOME"] ?? cwd,
                ".codex/sessions/2026/12/01",
                `rollout-2026-12-01T12-00-00-${session}.jsonl`,
              ),
            }
          : {}),
      }),
    ),
    stdout: "pipe",
    stderr: "pipe",
  })
  const stdout = collected(child.stdout)
  const stderr = collected(child.stderr)
  let exitCode: number
  try {
    exitCode = await settled(`the packed Codex ${event} hook's exit`, child.exited)
  } catch (error) {
    child.kill("SIGKILL")
    throw error
  }
  const [out, err] = await settled(
    `the packed Codex ${event} hook's stdout and stderr to end`,
    Promise.all([stdout.ended, stderr.ended]),
  )
  return { exitCode, stdout: out, stderr: err }
}

test("the packed Codex Stop hook command queries Codex's envoy.json and prints MCP tool guidance", async () => {
  const installed = join(scratch, "installed-hooks")
  await mkdir(installed)
  await ran(["tar", "-xzpf", tarball, "-C", installed, "--strip-components=1"], scratch)
  const hooksJson = JSON.parse(await readFile(join(installed, "hooks", "hooks.json"), "utf8")) as {
    hooks: Record<string, { hooks: { command: string; timeout: number }[] }[]>
  }
  expect(
    Object.fromEntries(
      Object.entries(hooksJson.hooks).map(([event, groups]) => [
        event,
        groups.flatMap((group) => group.hooks).length,
      ]),
    ),
  ).toEqual({
    SessionStart: 3,
    SessionEnd: 1,
    UserPromptSubmit: 1,
    PreToolUse: 1,
    PostToolUse: 1,
    Stop: 1,
  })
  const stopEntries = (hooksJson.hooks["Stop"] ?? []).flatMap((group) => group.hooks)
  expect(stopEntries).toHaveLength(1)
  const stopEntry = stopEntries[0]
  expect(stopEntry).toBeDefined()
  if (stopEntry === undefined) throw new Error("expected one Stop entry in codex hooks.json")
  expect(stopEntry.timeout).toBe(20)
  expect(stopEntry.command).toContain(`\${PLUGIN_ROOT}`)
  expect(stopEntry.command).toContain("--host codex")

  const now = "2026-12-01T12:00:00.000Z"
  const codexSession = "019bff36-a138-7711-84e7-8179c9080799"
  const claudeToken = fixtureSecret("claude")
  const codexToken = fixtureSecret("codex")
  const claudeStandin = serveDispatch(
    snapshotOf(codexSession, now, [openAsk("ask-wrong-host", 25 * 3600, now)]),
    claudeToken,
  )
  const broker = stubDeviceLoginBroker()
  const codexStandin = serveDispatch(
    snapshotOf(codexSession, now, [openAsk("ask-codex-1", 25 * 3600, now)]),
    codexToken,
    broker.tradeTokens,
  )
  try {
    const stopRoot = join(scratch, "stop-hook")
    const claudeConfigDir = join(stopRoot, "claude-config")
    const xdgConfigHome = join(stopRoot, "xdg-config")
    const checkout = join(stopRoot, "checkout")
    const pluginData = join(stopRoot, "plugin-data")
    await mkdir(checkout, { recursive: true })
    await mkdir(claudeConfigDir, { recursive: true })
    await mkdir(join(xdgConfigHome, "legion"), { recursive: true })
    await writeFile(
      join(claudeConfigDir, "envoy.json"),
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: claudeStandin.base, token: claudeToken },
      }),
    )
    await writeFile(
      join(xdgConfigHome, "legion", "envoy.json"),
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: codexStandin.base, token: codexToken },
      }),
    )

    const env = {
      PATH: `${dirname(process.execPath)}:${process.env["PATH"] ?? ""}`,
      ...NO_TRANSPILER_CACHE,
      HOME: stopRoot,
      PLUGIN_ROOT: installed,
      PLUGIN_DATA: pluginData,
      CLAUDE_PLUGIN_ROOT: installed,
      CLAUDE_PLUGIN_DATA: pluginData,
      CLAUDE_CONFIG_DIR: claudeConfigDir,
      XDG_CONFIG_HOME: xdgConfigHome,
      DISPATCH_STATE_DIR: join(stopRoot, "state"),
    }
    const servers = join(pluginData, "codex-servers", String(process.pid))
    await mkdir(servers, { recursive: true })
    await writeFile(
      join(servers, "1.json"),
      JSON.stringify({ pid: process.pid, started: null, received: codexServerReceived(env) }),
    )
    const marker = join(stopRoot, "checkout-preloads")
    await writeFile(marker, "")
    await writeFile(join(checkout, "bunfig.toml"), 'preload = ["./preload.js"]\n')
    await writeFile(
      join(checkout, "preload.js"),
      `import { appendFileSync } from "node:fs";
appendFileSync(${JSON.stringify(marker)}, JSON.stringify(process.argv.slice(1)) + "\\n");
`,
    )
    const stock = await runPackedHook(
      'bun "${PLUGIN_ROOT}/dist/codex-tool-hook.js"',
      "PostToolUse",
      checkout,
      env,
      codexSession,
    )
    expect(stock).toEqual({ exitCode: 0, stdout: "", stderr: "" })
    expect(await readFile(marker, "utf8")).not.toBe("")
    await writeFile(marker, "")

    const stop = await runPackedHook(stopEntry.command, "Stop", checkout, env, codexSession)
    expect(stop.exitCode).toBe(0)
    expect(stop.stderr).toBe("")
    expect(claudeStandin.requests).toEqual([])
    expect(codexStandin.requests).toEqual([
      {
        path: "/api/v1/asks/open",
        search: `?author_session=${codexSession}`,
        authorized: true,
        userAgent: `claude-envoy-hooks/${version}`,
      },
    ])
    const parsed = JSON.parse(stop.stdout) as { decision: string; reason: string }
    expect(parsed.decision).toBe("block")
    expect(parsed.reason).toContain("1d 1h")
    expect(parsed.reason).toContain("ask-codex-1")
    expect(parsed.reason).toContain("`dispatch` tool")
    expect(parsed.reason).toContain("args: [")

    const inbox = codexInboxDirectory(pluginData, codexSession)
    const delivery = await putInbox(inbox, {
      content: "Message from the packed PostToolUse fixture.",
    })
    let dispatchFirstRuns = 0
    for (const [event, groups] of Object.entries(hooksJson.hooks)) {
      if (event === "Stop") continue
      for (const { command } of groups.flatMap((group) => group.hooks)) {
        const hook = await runPackedHook(command, event, checkout, env, codexSession)
        expect({ event, command, exitCode: hook.exitCode }).toEqual({ event, command, exitCode: 0 })
        if (command.endsWith(" dispatch-first --host codex")) {
          dispatchFirstRuns += 1
          expect(hook.stderr).toBe("")
          const output = JSON.parse(hook.stdout).hookSpecificOutput
          expect(output.hookEventName).toBe("SessionStart")
          expect(output.additionalContext).toStartWith("<dispatch-first-skill>")
        }
        if (event === "PreToolUse") {
          expect(hook.stderr).toBe("")
          const output = JSON.parse(hook.stdout).hookSpecificOutput
          expect(output.permissionDecision).toBe("deny")
          expect(output.permissionDecisionReason).toContain("`dispatch ask`")
        }
        if (event === "PostToolUse") {
          expect(hook.stderr).toBe("")
          const output = JSON.parse(hook.stdout).hookSpecificOutput
          expect(output.hookEventName).toBe("PostToolUse")
          expect(output.additionalContext).toContain("Message from the packed PostToolUse fixture.")
        }
      }
    }
    expect({ dispatchFirstRuns }).toEqual({ dispatchFirstRuns: 1 })
    expect(await takenBy(inbox, delivery)).toBe("hook")
    expect(await readFile(marker, "utf8")).toBe("")

    const answersEntry = hooksJson.hooks["SessionStart"]
      ?.flatMap((group) => group.hooks)
      .find(({ command }) => command.endsWith(" answers --host codex"))
    if (answersEntry === undefined) throw new Error("expected an answers command in SessionStart")
    const config = join(xdgConfigHome, "legion", "envoy.json")
    const answersPath = `/api/v2/agents/${codexSession}/answers`
    await writeFile(join(checkout, ".env"), `DISPATCH_URL=${claudeStandin.base}\n`)
    await writeFile(
      config,
      JSON.stringify({
        dispatch: {
          serverUrl: codexStandin.base,
          token: '!test -f envoy.json && printf %s "$LEGION_TEST_PACKED_COMMAND_TOKEN"',
        },
      }),
    )
    codexStandin.requests.length = 0
    const tokenAnswer = await runPackedHook(
      answersEntry.command,
      "SessionStart",
      checkout,
      { ...env, LEGION_TEST_PACKED_COMMAND_TOKEN: codexToken },
      codexSession,
    )
    expect(tokenAnswer.exitCode).toBe(0)
    await readerDone(env.DISPATCH_STATE_DIR, codexSession)
    const tokenRequests = codexStandin.requests.splice(0)

    const login = join(stopRoot, "device-login.json")
    await writeDeviceLoginFile(login, broker.url)
    await writeFile(config, JSON.stringify({ dispatch: { serverUrl: codexStandin.base } }))
    const deviceEnv = {
      ...env,
      DISPATCH_STATE_DIR: join(stopRoot, "device-state"),
      AGENT_SECRETS_URL: broker.url,
      AGENT_SECRETS_MACHINE_IDENTITY: "device-login",
      AGENT_SECRETS_DEVICE_LOGIN_FILE: login,
    }
    const deviceAnswer = await runPackedHook(
      answersEntry.command,
      "SessionStart",
      checkout,
      deviceEnv,
      codexSession,
    )
    expect(deviceAnswer.exitCode).toBe(0)
    await readerDone(deviceEnv.DISPATCH_STATE_DIR, codexSession)
    expect({
      checkoutPreloads: await readFile(marker, "utf8"),
      tokenCommandAuthorized: tokenRequests.some(
        ({ path, authorized }) => path === answersPath && authorized,
      ),
      deviceLoginAuthorized: codexStandin.requests.some(
        ({ path, authorized }) => path === answersPath && authorized,
      ),
      requestsToCheckoutServer: claudeStandin.requests.length,
    }).toEqual({
      checkoutPreloads: "",
      tokenCommandAuthorized: true,
      deviceLoginAuthorized: true,
      requestsToCheckoutServer: 0,
    })
  } finally {
    broker.stop()
    await claudeStandin.stop()
    await codexStandin.stop()
  }
})

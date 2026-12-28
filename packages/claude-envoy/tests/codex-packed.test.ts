import { afterAll, beforeAll, expect, test } from "bun:test"
import { mkdir, mkdtemp, readdir, readFile, rm, stat, symlink, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import type { OpenAsk, OpenAsksResponse } from "@legion/contracts"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { settled } from "@legion/test-fixtures/wait"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")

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

function serveDispatch(snapshot: OpenAsksResponse) {
  const requests: {
    readonly path: string
    readonly authorization: string | null
    readonly userAgent: string | null
  }[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch(request) {
      const url = new URL(request.url)
      requests.push({
        path: `${url.pathname}${url.search}`,
        authorization: request.headers.get("authorization"),
        userAgent: request.headers.get("user-agent"),
      })
      if (url.pathname === "/api/v1/asks/open") {
        return Response.json(snapshot)
      }
      return new Response("not found", { status: 404 })
    },
  })
  return { base: server.url.origin, requests, stop: () => server.stop(true) }
}

test("the packed Codex Stop hook command queries Codex's envoy.json and prints MCP tool guidance", async () => {
  const hooksJson = JSON.parse(
    await readFile(join(codexPluginDir, "hooks", "hooks.json"), "utf8"),
  ) as {
    hooks: { Stop?: { hooks: { command: string; timeout: number }[] }[] }
  }
  const stopEntries = (hooksJson.hooks.Stop ?? []).flatMap((group) => group.hooks)
  expect(stopEntries).toHaveLength(1)
  const stopEntry = stopEntries[0]
  expect(stopEntry).toBeDefined()
  if (stopEntry === undefined) throw new Error("expected one Stop entry in codex hooks.json")
  expect(stopEntry.timeout).toBe(20)
  expect(stopEntry.command).toContain(`\${PLUGIN_ROOT}`)
  expect(stopEntry.command).toContain("--host codex")

  const now = "2026-12-01T12:00:00.000Z"
  const codexSession = "codex-thread-99"
  const claudeToken = fixtureSecret("claude")
  const codexToken = fixtureSecret("codex")
  const claudeStandin = serveDispatch(
    snapshotOf(codexSession, now, [openAsk("ask-wrong-host", 25 * 3600, now)]),
  )
  const codexStandin = serveDispatch(
    snapshotOf(codexSession, now, [openAsk("ask-codex-1", 25 * 3600, now)]),
  )
  try {
    const stopRoot = join(scratch, "stop-hook")
    const claudeConfigDir = join(stopRoot, "claude-config")
    const xdgConfigHome = join(stopRoot, "xdg-config")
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

    const command = stopEntry.command.replaceAll(`\${PLUGIN_ROOT}`, codexPluginDir)
    const child = Bun.spawn(["/bin/sh", "-c", command], {
      env: {
        PATH: process.env["PATH"] ?? "",
        ...NO_TRANSPILER_CACHE,
        HOME: stopRoot,
        CLAUDE_CONFIG_DIR: claudeConfigDir,
        XDG_CONFIG_HOME: xdgConfigHome,
        DISPATCH_STATE_DIR: join(stopRoot, "state"),
      },
      stdin: new TextEncoder().encode(
        JSON.stringify({
          session_id: codexSession,
          cwd: stopRoot,
          hook_event_name: "Stop",
          stop_hook_active: false,
          turn_id: "turn-1",
          model: "gpt-5",
        }),
      ),
      stdout: "pipe",
      stderr: "pipe",
    })
    const stdout = collected(child.stdout)
    const stderr = collected(child.stderr)
    let exitCode: number
    try {
      exitCode = await settled("the packed Codex Stop hook's exit", child.exited)
    } catch (error) {
      child.kill("SIGKILL")
      throw new Error(
        `${error instanceof Error ? error.message : String(error)}: stdout=${JSON.stringify(stdout.text())}, stderr=${JSON.stringify(stderr.text())}`,
        { cause: error },
      )
    }
    const [out, err] = await settled(
      "the packed Codex Stop hook's stdout and stderr to end",
      Promise.all([stdout.ended, stderr.ended]),
    )
    expect(exitCode).toBe(0)
    expect(err).toBe("")
    expect(claudeStandin.requests).toEqual([])
    expect(codexStandin.requests).toEqual([
      {
        path: `/api/v1/asks/open?author_session=${codexSession}`,
        authorization: `Bearer ${codexToken}`,
        userAgent: `claude-envoy-hooks/${version}`,
      },
    ])
    const parsed = JSON.parse(out) as { decision: string; reason: string }
    expect(parsed.decision).toBe("block")
    expect(parsed.reason).toContain("1d 1h")
    expect(parsed.reason).toContain("ask-codex-1")
    expect(parsed.reason).toContain("`dispatch` tool")
    expect(parsed.reason).toContain("args: [")
  } finally {
    await claudeStandin.stop()
    await codexStandin.stop()
  }
})

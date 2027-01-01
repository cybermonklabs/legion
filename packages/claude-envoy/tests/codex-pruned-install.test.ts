import { afterEach, beforeAll, describe, expect, spyOn, test } from "bun:test"
import * as fs from "node:fs"
import { existsSync, readdirSync, readFileSync, readlinkSync, writeFileSync } from "node:fs"
import { cp, mkdir, rm } from "node:fs/promises"
import { join, resolve } from "node:path"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { z } from "zod"
import { buildCodexPlugin } from "../scripts/build"
import { codexServersDirectory } from "../src/codex/codex-owner"
import { processStarted } from "../src/codex/codex-process-reads"
import { codexRuntimesDirectory } from "../src/codex/codex-runtime"
import { sharedCodexRecordFile, writeSharedCodexRecord } from "../src/codex/codex-session-record"
import { connectedBeforeTheDeadline, toolAnswer } from "./mcp-connect"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const ToolAnswer = z.object({ content: z.array(z.object({ text: z.string().optional() })) })
const ServerEntry = z.object({ pid: z.number(), standby: z.literal(true).optional() })

const scratch = temporaryDirectory("codex-pruned-build")
const built = join(scratch, "codex-envoy")

beforeAll(async () => {
  const dist = process.env["BUN_RUNNER_RUNFILE_ONLY_CLAUDE_ENVOY_BUILT"]
    ? resolve(import.meta.dir, "../dist")
    : undefined
  await settled("the Codex plugin's build", buildCodexPlugin(built, dist))
}, 150_000)

const stops: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const stop of stops.splice(0).reverse()) await stop()
}, 150_000)

const makeDirectory = temporaryDirectories("codex-pruned")
const makeToolSockets = temporaryDirectories("codex-pruned-tools-", {
  root: socketRoot("the Codex plugin server's tool socket", (root) =>
    socketPathRefusal(
      join(root, "codex-pruned-tools-XXXXXX", "codex-envoy-tools-XXXXXX", "tools.sock"),
    ),
  ),
})

async function installed(): Promise<{ home: string; install: string; state: string }> {
  const home = makeDirectory()
  const plugins = join(home, ".codex", "plugins")
  const install = join(plugins, "cache", "legion-plugins", "codex-envoy", "10.4.0")
  await mkdir(join(install, ".."), { recursive: true })
  await cp(built, install, { recursive: true })
  return { home, install, state: join(plugins, "data", "codex-envoy-legion-plugins") }
}

function serverEnv(home: string): Record<string, string> {
  return {
    HOME: home,
    PATH: process.env["PATH"] ?? "",
    XDG_RUNTIME_DIR: home,
    TMPDIR: makeToolSockets(),
  }
}

function standbysOf(pid: number, started: string): number[] {
  return [...new Set(readdirSync("/proc"))].flatMap((name) => {
    if (!/^\d+$/.test(name)) return []
    try {
      const args = readFileSync(`/proc/${name}/cmdline`, "utf8").split("\0")
      const at = args.indexOf("--codex-standby")
      return at >= 0 && args[at + 1] === String(pid) && args[at + 2] === started
        ? [Number(name)]
        : []
    } catch {
      return []
    }
  })
}

async function startedServer(home: string, install: string) {
  const transport = new StdioClientTransport({
    args: ["./dist/envoy-channel.js", "--host", "codex"],
    command: process.execPath,
    cwd: install,
    env: { ...serverEnv(home), ...NO_TRANSPILER_CACHE },
    stderr: "pipe",
  })
  let stderr = ""
  transport.stderr?.on("data", (chunk: Buffer | string) => {
    stderr += String(chunk)
  })
  const client = new Client({ name: "codex-pruned-install", version: "0.0.1" })
  stops.push(async () => {
    await client.close().catch(() => undefined)
    await transport.close()
  })
  await connectedBeforeTheDeadline(client, transport, () => stderr)
  const pid = transport.pid
  if (pid === null) throw new Error("the server has no pid")
  return { client, pid, stderr: () => stderr }
}

async function dispatchHelp(client: Client): Promise<{ first: string; last: string }> {
  const raw = await toolAnswer(client, "the dispatch tool's answer to dispatch --help", {
    _meta: { threadId: "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b" },
    arguments: { args: ["--help"] },
    name: "dispatch",
  })
  const lines = ToolAnswer.parse(raw)
    .content.map((item) => item.text ?? "")
    .join("")
    .trimEnd()
    .split("\n")
  return { first: lines[0] ?? "", last: lines.at(-1) ?? "" }
}

function workingDirectory(pid: number): string {
  return readlinkSync(`/proc/${pid}/cwd`)
}

const HELP = { first: "Usage: dispatch <command> [flags]", last: "[exit 0]" }

test("a repeated standby pid is read once and returned once", () => {
  const fsNames: { readdirSync(path: string): string[] } = fs
  const listing = spyOn(fsNames, "readdirSync").mockReturnValue(["101", "101", "self"])
  const command = spyOn(fs, "readFileSync").mockReturnValue(
    "bun\0--codex-standby\0" + "42\0" + "67\0",
  )
  try {
    const pids = standbysOf(42, "67")
    expect({ pids, reads: command.mock.calls }).toEqual({
      pids: [101],
      reads: [["/proc/101/cmdline", "utf8"]],
    })
  } finally {
    command.mockRestore()
    listing.mockRestore()
  }
})

describe("a Codex plugin server whose plugin version Codex deleted", () => {
  test("still runs its dispatch tool, and works in a directory that still exists", async () => {
    const { home, install, state } = await installed()
    const server = await startedServer(home, install)
    expect(await dispatchHelp(server.client)).toEqual(HELP)

    await rm(install, { force: true, recursive: true })

    expect({ answer: await dispatchHelp(server.client), stderr: server.stderr() }).toEqual({
      answer: HELP,
      stderr: "",
    })
    const cwd = workingDirectory(server.pid)
    expect(cwd).toStartWith(join(codexRuntimesDirectory(state), "10.4.0-"))
    expect(existsSync(join(cwd, "dist", "dispatch.js"))).toBe(true)
    expect(readdirSync(join(cwd, "users"))).toEqual([String(server.pid)])
  })

  test("puts the version back for the session's hooks when Codex deletes it for a newer one", async () => {
    const { home, install } = await installed()
    const server = await startedServer(home, install)
    const files = (root: string) => readdirSync(root, { recursive: true }).sort()
    const hooks = readFileSync(join(install, "hooks", "hooks.json"), "utf8")
    await mkdir(join(install, "..", "10.10.0"))

    await rm(install, { force: true, recursive: true })

    await until("the deleted version, back at its path", () => existsSync(install))
    expect(files(install)).toEqual(files(built))
    expect(readFileSync(join(install, "hooks", "hooks.json"), "utf8")).toBe(hooks)
    expect(server.stderr()).toBe("")
  })

  test("waits longer after each failure to put the version back", async () => {
    const { home, install } = await installed()
    const server = await startedServer(home, install)
    await rm(install, { force: true, recursive: true })
    writeFileSync(install, "a file where the directory goes")
    const missed = performance.now()

    await mkdir(join(install, "..", "10.10.0"))

    await until("the third failure to put the version back", () =>
      server.stderr().includes("trying again in 4 s"),
    )
    expect(performance.now() - missed).toBeGreaterThanOrEqual(3_000)
    expect(server.stderr().match(/trying again in \d+ s/g)).toEqual([
      "trying again in 1 s",
      "trying again in 2 s",
      "trying again in 4 s",
    ])
  })

  test("control: without its copy, its dispatch tool fails once the version is deleted", async () => {
    const { home, install, state } = await installed()
    await mkdir(state, { recursive: true })
    writeFileSync(codexRuntimesDirectory(state), "")
    const server = await startedServer(home, install)
    expect(await dispatchHelp(server.client)).toEqual(HELP)
    expect(server.stderr()).toContain(
      `could not copy this build out of Codex's plugin cache, so its dispatch tool, its deliveries and its standby fail once Codex deletes ${install}`,
    )

    await rm(install, { force: true, recursive: true })

    const after = await dispatchHelp(server.client)
    expect(after.first).toStartWith(
      `dispatch: could not run ${join(install, "dist", "dispatch.js")}`,
    )
    expect(after.last).toBe("[exit 2]")
    expect(workingDirectory(server.pid)).toBe(`${install} (deleted)`)
  })

  test("as a shared app server's owner, starts its standby from the copy, under the plugin's state", async () => {
    const { home, install, state } = await installed()
    const app = Bun.spawn(
      [
        "sh",
        "-c",
        'exec 3<&0; "$1" ./dist/envoy-channel.js --host codex <&3 & wait',
        "app-server",
        process.execPath,
      ],
      {
        cwd: install,
        env: { ...serverEnv(home), ...NO_TRANSPILER_CACHE },
        stderr: "pipe",
        stdin: "pipe",
        stdout: "ignore",
      },
    )
    let stderr = ""
    void (async () => {
      for await (const chunk of app.stderr.pipeThrough(new TextDecoderStream())) stderr += chunk
    })()
    const started = processStarted(app.pid)
    if (started === undefined) throw new Error("the stand-in app server's start cannot be read")
    const servers = codexServersDirectory(state, app.pid)
    const entries = (): z.infer<typeof ServerEntry>[] =>
      existsSync(servers)
        ? readdirSync(servers)
            .filter((name) => /^\d+\.json$/.test(name))
            .map((name) => ServerEntry.parse(JSON.parse(readFileSync(join(servers, name), "utf8"))))
        : []
    stops.push(async () => {
      app.stdin.end()
      await settled("the stand-in app server's exit", app.exited).catch(async (error: unknown) => {
        app.kill("SIGKILL")
        await app.exited
        throw error
      })
      try {
        await until("the standbys' exit", () => standbysOf(app.pid, started).length === 0)
      } finally {
        for (const pid of standbysOf(app.pid, started)) process.kill(pid, "SIGKILL")
      }
    })
    await until("the plugin server's owner entry", () => entries().length > 0 || stderr)
    expect(stderr).toBe("")

    await rm(install, { force: true, recursive: true })
    const thread = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b"
    await writeSharedCodexRecord(sharedCodexRecordFile(state, app.pid, thread), {
      codex_executable: null,
      codex_home: join(home, ".codex"),
      codex_started: started,
      cwd: home,
      generation: crypto.randomUUID(),
      session_id: thread,
      source: "startup",
      transcript_path: "/rollout.jsonl",
    })
    const standby = await until("the standby's entry", () => {
      if (stderr.includes("could not start the Codex Envoy standby")) throw new Error(stderr)
      return entries().find((entry) => entry.standby === true)?.pid
    })

    const cwd = workingDirectory(standby)
    expect(cwd).toStartWith(join(codexRuntimesDirectory(state), "10.4.0-"))
    expect(readFileSync(`/proc/${standby}/cmdline`, "utf8").split("\0")[1]).toBe(
      join(cwd, "dist", "envoy-channel.js"),
    )
    const environ = readFileSync(`/proc/${standby}/environ`, "utf8").split("\0")
    expect(environ).toContain(`PLUGIN_ROOT=${install}`)
    expect(environ).toContain(`PLUGIN_DATA=${state}`)
    expect(readdirSync(join(cwd, "users")).sort()).toEqual(
      [String(standby), String(entries().find((entry) => entry.standby !== true)?.pid)].sort(),
    )
  })
})

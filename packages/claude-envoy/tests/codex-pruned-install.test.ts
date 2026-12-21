// A Codex plugin server keeps working after Codex deletes the plugin version it started from.
//
// Codex keeps each installed plugin version in its plugin cache, at
// `<Codex home>/plugins/cache/<marketplace>/<plugin>/<version>/`, and when it installs another
// version it deletes every other version's directory, while the plugin servers it started from one
// still run (`remove_old_plugin_versions` in codex-rs/plugin-materialization/src/store.rs, Codex
// 0.179.0). Each row installs the built plugin there and starts its server as Codex does: `bun
// ./dist/envoy-channel.js --host codex` in the version's directory, with no PLUGIN_DATA. Then it
// deletes the directory as Codex does, and asks the server for what it starts after its own start:
// the `dispatch` tool's command from `dist/dispatch.js`, a child that inherits its working
// directory, such as the `codex app-server` the plugin puts a line in with where no app-server
// daemon runs, and the standby a shared app server's owner starts. The control row takes away the
// copy the server runs from (`../src/codex/codex-runtime`), and sees the failure a server without
// it has.

import { afterEach, beforeAll, describe, expect, test } from "bun:test"
import { existsSync, readdirSync, readFileSync, readlinkSync, writeFileSync } from "node:fs"
import { cp, mkdir, rm } from "node:fs/promises"
import { join } from "node:path"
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
import { codexRuntimesDirectory } from "../src/codex/codex-runtime"
import { sharedCodexRecordFile, writeSharedCodexRecord } from "../src/codex/codex-session-record"
import { processStarted } from "../src/session-identity"
import { connectedBeforeTheDeadline, toolAnswer } from "./mcp-connect"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

/** The part of a tool answer these rows read. */
const ToolAnswer = z.object({ content: z.array(z.object({ text: z.string().optional() })) })
/** A plugin server's entry among the app server's servers (`../src/codex/codex-owner`). */
const ServerEntry = z.object({ pid: z.number(), standby: z.literal(true).optional() })

const scratch = temporaryDirectory("codex-pruned-build")
const built = join(scratch, "codex-envoy")

beforeAll(async () => {
  await settled("the Codex plugin's build", buildCodexPlugin(built))
})

// Registered before the directory maker, so each row's processes stop before its directory goes.
const stops: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const stop of stops.splice(0).reverse()) await stop()
})

const makeDirectory = temporaryDirectories("codex-pruned")

/** The built plugin, installed as Codex installs version 10.4.0 of it under a new Codex home, and
 *  the state directory Codex keeps for it. */
async function installed(): Promise<{ home: string; install: string; state: string }> {
  const home = makeDirectory()
  const plugins = join(home, ".codex", "plugins")
  const install = join(plugins, "cache", "legion-plugins", "codex-envoy", "10.4.0")
  await mkdir(join(install, ".."), { recursive: true })
  await cp(built, install, { recursive: true })
  return { home, install, state: join(plugins, "data", "codex-envoy-legion-plugins") }
}

/** The environment Codex starts the plugin's server with: nothing of this machine's own. */
function serverEnv(home: string): Record<string, string> {
  return { HOME: home, PATH: process.env["PATH"] ?? "", XDG_RUNTIME_DIR: home }
}

/** The standbys of the app server `pid`, started at `started`, from /proc. A standby is no child
 *  of it, so it is found by its command line (`--codex-standby <pid> <started>`), which an exited
 *  process no longer has. */
function standbysOf(pid: number, started: string): number[] {
  return readdirSync("/proc").flatMap((name) => {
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

/** The server Codex starts for a thread, from `install`, with an MCP client on its pipes. */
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

/** The text the `dispatch` tool answers `dispatch --help` with, its first line and its last. */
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

/** The working directory of process `pid`, which Linux names with " (deleted)" once it is gone. */
function workingDirectory(pid: number): string {
  return readlinkSync(`/proc/${pid}/cwd`)
}

const HELP = { first: "Usage: dispatch <command> [flags]", last: "[exit 0]" }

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
    // The directory the server's other children start in, its own `codex app-server` among them.
    const cwd = workingDirectory(server.pid)
    expect(cwd).toStartWith(join(codexRuntimesDirectory(state), "10.4.0-"))
    expect(existsSync(join(cwd, "dist", "dispatch.js"))).toBe(true)
    expect(readdirSync(join(cwd, "users"))).toEqual([String(server.pid)])
  })

  test("control: without its copy, its dispatch tool fails once the version is deleted", async () => {
    const { home, install, state } = await installed()
    // The copies' directory is a file, so no copy can be made there.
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
    // `sh -c <script> app-server …`: the arguments after the script start with `app-server`, which
    // names Codex's shared app server. `exec 3<&0` keeps the shell's standard input for the server,
    // as Codex keeps the server's MCP pipe open, since a background job's own is /dev/null.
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
      // A standby outlives the app server only until it reads that the app server exited.
      try {
        await until("the standbys' exit", () => standbysOf(app.pid, started).length === 0)
      } finally {
        for (const pid of standbysOf(app.pid, started)) process.kill(pid, "SIGKILL")
      }
    })
    await until("the plugin server's owner entry", () => entries().length > 0 || stderr)
    expect(stderr).toBe("")

    await rm(install, { force: true, recursive: true })
    // A loaded thread, as the SessionStart hook records it: the owner starts a standby for it.
    const thread = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b"
    await writeSharedCodexRecord(sharedCodexRecordFile(state, app.pid, thread), {
      codex_executable: null,
      codex_home: join(home, ".codex"),
      codex_started: started,
      cwd: home,
      generation: crypto.randomUUID(),
      session_id: thread,
      source: "startup",
      transcript_path: null,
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
    // It holds the copy it runs, as its server does, so no server deletes the copy while it runs.
    expect(readdirSync(join(cwd, "users")).sort()).toEqual(
      [String(standby), String(entries().find((entry) => entry.standby !== true)?.pid)].sort(),
    )
  })
})

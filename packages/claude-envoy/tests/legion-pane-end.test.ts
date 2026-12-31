import { afterEach, expect, setDefaultTimeout, test } from "bun:test"
import { execFileSync, spawn } from "node:child_process"
import { mkdirSync } from "node:fs"
import { type FileHandle, open } from "node:fs/promises"
import { join, resolve } from "node:path"
import { createInterface } from "node:readline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard"
import {
  groupLeader,
  killProcess,
  type Owned,
  processEnded,
  runs,
} from "@legion/test-fixtures/process-end"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { waitFor } from "./channel-session-harness"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

setDefaultTimeout(HANG_GUARD_MS)

const makeDirectory = temporaryDirectories("legion-pane-end")
const stops: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const stop of stops.splice(0).reverse()) await stop()
}, 20_000)

function paneWhoseServerWaitsForItsToken() {
  const root = makeDirectory()
  const token = join(root, "boot-token")
  const configDir = join(root, "claude")
  mkdirSync(configDir)
  execFileSync("mkfifo", ["-m", "600", token])
  const events: Record<string, unknown>[] = []
  let output = ""
  const child = spawn(process.execPath, [resolve(import.meta.dir, "legion-pane-end-fixture.ts")], {
    cwd: root,
    env: {
      PATH: process.env["PATH"],
      HOME: root,
      CLAUDE_CODE_SESSION_ID: "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f",
      CLAUDE_CONFIG_DIR: configDir,
      CLAUDE_PLUGIN_DATA: join(root, "plugin-data"),
      DISPATCH_STATE_DIR: join(root, "dispatch-state"),
      LEGION_BOOT_TOKEN_FILE: token,
      LEGION_DAEMON_URL: "http://127.0.0.1:1",
      ...NO_TRANSPILER_CACHE,
    },
    stdio: ["pipe", "pipe", "pipe"],
  })
  child.stderr.on("data", (chunk) => {
    output += chunk
  })
  createInterface({ input: child.stdout }).on("line", (line) => {
    events.push(JSON.parse(line))
  })
  const said = () => `${JSON.stringify(events)} ${output}`
  const find = async (what: string, match: (event: Record<string, unknown>) => boolean) => {
    await waitFor(async () => events.some(match), what, said)
    return events.find(match) ?? {}
  }
  const owned = new Map<string, Owned>()
  const processOf = async (name: string): Promise<Owned> => {
    const known = owned.get(name)
    if (known !== undefined) return known
    const { pid } = await find(`the ${name} to start`, (event) => event["process"] === name)
    const started = groupLeader(Number(pid))
    owned.set(name, started)
    return started
  }
  stops.push(async () => {
    child.stdin.destroy()
    child.kill("SIGKILL")
    for (const each of owned.values()) {
      killProcess(each)
      await processEnded(each.pid)
    }
  })
  const tokenAsked = () => open(token, "w")
  return {
    find,
    processOf,
    output: () => output,
    said,
    reaperSignalled: () => events.some((event) => "reaperSignalled" in event),
    tokenAsked,
    giveToken: async (asked?: FileHandle) => {
      const file = asked ?? (await tokenAsked())
      await file.writeFile(fixtureSecret("boot"))
      await file.close()
    },
  }
}

test("a server whose pane runs ends the pane, and names why", async () => {
  const pane = paneWhoseServerWaitsForItsToken()
  await pane.processOf("server")
  await pane.giveToken()
  const ended = await pane.find("the end of the pane", (event) => "paneEnded" in event)
  expect(ended["paneEnded"]).toBe("SIGTERM")
  expect(pane.output()).toContain("stopping the pane so the daemon launches it again")
  expect(pane.reaperSignalled()).toBe(false)
})

for (const [when, serverRuns] of [
  ["before the server ran", false],
  ["while the server read its token", true],
] as const) {
  test(`a server whose pane ended ${when} signals no process that adopted it, and ends itself`, async () => {
    const pane = paneWhoseServerWaitsForItsToken()
    const claude = await pane.processOf("pane")
    const server = await pane.processOf("server")
    const asked = serverRuns ? await pane.tokenAsked() : undefined
    killProcess(claude)
    await pane.find("the end of the pane", ({ paneEnded }) => paneEnded === "SIGKILL")
    expect(runs(server)).toBe(true)
    await pane.giveToken(asked)
    await waitFor(
      async () => pane.reaperSignalled() || !runs(server),
      "the server to end after it lost its pane",
      pane.said,
    )
    expect(pane.reaperSignalled()).toBe(false)
    expect(pane.output()).toContain("stopping the pane so the daemon launches it again")
  })
}

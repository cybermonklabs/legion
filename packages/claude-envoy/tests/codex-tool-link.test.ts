import { afterEach, beforeAll, expect, test } from "bun:test"
import { type ChildProcessByStdio, spawn } from "node:child_process"
import { once } from "node:events"
import { existsSync, mkdirSync, readdirSync, renameSync, rmSync, writeFileSync } from "node:fs"
import { createServer, type Server } from "node:net"
import { join } from "node:path"
import type { Readable, Writable } from "node:stream"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { processStarted } from "../src/codex/codex-process-reads"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

type Owner = ChildProcessByStdio<Writable, Readable, null>

const root = temporaryDirectory("codex-tool-link")
const socketPrefix = "codex-tool-link"
const makeSockets = temporaryDirectories(socketPrefix, {
  root: socketRoot("codex-tool-link.test.ts's tool sockets", (parent) =>
    socketPathRefusal(join(parent, `${socketPrefix}-XXXXXX`, "codex-envoy-XXXXXX", "tools.sock")),
  ),
})
const program = join(root, "owner.ts")
beforeAll(() => {
  writeFileSync(
    program,
    `import { processStarted } from ${JSON.stringify(join(import.meta.dir, "..", "src", "codex", "codex-process-reads.ts"))}
import { serveSharedCodexTools } from ${JSON.stringify(join(import.meta.dir, "..", "src", "codex", "codex-tool-link.ts"))}
const close = await serveSharedCodexTools(
  process.argv[2],
  { seq: 1, pid: process.pid, started: processStarted(process.pid) ?? null },
  async () => "ok",
)
process.stdout.write("served\\n")
process.stdin.on("end", () => void close().then(() => process.exit(0)))
process.stdin.resume()
`,
  )
})

const owners: Owner[] = []
const servers: Server[] = []

afterEach(async () => {
  for (const owner of owners.splice(0)) {
    if (owner.exitCode === null && owner.signalCode === null) {
      owner.kill("SIGKILL")
      await once(owner, "exit")
    }
  }
  for (const server of servers.splice(0)) {
    await new Promise((done) => server.close(done))
  }
})

function socketDirectories(sockets: string): string[] {
  return readdirSync(sockets)
    .filter((name) => name.startsWith("codex-envoy-"))
    .sort()
}

async function serve(sockets: string): Promise<Owner> {
  const directory = join(root, `servers-${crypto.randomUUID()}`)
  mkdirSync(directory)
  const owner = spawn(process.execPath, [program, directory], {
    env: { ...process.env, ...NO_TRANSPILER_CACHE, TMPDIR: sockets },
    stdio: ["pipe", "pipe", "inherit"],
  })
  owners.push(owner)
  let out = ""
  owner.stdout.on("data", (chunk: Buffer) => {
    out += chunk.toString()
  })
  await until(
    "the owner to serve its Envoy tools",
    () => out.includes("served") || owner.exitCode !== null,
  )
  expect(out).toContain("served")
  return owner
}

async function killed(owner: Owner): Promise<void> {
  owner.kill("SIGKILL")
  await once(owner, "exit")
}

async function closed(owner: Owner): Promise<number | null> {
  owner.stdin.end()
  const [code] = (await once(owner, "exit")) as [number | null]
  return code
}

test("a killed owner's socket directory is gone once the next owner has served and closed", async () => {
  const sockets = makeSockets()
  await killed(await serve(sockets))
  const [left, ...more] = socketDirectories(sockets)
  expect(more).toEqual([])
  expect(existsSync(join(sockets, `${left}`, "tools.sock"))).toBe(true)
  expect(await closed(await serve(sockets))).toBe(0)
  expect(socketDirectories(sockets)).toEqual([])
})

test.skipIf(!existsSync("/proc/self/stat"))(
  "the next owner removes the socket directories of owners gone or restarted and of sockets no one serves, and keeps the rest",
  async () => {
    const sockets = makeSockets()
    await killed(await serve(sockets))
    const [dead] = socketDirectories(sockets)
    rmSync(join(sockets, `${dead}`, "owner.json"), { force: true })
    renameSync(join(sockets, `${dead}`), join(sockets, "codex-envoy-orphan"))
    const place = (name: string, owner?: object): string => {
      const directory = join(sockets, name)
      mkdirSync(directory)
      if (owner !== undefined) writeFileSync(join(directory, "owner.json"), JSON.stringify(owner))
      return directory
    }
    const started = processStarted(process.pid)
    expect(started).toBeDefined()
    place("codex-envoy-living", { pid: process.pid, started })
    place("codex-envoy-reused", { pid: process.pid, started: `${started}-before` })
    place("codex-envoy-making")
    place("codex-envoy-packed-unused")
    const served = createServer()
    servers.push(served)
    served.listen(join(place("codex-envoy-served"), "tools.sock"))
    await once(served, "listening")
    expect(await closed(await serve(sockets))).toBe(0)
    expect(socketDirectories(sockets)).toEqual([
      "codex-envoy-living",
      "codex-envoy-making",
      "codex-envoy-packed-unused",
      "codex-envoy-served",
    ])
  },
)

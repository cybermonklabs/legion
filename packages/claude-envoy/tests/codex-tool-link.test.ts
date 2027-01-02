import { dlopen, FFIType } from "bun:ffi"
import { afterEach, beforeAll, expect, test } from "bun:test"
import { type ChildProcessByStdio, spawn, spawnSync } from "node:child_process"
import { once } from "node:events"
import {
  chmodSync,
  closeSync,
  constants,
  existsSync,
  lstatSync,
  mkdirSync,
  openSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs"
import { createConnection } from "node:net"
import { constants as osConstants } from "node:os"
import { basename, dirname, join } from "node:path"
import type { Readable, Writable } from "node:stream"
import { captureEnvironment } from "@legion/test-fixtures/environment"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { serverAlive } from "../src/codex/codex-owner"
import { processStarted } from "../src/codex/codex-process-reads"
import { serveSharedCodexTools } from "../src/codex/codex-tool-link"
import { processReads } from "../src/session-identity"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

type Owner = ChildProcessByStdio<Writable, Readable, null>
type Report = { pid: number; ns: string; sees: string }
type Started = { owner: Owner; state: string; output: () => string }
type Served = { owner: Owner; report: Report; socket: string; output: () => string }

const onLinux = process.platform === "linux"
const readsAnything = process.getuid?.() === 0
const namespaces = onLinux && spawnSync("unshare", ["-Urpf", "--kill-child", "true"]).status === 0
const libc = onLinux
  ? dlopen("libc.so.6", {
      flock: { args: [FFIType.i32, FFIType.i32], returns: FFIType.i32 },
      socket: { args: [FFIType.i32, FFIType.i32, FFIType.i32], returns: FFIType.i32 },
      bind: { args: [FFIType.i32, FFIType.ptr, FFIType.u32], returns: FFIType.i32 },
      listen: { args: [FFIType.i32, FFIType.i32], returns: FFIType.i32 },
      close: { args: [FFIType.i32], returns: FFIType.i32 },
    }).symbols
  : undefined

const root = temporaryDirectory("codex-tool-link")
const socketPrefix = "codex-tool-link"
const makeSockets = temporaryDirectories(socketPrefix, {
  root: socketRoot("codex-tool-link.test.ts's tool sockets", (parent) =>
    socketPathRefusal(join(parent, `${socketPrefix}-XXXXXX`, "codex-envoy-tools-XXXXXX", "sock")),
  ),
})
const program = join(root, "owner.ts")
const steps = join(import.meta.dir, "codex-tool-link-steps.ts")
beforeAll(() => {
  writeFileSync(
    program,
    `import { existsSync, readlinkSync } from "node:fs"
import { processStarted } from ${JSON.stringify(join(import.meta.dir, "..", "src", "codex", "codex-process-reads.ts"))}
import { serveSharedCodexTools } from ${JSON.stringify(join(import.meta.dir, "..", "src", "codex", "codex-tool-link.ts"))}
const [state, foreign] = process.argv.slice(2)
let sees = "-"
if (foreign !== undefined) {
  try {
    process.kill(Number(foreign), 0)
    sees = "yes"
  } catch (error) {
    sees = String(error.code)
  }
}
const close = await serveSharedCodexTools(
  state,
  { seq: 1, pid: process.pid, started: processStarted(process.pid) ?? null },
  async () => "ok",
)
const ns = existsSync("/proc/self/ns/pid") ? readlinkSync("/proc/self/ns/pid") : "-"
process.stdout.write("served " + JSON.stringify({ pid: process.pid, ns, sees }) + "\\n")
process.stdin.on("end", () => void close().then(() => process.exit(0)))
process.stdin.resume()
`,
  )
})

const owners: Owner[] = []
const cleanups: (() => void)[] = []

afterEach(async () => {
  for (const cleanup of cleanups.splice(0).reverse()) cleanup()
  for (const owner of owners.splice(0)) {
    if (owner.exitCode === null && owner.signalCode === null) {
      owner.kill("SIGKILL")
      await once(owner, "exit")
    }
  }
})

function socketDirectories(sockets: string): string[] {
  return readdirSync(sockets)
    .filter((name) => name.startsWith("codex-envoy-"))
    .sort()
}

function start(
  sockets: string,
  options: {
    step?: string
    namespace?: boolean
    foreign?: number
    faults?: Record<string, string>
  } = {},
): Started {
  const state = join(root, `servers-${crypto.randomUUID()}`)
  mkdirSync(state)
  const args = [
    ...(options.step === undefined && options.faults === undefined ? [] : ["--preload", steps]),
    program,
    state,
    ...(options.foreign === undefined ? [] : [String(options.foreign)]),
  ]
  const [command, ...rest] = options.namespace
    ? ["unshare", "-Urpf", "--kill-child", process.execPath, ...args]
    : [process.execPath, ...args]
  const owner = spawn(command ?? process.execPath, rest, {
    env: {
      ...process.env,
      ...NO_TRANSPILER_CACHE,
      TMPDIR: sockets,
      CODEX_TOOL_LINK_STEP: options.step ?? "",
      ...options.faults,
    },
    stdio: ["pipe", "pipe", "inherit"],
  })
  owners.push(owner)
  let out = ""
  owner.stdout.on("data", (chunk: Buffer) => {
    out += chunk.toString()
  })
  return { owner, state, output: () => out }
}

async function servedBy(started: Started): Promise<Served> {
  const { owner, state, output } = started
  await until(
    "the owner to serve its Envoy tools",
    () => output().includes("served ") || owner.exitCode !== null,
  )
  const line = output()
    .split("\n")
    .find((each) => each.startsWith("served "))
  expect(line).toBeDefined()
  const report = JSON.parse(`${line}`.slice("served ".length)) as Report
  const socket = readFileSync(join(state, `1.${report.pid}.socket`), "utf8")
  return { owner, report, socket, output }
}

function served(
  sockets: string,
  options: { namespace?: boolean; foreign?: number } = {},
): Promise<Served> {
  return servedBy(start(sockets, options))
}

async function closed(owner: Owner): Promise<number | null> {
  owner.stdin.end()
  const [code] = (await settled("the owner to close", once(owner, "exit"))) as [number | null]
  return code
}

async function swept(sockets: string): Promise<void> {
  expect(await closed((await served(sockets)).owner)).toBe(0)
}

async function killedAt(sockets: string, step: string): Promise<void> {
  const { owner, output } = start(sockets, { step: `${step}:kill` })
  const ended = (): boolean => owner.exitCode !== null || owner.signalCode !== null
  await until(`the owner to die at ${step} or serve`, () => ended() || output().includes("served "))
  owner.stdin.end()
  await until(`the owner to end at ${step} or close`, ended)
  expect(output()).toMatch(new RegExp(`^${step} `, "m"))
  expect(owner.signalCode).toBe("SIGKILL")
}

async function pausedAt(
  sockets: string,
  step: string,
  faults: Record<string, string> = {},
): Promise<Started> {
  const paused = start(sockets, { step: `${step}:pause`, faults })
  await until(
    `the owner to pause at ${step}`,
    () =>
      paused.output().startsWith(`${step} `) ||
      paused.output().includes("served ") ||
      paused.owner.exitCode !== null,
  )
  expect(paused.output()).toStartWith(`${step} `)
  return paused
}

function connects(path: string): Promise<string> {
  const { promise, resolve } = Promise.withResolvers<string>()
  const client = createConnection(path)
  client.once("connect", () => {
    client.destroy()
    resolve("connected")
  })
  client.once("error", (error: NodeJS.ErrnoException) => resolve(error.code ?? error.message))
  return promise
}

function hold(directory: string): () => void {
  const fd = openSync(directory, constants.O_RDONLY | constants.O_DIRECTORY)
  expect(libc?.flock(fd, 2 | 4)).toBe(0)
  let held = true
  const release = (): void => {
    if (held) closeSync(fd)
    held = false
  }
  cleanups.push(release)
  return release
}

function bindOnly(path: string): { listen: () => void } {
  const fd = Number(libc?.socket(1, 1, 0))
  expect(fd).toBeGreaterThanOrEqual(0)
  const address = new Uint8Array(110)
  new DataView(address.buffer).setUint16(0, 1, true)
  address.set(new TextEncoder().encode(path), 2)
  cleanups.push(() => void libc?.close(fd))
  expect(libc?.bind(fd, address, address.length)).toBe(0)
  return { listen: () => expect(libc?.listen(fd, 16)).toBe(0) }
}

async function servedHere(sockets: string, state = join(root, `here-${crypto.randomUUID()}`)) {
  const restore = captureEnvironment(["TMPDIR"])
  process.env["TMPDIR"] = sockets
  try {
    return await serveSharedCodexTools(
      state,
      { seq: 1, pid: process.pid, started: null },
      async () => "ok",
    )
  } finally {
    restore()
  }
}

test("a killed owner's socket directory is gone once the next owner has served and closed", async () => {
  const sockets = makeSockets()
  const { owner } = await served(sockets)
  owner.kill("SIGKILL")
  await once(owner, "exit")
  const [left, ...more] = socketDirectories(sockets)
  expect(more).toEqual([])
  expect(existsSync(join(sockets, `${left}`, "sock"))).toBe(true)
  await swept(sockets)
  expect(socketDirectories(sockets)).toEqual([])
})

for (const [step, done] of [
  ["made", "made its socket directory"],
  ["locked", "locked its socket directory"],
  ["bound", "bound its socket"],
  ["published", "published its endpoint"],
] as const) {
  test(`an owner killed once it has ${done} leaves no directory once the next owner has served and closed`, async () => {
    const sockets = makeSockets()
    await killedAt(sockets, step)
    expect(socketDirectories(sockets)).toHaveLength(1)
    await swept(sockets)
    expect(socketDirectories(sockets)).toEqual([])
  })
}

test("an owner killed while its sweep holds a stale directory's lock leaves neither directory once the next owner has served and closed", async () => {
  const sockets = makeSockets()
  await killedAt(sockets, "bound")
  await killedAt(sockets, "sweeping")
  expect(socketDirectories(sockets)).toHaveLength(2)
  await swept(sockets)
  expect(socketDirectories(sockets)).toEqual([])
})

test.skipIf(!namespaces)(
  "a sweep from a second PID namespace that shares the temporary directory keeps a live owner's socket",
  async () => {
    const sockets = makeSockets()
    const live = await served(sockets)
    const nested = await served(sockets, { namespace: true, foreign: live.report.pid })
    expect(nested.report.ns).not.toBe(live.report.ns)
    expect(nested.report.sees).toBe("ESRCH")
    expect(await closed(nested.owner)).toBe(0)
    expect(live.owner.exitCode).toBeNull()
    expect(await connects(live.socket)).toBe("connected")
  },
)

test.skipIf(!namespaces)(
  "an owner in a second PID namespace keeps its directory while it lives and loses it once it is killed",
  async () => {
    const sockets = makeSockets()
    const nested = await served(sockets, { namespace: true })
    await swept(sockets)
    expect(await connects(nested.socket)).toBe("connected")
    nested.owner.kill("SIGKILL")
    await once(nested.owner, "exit")
    await until(
      "the owner in the second PID namespace to end with the unshare that started it",
      async () => (await connects(nested.socket)) === "ECONNREFUSED",
    )
    await swept(sockets)
    expect(socketDirectories(sockets)).toEqual([])
  },
)

test.skipIf(!existsSync("/proc/self/stat"))(
  "a start time cached for a live owner's PID from an earlier process does not remove its socket",
  async () => {
    const sockets = makeSockets()
    const live = await served(sockets)
    const pid = live.report.pid
    const started = processStarted(pid)
    expect(started).toBeDefined()
    const older = String(Number(started) - 1)
    const fake = join(root, `proc-${crypto.randomUUID()}`)
    mkdirSync(join(fake, String(pid)), { recursive: true })
    const stat = Array(20).fill("0")
    stat[19] = older
    writeFileSync(join(fake, String(pid), "stat"), `${pid} (fixture) ${stat.join(" ")} 0\n`)
    const proc = processReads.proc
    processReads.proc = fake
    try {
      expect(serverAlive({ pid, started: older })).toBe(true)
    } finally {
      processReads.proc = proc
    }
    expect(processStarted(pid)).toBe(started)
    await (await servedHere(sockets))()
    expect(await connects(live.socket)).toBe("connected")
  },
)

test.skipIf(!onLinux)(
  "a starting owner's directory whose lock it holds is kept while its bound socket does not yet listen",
  async () => {
    const sockets = makeSockets()
    const directory = join(sockets, "codex-envoy-tools-starts")
    mkdirSync(directory, { mode: 0o700 })
    hold(directory)
    const socket = join(directory, "sock")
    const starting = bindOnly(socket)
    expect(await connects(socket)).toBe("ECONNREFUSED")
    await swept(sockets)
    starting.listen()
    expect(await connects(socket)).toBe("connected")
  },
)

for (const owned of ["missing", "unreadable"] as const) {
  test.skipIf(!onLinux || (owned === "unreadable" && readsAnything))(
    `an earlier version's directory whose bound socket does not yet listen is kept, with its owner file ${owned}`,
    async () => {
      const sockets = makeSockets()
      const directory = join(sockets, "codex-envoy-starts")
      mkdirSync(directory, { mode: 0o700 })
      const socket = join(directory, "sock")
      const starting = bindOnly(socket)
      const record = join(directory, "owner.json")
      if (owned === "unreadable") {
        writeFileSync(
          record,
          JSON.stringify({ pid: process.pid, started: processStarted(process.pid) ?? null }),
          { mode: 0o000 },
        )
      }
      expect(() => readFileSync(record)).toThrow(owned === "missing" ? "ENOENT" : "EACCES")
      expect(await connects(socket)).toBe("ECONNREFUSED")
      await swept(sockets)
      starting.listen()
      expect(await connects(socket)).toBe("connected")
    },
  )
}

test("an owner whose new directory a sweep removed before it opened it serves from another", async () => {
  const sockets = makeSockets()
  const racing = await pausedAt(sockets, "made")
  const [made] = socketDirectories(sockets)
  await swept(sockets)
  expect(existsSync(join(sockets, `${made}`))).toBe(false)
  racing.owner.stdin.write("\n")
  const live = await servedBy(racing)
  expect(await connects(live.socket)).toBe("connected")
  expect(await closed(live.owner)).toBe(0)
  expect(socketDirectories(sockets)).toEqual([])
})

test("an owner whose new directory a sweep removed before it locked it serves from another", async () => {
  const sockets = makeSockets()
  const racing = await pausedAt(sockets, "locking")
  const [made] = socketDirectories(sockets)
  await swept(sockets)
  expect(existsSync(join(sockets, `${made}`))).toBe(false)
  racing.owner.stdin.write("\n")
  const live = await servedBy(racing)
  expect(await connects(live.socket)).toBe("connected")
  expect(await closed(live.owner)).toBe(0)
  expect(socketDirectories(sockets)).toEqual([])
})

test.skipIf(!onLinux)(
  "an owner whose new directory another process locked first serves from another, which no sweep removes",
  async () => {
    const sockets = makeSockets()
    const racing = await pausedAt(sockets, "locking")
    const [made] = socketDirectories(sockets)
    const release = hold(join(sockets, `${made}`))
    racing.owner.stdin.write("\n")
    const live = await servedBy(racing)
    release()
    await swept(sockets)
    expect(existsSync(join(sockets, `${made}`))).toBe(false)
    expect(await connects(live.socket)).toBe("connected")
    expect(await closed(live.owner)).toBe(0)
    expect(socketDirectories(sockets)).toEqual([])
  },
)

test("an owner that finds each of eight new directories locked by another process serves from a directory no sweep removes", async () => {
  const sockets = makeSockets()
  const live = await servedBy(
    start(sockets, {
      faults: { CODEX_TOOL_LINK_REFUSE: String(osConstants.errno.EWOULDBLOCK) },
    }),
  )
  const unswept = basename(dirname(live.socket))
  expect(unswept).toMatch(/^codex-envoy-[A-Za-z0-9]{6}$/)
  const held = socketDirectories(sockets).filter((name) => name !== unswept)
  expect(held).toHaveLength(8)
  for (const name of held) expect(name).toMatch(/^codex-envoy-tools-[A-Za-z0-9]{6}$/)
  expect(await connects(live.socket)).toBe("connected")
  expect(await closed(live.owner)).toBe(0)
  expect(socketDirectories(sockets)).toEqual(held)
  await swept(sockets)
  expect(socketDirectories(sockets)).toEqual([])
})

test("an owner that closes while its sweep still removes another directory stops serving and removes its endpoint and its own directory first", async () => {
  const sockets = makeSockets()
  const stale = join(sockets, "codex-envoy-tools-stale0")
  mkdirSync(stale, { mode: 0o700 })
  const started = start(sockets, { faults: { CODEX_TOOL_LINK_HOLD_SWEEP: "1" } })
  const live = await servedBy(started)
  await until("the owner's sweep to hold its removal of the stale directory", () =>
    live.output().includes(`sweep-held ${stale}\n`),
  )
  const pointer = join(started.state, `1.${live.report.pid}.socket`)
  live.owner.stdin.end()
  await until(
    "the owner to remove its endpoint and its own directory",
    () => !existsSync(pointer) && !existsSync(dirname(live.socket)),
  )
  expect(await connects(live.socket)).toBe("ENOENT")
  expect(existsSync(stale)).toBe(true)
  expect(live.owner.exitCode).toBeNull()
  live.owner.kill("SIGUSR2")
  const [code] = (await settled("the owner to close", once(live.owner, "exit"))) as [number | null]
  expect(code).toBe(0)
  expect(socketDirectories(sockets)).toEqual([])
})

test("an owner that cannot publish its endpoint removes its socket directory", async () => {
  const sockets = makeSockets()
  const state = join(root, `here-${crypto.randomUUID()}`)
  mkdirSync(join(state, `1.${process.pid}.socket`), { recursive: true })
  await expect(servedHere(sockets, state)).rejects.toThrow()
  expect(socketDirectories(sockets)).toEqual([])
})

test("an owner that cannot publish its endpoint leaves no staged endpoint in the state directory", async () => {
  const sockets = makeSockets()
  const state = join(root, `here-${crypto.randomUUID()}`)
  mkdirSync(join(state, `1.${process.pid}.socket`), { recursive: true })
  await expect(servedHere(sockets, state)).rejects.toThrow()
  expect(readdirSync(state)).toEqual([`1.${process.pid}.socket`])
})

for (const refusal of ["EOPNOTSUPP", "ENOTSUP", "ENOLCK", "EINVAL", "EBADF"] as const) {
  test(`an owner whose directory lock is refused with ${refusal} serves from a directory no sweep removes, and removes it when it closes`, async () => {
    const sockets = makeSockets()
    const live = await servedBy(
      start(sockets, {
        faults: { CODEX_TOOL_LINK_REFUSE: String(osConstants.errno[refusal]) },
      }),
    )
    const [unswept, ...more] = socketDirectories(sockets)
    expect(more).toEqual([])
    expect(unswept).toMatch(/^codex-envoy-[A-Za-z0-9]{6}$/)
    expect(live.socket).toBe(join(sockets, `${unswept}`, "sock"))
    await swept(sockets)
    expect(socketDirectories(sockets)).toEqual([`${unswept}`])
    expect(await connects(live.socket)).toBe("connected")
    expect(await closed(live.owner)).toBe(0)
    expect(socketDirectories(sockets)).toEqual([])
  })
}

test("an owner whose every lock is refused makes no directory a sweep looks at", async () => {
  const sockets = makeSockets()
  const refused = await pausedAt(sockets, "made", {
    CODEX_TOOL_LINK_REFUSE: String(osConstants.errno.ENOLCK),
  })
  expect(refused.output()).toMatch(/^made \S+\/codex-envoy-[A-Za-z0-9]{6}\n/)
  refused.owner.stdin.write("\n")
  const live = await servedBy(refused)
  expect(socketDirectories(sockets)).toEqual([basename(dirname(live.socket))])
  expect(await closed(live.owner)).toBe(0)
  expect(socketDirectories(sockets)).toEqual([])
})

test("an owner whose exclusive locks are refused while shared locks are granted makes no directory a sweep looks at", async () => {
  const sockets = makeSockets()
  const refused = await pausedAt(sockets, "made", {
    CODEX_TOOL_LINK_REFUSE_EXCLUSIVE: String(osConstants.errno.EBADF),
  })
  expect(refused.output()).toMatch(/^made \S+\/codex-envoy-[A-Za-z0-9]{6}\n/)
  refused.owner.stdin.write("\n")
  const live = await servedBy(refused)
  expect(socketDirectories(sockets)).toEqual([basename(dirname(live.socket))])
  expect(await closed(live.owner)).toBe(0)
  expect(socketDirectories(sockets)).toEqual([])
})

test.skipIf(readsAnything)(
  "an owner whose temporary directory it may write in but not read serves there, and removes its directory when it closes",
  async () => {
    const sockets = makeSockets()
    chmodSync(sockets, 0o300)
    try {
      const live = await served(sockets)
      expect(basename(dirname(live.socket))).toMatch(/^codex-envoy-tools-[A-Za-z0-9]{6}$/)
      expect(await connects(live.socket)).toBe("connected")
      expect(await closed(live.owner)).toBe(0)
    } finally {
      chmodSync(sockets, 0o700)
    }
    expect(socketDirectories(sockets)).toEqual([])
  },
)

test.skipIf(!onLinux)(
  "an owner refused the lock on its new directory once leaves that directory where it is, to the sweep that holds it, and serves from one no sweep takes",
  async () => {
    const sockets = makeSockets()
    const racing = await pausedAt(sockets, "made", {
      CODEX_TOOL_LINK_REFUSE_ONCE: String(osConstants.errno.ENOLCK),
    })
    const [made] = socketDirectories(sockets)
    const candidate = join(sockets, `${made}`)
    const inode = statSync(candidate).ino
    const release = hold(candidate)
    racing.owner.stdin.write("\n")
    const live = await servedBy(racing)
    expect(statSync(candidate, { throwIfNoEntry: false })?.ino).toBe(inode)
    expect(readdirSync(candidate)).toEqual([])
    expect(basename(dirname(live.socket))).toMatch(/^codex-envoy-[A-Za-z0-9]{6}$/)
    release()
    await swept(sockets)
    expect(existsSync(candidate)).toBe(false)
    expect(await connects(live.socket)).toBe("connected")
    expect(await closed(live.owner)).toBe(0)
    expect(socketDirectories(sockets)).toEqual([])
  },
)

test("an owner refused the lock on its new directory once keeps off the live directory another owner made under that name after a sweep removed it", async () => {
  const sockets = makeSockets()
  const racing = await pausedAt(sockets, "made", {
    CODEX_TOOL_LINK_REFUSE_ONCE: String(osConstants.errno.ENOLCK),
  })
  const [made] = socketDirectories(sockets)
  await swept(sockets)
  expect(existsSync(join(sockets, `${made}`))).toBe(false)
  const other = await servedBy(start(sockets, { faults: { CODEX_TOOL_LINK_NAME: `${made}` } }))
  expect(other.socket).toBe(join(sockets, `${made}`, "sock"))
  racing.owner.stdin.write("\n")
  await until(
    "the refused owner to serve or end",
    () => racing.output().includes("served ") || racing.owner.exitCode !== null,
  )
  expect(await connects(other.socket)).toBe("connected")
  const live = await servedBy(racing)
  expect(basename(dirname(live.socket))).toMatch(/^codex-envoy-[A-Za-z0-9]{6}$/)
  expect(await connects(live.socket)).toBe("connected")
  expect(await closed(live.owner)).toBe(0)
  expect(await closed(other.owner)).toBe(0)
  expect(socketDirectories(sockets)).toEqual([])
})

test("an owner that cannot open its new directory leaves it to the next owner's sweep", async () => {
  const sockets = makeSockets()
  const failed = start(sockets, { faults: { CODEX_TOOL_LINK_OPEN_FAILS: "EMFILE" } })
  await until("the owner to fail to start", () => failed.owner.exitCode !== null)
  expect(failed.owner.exitCode).not.toBe(0)
  const [left, ...more] = socketDirectories(sockets)
  expect(more).toEqual([])
  expect(left).toMatch(/^codex-envoy-tools-[A-Za-z0-9]{6}$/)
  await swept(sockets)
  expect(socketDirectories(sockets)).toEqual([])
})

test("an owner closed more than once removes its directory and lets go of its lock once", async () => {
  const sockets = makeSockets()
  const close = await servedHere(sockets)
  expect(socketDirectories(sockets)).toHaveLength(1)
  await Promise.all([close(), close()])
  await close()
  expect(socketDirectories(sockets)).toEqual([])
})

test.skipIf(readsAnything)(
  "a stale directory the sweep cannot remove does not keep it from removing the others",
  async () => {
    const sockets = makeSockets()
    for (let each = 0; each < 3; each++) await killedAt(sockets, "bound")
    const [first, ...others] = readdirSync(sockets).filter((name) =>
      name.startsWith("codex-envoy-"),
    )
    expect(others).toHaveLength(2)
    const refusing = join(sockets, `${first}`)
    chmodSync(refusing, 0o500)
    try {
      await swept(sockets)
      expect(socketDirectories(sockets)).toEqual([`${first}`])
    } finally {
      chmodSync(refusing, 0o700)
    }
    await swept(sockets)
    expect(socketDirectories(sockets)).toEqual([])
  },
)

test("a stale directory that holds a named pipe is removed without blocking the next owner's close", async () => {
  const sockets = makeSockets()
  await killedAt(sockets, "bound")
  const [stale] = socketDirectories(sockets)
  const pipe = join(sockets, `${stale}`, "owner.json")
  rmSync(pipe, { force: true })
  expect(spawnSync("mkfifo", [pipe]).status).toBe(0)
  await swept(sockets)
  expect(socketDirectories(sockets)).toEqual([])
})

test("an entry named as a socket directory that is not a directory is kept, and the sweep does not block on it", async () => {
  const sockets = makeSockets()
  const pipe = join(sockets, "codex-envoy-tools-pipe00")
  expect(spawnSync("mkfifo", [pipe]).status).toBe(0)
  const file = join(sockets, "codex-envoy-tools-file00")
  writeFileSync(file, "")
  const elsewhere = join(sockets, "elsewhere")
  mkdirSync(elsewhere)
  writeFileSync(join(elsewhere, "kept"), "")
  const link = join(sockets, "codex-envoy-tools-link00")
  symlinkSync(elsewhere, link)
  await swept(sockets)
  expect(lstatSync(pipe).isFIFO()).toBe(true)
  expect(lstatSync(file).isFile()).toBe(true)
  expect(lstatSync(link).isSymbolicLink()).toBe(true)
  expect(existsSync(join(elsewhere, "kept"))).toBe(true)
})

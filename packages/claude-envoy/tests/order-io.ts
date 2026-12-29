import { mock } from "bun:test"
import { AsyncLocalStorage } from "node:async_hooks"
import { EventEmitter } from "node:events"
import * as realFs from "node:fs"
import type { FileHandle } from "node:fs/promises"
import * as realPromises from "node:fs/promises"
import * as realNet from "node:net"

type FileListener = (current: realFs.Stats, previous: realFs.Stats) => void

/** One run of a host's plugin process inside the test's process. Once it is over, nothing that it awaits comes back. */
export interface Life {
  isOver: boolean
  readonly files: Set<FileHandle>
  readonly stops: Set<() => void>
  readonly watchers: Map<string, Set<FileListener>>
  readonly watches: Map<string, Set<() => void>>
}

/** What Codex's own queue answers to a question about an input that it was given. */
export interface CodexQueue {
  holds(thread: string, isIt: (input: string) => boolean): Promise<boolean>
  take(thread: string, isIt: (input: string) => boolean): Promise<boolean>
}

export interface OrderIo {
  readonly lifeOf: AsyncLocalStorage<Life>
  /** File operations of the plugin that have not come back yet. */
  underWay: number
  /** Grows with each change that the plugin makes to a file. */
  changes: number
  refusesWrite: (path: string) => boolean
  connect: () => Promise<unknown>
  queueMessage: (thread: string, message: string) => Promise<void>
  askSideQuestion: (question: string) => Promise<string>
  queue: CodexQueue
  /** What listens behind the socket of a Legion bridge. */
  openSocket: (path: string) => EventEmitter
  say: (line: string) => void
}

const never = new Promise<never>(() => undefined)
const unset = (): never => {
  throw new Error("the order's program has not started")
}

const STORE = Symbol.for("legion.claude-envoy.order-io")
const store = globalThis as unknown as Record<symbol, OrderIo | undefined>
const installed = store[STORE]

/** One for the process, also where a preload and a test both load this file. */
export const orderIo: OrderIo = installed ?? {
  lifeOf: new AsyncLocalStorage<Life>(),
  underWay: 0,
  changes: 0,
  refusesWrite: () => false,
  connect: unset,
  queueMessage: unset,
  askSideQuestion: unset,
  queue: { holds: unset, take: unset },
  openSocket: unset,
  say: () => undefined,
}
store[STORE] = orderIo

const CHANGES = new Set(["appendFile", "rename", "rm", "truncate", "unlink", "write", "writeFile"])
const NOT_AWAITED = new Set(["glob", "watch"])
const HANDLE_CALLS = [
  "appendFile",
  "close",
  "datasync",
  "read",
  "readFile",
  "stat",
  "sync",
  "truncate",
  "write",
  "writeFile",
] as const

const paths = new WeakMap<object, string>()

let last: Promise<unknown> = Promise.resolve()

/** One after the other, so that an order's operations end in the same sequence each time that it runs. */
async function follow<T>(life: Life, name: string, call: () => Promise<T>): Promise<T> {
  if (life.isOver) return never
  orderIo.underWay += 1
  if (CHANGES.has(name)) orderIo.changes += 1
  const ended = last.then(call).then(
    (value) => ({ value }),
    (error: unknown) => ({ error }),
  )
  last = ended
  const outcome = await ended
  orderIo.underWay -= 1
  if (life.isOver) return never
  if ("error" in outcome) throw outcome.error
  return outcome.value
}

type Call = (this: unknown, ...args: unknown[]) => Promise<unknown>

const followed = (name: string, call: Call): Call =>
  function (...args) {
    const life = orderIo.lifeOf.getStore()
    if (life === undefined) return call.apply(this, args)
    return follow(life, name, async () => {
      const value = await call.apply(this, args)
      if (name === "open") {
        paths.set(value as FileHandle, String(args[0]))
        life.files.add(value as FileHandle)
      }
      return value
    })
  }

async function install(): Promise<void> {
  const probe = await realPromises.open("/dev/null")
  const handles = Object.getPrototypeOf(probe) as Record<string, Call>
  await probe.close()
  for (const name of HANDLE_CALLS) {
    const call = handles[name]
    if (call === undefined) throw new Error(`a file handle has no ${name}`)
    handles[name] = function (...args) {
      const life = orderIo.lifeOf.getStore()
      if (life === undefined) return call.apply(this, args)
      return follow(life, name, async () => {
        if (name === "close") life.files.delete(this as FileHandle)
        const path = paths.get(this as object)
        if (CHANGES.has(name) && path !== undefined && orderIo.refusesWrite(path)) {
          throw Object.assign(new Error("ENOSPC: no space left on device, write"), { code: "ENOSPC" })
        }
        return call.apply(this, args)
      })
    }
  }

  const { scan } = Bun.Glob.prototype
  Bun.Glob.prototype.scan = function (...args: Parameters<typeof scan>) {
    const life = orderIo.lifeOf.getStore()
    if (life === undefined) return scan.apply(this, args)
    const listed = follow(life, "scan", () => Array.fromAsync(scan.apply(this, args)))
    return (async function* () {
      yield* (await listed).sort()
    })()
  }

  const promises: Record<string, unknown> = Object.fromEntries(
    Object.entries(realPromises).map(([name, value]) => [
      name,
      typeof value === "function" && !NOT_AWAITED.has(name) ? followed(name, value as Call) : value,
    ]),
  )
  for (const name of ["node:fs/promises", "fs/promises"]) {
    mock.module(name, () => ({ ...promises, default: promises }))
  }

  const fs = {
    ...realFs,
    watchFile: (path: string, options: object, listener: FileListener) => {
      const life = orderIo.lifeOf.getStore()
      if (life === undefined) return realFs.watchFile(path, options, listener)
      const listeners = life.watchers.get(path) ?? new Set()
      life.watchers.set(path, listeners.add(listener))
      return undefined
    },
    unwatchFile: (path: string, listener: FileListener) => {
      const life = orderIo.lifeOf.getStore()
      if (life === undefined) return realFs.unwatchFile(path, listener)
      life.watchers.get(path)?.delete(listener)
    },
    watch: (path: string, changed: () => void) => {
      const life = orderIo.lifeOf.getStore()
      if (life === undefined) return realFs.watch(path, changed)
      const listeners = life.watches.get(path) ?? new Set()
      life.watches.set(path, listeners.add(changed))
      return Object.assign(new EventEmitter(), { close: () => listeners.delete(changed) })
    },
  }
  for (const name of ["node:fs", "fs"]) mock.module(name, () => ({ ...fs, default: fs }))

  const createConnection = (path: string) =>
    orderIo.lifeOf.getStore() === undefined
      ? realNet.createConnection(path)
      : orderIo.openSocket(path)
  const net = { ...realNet, createConnection }
  for (const name of ["node:net", "net"]) mock.module(name, () => ({ ...net, default: net }))

  for (const name of ["nats", "@nats-io/transport-node"]) {
    const real = await import(name).catch(() => undefined)
    if (real === undefined) continue
    mock.module(name, () => ({
      ...real,
      connect: (options: unknown) =>
        orderIo.lifeOf.getStore() === undefined ? real.connect(options) : orderIo.connect(),
    }))
  }

  mock.module("@modelcontextprotocol/sdk/server/stdio.js", () => ({
    StdioServerTransport: class {
      onclose: (() => void) | undefined
      async start(): Promise<void> {}
      async send(): Promise<void> {}
      async close(): Promise<void> {
        this.onclose?.()
      }
    },
  }))

  const gates = { ...(await import("../src/stop-gates")) }
  mock.module("../src/stop-gates", () => ({
    ...gates,
    gatedStderr: (stopping: () => boolean) =>
      orderIo.lifeOf.getStore() === undefined
        ? gates.gatedStderr(stopping)
        : (line: string) => orderIo.say(line),
  }))

  const reads = { ...(await import("../src/codex/codex-process-reads")) }
  mock.module("../src/codex/codex-process-reads", () => ({
    ...reads,
    beginStop: async () => {
      const life = orderIo.lifeOf.getStore()
      if (life === undefined) return reads.beginStop()
      const stops = [...life.stops]
      life.stops.clear()
      for (const stop of stops) stop()
    },
    onStop: (step: () => void) => {
      const life = orderIo.lifeOf.getStore()
      if (life === undefined) reads.onStop(step)
      else life.stops.add(step)
    },
  }))

  const cli = { ...(await import("../src/codex/codex-cli")) }
  mock.module("../src/codex/codex-cli", () => ({
    ...cli,
    queueMessage: (...args: Parameters<typeof cli.queueMessage>) =>
      orderIo.lifeOf.getStore() === undefined
        ? cli.queueMessage(...args)
        : orderIo.queueMessage(args[1], args[2]),
    askSideQuestion: (...args: Parameters<typeof cli.askSideQuestion>) =>
      orderIo.lifeOf.getStore() === undefined
        ? cli.askSideQuestion(...args)
        : orderIo.askSideQuestion(args[2]),
    codexQueueReader: () => ({ ...orderIo.queue, end: () => undefined }),
  }))
}

if (installed === undefined) await install()

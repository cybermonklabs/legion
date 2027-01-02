import { createConnection, createServer } from "node:net"
import { connect } from "@nats-io/transport-node"
import { afterAll, beforeAll, describe, expect, test } from "bun:test"
import { mkdir, readFile, rename, rm, rmdir, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import {
  type EnvoyStack,
  startStoppableEnvoyStack,
  useEnvoyStackDirectory,
} from "@legion/envoy-client/test/envoy-stack"
import { startStallProxy } from "@legion/envoy-client/test/stall-proxy"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { withPathsServer } from "./channel-paths-server"
import { sharedCodexFixture } from "./codex-shared-fixture"
import { type FakeMod, startFakeMod } from "./fake-mod"
import { modSocketScratch, sessionModSocket } from "./mod-socket-scratch"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const codexFixture = sharedCodexFixture()
const channelEntry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")
const HEARTBEAT = 500
const LIMIT = 200_000
const wait = (ms: number): Promise<void> => new Promise((done) => setTimeout(done, ms))
const seen = (row: string, what: unknown): void =>
  console.log(`SEEN ${row} ${JSON.stringify(what)}`)

async function until(what: string, ready: () => unknown, ms = 30_000): Promise<number> {
  const from = Date.now()
  for (;;) {
    if (await ready()) return Date.now() - from
    if (Date.now() - from > ms) throw new Error(`TIMED OUT (${ms} ms): ${what}`)
    await wait(25)
  }
}

interface Call {
  readonly at: number
  readonly path: string
  readonly by: string
  readonly topics: readonly string[]
  readonly status: number
}

let stack: EnvoyStack
const proxies: ReturnType<typeof Bun.serve>[] = []
const calls: Call[] = []
const work = useEnvoyStackDirectory()
let stopStack: () => Promise<void> = async () => undefined

beforeAll(async () => {
  const start = startStoppableEnvoyStack({ work })
  stopStack = start.stop
  stack = await start.started
}, 200_000)
afterAll(async () => {
  for (const proxy of proxies) void proxy.stop(true)
  await stopStack()
}, 60_000)

type Before = (path: string, count: number) => Promise<void> | void

function proxyOf(by: string, before?: Before): number {
  const seenPaths = new Map<string, number>()
  const proxy = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    idleTimeout: 120,
    async fetch(request) {
      const url = new URL(request.url)
      const body = await request.text()
      const headers = new Headers(request.headers)
      headers.delete("host")
      const at = Date.now()
      const path = `${request.method} ${url.pathname}`
      const count = (seenPaths.get(path) ?? 0) + 1
      seenPaths.set(path, count)
      await before?.(path, count)
      const answer = await fetch(`${stack.envoyUrl}${url.pathname}${url.search}`, {
        method: request.method,
        headers,
        ...(body === "" ? {} : { body }),
      })
      const text = await answer.text()
      let said: { topics?: string[] } = {}
      try {
        said = JSON.parse(body)
      } catch {}
      calls.push({ at, path, by, topics: said.topics ?? [], status: answer.status })
      const out = new Headers(answer.headers)
      out.delete("content-encoding")
      out.delete("content-length")
      return new Response(text, { status: answer.status, headers: out })
    },
  })
  proxies.push(proxy)
  return proxy.port ?? 0
}

interface Home {
  readonly session: string
  readonly root: string
  readonly config: string
  readonly records: string
  readonly transcript: string
  readonly team: (name: string) => string
  readonly end: () => Promise<void>
  readonly hosts: Host[]
}

async function home(): Promise<Home> {
  const root = await modSocketScratch("two-")
  const session = crypto.randomUUID()
  const config = join(root, "config")
  const projects = join(config, "projects", "workspace")
  await mkdir(projects, { recursive: true })
  await mkdir(join(root, "data"))
  const transcript = join(projects, `${session}.jsonl`)
  await writeFile(transcript, "")
  const short = session.slice(0, 8)
  const hosts: Host[] = []
  return {
    session,
    root,
    config,
    records: join(config, `envoy-host-records-${session}.ndjson`),
    transcript,
    team: (name) => `notifications.team.${name}-${short}`,
    hosts,
    async end() {
      for (const host of hosts) host.kill("SIGKILL")
      await Promise.all(hosts.map((host) => host.exited))
      await rm(root, { recursive: true, force: true })
    },
  }
}

interface Host {
  readonly name: string
  readonly exited: Promise<number>
  readonly stderr: () => string
  readonly asked: string[]
  tool(name: string, args: Record<string, unknown>): Promise<string>
  shown(marker: string): number
  kill(signal: NodeJS.Signals): void
  link(stuck?: boolean): Promise<void>
}

interface Wire {
  readonly url: string
  cut(isCut: boolean): void
  hold(isOn: boolean): number
  readonly opened: () => number
  end(): void
}
function wireOf(): Wire {
  const target = new URL(stack.natsUrl)
  const pairs = new Set<{ end(): void }>()
  let isOff = false
  let isHeld = false
  const kept: (() => void)[] = []
  let opened = 0
  const server = createServer((socket) => {
    if (isOff) {
      socket.destroy()
      return
    }
    opened += 1
    const up = createConnection({ host: target.hostname, port: Number(target.port) })
    const pair = {
      end() {
        pairs.delete(pair)
        socket.destroy()
        up.destroy()
      },
    }
    pairs.add(pair)
    for (const side of [socket, up]) {
      side.on("error", () => pair.end())
      side.on("close", () => pair.end())
    }
    socket.pipe(up)
    up.on("data", (data) => {
      if (isHeld) kept.push(() => socket.write(data))
      else socket.write(data)
    })
  })
  server.listen(0, "127.0.0.1")
  const address = server.address() as { port: number }
  return {
    url: `nats://127.0.0.1:${address.port}`,
    cut(isCut) {
      isOff = isCut
      if (isCut) for (const pair of [...pairs]) pair.end()
    },
    hold(isOn) {
      isHeld = isOn
      const count = kept.length
      if (!isOn) for (const give of kept.splice(0)) give()
      return count
    },
    opened: () => opened,
    end() {
      for (const pair of [...pairs]) pair.end()
      server.close()
    },
  }
}

async function host(
  at: Home,
  name: string,
  options: {
    runtime?: string
    mod?: boolean
    stuck?: () => boolean
    heartbeat?: number
    before?: Before
    asked?: string
    nats?: string
    preload?: (root: string) => string
  } = {},
): Promise<Host> {
  const port = proxyOf(`${at.session}/${name}`, options.before)
  await writeFile(
    join(at.config, "envoy.json"),
    JSON.stringify({
      envoy: { enabled: true, url: `http://127.0.0.1:${port}`, natsUrls: [options.nats ?? stack.natsUrl] },
      dispatch: { enabled: false },
    }),
  )
  const runtime = join(at.root, options.runtime ?? name)
  await mkdir(runtime, { recursive: true, mode: 0o700 })
  const pidFile = join(at.root, `${name}.pid`)
  const preload = join(at.root, "preload.ts")
  await writeFile(preload, options.preload?.(at.root) ?? "")
  const heard: { at: number; text: string }[] = []
  const notes: unknown[] = []
  const child = Bun.spawn(
    [
      "sh",
      "-c",
      'exec 3<&0; "$0" --preload "$3" "$1" <&3 & echo $! > "$2"; wait $!',
      process.execPath,
      channelEntry,
      pidFile,
      preload,
    ],
    {
      cwd: at.root,
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: at.root,
        CLAUDE_CONFIG_DIR: at.config,
        CLAUDE_CODE_SESSION_ID: at.session,
        CLAUDE_PLUGIN_DATA: join(at.root, "data"),
        XDG_RUNTIME_DIR: runtime,
        ENVOY_HEARTBEAT_MS: String(options.heartbeat ?? HEARTBEAT),
        ...(options.asked === undefined ? {} : { ENVOY_ASKED_FILE: options.asked }),
        ...NO_TRANSPILER_CACHE,
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    },
  )
  let stderr = ""
  void (async () => {
    for await (const part of child.stderr) {
      const text = new TextDecoder().decode(part)
      stderr += text
      heard.push({ at: Date.now(), text })
    }
  })()
  const answers = new Map<number, (answer: unknown) => void>()
  void (async () => {
    let rest = ""
    for await (const part of child.stdout) {
      rest += new TextDecoder().decode(part)
      const lines = rest.split("\n")
      rest = lines.pop() ?? ""
      for (const line of lines) {
        if (line.trim() === "") continue
        const said = JSON.parse(line) as { id?: number }
        if (said.id !== undefined) answers.get(said.id)?.(said)
        else notes.push(said)
      }
    }
  })()
  let next = 0
  const request = async (method: string, params: unknown): Promise<any> => {
    next += 1
    const id = next
    const answer = Promise.withResolvers<unknown>()
    answers.set(id, answer.resolve)
    child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id, method, params })}\n`)
    child.stdin.flush()
    return await Promise.race([
      answer.promise,
      wait(40_000).then(() => {
        throw new Error(`${name}: no answer to ${method}: ${stderr.slice(-800)}`)
      }),
    ])
  }
  const asked: string[] = []
  let mod: FakeMod | undefined
  const link = async (): Promise<void> => {
    mod = await startFakeMod(sessionModSocket(at.session, { XDG_RUNTIME_DIR: runtime }), {
      sessionId: at.session,
      exited: child.exited,
      wrote: () => stderr,
      transcript: at.transcript,
      ...(options.stuck === undefined
        ? {}
        : {
            answers: {
              "session.message": (args) => {
                asked.push(args.message.text)
                return new Promise(() => undefined)
              },
            },
          }),
    })
  }
  const made = {
    name,
    exited: child.exited,
    stderr: () => stderr,
    asked,
    heard,
    notes,
    told: () => (mod?.madeOf("session.message") ?? []).map(({ message }) => message.text),
    async tool(tool, args) {
      const from = Date.now()
      let answer = await request("tools/call", { name: tool, arguments: args })
      while (JSON.stringify(answer).includes("is still starting") && Date.now() - from < 20_000) {
        await wait(50)
        answer = await request("tools/call", { name: tool, arguments: args })
      }
      const text = JSON.stringify(answer.result ?? answer.error)
      if (answer.error !== undefined || answer.result?.isError === true)
        throw new Error(`${name} ${tool}: ${text}`)
      return text
    },
    shown: (marker) =>
      (mod?.madeOf("session.message") ?? []).filter(({ message }) => message.text.includes(marker))
        .length,
    kill(signal) {
      try {
        const pid = Number(require("node:fs").readFileSync(pidFile, "utf8"))
        process.kill(pid, signal)
      } catch {}
    },
    link,
  }
  at.hosts.push(made)
  await request("initialize", {
    protocolVersion: "2025-06-18",
    capabilities: {},
    clientInfo: { name: "tester", version: "0" },
  })
  child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", method: "notifications/initialized" })}\n`)
  child.stdin.flush()
  if (options.mod !== false) await link()
  return made
}

const row = async (at: Home): Promise<readonly string[]> => {
  const answer = await fetch(`${stack.envoyUrl}/v1/interests/${at.session}`)
  if (!answer.ok) return []
  return ((await answer.json()) as { topics?: string[] }).topics ?? []
}
const follow = (by: Host, ...topics: string[]): Promise<string> =>
  by.tool("envoy_subscribe", { topics })
const leave = (by: Host, ...topics: string[]): Promise<string> =>
  by.tool("envoy_unsubscribe", { topics })
const publish = async (topic: string, message: string): Promise<void> => {
  const answer = await fetch(`${stack.envoyUrl}/v1/messages/publish`, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ topic, message, source: "agent" }),
  })
  if (!answer.ok) throw new Error(`publish ${answer.status} ${await answer.text()}`)
}
interface Heard {
  readonly at: number
  readonly text: string
}
const LONG = Number(process.env["TESTER_LONG_MS"] ?? 665_000)
const LIMIT_ROW = 840_000
const SECRET = "word-9352-hidden"
const FIXED_RANDOM = () => "Math.random = () => 0.5\n"
const flagOf = (root: string) => join(root, "no-lookup")
const LOOKUP = (root: string): string => `
import { existsSync } from "node:fs"
import dns from "node:dns"
import { mock } from "bun:test"
Math.random = () => 0.5
const flag = ${JSON.stringify(flagOf(root))}
const real = dns.lookup
const refused = () => Object.assign(new Error("getaddrinfo ENOTFOUND hub.tester"), { code: "ENOTFOUND", syscall: "getaddrinfo", hostname: "hub.tester" })
const lookup = (name, options, done) => {
  const given = typeof options === "function" ? options : done
  const asked = typeof options === "function" ? {} : options
  if (name !== "hub.tester") return real(name, options, done)
  if (existsSync(flag)) return void setTimeout(() => given(refused()), 5)
  return real("127.0.0.1", asked, given)
}
const promised = (name, options = {}) =>
  new Promise((resolve, reject) => lookup(name, options, (error, address, family) => error ? reject(error) : resolve(options.all ? address : { address, family })))
dns.lookup = lookup
dns.promises.lookup = promised
mock.module("node:dns", () => ({ ...dns, default: dns, lookup }))
mock.module("dns", () => ({ ...dns, default: dns, lookup }))
mock.module("node:dns/promises", () => ({ ...dns.promises, default: dns.promises, lookup: promised }))
`

interface Refuser {
  readonly port: number
  refuse(): Promise<void>
  allow(): Promise<void>
  end(): void
}
async function refuser(): Promise<Refuser> {
  const target = new URL(stack.natsUrl)
  const sockets = new Set<import("node:net").Socket>()
  const make = () =>
    createServer((socket) => {
      const up = createConnection({ host: target.hostname, port: Number(target.port) })
      for (const side of [socket, up]) {
        sockets.add(side)
        side.on("error", () => undefined)
        side.on("close", () => {
          sockets.delete(side)
          socket.destroy()
          up.destroy()
        })
      }
      socket.pipe(up)
      up.pipe(socket)
    })
  let server = make()
  const listen = (port: number) =>
    new Promise<void>((done, fail) => {
      server.once("error", fail)
      server.listen(port, "127.0.0.1", () => done())
    })
  await listen(0)
  const { port } = server.address() as { port: number }
  return {
    port,
    async refuse() {
      const closed = new Promise<void>((done) => server.close(() => done()))
      for (const socket of sockets) socket.destroy()
      await closed
    },
    async allow() {
      server = make()
      await listen(port)
    },
    end() {
      for (const socket of sockets) socket.destroy()
      server.close()
    },
  }
}

const secondsAt = (from: number, at: number): number => Math.round((at - from) / 100) / 10
const outageLines = (heard: readonly Heard[], from: number): string[] =>
  heard
    .flatMap(({ at, text }) => text.split("\n").map((line) => ({ at, line })))
    .filter(({ line }) => /NATS connection/.test(line))
    .map(({ at, line }) => `+${secondsAt(from, at)}s ${line.replace("envoy-channel: ", "")}`)
const otherLines = (heard: readonly Heard[], from: number): string[] =>
  heard
    .filter(({ at }) => at >= from)
    .flatMap(({ at, text }) => text.split("\n").map((line) => ({ at, line })))
    .filter(({ line }) => line.trim() !== "" && !/NATS connection/.test(line))
    .map(({ at, line }) => `+${secondsAt(from, at)}s ${line.slice(0, 170)}`)

interface Up {
  readonly at: Home
  readonly made: Host & { heard: Heard[]; notes: unknown[]; told(): string[] }
  readonly topic: string
  readonly accepted: (from: number, to?: number) => Record<string, number>
}
async function up(nats: string, preload: (root: string) => string): Promise<Up> {
  const at = await home()
  const made = (await host(at, "a", { nats, preload })) as Up["made"]
  await until("the session on its row", async () => (await row(at)).length > 0)
  const topic = at.team("news")
  await follow(made, topic)
  await publish(topic, `before-${at.session}`)
  await until("the message before the loss", () => made.shown(`before-${at.session}`) === 1)
  return {
    at,
    made,
    topic,
    accepted(from, to = Date.now()) {
      const by: Record<string, number> = {}
      for (const call of calls) {
        if (!call.by.startsWith(at.session) || call.at < from || call.at > to) continue
        if (call.path !== "POST /v1/interests/subscribe") continue
        by[call.status] = (by[call.status] ?? 0) + 1
      }
      return by
    },
  }
}
async function stopped(made: Host): Promise<{ ms: number; code: unknown }> {
  const from = Date.now()
  made.kill("SIGTERM")
  const code = await Promise.race([made.exited, wait(40_000).then(() => "STILL RUNS")])
  return { ms: Date.now() - from, code }
}
const gone = async (from: number, ms: number): Promise<void> => {
  const left = from + ms - Date.now()
  if (left > 0) await wait(left)
}

type Scene = () => Promise<Record<string, unknown>>
const STALLS = 1_000_000
const scenes: Record<string, Scene> = {
  async long() {
    const proxy = await startStallProxy(new URL(stack.natsUrl).host)
    const s = await up(proxy.url, FIXED_RANDOM)
    const before = proxy.connections.length
    const toldBefore = s.made.told().length
    const notesBefore = s.made.notes.length
    proxy.stallNext(STALLS)
    const cut = Date.now()
    proxy.cut()
    await wait(5_000)
    await publish(s.topic, `during-${s.at.session}`)
    await gone(cut, LONG)
    const during = { accepted: s.accepted(cut), told: s.made.told().length - toldBefore, notes: s.made.notes.length - notesBefore }
    const dials = proxy.connections.slice(before).map(({ acceptedAt }) => secondsAt(cut, acceptedAt))
    proxy.stallNext(-STALLS)
    const open = Date.now()
    proxy.cut()
    const shown = await until("the waiting message", () => s.made.shown(`during-${s.at.session}`) > 0, 60_000).catch(() => -1)
    await wait(3_000)
    const result = {
      during,
      dials,
      openedAgain: secondsAt(cut, open),
      shownAfterMs: shown,
      shownTimes: s.made.shown(`during-${s.at.session}`),
      toldAfter: s.made.told().length - toldBefore,
      notesAfter: s.made.notes.length - notesBefore,
      lines: outageLines(s.made.heard, cut),
      other: otherLines(s.made.heard, cut).slice(0, 12),
      stop: await stopped(s.made),
    }
    await s.at.end()
    await proxy.close()
    return result
  },
  async short() {
    const proxy = await startStallProxy(new URL(stack.natsUrl).host)
    const s = await up(proxy.url, FIXED_RANDOM)
    proxy.stallNext(STALLS)
    const cut = Date.now()
    proxy.cut()
    await gone(cut, 55_000)
    const before = proxy.connections.length
    proxy.stallNext(-STALLS)
    proxy.cut()
    await until("the connection again", () => proxy.connections.slice(before).some((c) => c.subscribedAt !== undefined))
    const back = proxy.connections.slice(before).find((c) => c.subscribedAt !== undefined)?.subscribedAt ?? 0
    await wait(3_000)
    proxy.stallNext(STALLS)
    const second = Date.now()
    proxy.cut()
    await gone(second, 66_000)
    proxy.stallNext(-STALLS)
    proxy.cut()
    await wait(6_000)
    const result = {
      backAt: secondsAt(cut, back),
      linesFromFirstCut: outageLines(s.made.heard, cut),
      linesFromSecondCut: outageLines(s.made.heard, second),
      accepted: s.accepted(cut),
      stop: await stopped(s.made),
    }
    await s.at.end()
    await proxy.close()
    return result
  },
  async "stop at 30 s"() {
    return await stopAt(30_000)
  },
  async "stop at 59.9 s"() {
    return await stopAt(59_900)
  },
  async "stop at 66 s"() {
    return await stopAt(66_000)
  },
  async frozen() {
    const proxy = await startStallProxy(new URL(stack.natsUrl).host)
    const s = await up(proxy.url, FIXED_RANDOM)
    const before = proxy.connections.length
    proxy.stallNext(STALLS)
    const cut = proxy.freeze()
    await gone(cut, 105_000)
    proxy.stallNext(-STALLS)
    proxy.cut()
    await wait(8_000)
    const result = {
      dials: proxy.connections.slice(before).map(({ acceptedAt }) => secondsAt(cut, acceptedAt)),
      lines: outageLines(s.made.heard, cut),
      accepted: s.accepted(cut),
      stop: await stopped(s.made),
    }
    await s.at.end()
    await proxy.close()
    return result
  },
  async refused() {
    const wire = await refuser()
    const s = await up(`nats://tester:${SECRET}@127.0.0.1:${wire.port}`, FIXED_RANDOM)
    const cut = Date.now()
    await wire.refuse()
    await gone(cut, 68_000)
    await wire.allow()
    await wait(8_000)
    const result = {
      lines: outageLines(s.made.heard, cut),
      hasSecret: s.made.stderr().includes(SECRET),
      accepted: s.accepted(cut),
      stop: await stopped(s.made),
    }
    await s.at.end()
    wire.end()
    return result
  },
  async lookup() {
    const proxy = await startStallProxy(new URL(stack.natsUrl).host)
    try {
      const s = await up(`nats://hub.tester:${new URL(proxy.url).port}`, LOOKUP)
      const flag = flagOf(s.at.root)
      const before = proxy.connections.length
      await writeFile(flag, "")
      const cut = Date.now()
      proxy.cut()
      await gone(cut, 68_000)
      const reached = proxy.connections.length - before
      await rm(flag)
      await wait(8_000)
      const result = { reached, lines: outageLines(s.made.heard, cut), stop: await stopped(s.made) }
      await s.at.end()
      return result
    } finally {
      await proxy.close()
    }
  },
  async codex() {
    const proxy = await startStallProxy(new URL(stack.natsUrl).host)
    const run = await codexFixture.startSharedAppServer(1, {
      natsUrl: proxy.url,
      envoyUrl: stack.envoyUrl,
    })
    const thread = crypto.randomUUID()
    await run.record(thread, "work")
    const interests = async () => (await fetch(`${stack.envoyUrl}/v1/interests/${thread}`)).status
    await until("the thread at the listener", async () => (await interests()) === 200, 60_000)
    await until("the thread's relay", () => proxy.connections.some((c) => c.subscribedAt !== undefined), 60_000)
    const heard: Heard[] = []
    let length = 0
    let on = true
    const reading = (async () => {
      while (on) {
        const all = run.stderr()
        if (all.length > length) heard.push({ at: Date.now(), text: all.slice(length) })
        length = all.length
        await wait(100)
      }
    })()
    const queuedBefore = run.queued().length
    proxy.stallNext(STALLS)
    const before = proxy.connections.length
    const cut = Date.now()
    proxy.cut()
    const sent = await fetch(`${stack.envoyUrl}/v1/messages/send`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ target_session: thread, message: `codex-${thread}`, source: "agent", source_session: "ses_peer" }),
    })
    const answer = `${sent.status} ${(await sent.text()).slice(0, 200)}`
    await gone(cut, 66_000)
    const dials = proxy.connections.slice(before).map(({ acceptedAt }) => secondsAt(cut, acceptedAt))
    const queuedDuring = run.queued().length - queuedBefore
    proxy.stallNext(-STALLS)
    proxy.cut()
    await until("the waiting message in Codex's queue", () => JSON.stringify(run.queued()).includes(`codex-${thread}`), 40_000).catch(() => -1)
    await wait(3_000)
    on = false
    await reading
    const all = run.queued()
    await proxy.close().catch(() => undefined)
    return {
      answer,
      dials,
      queuedDuring,
      queuedAfter: all.length - queuedBefore,
      shown: all.filter((args) => JSON.stringify(args).includes(`codex-${thread}`)).length,
      lines: outageLines(heard, cut),
      other: otherLines(heard, cut).slice(0, 8),
    }
  },
  async "path: relay lost, then native"() {
    return await pathRow("legacy", "native")
  },
  async "path: native lost, then relay"() {
    return await pathRow("native", "legacy")
  },
  async "path: native lost, and back"() {
    return await pathRow("native", "native")
  },
}

async function stopAt(ms: number): Promise<Record<string, unknown>> {
  const proxy = await startStallProxy(new URL(stack.natsUrl).host)
  const s = await up(proxy.url, FIXED_RANDOM)
  proxy.stallNext(STALLS)
  const cut = Date.now()
  proxy.cut()
  await gone(cut, ms)
  const stop = await stopped(s.made)
  await wait(500)
  const result = { stop, lines: outageLines(s.made.heard, cut) }
  await s.at.end()
  await proxy.close()
  return result
}

async function pathRow(first: string, then: string): Promise<Record<string, unknown>> {
  const entry = resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")
  const answer: Record<string, unknown> = { envoy_path: first }
  let proxy: Awaited<ReturnType<typeof startStallProxy>> | undefined
  let result: Record<string, unknown> = {}
  await withPathsServer(
    {
      entry,
      answer,
      hasNativeServer: true,
      async through(path, url) {
        if ((first === "native") !== (path === "native")) return url
        proxy = await startStallProxy(new URL(url).host)
        return proxy.url
      },
    },
    async (session) => {
      if (proxy === undefined) throw new Error("no proxy")
      const wire = proxy
      const lost = first === "native" ? session.native : session.relay
      const other = first === "native" ? session.relay : session.native
      await until("the first path", () => lost.connects.length > 0)
      if (first === "legacy") await session.untilOnRelay()
      await wait(4_000)
      const heard: Heard[] = []
      let length = session.stderr().length
      let on = true
      const reading = (async () => {
        while (on) {
          const all = session.stderr()
          if (all.length > length) heard.push({ at: Date.now(), text: all.slice(length) })
          length = all.length
          await wait(50)
        }
      })()
      const told = session.told().length
      const asked = session.asked.length
      wire.stallNext(STALLS)
      const cut = Date.now()
      wire.cut()
      await gone(cut, 66_000)
      const atMove = Date.now()
      answer["envoy_path"] = then
      if (then === first) wire.stallNext(-STALLS)
      wire.cut()
      const movedMs = await until(
        "the other path",
        () => (then === first ? lost.connects.length > 1 : other.connects.length > 0),
        90_000,
      ).catch(() => -1)
      await wait(8_000)
      on = false
      await reading
      result = {
        movedMs,
        movedAt: secondsAt(cut, atMove),
        trades: session.asked.length - asked,
        told: session.told().slice(told),
        lines: outageLines(heard, cut),
        other: otherLines(heard, cut).slice(0, 14),
      }
    },
  )
  await proxy?.close()
  return result
}

const wanted = (process.env["TESTER_SCENES"] ?? "").split(",").filter((name) => name !== "")
describe("TESTER connection", () => {
  test(
    "TESTER every scene of a lost connection, in real time",
    async () => {
      useRowGuard(LIMIT_ROW)
      const failed: string[] = []
      await Promise.all(
        Object.entries(scenes)
          .filter(([name]) => wanted.length === 0 || wanted.includes(name))
          .map(async ([name, play], n) => {
            await wait(n * 1_200)
            try {
              seen(`[${name}]`, await play())
            } catch (error) {
              failed.push(name)
              seen(`[${name}] THREW`, String(error instanceof Error ? error.stack : error).slice(0, 900))
            }
          }),
      )
      expect(failed).toEqual([])
    },
    LIMIT_ROW,
  )
})

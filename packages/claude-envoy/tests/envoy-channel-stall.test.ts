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
import { type FakeMod, startFakeMod } from "./fake-mod"
import { modSocketScratch, sessionModSocket } from "./mod-socket-scratch"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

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
  const child = Bun.spawn(
    [
      "sh",
      "-c",
      'exec 3<&0; "$0" "$1" <&3 & echo $! > "$2"; wait $!',
      process.execPath,
      channelEntry,
      pidFile,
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
    for await (const part of child.stderr) stderr += new TextDecoder().decode(part)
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
  const made: Host = {
    name,
    exited: child.exited,
    stderr: () => stderr,
    asked,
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
const registrations = (since: number): Map<string, Call[]> => {
  const by = new Map<string, Call[]>()
  for (const call of calls) {
    if (call.at < since || call.path !== "POST /v1/interests/subscribe") continue
    by.set(call.by, [...(by.get(call.by) ?? []), call])
  }
  return by
}
const beats = async (count: number): Promise<number> => {
  const since = Date.now()
  await until(`${count} registrations of each process`, () => {
    const by = [...registrations(since).values()]
    return by.length >= 2 && by.every((made) => made.length >= count)
  })
  return since
}
const twoUp = async (at: Home, b: Parameters<typeof host>[2] = {}, a: typeof b = {}) => {
  const first = await host(at, "a", a)
  await until("the first process on the row", async () => (await row(at)).length > 0)
  const second = await host(at, "b", b)
  await beats(1)
  return { first, second }
}
const watched = (at: Home, topic: string) => {
  let missed = 0
  let held = 0
  let on = true
  const done = (async () => {
    while (on) {
      if ((await row(at)).includes(topic)) held += 1
      else missed += 1
      await wait(20)
    }
  })()
  return async () => {
    on = false
    await done
    return { held, missed }
  }
}
const counts = (hosts: readonly Host[], markers: readonly string[]) =>
  markers.map((marker) => hosts.map((by) => by.shown(marker)))

const isShown = (shown: readonly number[]): boolean =>
  shown.every((count) => count <= 1) && shown.some((count) => count === 1)
const twice = (shown: readonly (readonly number[])[]): string =>
  `${shown.filter((each) => each.every((count) => count > 0)).length} of ${shown.length}`

describe("TESTER parts: two real processes of one session at a real listener", () => {
  const gate = () => {
    let isArmed = false
    let reached = Promise.withResolvers<void>()
    let go = Promise.withResolvers<void>()
    return {
      before: async (path: string) => {
        if (!isArmed || path !== "POST /v1/interests/subscribe") return
        reached.resolve()
        await go.promise
      },
      arm() {
        reached = Promise.withResolvers<void>()
        go = Promise.withResolvers<void>()
        isArmed = true
      },
      reached: () => reached.promise,
      open() {
        isArmed = false
        go.resolve()
      },
    }
  }
  const mail = async (at: Home, topic: string, hosts: readonly Host[], count = 4) => {
    const markers: string[] = []
    for (let n = 0; n < count; n += 1) {
      const marker = `mail${n}-${crypto.randomUUID().slice(0, 8)}`
      markers.push(marker)
      await publish(topic, marker)
      await wait(HEARTBEAT / 2)
    }
    await wait(4 * HEARTBEAT)
    return counts(hosts, markers)
  }
  const lostOf = (shown: readonly (readonly number[])[]) =>
    shown.filter((each) => each.every((count) => count === 0)).length

  for (const order of ["after the follow and before its answer", "before the follow"] as const)
    for (const turn of [1, 2, 3])
      test(
        `P1 one process unsubscribes ${order} of the other one (${turn})`,
        async () => {
          const at = await home()
          const held = gate()
          try {
            const { first, second } = await twoUp(at, { before: held.before })
            const topic = at.team("parts")
            const old = at.team("old")
            await follow(first, topic, old)
            await follow(second, topic)
            await beats(3)
            let answer: string
            let left: string
            if (order === "before the follow") {
              left = await leave(first, topic)
              answer = await follow(second, topic)
            } else {
              held.arm()
              const asking = follow(second, topic)
              await held.reached()
              await wait(150)
              left = await leave(first, topic)
              held.open()
              answer = await asking
            }
            await beats(4)
            const isOnRow = (await row(at)).includes(topic)
            const shown = await mail(at, topic, [first, second])
            const lost = lostOf(shown)
            const isToldEnded = answer.includes("ended in another process")
            seen(`P1 ${order}`, { isOnRow, lost, isToldEnded, answer: answer.slice(0, 420), left: left.slice(0, 200), shown, old: (await row(at)).includes(old) })
            expect({ isOnRow, lost, isToldEnded }).toEqual(
              order === "before the follow" ? { isOnRow: true, lost: 0, isToldEnded: false } : { isOnRow: false, lost: 4, isToldEnded: true },
            )
          } finally {
            held.open()
            await at.end()
          }
        },
        LIMIT,
      )

  for (const turn of [1, 2, 3, 4])
    test(
      `P2 an unsubscribe waits behind other saves of its process, and the other process is asked for the topic after it (${turn})`,
      async () => {
        const at = await home()
        try {
          const { first, second } = await twoUp(at)
          const rounds: unknown[] = []
          let ended = 0
          for (const [n, gap] of [4, 8, 12, 16, 20, 25, 30, 40, 60, 100].entries()) {
            const topic = at.team(`wait${n}`)
            await follow(first, topic)
            await follow(second, topic)
            await beats(2)
            const burst = Array.from({ length: 25 }, (_, k) => follow(first, at.team(`burst${n}x${k}`)))
            const leaving = leave(first, topic)
            let leftBy = 0
            void leaving.then(() => { leftBy = Date.now() })
            await wait(gap)
            const askedAt = Date.now()
            const answer = await follow(second, topic)
            const answeredAt = Date.now()
            const left = await leaving
            await wait(1)
            await Promise.all(burst)
            await beats(3)
            const isOnRow = (await row(at)).includes(topic)
            const ends = (await readFile(at.records, "utf8")).split("\n").filter((line) => line.includes('"follow-change"') && line.includes(topic)).map((line) => JSON.parse(line) as { recordedAt: number; payload: { removed?: { topics?: readonly string[] } } }).filter(({ payload }) => payload.removed?.topics?.includes(topic)).map(({ recordedAt }) => recordedAt - askedAt)
            const isToldFollowed = /"(added|already)\\?":\[[^\]]*wait/.test(answer.replaceAll("\\", ""))
            const shown = await mail(at, topic, [first, second], 2)
            const lost = lostOf(shown)
            if (isToldFollowed && lost > 0 && ends.every((end) => end < 0)) ended += 1
            rounds.push({ gap, isOnRow, isToldFollowed, lost, unfollowSavedWith: ends, answeredAfter: answeredAt - askedAt, leaveAnsweredAfter: leftBy - askedAt, isRemoved: left.includes("wait") })
          }
          seen("P2", { ended, rounds })
          expect(ended).toBe(0)
        } finally {
          await at.end()
        }
      },
      LIMIT,
    )

  for (const turn of [1, 2, 3])
    test(
      `P3 both processes are asked for one topic, and a message comes between the two asks (${turn})`,
      async () => {
        const at = await home()
        const held = gate()
        try {
          const { first, second } = await twoUp(at, { before: held.before })
          const topic = at.team("between")
          await follow(first, at.team("old"))
          await beats(3)
          held.arm()
          const asking = follow(second, topic)
          await held.reached()
          await wait(200)
          const marker = `between-${at.session}`
          await publish(topic, marker)
          await wait(200)
          const other = await follow(first, topic)
          await wait(100)
          held.open()
          const answer = await asking
          await beats(6)
          const shown = counts([first, second], [marker])
          const later = await mail(at, topic, [first, second], 2)
          seen("P3", { shown, later, answer: answer.slice(0, 200), other: other.slice(0, 200) })
          expect({ between: lostOf(shown), later: lostOf(later) }).toEqual({ between: 0, later: 0 })
        } finally {
          held.open()
          await at.end()
        }
      },
      LIMIT,
    )
})

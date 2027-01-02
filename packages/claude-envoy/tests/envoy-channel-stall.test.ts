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

describe("two real processes of one session at a real listener", () => {
  test(
    "1 one follows and the other sends heartbeats",
    async () => {
      const at = await home()
      try {
        const { first, second } = await twoUp(at)
        for (const [by, other, name] of [
          [first, second, "one"],
          [second, first, "two"],
        ] as const) {
          const topic = at.team(name)
          await follow(by, topic)
          const stop = watched(at, topic)
          await beats(4)
          const held = await stop()
          const markers = [1, 2, 3, 4].map((n) => `${name}-message-${n}-${at.session}`)
          for (const marker of markers) await publish(topic, marker)
          await until("each message shown", () =>
            markers.every((marker) => by.shown(marker) + other.shown(marker) > 0),
          ).catch((error) => seen(`1 ${name} late`, String(error)))
          await beats(3)
          const shown = counts([by, other], markers)
          seen(`1 follow-by-${by.name}`, { held, shown, twice: twice(shown), row: (await row(at)).includes(topic) })
          expect(held.missed).toBe(0)
          expect(shown.every(isShown)).toBe(true)
        }
      } finally {
        seen("1 stderr", at.hosts.map((by) => by.stderr().slice(-700)))
        await at.end()
      }
    },
    LIMIT,
  )

  test(
    "1b twenty topics followed in turn by both while both send heartbeats",
    async () => {
      const at = await home()
      try {
        const { first, second } = await twoUp(at)
        const topics = Array.from({ length: 20 }, (_, n) => at.team(`many${n}`))
        await Promise.all([
          ...topics.map(async (topic, n) => {
            await wait(n * 90)
            await follow(n % 2 === 0 ? first : second, topic)
          }),
        ])
        await beats(3)
        const held = await row(at)
        const lost = topics.filter((topic) => !held.includes(topic))
        const markers = topics.map((_, n) => `many-${n}-${at.session}.`)
        for (const [n, topic] of topics.entries()) await publish(topic, markers[n] ?? "")
        await until("each message shown", () =>
          markers.every((marker) => first.shown(marker) + second.shown(marker) > 0),
        ).catch((error) => seen("1b late", String(error)))
        await beats(2)
        const shown = counts([first, second], markers)
        seen("1b", { lost: lost.length, twice: twice(shown), shown })
        expect(lost).toEqual([])
        expect(shown.every(isShown)).toBe(true)
      } finally {
        await at.end()
      }
    },
    LIMIT,
  )

  test(
    "1c both know a topic from their start: how often both show one message",
    async () => {
      const at = await home()
      try {
        const topic = at.team("known")
        const first = await host(at, "a")
        await until("the first process on the row", async () => (await row(at)).length > 0)
        await follow(first, topic)
        const second = await host(at, "b")
        await beats(2)
        const markers = Array.from({ length: 30 }, (_, n) => `known-${n}-${at.session}.`)
        for (const marker of markers) {
          await publish(topic, marker)
          await wait(60)
        }
        await until("each message shown", () =>
          markers.every((marker) => first.shown(marker) + second.shown(marker) > 0),
        ).catch((error) => seen("1c late", String(error)))
        await beats(3)
        const shown = counts([first, second], markers)
        seen("1c", { twice: twice(shown), shown })
        expect(shown.every(isShown)).toBe(true)
      } finally {
        await at.end()
      }
    },
    LIMIT,
  )

  test(
    "2 one leaves a topic and the other's heartbeats do not bring it back",
    async () => {
      const at = await home()
      try {
        const { first, second } = await twoUp(at)
        const outcome: Record<string, unknown> = {}
        const faults: string[] = []
        for (const [by, name] of [
          [first, "own"],
          [second, "others"],
        ] as const) {
          const topic = at.team(name)
          await follow(first, topic)
          await beats(3)
          const before = (await row(at)).includes(topic)
          const answer = await leave(by, topic)
          const left = await until(
            "the topic off the row",
            async () => !(await row(at)).includes(topic),
            8_000,
          ).catch(() => -1)
          const since = Date.now()
          const stop = watched(at, topic)
          await beats(6)
          const { held } = await stop()
          const named = [...registrations(since).values()].map(
            (made) => made.filter((call) => call.topics.includes(topic)).length,
          )
          const marker = `left-${name}-${at.session}`
          await publish(topic, marker)
          await beats(3)
          outcome[`${name} (left by ${by.name})`] = {
            before,
            left,
            heldAfter: held,
            named,
            shown: counts([first, second], [marker]),
            answer: answer.slice(0, 160),
          }
          if (!before) faults.push(`${name}: not on the row before`)
          if (left < 0 || held > 0) faults.push(`${name}: still on the row`)
          if (first.shown(marker) + second.shown(marker) > 0) faults.push(`${name}: shown`)
        }
        const many = Array.from({ length: 10 }, (_, n) => at.team(`gone${n}`))
        await follow(first, ...many)
        await beats(3)
        const there = await row(at)
        const wasOn = many.filter((topic) => there.includes(topic)).length
        await Promise.all(
          many.map(async (topic, n) => {
            await wait(n * 110)
            await leave(n % 2 === 0 ? first : second, topic)
          }),
        )
        await beats(6)
        const now = await row(at)
        const back = many.filter((topic) => now.includes(topic)).length
        outcome["ten"] = { wasOn, back }
        if (wasOn !== 10) faults.push("ten: not all on the row before")
        if (back > 0) faults.push("ten: back on the row")
        seen("2", outcome)
        expect(faults).toEqual([])
      } finally {
        seen("2 stderr", at.hosts.map((by) => by.stderr().slice(-500)))
        await at.end()
      }
    },
    LIMIT,
  )

  test(
    "3 one ends before it has shown a message on a topic that only it was asked for",
    async () => {
      const at = await home()
      try {
        const { first, second } = await twoUp(at, {}, { stuck: () => true })
        const topic = at.team("handed")
        await follow(first, topic)
        await beats(3)
        const marker = `handed-${at.session}`
        second.kill("SIGSTOP")
        await publish(topic, marker)
        const took = await until("the first process to hand the message over", () =>
          first.asked.some((text) => text.includes(marker)),
        )
        const before = second.shown(marker)
        first.kill("SIGKILL")
        await first.exited
        second.kill("SIGCONT")
        const shownAfter = await until("the other process to show it", () =>
          second.shown(marker) > 0,
        60_000).catch(() => -1)
        await wait(4 * HEARTBEAT)
        seen("3", {
          took,
          before,
          shownAfter,
          shown: second.shown(marker),
          row: (await row(at)).includes(topic),
        })
        expect(shownAfter).toBeGreaterThanOrEqual(0)
        expect(second.shown(marker)).toBe(1)
        expect(await row(at)).toContain(topic)
      } finally {
        seen("3 stderr", at.hosts.map((by) => by.stderr().slice(-700)))
        await at.end()
      }
    },
    LIMIT,
  )

  test(
    "3b both run, one hands over nothing and ends",
    async () => {
      const at = await home()
      try {
        const { first, second } = await twoUp(at, {}, { stuck: () => true })
        const topic = at.team("handed")
        await follow(first, topic)
        await beats(3)
        const markers = [1, 2, 3, 4, 5, 6].map((n) => `both-${n}-${at.session}`)
        for (const marker of markers) await publish(topic, marker)
        await wait(3_000)
        const inFirst = markers.map((marker) => first.asked.some((text) => text.includes(marker)))
        const before = counts([second], markers)
        first.kill("SIGKILL")
        await first.exited
        const shownAfter = await until("each message shown", () =>
          markers.every((marker) => second.shown(marker) > 0),
        60_000).catch(() => -1)
        await wait(4 * HEARTBEAT)
        seen("3b", { inFirst, before, shownAfter, shown: counts([second], markers) })
        expect(counts([second], markers)).toEqual(markers.map(() => [1]))
      } finally {
        seen("3b stderr", at.hosts.map((by) => by.stderr().slice(-700)))
        await at.end()
      }
    },
    LIMIT,
  )

  for (const ends of [false, true]) {
    test(
      `4${ends ? "b" : ""} the saved records cannot be read for a while${ends ? " and the one that follows ends" : ""}`,
      async () => {
        const at = await home()
        try {
          const { first, second } = await twoUp(at)
          const old = at.team("old")
          const fresh = at.team("fresh")
          await follow(first, old)
          await beats(3)
          second.kill("SIGSTOP")
          await follow(first, fresh)
          const aside = `${at.records}.aside`
          const lines = (await readFile(at.records, "utf8")).split("\n").length
          await rename(at.records, aside)
          await mkdir(at.records)
          if (ends) first.kill("SIGKILL")
          second.kill("SIGCONT")
          const stop = watched(at, fresh)
          const stopOld = watched(at, old)
          const markers = [`old-${at.session}`, `fresh-${at.session}`]
          await wait(4 * HEARTBEAT)
          await publish(old, markers[0] ?? "")
          await publish(fresh, markers[1] ?? "")
          const since = Date.now()
          await wait(8_000)
          const during = {
            fresh: await stop(),
            old: await stopOld(),
            shown: counts([first, second], markers),
            registrations: [...registrations(since).values()].map((made) => [
              made.length,
              made.filter((call) => call.topics.includes(fresh)).length,
            ]),
          }
          await rmdir(at.records)
          await rename(aside, at.records)
          const shownAfter = await until("both messages shown", () =>
            markers.every((marker) => first.shown(marker) + second.shown(marker) > 0),
          90_000).catch(() => -1)
          await wait(6 * HEARTBEAT)
          const held = await row(at)
          seen(`4${ends ? "b" : ""}`, {
            lines,
            during,
            shownAfter,
            shown: counts([first, second], markers),
            row: [held.includes(old), held.includes(fresh)],
          })
          expect(during.fresh.missed + during.old.missed).toBe(0)
          expect(during.shown).toEqual([
            [0, 0],
            [0, 0],
          ])
          expect(counts([first, second], markers).every(isShown)).toBe(true)
          expect([held.includes(old), held.includes(fresh)]).toEqual([true, true])
        } finally {
          seen(`4${ends ? "b" : ""} stderr`, at.hosts.map((by) => by.stderr().slice(-900)))
          await at.end()
        }
      },
      LIMIT,
    )
  }

  for (const saved of [false, true]) {
    test(
      `5${saved ? "b" : ""} the second process has no link to Claude Code, as in a second terminal${saved ? ", and both know the topic from their start" : ""}`,
      async () => {
        const at = await home()
        try {
          const topic = at.team("shared")
          const first = await host(at, "a", { runtime: "one" })
          await until("the first process on the row", async () => (await row(at)).length > 0)
          if (saved) await follow(first, topic)
          const second = await host(at, "b", { runtime: "one", mod: false })
          await beats(1)
          if (!saved) await follow(first, topic)
          await beats(4)
          const markers = Array.from({ length: 8 }, (_, n) => `shared-${n}-${at.session}`)
          const late: number[] = []
          for (const marker of markers) {
            await publish(topic, marker)
            late.push(
              await until("the message shown", () => first.shown(marker) > 0, 15_000).catch(
                () => -1,
              ),
            )
          }
          const before = counts([first], markers)
          first.kill("SIGKILL")
          await first.exited
          await second.link()
          const after = `after-${at.session}`
          await publish(topic, after)
          const shownAfter = await until(
            "the second process to show one",
            () => second.shown(after) > 0,
            60_000,
          ).catch(() => -1)
          await wait(4 * HEARTBEAT)
          seen(`5${saved ? "b" : ""}`, {
            late,
            before,
            shownAfter,
            later: counts([second], [...markers, after]),
            row: (await row(at)).includes(topic),
          })
          expect(late.every((ms) => ms >= 0)).toBe(true)
          expect(counts([first], markers)).toEqual(markers.map(() => [1]))
          expect(second.shown(after)).toBe(1)
        } finally {
          seen(`5${saved ? "b" : ""} stderr`, at.hosts.map((by) => by.stderr().slice(-900)))
          await at.end()
        }
      },
      LIMIT,
    )
  }

  for (const moment of [0, 1, 2, 3]) {
    test(
      `6.${moment} the second process starts while the saved records cannot be read (${moment === 0 ? "from before its start" : `from its read ${moment} of the listener's row`})`,
      async () => {
        const at = await home()
        const aside = `${at.records}.aside`
        let broken = 0
        try {
          const first = await host(at, "a")
          await until("the first process on the row", async () => (await row(at)).length > 0)
          const old = at.team("old")
          const fresh = at.team("fresh")
          await follow(first, old)
          const breaks = async (): Promise<void> => {
            await follow(first, fresh)
            await rename(at.records, aside)
            await mkdir(at.records)
            broken = Date.now()
          }
          if (moment === 0) await breaks()
          const second = await host(at, "b", {
            before: async (path, count) => {
              if (moment > 0 && count === moment && path === `GET /v1/interests/${at.session}`)
                await breaks()
            },
          })
          const isBroken = await until("the fault", () => broken > 0, 20_000).catch(() => -1)
          const stops = [watched(at, old), watched(at, fresh)]
          await wait(8 * HEARTBEAT)
          const markers = [`old-${at.session}`, `fresh-${at.session}`]
          await publish(old, markers[0] ?? "")
          await publish(fresh, markers[1] ?? "")
          await wait(8 * HEARTBEAT)
          const during = {
            rows: [await stops[0]?.(), await stops[1]?.()],
            shown: counts([first, second], markers),
            removedBySecond: calls
              .filter(
                (call) =>
                  call.by === `${at.session}/b` && call.path === "POST /v1/interests/unsubscribe",
              )
              .map((call) => call.topics),
          }
          if (broken > 0) {
            await rmdir(at.records)
            await rename(aside, at.records)
          }
          const shownAfter = await until(
            "both messages shown",
            () => markers.every((marker) => first.shown(marker) + second.shown(marker) > 0),
            60_000,
          ).catch(() => -1)
          first.kill("SIGKILL")
          await first.exited
          await wait(6 * HEARTBEAT)
          const alone = [`alone-old-${at.session}`, `alone-fresh-${at.session}`]
          await publish(old, alone[0] ?? "")
          await publish(fresh, alone[1] ?? "")
          await until(
            "the second process to show both alone",
            () => alone.every((marker) => second.shown(marker) > 0),
            40_000,
          ).catch(() => -1)
          const held = await row(at)
          seen(`6.${moment}`, {
            isBroken,
            during,
            shownAfter,
            shown: counts([first, second], markers),
            alone: counts([second], alone),
            row: [held.includes(old), held.includes(fresh)],
          })
          expect(during.rows.map((each) => each?.missed)).toEqual([0, 0])
          expect(counts([first, second], markers).every(isShown)).toBe(true)
          expect(counts([second], alone)).toEqual([[1], [1]])
          expect([held.includes(old), held.includes(fresh)]).toEqual([true, true])
        } finally {
          seen(
            `6.${moment} stderr`,
            at.hosts.map((by) => by.stderr().slice(-900)),
          )
          await at.end()
        }
      },
      LIMIT,
    )
  }

  for (const how of ["two named", "all"] as const) {
    test(
      `7 limit 1: an unsubscribe of ${how} in one process before it has read of a topic that only the other one was asked for`,
      async () => {
        const at = await home()
        try {
          const first = await host(at, "a")
          await until("the first process on the row", async () => (await row(at)).length > 0)
          const quiet = await host(at, "b", { heartbeat: 3_600_000 })
          await until("the second process registered", () =>
            calls.some(
              (call) =>
                call.by === `${at.session}/b` && call.path === "POST /v1/interests/subscribe",
            ),
          )
          await wait(1_500)
          const theirs = at.team("theirs")
          const own = at.team("own")
          await follow(quiet, own)
          await follow(first, theirs)
          const before = await row(at)
          const answer =
            how === "all"
              ? await quiet.tool("envoy_unsubscribe", {})
              : await leave(quiet, own, theirs)
          const left = await until(
            "both topics off the row",
            async () => {
              const now = await row(at)
              return !now.includes(own)
            },
            8_000,
          ).catch(() => -1)
          const isNamed = answer.includes(theirs)
          const isLeft = !(await row(at)).includes(theirs)
          const stops = [watched(at, own), watched(at, theirs)]
          await wait(8 * HEARTBEAT)
          const held = [(await stops[0]?.())?.held, (await stops[1]?.())?.held]
          const marker = `ended-${at.session}`
          await publish(theirs, marker)
          await wait(3 * HEARTBEAT)
          await leave(first, theirs)
          const endedLater = await until(
            "the topic off the row",
            async () => !(await row(at)).includes(theirs),
            8_000,
          ).catch(() => -1)
          await wait(4 * HEARTBEAT)
          const staysOff = !(await row(at)).includes(theirs)
          seen(`7 ${how}`, {
            isNamed,
            isLeft,
            endedLater,
            staysOff,
            before: [before.includes(own), before.includes(theirs)],
            left,
            held,
            shown: counts([first, quiet], [marker]),
            answer: answer.slice(0, 300),
          })
          expect([before.includes(own), before.includes(theirs)]).toEqual([true, true])
          expect(left).toBeGreaterThanOrEqual(0)
          expect(held[0]).toBe(0)
          expect(isNamed).toBe(isLeft)
          expect((held[1] ?? 0) === 0).toBe(isLeft)
          expect(first.shown(marker) + quiet.shown(marker) > 0).toBe(!isLeft)
          expect([endedLater >= 0, staysOff]).toEqual([true, true])
        } finally {
          await at.end()
        }
      },
      LIMIT,
    )
  }

  test(
    "8 an unsubscribe and a follow of the same topic right after it",
    async () => {
      const at = await home()
      try {
        const { first, second } = await twoUp(at)
        const rounds: unknown[] = []
        const topics: string[] = []
        for (const gap of [-1, 0, 3, 15, 60]) {
          const topic = at.team(`again${gap + 1}`)
          topics.push(topic)
          await follow(first, topic)
          await beats(2)
          const left = leave(first, topic).then(
            () => "ok",
            (error) => String(error).slice(0, 160),
          )
          if (gap >= 0) await wait(gap)
          const again = follow(first, topic).then(
            () => "ok",
            (error) => String(error).slice(0, 160),
          )
          rounds.push([gap, await left, await again])
        }
        await beats(4)
        const held = await row(at)
        const markers = topics.map((_, n) => `again-${n}-${at.session}`)
        for (const [n, topic] of topics.entries()) await publish(topic, markers[n] ?? "")
        await until("each message shown", () =>
          markers.every((marker) => first.shown(marker) + second.shown(marker) > 0),
        30_000).catch(() => -1)
        await wait(4 * HEARTBEAT)
        const onRow = topics.map((topic) => held.includes(topic))
        seen("8", { rounds, onRow, shown: counts([first, second], markers) })
        expect(onRow).toEqual(topics.map(() => true))
        expect(counts([first, second], markers).every(isShown)).toBe(true)
      } finally {
        await at.end()
      }
    },
    LIMIT,
  )

  for (const alone of [true, false]) {
    test(
      `8b a stop right after an unsubscribe${alone ? ", no other process" : ", another process runs on"}`,
      async () => {
        const rounds: { gap: number; answer: string; held: boolean; text?: string; shown?: number; again?: string; heldAfter?: boolean; code?: unknown; unsaved?: boolean; took?: number; saved?: unknown; logs?: string[] }[] = []
        for (const gap of [0, 3, 15, 60]) {
          const at = await home()
          try {
            const first = await host(at, "a")
            let other: Host | undefined
            let text = ""
            await until("the first process on the row", async () => (await row(at)).length > 0)
            if (!alone) {
              other = await host(at, "b")
              await beats(1)
            }
            const topic = at.team("stop")
            await follow(first, topic)
            await wait(4 * HEARTBEAT)
            const left = Promise.race([
              leave(first, topic).then(
                (said) => {
                  text = said.slice(0, 300)
                  return "ok"
                },
                (error) => `refused ${String(error).slice(0, 200)}`,
              ),
              first.exited.then(async () => {
                await wait(300)
                return "no answer"
              }),
            ])
            await wait(gap)
            first.kill("SIGTERM")
            const termAt = Date.now()
            let took = -1
            const ended = first.exited.then((code) => {
              took = Date.now() - termAt
              return code
            })
            const answer = await left
            const code = await Promise.race([ended, wait(15_000).then(() => "runs on")])
            if (alone) {
              await host(at, "c")
              await wait(6 * HEARTBEAT)
            } else await wait(6 * HEARTBEAT)
            const held = (await row(at)).includes(topic)
            const round: (typeof rounds)[number] = { gap, answer, held, text }
            rounds.push(round)
            Object.assign(round, { code, took, unsaved: first.stderr().includes("was not saved before the stop") })
            if (held) {
              const files = Bun.spawnSync(["grep", "-rlF", topic, at.root]).stdout.toString().split("\n").filter(Boolean)
              round.saved = files.map((file) => [
                file.slice(at.root.length),
                Bun.spawnSync(["sh", "-c", 'grep -n "" "$0" | tail -n 6 | cut -c1-700', file]).stdout.toString(),
              ])
              round.logs = at.hosts.map((by) => by.stderr().slice(-600))
            }
            if (held && other !== undefined) {
              const word = `stays-${at.session}`
              await publish(topic, word)
              await wait(6 * HEARTBEAT)
              round.shown = other.shown(word)
              round.again = (await leave(other, topic)).slice(0, 120)
              await wait(4 * HEARTBEAT)
              round.heldAfter = (await row(at)).includes(topic)
            }
          } finally {
            await at.end()
          }
        }
        seen(`8b ${alone ? "alone" : "two"}`, rounds)
        expect(rounds.filter(({ answer, held }) => answer === "ok" && held)).toEqual([])
      },
      LIMIT,
    )
  }

  for (const ends of [false, true]) {
    for (const knows of [false, true]) {
      test(
        `9${ends ? "b" : "a"} a process follows a topic that the other one has followed for longer${knows ? " and that it knows already" : ""}, and the other one ${ends ? "ends" : "goes on"}`,
        async () => {
          const at = await home()
          try {
            const { first, second } = await twoUp(at)
            const topic = at.team("longer")
            await follow(first, topic)
            if (knows) await beats(4)
            first.kill("SIGSTOP")
            if (knows) second.kill("SIGSTOP")
            const between = `between-${at.session}`
            await publish(topic, between)
            await wait(300)
            if (knows) second.kill("SIGCONT")
            const answer = await follow(second, topic)
            if (ends) first.kill("SIGKILL")
            first.kill("SIGCONT")
            const took = await until(
              "the message from before the second follow",
              () => first.shown(between) + second.shown(between) > 0,
              60_000,
            ).catch(() => -1)
            await wait(4 * HEARTBEAT)
            const later = `later-${at.session}`
            await publish(topic, later)
            await until(
              "a later message",
              () => first.shown(later) + second.shown(later) > 0,
              30_000,
            ).catch(() => -1)
            await wait(3 * HEARTBEAT)
            const held = (await row(at)).includes(topic)
            seen(`9${ends ? "b" : "a"}${knows ? " known" : ""}`, {
              took,
              shown: counts([first, second], [between, later]),
              held,
              answer: answer.slice(0, 160),
            })
            expect(counts([first, second], [between, later]).every(isShown)).toBe(true)
            expect(held).toBe(true)
          } finally {
            await at.end()
          }
        },
        LIMIT,
      )
    }
  }

  for (const again of [false, true]) {
    test(
      `10${again ? "b" : "a"} an unsubscribe one second after the other process's follow${again ? ", and the other one follows again right after it" : ""}`,
      async () => {
        const at = await home()
        try {
          const { first, second } = await twoUp(at)
          const rounds: unknown[] = []
          const faults: string[] = []
          for (const gap of [1_000, 150, 0]) {
            const topic = at.team(`theirs${gap}`)
            await follow(first, topic)
            await wait(gap)
            const answer = (await leave(second, topic)).slice(0, 200)
            if (again) await follow(first, topic)
            const off = again
              ? 0
              : await until("the topic off the row", async () => !(await row(at)).includes(topic), 8_000).catch(
                  () => -1,
                )
            const stop = watched(at, topic)
            await wait(6 * HEARTBEAT)
            const seenOnRow = await stop()
            const marker = `ten-${gap}-${at.session}`
            await publish(topic, marker)
            if (again)
              await until("the message", () => first.shown(marker) + second.shown(marker) > 0, 20_000).catch(
                () => -1,
              )
            await wait(4 * HEARTBEAT)
            const shown = counts([first, second], [marker])[0] ?? []
            rounds.push({ gap, answer, off, seenOnRow, shown })
            if (again) {
              if (!(await row(at)).includes(topic)) faults.push(`${gap}: the topic is off the row`)
              if (!isShown(shown)) faults.push(`${gap}: the message is not shown once`)
            } else {
              const mayStay = gap < 1_000 && !answer.includes(topic)
              if (!mayStay && (off < 0 || seenOnRow.held > 0)) faults.push(`${gap}: the topic stays or comes back`)
              if (!mayStay && shown.some((count) => count > 0)) faults.push(`${gap}: a message of it is shown`)
              if (mayStay && seenOnRow.missed > 0 && seenOnRow.held > 0) faults.push(`${gap}: the topic comes and goes`)
              if (mayStay && !isShown(shown)) faults.push(`${gap}: the topic stays and its message is not shown once`)
            }
          }
          seen(`10${again ? "b" : "a"}`, { rounds, faults })
          expect(faults).toEqual([])
        } finally {
          await at.end()
        }
      },
      LIMIT,
    )
  }

  for (const below of [".part", ""])
  for (const how of ["in one call", "the wide one later", "the narrow one later", "two processes"] as const) {
    test(
      `${below === "" ? "12 a wide topic and its own base" : "11 a wide topic and a topic below it"}, ${how}`,
      async () => {
        const at = await home()
        try {
          const { first, second } = await twoUp(at)
          const narrow = `${at.team("wide")}${below}`
          const wide = `${at.team("wide")}.>`
          if (how === "in one call") await follow(first, wide, narrow)
          else if (how === "the wide one later") {
            await follow(first, narrow)
            await follow(first, wide)
          } else if (how === "the narrow one later") {
            await follow(first, wide)
            await follow(first, narrow)
          } else {
            await follow(first, narrow)
            await follow(second, wide)
          }
          await beats(4)
          const before = await row(at)
          const markers = [`narrow-${at.session}`, `other-${at.session}`]
          await publish(narrow, markers[0] ?? "")
          await publish(`${at.team("wide")}.other`, markers[1] ?? "")
          await until(
            "both messages",
            () => markers.every((marker) => first.shown(marker) + second.shown(marker) > 0),
            20_000,
          ).catch(() => -1)
          await wait(3 * HEARTBEAT)
          const shown = counts([first, second], markers)
          await leave(first, wide)
          await wait(6 * HEARTBEAT)
          const after = await row(at)
          const later = [`narrow2-${at.session}`, `other2-${at.session}`]
          await publish(narrow, later[0] ?? "")
          await publish(`${at.team("wide")}.other`, later[1] ?? "")
          await until("the narrow one", () => first.shown(later[0] ?? "") + second.shown(later[0] ?? "") > 0, 15_000).catch(
            () => -1,
          )
          await wait(4 * HEARTBEAT)
          const shownLater = counts([first, second], later)
          seen(`${below === "" ? 12 : 11} ${how}`, {
            before: [before.includes(narrow), before.includes(wide)],
            shown,
            after: [after.includes(narrow), after.includes(wide)],
            shownLater,
          })
          expect(before.includes(wide)).toBe(true)
          expect(shown.every(isShown)).toBe(true)
          expect([after.includes(narrow), after.includes(wide)]).toEqual([true, false])
          expect(isShown(shownLater[0] ?? [])).toBe(true)
          expect(shownLater[1]).toEqual([0, 0])
        } finally {
          await at.end()
        }
      },
      LIMIT,
    )
  }

  for (const below of [".part", ""])
  for (const isAtOnce of [false, true]) {
    test(
      `13 a wide topic ends in the process that was asked for it, the other one was asked for ${below === "" ? "its base" : "a topic below it"}${isAtOnce ? " just before (limit 2)" : ""}`,
      async () => {
        const at = await home()
        try {
          const { first, second } = await twoUp(at)
          const narrow = `${at.team("wide")}${below}`
          const wide = `${at.team("wide")}.>`
          const other = `${at.team("wide")}.other`
          await follow(first, wide)
          await beats(4)
          await follow(second, narrow)
          if (!isAtOnce) await beats(6)
          const answer = (await leave(first, wide)).slice(0, 260)
          await wait(3 * HEARTBEAT)
          const stop = watched(at, narrow)
          const rounds: number[][][] = []
          for (let n = 0; n < 6; n += 1) {
            const markers = [`narrow${n}-${at.session}`, `other${n}-${at.session}`]
            await publish(narrow, markers[0] ?? "")
            await publish(other, markers[1] ?? "")
            await wait(HEARTBEAT + 70)
            rounds.push(markers.map((marker) => [first.shown(marker), second.shown(marker)]))
          }
          await wait(4 * HEARTBEAT)
          const markers = rounds.flatMap((_, n) => [`narrow${n}-${at.session}`, `other${n}-${at.session}`])
          const last = counts([first, second], markers)
          const onRow = await stop()
          const now = await row(at)
          const narrows = last.filter((_, n) => n % 2 === 0)
          const others = last.filter((_, n) => n % 2 === 1)
          const lost = narrows.filter((each) => each.every((count) => count === 0)).length
          const isNarrowKept = now.includes(narrow)
          seen(`13${below === "" ? " base" : " below"}${isAtOnce ? " at once" : ""}`, { answer, onRow, now: [isNarrowKept, now.includes(wide)], narrows, others, lost })
          expect(now.length).toBeGreaterThan(0)
          expect(now.includes(wide)).toBe(false)
          expect(others.flat().every((count) => count === 0)).toBe(true)
          if (!isAtOnce) {
            expect({ lost, missed: onRow.missed, isNarrowKept }).toEqual({ lost: 0, missed: 0, isNarrowKept: true })
          }
        } finally {
          await at.end()
        }
      },
      LIMIT,
    )
  }

  for (const isHeld of [true, false])
  for (const ends of [true, false]) {
    test(
      `14 a topic that the other process left is asked for again while the saved records cannot be read${isHeld ? " and a message waits" : ""}, the other process ${ends ? "has ended" : "runs on"}`,
      async () => {
        const at = await home()
        try {
          const { first, second } = await twoUp(at)
          const topic = at.team("again")
          const old = at.team("old")
          await follow(first, topic, old)
          await beats(4)
          second.kill("SIGSTOP")
          const left = (await leave(first, topic)).slice(0, 160)
          await wait(300)
          const isSavedAsLeft = (await readFile(at.records, "utf8")).split("\n").filter((line) => line.includes(topic)).length
          if (ends) {
            first.kill("SIGKILL")
            await first.exited
          }
          const aside = `${at.records}.aside`
          await rename(at.records, aside)
          await mkdir(at.records)
          if (isHeld) await publish(old, `waits-${at.session}`)
          second.kill("SIGCONT")
          await wait(1_500)
          const asking = follow(second, topic).then((text) => text.slice(0, 260), (error) => `refused ${String(error).slice(0, 200)}`)
          const early = await Promise.race([asking, wait(4_000).then(() => "no answer in 4 s")])
          await rmdir(at.records)
          await rename(aside, at.records)
          const answer = await asking
          await wait(10 * HEARTBEAT)
          const stop = watched(at, topic)
          const markers: string[] = []
          for (let n = 0; n < 4; n += 1) {
            markers.push(`again${n}-${at.session}`)
            await publish(topic, markers[n] ?? "")
            await wait(HEARTBEAT + 70)
          }
          await wait(4 * HEARTBEAT)
          const onRow = await stop()
          const now = await row(at)
          const shown = counts([first, second], markers)
          const lost = shown.filter((each) => each.every((count) => count === 0)).length
          seen(`14${isHeld ? " message" : ""}${ends ? " ended" : ""}`, { left, isSavedAsLeft, early: early.slice(0, 200), answer, onRow, now: [now.includes(topic), now.includes(old)], shown, lost, waited: counts([first, second], [`waits-${at.session}`]) })
          expect(now.includes(old)).toBe(true)
          expect({ lost, isKept: now.includes(topic) }).toEqual({ lost: 0, isKept: true })
        } finally {
          seen("14 stderr", at.hosts.map((by) => by.stderr().slice(-700)))
          await at.end()
        }
      },
      LIMIT,
    )
  }

  test(
    "15 a topic that both follow is asked for again in one process, and the other one leaves it afterwards",
    async () => {
      const at = await home()
      try {
        const { first, second } = await twoUp(at)
        const rounds: unknown[] = []
        const faults: string[] = []
        for (const gap of [1_500, 150, 0]) {
          const topic = at.team(`both${gap}`)
          await follow(first, topic)
          await beats(4)
          const again = (await follow(second, topic)).slice(0, 160)
          await wait(gap)
          const answer = (await leave(first, topic)).slice(0, 200)
          const off = await until("the topic off the row", async () => !(await row(at)).includes(topic), 8_000).catch(() => -1)
          await wait(3 * HEARTBEAT)
          const stop = watched(at, topic)
          const marker = `fifteen-${gap}-${at.session}`
          await publish(topic, marker)
          await wait(6 * HEARTBEAT)
          const onRow = await stop()
          const shown = counts([first, second], [marker])[0] ?? []
          rounds.push({ gap, again, answer, off, onRow, shown })
          if (off < 0 || onRow.held > 0) faults.push(`${gap}: the topic stays or comes back`)
          if (shown.some((count) => count > 0)) faults.push(`${gap}: a message of it is shown`)
        }
        seen("15", { rounds, faults })
        expect((await row(at)).length).toBeGreaterThan(0)
        expect(faults).toEqual([])
      } finally {
        await at.end()
      }
    },
    LIMIT,
  )

  for (const [isDuring, ends] of [[false, false], [true, false], [true, true]] as const) {
    test(
      `16 the second process starts with the topics of envoy-agent${isDuring ? ", and the first one is asked for a topic while the second reads the row" : ""}${ends ? " and then ends" : ""}`,
      async () => {
        const at = await home()
        try {
          const first = await host(at, "a")
          await until("the first process on the row", async () => (await row(at)).length > 0)
          const names = ["mine", "fresh", "asked", "leaving"] as const
          const [mine, fresh, asked, leaving] = names.map((name) => at.team(name)) as [string, string, string, string]
          await follow(first, mine, leaving)
          await wait(4 * HEARTBEAT)
          const file = join(at.root, "asked.json")
          await writeFile(file, JSON.stringify({ topics: [asked], leaving: [leaving], session: at.session }))
          let during = ""
          const second = await host(at, "b", {
            asked: file,
            before: async (path) => {
              if (isDuring && during === "" && path === `GET /v1/interests/${at.session}`) {
                during = "asked"
                during = (await follow(first, fresh)).slice(0, 160)
                if (ends) {
                  first.kill("SIGKILL")
                  await first.exited
                }
              }
            },
          })
          await wait(10 * HEARTBEAT)
          if (!isDuring) during = (await follow(first, fresh)).slice(0, 160)
          await wait(6 * HEARTBEAT)
          const stop = watched(at, fresh)
          const markers: string[] = []
          for (let n = 0; n < 3; n += 1) {
            for (const name of names) {
              markers.push(`${name}${n}-${at.session}`)
              await publish(at.team(name), `${name}${n}-${at.session}`)
            }
            await wait(HEARTBEAT + 70)
          }
          await wait(5 * HEARTBEAT)
          const onRow = await stop()
          const now = await row(at)
          const shown = counts([first, second], markers)
          const lostOf = (name: string): number =>
            markers.filter((marker, n) => marker.startsWith(name) && (shown[n] ?? []).every((count) => count === 0)).length
          const lists = (await readFile(at.records, "utf8")).split("\n").filter((line) => line.includes('"takenFrom"')).length
          const now4 = names.map((name) => now.includes(at.team(name)))
          const lost = names.map(lostOf)
          seen(`16${isDuring ? " during" : ""}${ends ? " ended" : ""}`, { during, lists, file: (await readFile(file, "utf8")).slice(0, 200), row: now4, lost, onRow, shown })
          expect(lists).toBe(1)
          expect({ row: now4, lost }).toEqual({ row: [true, true, true, false], lost: [0, 0, 0, 3] })
        } finally {
          seen("16 stderr", at.hosts.map((by) => by.stderr().slice(-700)))
          await at.end()
        }
      },
      LIMIT,
    )
  }

  for (const isAskedAfter of [true, false])
  for (const turn of [1, 2, 3]) {
    test(
      `23 a removal by Dispatch is held back from one process, which registers before it comes and was asked for the topic ${isAskedAfter ? "after" : "before"} it (${turn})`,
      async () => {
        const at = await home()
        const bus = await connect({ servers: stack.natsUrl })
        const wire = wireOf()
        const put = (subject: string, id: string, rest: Record<string, unknown>): void => {
          bus.publish(subject, JSON.stringify({ event_id: id, source_event_id: id, topic: subject, dedupe_key: `tester-${id}`, issued_at: Math.floor(Date.now() / 1000), ...rest }))
        }
        try {
          const { first, second } = await twoUp(at, { nats: wire.url })
          const topic = `notifications.dispatch.issue.TST-${1 + Math.floor(Math.random() * 90_000)}`
          const old = at.team("old")
          await follow(first, topic, old)
          await follow(second, topic)
          await beats(4)
          const before = await row(at)
          await wait(3_000)
          const removedAt = Date.now()
          await wait(5_000)
          const again = isAskedAfter ? (await follow(second, topic)).slice(0, 160) : ""
          await wait(5_000)
          const openedBefore = wire.opened()
          wire.hold(true)
          await wait(200)
          const inbox = `notifications.agent.${at.session}`
          const event = `removal-${at.session}`
          put(inbox, event, {
            source: "dispatch",
            payload_summary: "subscription removed",
            payload: JSON.stringify({
              issue_key: topic.split(".").at(-1),
              type: "subscription.removed",
              actor: { kind: "user", id: "alice" },
              created_at: new Date(removedAt).toISOString(),
              payload: { session_id: at.session, by: { kind: "user", id: "alice" }, topics: [topic] },
            }),
          })
          await bus.flush()
          const taken = await until("the first process to take the removal", async () => (await readFile(at.records, "utf8")).includes(event), 20_000).catch(() => -1)
          const since = Date.now()
          await wait(4 * HEARTBEAT)
          const made = [...registrations(since)].map(([by, calls]) => `${by.slice(-1)} ${calls.length}`)
          const between = (await row(at)).includes(topic)
          const isBack = [made, wire.hold(false)]
          await wait(10 * HEARTBEAT)
          const removalLines = (await readFile(at.records, "utf8")).split("\n").filter((line) => line.includes(event)).length
          const stop = watched(at, topic)
          const markers: string[] = []
          for (let n = 0; n < 4; n += 1) {
            const marker = `after${n}-${at.session}`
            markers.push(marker)
            put(topic, marker, { source: "agent", source_session: "ses_peer", payload_summary: marker })
            await wait(HEARTBEAT + 70)
          }
          await wait(6 * HEARTBEAT)
          const onRow = await stop()
          const now = await row(at)
          const shown = counts([first, second], markers)
          const lost = shown.filter((each) => each.every((count) => count === 0)).length
          seen(`23 ${isAskedAfter ? "after" : "before"}`, { between, before: before.includes(topic), again, taken, isBack, opened: [openedBefore, wire.opened()], removalLines, onRow, now: [now.includes(topic), now.includes(old)], shown, lost })
          expect(before.includes(topic)).toBe(true)
          expect(taken).toBeGreaterThanOrEqual(0)
          expect(now.length).toBeGreaterThan(0)
          expect({ lost, isOnRow: now.includes(topic) }).toEqual(isAskedAfter ? { lost: 0, isOnRow: true } : { lost: 4, isOnRow: false })
        } finally {
          seen("23 stderr", at.hosts.map((by) => by.stderr().slice(-700)))
          await bus.close()
          wire.end()
          await at.end()
        }
      },
      LIMIT,
    )
  }

  for (const isAskedAfter of [true, false])
  for (const ends of [true, false]) {
    test(
      `17 a removal by Dispatch comes late to one process, the other one was asked for the topic ${isAskedAfter ? "after" : "before"} it${ends ? ", and the one that took it ends" : ""}`,
      async () => {
        const at = await home()
        const bus = await connect({ servers: stack.natsUrl })
        const wire = wireOf()
        const put = (subject: string, id: string, rest: Record<string, unknown>): void => {
          bus.publish(subject, JSON.stringify({ event_id: id, source_event_id: id, topic: subject, dedupe_key: `tester-${id}`, issued_at: Math.floor(Date.now() / 1000), ...rest }))
        }
        try {
          const { first, second } = await twoUp(at, { nats: wire.url })
          const topic = `notifications.dispatch.issue.TST-${1 + Math.floor(Math.random() * 90_000)}`
          const old = at.team("old")
          await follow(first, topic, old)
          await follow(second, topic)
          await beats(4)
          const before = await row(at)
          await wait(3_000)
          const removedAt = Date.now()
          await wait(5_000)
          const again = isAskedAfter ? (await follow(second, topic)).slice(0, 160) : ""
          await wait(5_000)
          const openedBefore = wire.opened()
          wire.cut(true)
          await wait(200)
          const inbox = `notifications.agent.${at.session}`
          const event = `removal-${at.session}`
          put(inbox, event, {
            source: "dispatch",
            payload_summary: "subscription removed",
            payload: JSON.stringify({
              issue_key: topic.split(".").at(-1),
              type: "subscription.removed",
              actor: { kind: "user", id: "alice" },
              created_at: new Date(removedAt).toISOString(),
              payload: { session_id: at.session, by: { kind: "user", id: "alice" }, topics: [topic] },
            }),
          })
          await bus.flush()
          const taken = await until("the first process to take the removal", async () => (await readFile(at.records, "utf8")).includes(event), 20_000).catch(() => -1)
          await wait(700)
          if (ends) {
            first.kill("SIGKILL")
            await first.exited
          }
          wire.cut(false)
          const isBack = await until("the second process back on the bus", () => wire.opened() > openedBefore, 30_000).catch(() => -1)
          await wait(10 * HEARTBEAT)
          const removalLines = (await readFile(at.records, "utf8")).split("\n").filter((line) => line.includes(event)).length
          const stop = watched(at, topic)
          const markers: string[] = []
          for (let n = 0; n < 4; n += 1) {
            const marker = `after${n}-${at.session}`
            markers.push(marker)
            put(topic, marker, { source: "agent", source_session: "ses_peer", payload_summary: marker })
            await wait(HEARTBEAT + 70)
          }
          await wait(6 * HEARTBEAT)
          const onRow = await stop()
          const now = await row(at)
          const shown = counts([first, second], markers)
          const lost = shown.filter((each) => each.every((count) => count === 0)).length
          seen(`17 ${isAskedAfter ? "after" : "before"}${ends ? " ended" : ""}`, { before: before.includes(topic), again, taken, isBack, opened: [openedBefore, wire.opened()], removalLines, onRow, now: [now.includes(topic), now.includes(old)], shown, lost })
          expect(before.includes(topic)).toBe(true)
          expect(taken).toBeGreaterThanOrEqual(0)
          expect(now.length).toBeGreaterThan(0)
          expect({ lost, isOnRow: now.includes(topic) }).toEqual(isAskedAfter ? { lost: 0, isOnRow: true } : { lost: 4, isOnRow: false })
        } finally {
          seen("17 stderr", at.hosts.map((by) => by.stderr().slice(-700)))
          await bus.close()
          wire.end()
          await at.end()
        }
      },
      LIMIT,
    )
  }

  for (const [turn, count] of Array.from({ length: 24 }, (_, n) => [n, n % 2 === 0 ? 1 : 2] as const)) {
    const isBusy = turn % 4 > 1
    test(
      `21 both processes stop, the first one right after ${count === 1 ? "one follow" : "two follows"}, and a new one starts${isBusy ? ", under load" : ""} (${turn})`,
      async () => {
        const load = isBusy ? Array.from({ length: 12 }, () => Bun.spawn(["sh", "-c", "while :; do :; done"])) : []
        const rounds: Record<string, unknown>[] = []
        const play = async (gap: number): Promise<void> => {
          const at = await home()
          try {
            const first = await host(at, "a")
            await until("the first process on the row", async () => (await row(at)).length > 0)
            const second = await host(at, "b")
            await wait(4 * HEARTBEAT)
            const old = at.team("old")
            await follow(second, old)
            await wait(3 * HEARTBEAT)
            const topics = [at.team("one"), at.team("two")].slice(0, count)
            const said = topics.map(() => "")
            const asks = topics.map((topic, n) =>
              Promise.race([
                follow(first, topic).then(
                  (text) => {
                    said[n] = text.includes("Not saved") ? "not saved yet" : text.includes("added") ? "plain" : text.slice(0, 60)
                  },
                  (error) => {
                    said[n] = String(error).includes("is stopping") ? "refused" : String(error).slice(0, 60)
                  },
                ),
                first.exited.then(() => wait(300)),
              ]),
            )
            await wait(gap)
            first.kill("SIGTERM")
            await Promise.all(asks)
            await Promise.race([first.exited, wait(15_000)])
            await wait(2_000)
            const between = await row(at)
            second.kill("SIGTERM")
            await Promise.race([second.exited, wait(15_000)])
            await wait(300)
            const third = await host(at, "c")
            await wait(5 * HEARTBEAT)
            const now = await row(at)
            const marks = [...topics, old].map((_, n) => `again${n}-${at.session}`)
            for (const [n, topic] of [...topics, old].entries()) await publish(topic, marks[n] ?? "")
            await wait(5 * HEARTBEAT)
            rounds.push({
              gap,
              said,
              between: topics.map((topic) => between.includes(topic)),
              row: topics.map((topic) => now.includes(topic)),
              shown: topics.map((_, n) => third.shown(marks[n] ?? "")),
              old: third.shown(marks.at(-1) ?? ""),
              noted: first.stderr().includes("was not saved before the stop"),
            })
          } finally {
            await at.end()
          }
        }
        try {
          await Promise.all([0, 1, 3].map(play))
          await Promise.all([3, 6, 10].map(play))
        } finally {
          for (const each of load) each.kill("SIGKILL")
        }
        seen(`21 ${count === 1 ? "one" : "two"}${isBusy ? " busy" : ""}`, rounds)
        expect(rounds.length).toBe(6)
        expect(rounds.filter(({ said, shown, old }) => old === 0 || (said as string[]).some((each, n) => each === "plain" && (shown as number[])[n] === 0))).toEqual([])
      },
      LIMIT,
    )
  }

  for (const turn of Array.from({ length: 36 }, (_, n) => n)) {
    const isBusy = turn % 2 === 1
    test(
      `22 a stop right after two follows, then the other process stops and a new one starts${isBusy ? ", under load" : ""} (${turn})`,
      async () => {
        const load = isBusy ? Array.from({ length: 12 }, () => Bun.spawn(["sh", "-c", "while :; do :; done"])) : []
        const rounds: Record<string, unknown>[] = []
        try {
          for (const gap of [[0, 1], [3, 3], [6, 10]][Math.floor(turn / 2) % 3] ?? []) {
            const at = await home()
            try {
              const first = await host(at, "a")
              await until("the first process on the row", async () => (await row(at)).length > 0)
              const second = await host(at, "b")
              await beats(1)
              await wait(3 * HEARTBEAT)
              const topics = [at.team("one"), at.team("two")]
              const said = ["", ""]
              const asks = topics.map((topic, n) =>
                Promise.race([
                  follow(first, topic).then(
                    (text) => {
                      said[n] = text.includes("Not saved") ? "not saved yet" : text.includes("added") ? "plain" : text.slice(0, 120)
                    },
                    (error) => {
                      said[n] = `refused ${String(error).slice(0, 120)}`
                    },
                  ),
                  first.exited.then(() => wait(300)),
                ]),
              )
              await wait(gap)
              first.kill("SIGTERM")
              const termAt = Date.now()
              let took = -1
              const ended = first.exited.then((code) => {
                took = Date.now() - termAt
                return code
              })
              await Promise.all(asks)
              const code = await Promise.race([ended, wait(15_000).then(() => "runs on")])
              await wait(2_000)
              const between = await row(at)
              second.kill("SIGTERM")
              await Promise.race([second.exited, wait(15_000)])
              await wait(300)
              const third = await host(at, "c")
              await wait(5 * HEARTBEAT)
              const now = await row(at)
              const marks = topics.map((_, n) => `after${n}-${at.session}`)
              for (const [n, topic] of topics.entries()) await publish(topic, marks[n] ?? "")
              await wait(5 * HEARTBEAT)
              rounds.push({ gap, said, between: topics.map((topic) => between.includes(topic)), row: topics.map((topic) => now.includes(topic)), shown: marks.map((mark) => third.shown(mark)), old: 1, code, took, noted: first.stderr().includes("was not saved before the stop") })
            } finally {
              await at.end()
            }
          }
        } finally {
          for (const each of load) each.kill("SIGKILL")
        }
        seen(`22 two${isBusy ? " busy" : ""}`, rounds)
        expect(rounds.filter(({ said, shown }) => (said as string[]).some((each, n) => each === "plain" && (shown as number[])[n] === 0))).toEqual([])
      },
      LIMIT,
    )
  }

  for (const [turn, alone] of Array.from({ length: 24 }, (_, n) => [n, n % 2 === 0] as const)) {
    const isBusy = turn % 4 > 1
    test(
      `20 a stop right after two follows${alone ? ", no other process" : ", another process runs on"}${isBusy ? ", under load" : ""} (${turn})`,
      async () => {
        const load = isBusy ? Array.from({ length: 12 }, () => Bun.spawn(["sh", "-c", "while :; do :; done"])) : []
        const rounds: Record<string, unknown>[] = []
        try {
          for (const gap of [0, 1, 3, 3, 6, 10]) {
            const at = await home()
            try {
              const first = await host(at, "a")
              await until("the first process on the row", async () => (await row(at)).length > 0)
              if (!alone) {
                await host(at, "b")
                await beats(1)
              }
              await wait(3 * HEARTBEAT)
              const topics = [at.team("one"), at.team("two")]
              const said = ["", ""]
              const asks = topics.map((topic, n) =>
                Promise.race([
                  follow(first, topic).then(
                    (text) => {
                      said[n] = text.includes("Not saved") ? "not saved yet" : text.includes("added") ? "plain" : text.slice(0, 120)
                    },
                    (error) => {
                      said[n] = `refused ${String(error).slice(0, 120)}`
                    },
                  ),
                  first.exited.then(() => wait(300)),
                ]),
              )
              await wait(gap)
              first.kill("SIGTERM")
              const termAt = Date.now()
              let took = -1
              const ended = first.exited.then((code) => {
                took = Date.now() - termAt
                return code
              })
              await Promise.all(asks)
              const code = await Promise.race([ended, wait(15_000).then(() => "runs on")])
              if (alone) await host(at, "c")
              await wait(6 * HEARTBEAT)
              const now = await row(at)
              rounds.push({ gap, said, held: topics.map((topic) => now.includes(topic)), code, took, noted: first.stderr().includes("was not saved before the stop") })
            } finally {
              await at.end()
            }
          }
        } finally {
          for (const each of load) each.kill("SIGKILL")
        }
        seen(`20 ${alone ? "alone" : "two"}${isBusy ? " busy" : ""}`, rounds)
        expect(rounds.filter(({ said, held }) => (said as string[]).some((each, n) => each === "plain" && !(held as boolean[])[n]))).toEqual([])
      },
      LIMIT,
    )
  }

  for (const [turn, taker, isAskedAfter] of [
    [1, "first", true], [2, "second", true], [3, "first", true], [4, "second", true], [5, "first", true], [6, "second", true], [7, "first", false], [8, "second", false],
  ] as const) {
    test(
      `19 a removal by Dispatch reaches the ${taker} process and right after it the other one, the second one was asked for the topic ${isAskedAfter ? "after" : "before"} it (${turn})`,
      async () => {
        const at = await home()
        const bus = await connect({ servers: stack.natsUrl })
        const put = (subject: string, id: string, rest: Record<string, unknown>): void => {
          bus.publish(subject, JSON.stringify({ event_id: id, source_event_id: id, topic: subject, dedupe_key: `tester-${id}`, issued_at: Math.floor(Date.now() / 1000), ...rest }))
        }
        const lines = async (event: string) => (await readFile(at.records, "utf8")).split("\n").filter((line) => line.includes(event)).length
        try {
          const first = await host(at, "a", { heartbeat: 40_000 })
          await until("the first process on the row", async () => (await row(at)).length > 0)
          const second = await host(at, "b", { heartbeat: 40_000 })
          await wait(2_000)
          const topic = `notifications.dispatch.issue.TST-${1 + Math.floor(Math.random() * 90_000)}`
          const old = at.team("old")
          await follow(first, topic, old)
          await follow(second, topic)
          await wait(2_000)
          const before = await row(at)
          const removedAt = Date.now()
          await wait(6_000)
          const again = isAskedAfter ? (await follow(second, topic)).slice(0, 90) : ""
          await wait(3_000)
          const late = taker === "first" ? second : first
          late.kill("SIGSTOP")
          await wait(200)
          const event = `removal-${at.session}`
          const since = Date.now()
          put(`notifications.agent.${at.session}`, event, {
            source: "dispatch",
            payload_summary: "subscription removed",
            payload: JSON.stringify({
              issue_key: topic.split(".").at(-1),
              type: "subscription.removed",
              actor: { kind: "user", id: "alice" },
              created_at: new Date(removedAt).toISOString(),
              payload: { session_id: at.session, by: { kind: "user", id: "alice" }, topics: [topic] },
            }),
          })
          await bus.flush()
          await until(`the ${taker} process to take the removal`, async () => (await lines(event)) > 0, 20_000)
          await wait(500)
          const byOne = { lines: await lines(event), onRow: (await row(at)).includes(topic) }
          const freed = Date.now()
          late.kill("SIGCONT")
          await wait(2_500)
          const made = [...registrations(since)].flatMap(([by, calls]) => calls.map((call) => `${by.slice(-1)} ${call.at - freed}`))
          const took = (await readFile(at.records, "utf8")).split("\n").filter((line) => line.includes(event)).map((line) => line.slice(0, 420))
          const byBoth = { lines: await lines(event), onRow: (await row(at)).includes(topic) }
          await wait(42_000)
          seen(`19 records ${taker} first ${isAskedAfter ? "after" : "before"}`, { since, freed, took })
          const stop = watched(at, topic)
          const markers: string[] = []
          for (let n = 0; n < 4; n += 1) {
            markers.push(`both${n}-${at.session}`)
            put(topic, markers[n] ?? "", { source: "agent", source_session: "ses_peer", payload_summary: markers[n] })
            await wait(600)
          }
          await wait(3_000)
          const onRow = await stop()
          const now = await row(at)
          const shown = counts([first, second], markers)
          const lost = shown.filter((each) => each.every((count) => count === 0)).length
          seen(`19 ${taker} first ${isAskedAfter ? "after" : "before"}`, { before: before.includes(topic), lost, now: [now.includes(topic), now.includes(old)], shown, byOne, byBoth, made, onRow, again })
          expect({ before: before.includes(topic), old: now.includes(old) }).toEqual({ before: true, old: true })
          expect({ lost, isOnRow: now.includes(topic) }).toEqual(isAskedAfter ? { lost: 0, isOnRow: true } : { lost: 4, isOnRow: false })
        } finally {
          seen("19 stderr", at.hosts.map((by) => by.stderr().slice(-700)))
          await bus.close()
          await at.end()
        }
      },
      LIMIT,
    )
  }

  for (const isBetween of [true, false]) {
    test(
      `18 a topic that is asked for again after the other process left it, and a restart that reads a removal by Dispatch from ${isBetween ? "between the two" : "after the ask"}`,
      async () => {
        const at = await home()
        const bus = await connect({ servers: stack.natsUrl })
        const wire = wireOf()
        const put = (subject: string, id: string, rest: Record<string, unknown>): void => {
          bus.publish(subject, JSON.stringify({ event_id: id, source_event_id: id, topic: subject, dedupe_key: `tester-${id}`, issued_at: Math.floor(Date.now() / 1000), ...rest }))
        }
        try {
          const { first, second } = await twoUp(at, { nats: wire.url })
          const topic = `notifications.dispatch.issue.TST-${1 + Math.floor(Math.random() * 90_000)}`
          const old = at.team("old")
          await follow(first, topic, old)
          await follow(second, topic)
          await beats(4)
          const before = await row(at)
          second.kill("SIGSTOP")
          const left = (await leave(first, topic)).slice(0, 120)
          await wait(300)
          first.kill("SIGKILL")
          await first.exited
          const aside = `${at.records}.aside`
          await rename(at.records, aside)
          await mkdir(at.records)
          wire.cut(true)
          second.kill("SIGCONT")
          await wait(4_000)
          const between = Date.now()
          await wait(4_000)
          const asking = follow(second, topic).then((text) => text.slice(0, 260), (error) => `refused ${String(error).slice(0, 200)}`)
          await wait(4_000)
          const after = Date.now()
          await wait(1_000)
          await rmdir(at.records)
          await rename(aside, at.records)
          const answer = await asking
          await wait(10 * HEARTBEAT)
          const kept = (await row(at)).includes(topic)
          const event = `removal-${at.session}`
          put(`notifications.agent.${at.session}`, event, {
            source: "dispatch",
            payload_summary: "subscription removed",
            payload: JSON.stringify({
              issue_key: topic.split(".").at(-1),
              type: "subscription.removed",
              actor: { kind: "user", id: "alice" },
              created_at: new Date(isBetween ? between : after).toISOString(),
              payload: { session_id: at.session, by: { kind: "user", id: "alice" }, topics: [topic] },
            }),
          })
          await bus.flush()
          await wait(1_000)
          const linesBefore = (await readFile(at.records, "utf8")).split("\n").filter((line) => line.includes(event)).length
          second.kill("SIGKILL")
          await second.exited
          const third = await host(at, "c")
          const read = await until("the new process to read the removal", async () => (await readFile(at.records, "utf8")).includes(event), 20_000).catch(() => -1)
          await wait(10 * HEARTBEAT)
          const stop = watched(at, topic)
          const markers: string[] = []
          for (let n = 0; n < 4; n += 1) {
            markers.push(`restart${n}-${at.session}`)
            put(topic, markers[n] ?? "", { source: "agent", source_session: "ses_peer", payload_summary: markers[n] })
            await wait(HEARTBEAT + 70)
          }
          await wait(6 * HEARTBEAT)
          const onRow = await stop()
          const now = await row(at)
          const shown = counts([third], markers)
          const lost = shown.filter((each) => each.every((count) => count === 0)).length
          seen(`18 ${isBetween ? "between" : "after"}`, { before: before.includes(topic), left, answer, kept, linesBefore, read, onRow, now: [now.includes(topic), now.includes(old)], shown, lost })
          expect({ before: before.includes(topic), kept, old: now.includes(old) }).toEqual({ before: true, kept: true, old: true })
          expect({ lost, isOnRow: now.includes(topic) }).toEqual(isBetween ? { lost: 0, isOnRow: true } : { lost: 4, isOnRow: false })
        } finally {
          seen("18 stderr", at.hosts.map((by) => by.stderr().slice(-700)))
          await bus.close()
          wire.end()
          await at.end()
        }
      },
      LIMIT,
    )
  }
})

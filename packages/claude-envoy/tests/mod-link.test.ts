import { afterEach, expect, jest, onTestFinished, spyOn, test } from "bun:test"
import { readFileSync } from "node:fs"
import {
  chmod,
  constants,
  type FileHandle,
  mkdir,
  open,
  readdir,
  rename,
  rm,
  stat,
  writeFile,
} from "node:fs/promises"
import { request as httpRequest } from "node:http"
import { createConnection, createServer, type Server, type Socket } from "node:net"
import { basename, dirname, join } from "node:path"
import { type DeliveryReplyArgs, renderInbound } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { createStoreHold } from "@legion/envoy-client/host/record-delivery"
import { settledInRealTime, turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { settled, timeLeft, until } from "@legion/test-fixtures/wait"
import {
  MOD_ANSWER_MS,
  MOD_HEALTH_MARKER,
  MOD_INSTANCE_HEADER,
  MOD_NUMBER_HEADER,
  MOD_POLL_ANSWER_MS,
  MOD_POLL_HOLD_MS,
  MOD_ROUTE_EVENTS,
  MOD_ROUTE_HEALTH,
  MOD_ROUTE_LEAVE,
  MOD_ROUTE_REQUESTS,
  MOD_ROUTE_RESULTS,
  MOD_ROUTE_ROW_ATTRIBUTION,
  MOD_STATUS_TAKEN,
  MOD_STATUS_UNNAMED,
  type ModConfigRow,
  type ModEvent,
  type ModRequest,
  type ModResult,
  modSocketPath,
} from "../hooks/mod-protocol"
import { createModSeat } from "../src/mod-holder"
import {
  MOD_APART_READ_MS,
  MOD_POLL_HOLD_VARIABLE,
  type ModLink,
  type ModLinkOptions,
  type ModLinkTimers,
  ModRequestGoneError,
  ModRequestLateError,
  ModRequestNotSentError,
  ModRequestUnansweredError,
  startModLink,
} from "../src/mod-link"
import { type ModSession, modSession } from "../src/mod-session"
import { writeSessionHandoff } from "../src/session-identity"
import { createUserTurnRouter } from "../src/user-turn-router"
import { userTurnState } from "../src/user-turn-state"
import { modSocketScratch, sessionModSocket } from "./mod-socket-scratch"
import { NO_TRANSCRIPT } from "./no-transcript"
import {
  A_MINUTE_MS,
  A_SECOND_MS,
  comesWithinAMinute,
  heldClock,
  holdsRequest,
  losesOnePost,
  startMod,
} from "./started-mod"

const scratch: string[] = []
const links: ModLink[] = []
afterEach(async () => {
  jest.useRealTimers()
  for (const link of links.splice(0)) await link.close()
  for (const dir of scratch.splice(0)) await rm(dir, { recursive: true, force: true })
}, 150_000)

async function directory(): Promise<string> {
  const dir = await modSocketScratch("mod-")
  scratch.push(dir)
  return dir
}

async function start(
  dir: string,
  sessionId: string,
  more: Pick<ModLinkOptions, "timers" | "warn"> = {},
): Promise<ModLink> {
  const link = await startModLink({ sessionId, env: { XDG_RUNTIME_DIR: dir }, ...more })
  links.push(link)
  return link
}

interface Answer {
  readonly status: number
  readonly body: unknown
}

function call(
  socketPath: string,
  method: string,
  path: string,
  body?: unknown,
  instance?: string,
  number?: number,
): Promise<Answer> {
  const { promise, resolve, reject } = Promise.withResolvers<Answer>()
  const text = body === undefined ? undefined : JSON.stringify(body)
  const sent = httpRequest(
    {
      socketPath,
      path,
      method,
      headers: {
        host: "claude-envoy",
        ...(text === undefined ? {} : { "content-type": "application/json" }),
        ...(instance === undefined ? {} : { [MOD_INSTANCE_HEADER]: instance }),
        ...(number === undefined ? {} : { [MOD_NUMBER_HEADER]: String(number) }),
      },
    },
    (response) => {
      let answer = ""
      response.setEncoding("utf8")
      response.on("data", (chunk: string) => {
        answer += chunk
      })
      response.on("end", () => {
        try {
          resolve({ status: response.statusCode ?? 0, body: JSON.parse(answer) })
        } catch {
          resolve({ status: response.statusCode ?? 0, body: answer })
        }
      })
    },
  )
  sent.on("error", reject)
  sent.end(text)
  return promise
}

const naming = (sessionId: string): { readonly events: readonly ModEvent[] } => ({
  events: [{ kind: "session-id", sessionId }],
})

const asksToLeave = (socketPath: string, sessionId: string): Promise<Answer> =>
  call(socketPath, "POST", MOD_ROUTE_LEAVE, { sessionId })

const ROUND_TRIPS = 20

async function roundTrips(socketPath: string): Promise<void> {
  for (let trip = 0; trip < ROUND_TRIPS; trip += 1) await call(socketPath, "GET", "/elsewhere")
}

function polled(answer: Answer): readonly ModRequest[] {
  const { body } = answer
  if (typeof body !== "object" || body === null || !("requests" in body)) return []
  const { requests } = body
  return Array.isArray(requests) ? (requests as ModRequest[]) : []
}

async function readEvents(link: ModLink, count: number): Promise<ModEvent[]> {
  const read: ModEvent[] = []
  while (read.length < count) {
    const next = await settled(
      `event ${read.length + 1} of ${count} from the mod`,
      link.events.next(),
    )
    if (next.done === true) break
    read.push(next.value)
  }
  return read
}

async function untilPolled(link: ModLink): Promise<void> {
  await until("the link to hold the mod's poll", () => link.connected())
}

async function staleSocket(path: string): Promise<void> {
  const server: Server = createServer()
  const bound = `${path}.bound`
  const listening = Promise.withResolvers<void>()
  server.listen(bound, () => listening.resolve())
  await listening.promise
  await rename(bound, path)
  const closed = Promise.withResolvers<void>()
  server.close(() => closed.resolve())
  await closed.promise
}

async function tricklingHolder(
  path: string,
): Promise<{ readonly outlasts: Promise<string>; readonly close: () => Promise<void> }> {
  const outlasts = Promise.withResolvers<string>()
  let trickled = 0
  const sockets = new Set<Socket>()
  const server: Server = createServer((socket) => {
    sockets.add(socket)
    socket.on("error", () => undefined)
    socket.write("HTTP/1.1 200 OK\r\nx-pad: ")
    const timer = setInterval(() => {
      if (socket.destroyed) return
      socket.write("a")
      trickled += 1
      if (trickled === 10) outlasts.resolve("still waits after 2 seconds")
    }, 200)
    socket.on("close", () => clearInterval(timer))
  })
  const listening = Promise.withResolvers<void>()
  server.listen(path, () => listening.resolve())
  await listening.promise
  return {
    outlasts: outlasts.promise,
    close: async () => {
      for (const socket of sockets) socket.destroy()
      const closed = Promise.withResolvers<void>()
      server.close(() => closed.resolve())
      await closed.promise
    },
  }
}

function rejection(answered: Promise<unknown>): Promise<string> {
  return answered.then(
    (value) => `resolved with ${JSON.stringify(value)}`,
    (error: unknown) => (error instanceof Error ? error.message : String(error)),
  )
}

type Outcome<T> = { readonly value: T } | { readonly error: unknown }

function outcome<T>(pending: Promise<T>): Promise<Outcome<T>> {
  return pending.then(
    (value) => ({ value }),
    (error: unknown) => ({ error }),
  )
}

function unwrap<T>(result: Outcome<T>): T {
  if ("error" in result) throw result.error
  return result.value
}

function connection(link: ModLink): () => string {
  return () => `the link's connected() is ${link.connected()}`
}

async function onHeldPoll<T>(
  link: ModLink,
  body: (poll: Promise<Outcome<Answer>>) => T | Promise<T>,
): Promise<T> {
  const heard = Promise.withResolvers<void>()
  let listening = true
  link.onConnected(() => {
    if (listening) heard.resolve()
  })
  const epoch = Date.now()
  jest.useFakeTimers({ now: epoch })
  try {
    const poll = outcome(call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
    const early = await settledInRealTime(
      "the link to hear the mod's first poll",
      Promise.race([heard.promise.then(() => undefined), poll]),
      connection(link),
    )
    if (early !== undefined)
      throw new Error(
        `the mod's first poll came back before the link reported it: ${JSON.stringify(unwrap(early))}`,
      )
    return await body(poll)
  } finally {
    listening = false
    jest.useRealTimers()
  }
}

test("binds the path the mod computes, answers the liveness marker, and keeps the socket private", async () => {
  const dir = await directory()
  const link = await start(dir, "s1")
  expect(link.socketPath.startsWith(join(dir, "claude-envoy/"))).toBe(true)
  expect(modSocketPath("s1", { XDG_RUNTIME_DIR: dir })).toBe(link.socketPath)
  expect(await call(link.socketPath, "GET", MOD_ROUTE_HEALTH)).toEqual({
    status: 200,
    body: { link: MOD_HEALTH_MARKER },
  })
  expect((await stat(link.socketPath)).mode & 0o777).toBe(0o600)
  expect((await stat(dirname(link.socketPath))).mode & 0o777).toBe(0o700)
})

test("a configuration directory too deep for its socket links under the home's .claude, says where, and carries the mod's rows", async () => {
  const home = await modSocketScratch("home-", "HOME")
  scratch.push(home)
  const env = { CLAUDE_CONFIG_DIR: join(home, "c".repeat(100)), HOME: home }
  const warned: string[] = []
  const link = await startModLink({ sessionId: "deep", env, warn: (text) => warned.push(text) })
  links.push(link)
  expect(dirname(link.socketPath)).toBe(join(home, ".claude", "claude-envoy"))
  expect(modSocketPath("deep", env)).toBe(link.socketPath)
  const passedOver = join(env.CLAUDE_CONFIG_DIR, "claude-envoy", basename(link.socketPath))
  expect(warned).toHaveLength(1)
  expect(warned[0]).toContain(link.socketPath)
  expect(warned[0]).toContain(`${passedOver} (${Buffer.byteLength(passedOver)} bytes)`)
  const row: ModEvent = {
    kind: "append",
    uuid: "row-deep",
    door: "prompt",
    origin: { kind: "plugin", name: "claude-envoy", asUser: true },
    message: { type: "user", role: "user", content: [{ type: "text", text: "a person's Send" }] },
  }
  expect(await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, { events: [row] })).toEqual({
    status: 200,
    body: { ok: true },
  })
  expect(await readEvents(link, 1)).toEqual([row])
})

test("a configuration directory whose socket fits keeps it there, and says nothing", async () => {
  const config = await directory()
  const env = { CLAUDE_CONFIG_DIR: config, HOME: "/home/kim" }
  const warned: string[] = []
  const link = await startModLink({ sessionId: "fits", env, warn: (text) => warned.push(text) })
  links.push(link)
  expect(dirname(link.socketPath)).toBe(join(config, "claude-envoy"))
  expect(modSocketPath("fits", env)).toBe(link.socketPath)
  expect(warned).toEqual([])
})

test("refuses a socket directory another user could use, rather than binding in it", async () => {
  const dir = await directory()
  const path = sessionModSocket("open", { XDG_RUNTIME_DIR: dir })
  await mkdir(dirname(path), { recursive: true, mode: 0o700 })
  await chmod(dirname(path), 0o755)
  const warned: string[] = []
  const link = await start(dir, "open", { warn: (text) => warned.push(text) })
  expect(warned.join("\n")).toContain(`${dirname(path)} is mode 755`)
  expect(link.socketPath).toBe("")
  expect(await stat(path).catch(() => undefined)).toBeUndefined()
})

test("takes over a socket a dead server left behind", async () => {
  const dir = await directory()
  const path = sessionModSocket("s2", { XDG_RUNTIME_DIR: dir })
  await mkdir(dirname(path), { recursive: true, mode: 0o700 })
  await staleSocket(path)
  expect((await stat(path)).isSocket()).toBe(true)
  const link = await start(dir, "s2")
  expect(link.socketPath).toBe(path)
  expect(await call(path, "GET", MOD_ROUTE_HEALTH)).toEqual({
    status: 200,
    body: { link: MOD_HEALTH_MARKER },
  })
})

test("takes over a socket a dead server left behind where the refusal has the name that Bun 1.3 gives it", async () => {
  const dir = await directory()
  const path = sessionModSocket("s35", { XDG_RUNTIME_DIR: dir })
  await mkdir(dirname(path), { recursive: true, mode: 0o700 })
  await staleSocket(path)
  const refusal = Object.assign(new Error("Was there a typo in the url or port?"), {
    code: "FailedToOpenSocket",
  })
  const asks = spyOn(globalThis, "fetch").mockRejectedValue(refusal)
  try {
    const link = await start(dir, "s35", { warn: () => undefined })
    expect({ asks: asks.mock.calls.length, path: link.socketPath }).toEqual({ asks: 1, path })
  } finally {
    asks.mockRestore()
  }
})

test("leaves a socket to a holder that does not end its answer, and waits a second for it", async () => {
  const dir = await directory()
  const path = sessionModSocket("trickled", { XDG_RUNTIME_DIR: dir })
  await mkdir(dirname(path), { recursive: true, mode: 0o700 })
  const holder = await tricklingHolder(path)
  try {
    const { ino } = await stat(path)
    const got = await Promise.race([
      start(dir, "trickled", { warn: () => undefined }).then(({ socketPath }) => socketPath),
      holder.outlasts,
    ])
    expect({ got, ino: (await stat(path)).ino }).toEqual({ got: "", ino })
  } finally {
    await holder.close()
  }
})

test("leaves a socket that a live link answers to that link, says so once, and takes it once that link is closed", async () => {
  const { passes, timers } = heldClock({ holdsLooks: true })
  const dir = await directory()
  const first = await start(dir, "s3", { timers })
  const warned: string[] = []
  const second = await start(dir, "s3", { timers, warn: (text) => warned.push(text) })
  const path = first.socketPath
  for (let look = 0; look < 3; look += 1) {
    passes(MOD_POLL_HOLD_MS)
    expect((await call(path, "GET", MOD_ROUTE_HEALTH)).status).toBe(200)
  }
  expect(warned).toEqual([
    `no link to this session's Claude Code mod; the session runs on without one, and tries again every 5 s — another claude-envoy server already serves this session at ${path}`,
  ])
  expect(await rejection(second.request("session.model", undefined))).toBe(
    "this session has no link to Claude Code",
  )
  await first.close()
  passes(MOD_POLL_HOLD_MS)
  await until("the second link at the socket", () => second.socketPath === path)
  expect((await call(path, "GET", MOD_ROUTE_HEALTH)).status).toBe(200)
})

test("a session without a socket path of its own says so once and promises no other try", async () => {
  const { passes, timers } = heldClock({ holdsLooks: true })
  const warned: string[] = []
  const link = await startModLink({
    timers,
    sessionId: "nowhere",
    env: {},
    warn: (text) => warned.push(text),
  })
  links.push(link)
  passes(MOD_POLL_HOLD_MS)
  await link.close()
  expect(warned).toHaveLength(1)
  expect(warned[0]).toContain("no socket path for this session")
  expect(warned[0]).not.toContain("tries again")
})

test("a link that cannot look for its session says so once, and looks again", async () => {
  const { passes, timers } = heldClock({ holdsLooks: true })
  const dir = await directory()
  const first = await start(dir, "s26", { timers })
  const path = first.socketPath
  let isBroken = false
  const env = {
    get XDG_RUNTIME_DIR() {
      if (isBroken) throw new Error("the directory has no name")
      return dir
    },
  }
  const warned: string[] = []
  const second = await startModLink({
    timers,
    sessionId: "s26",
    env,
    warn: (text) => warned.push(text),
  })
  links.push(second)
  warned.length = 0
  isBroken = true
  for (let look = 0; look < 3; look += 1) {
    passes(MOD_POLL_HOLD_MS)
    await roundTrips(path)
  }
  expect(warned).toEqual([
    "the link to Claude Code could not look for its session, and tries again every 5 s — the directory has no name",
  ])
  isBroken = false
  await first.close()
  passes(MOD_POLL_HOLD_MS)
  for (let look = 0; look < 1_000 && second.socketPath !== path; look += 1) await stat(dir)
  expect(second.socketPath).toBe(path)
})

test("a link with a mod goes to the socket of its present session only for a question that names the session of the socket that it has", async () => {
  const { passes, timers } = heldClock({ holdsLooks: true })
  const dir = await directory()
  const handoffFile = join(dir, "session-id")
  const env = { XDG_RUNTIME_DIR: dir }
  const link = await startModLink({ timers, sessionId: "s18", env, handoffFile })
  links.push(link)
  let left = "s18"
  for (const sessionId of ["s19", "s20"]) {
    const older = link.socketPath
    const next = sessionModSocket(sessionId, env)
    const paths: string[] = []
    const looksAgain = async (): Promise<void> => {
      for (let probe = 0; probe < 20; probe += 1) {
        await outcome(call(link.socketPath, "GET", MOD_ROUTE_HEALTH))
      }
      paths.push(link.socketPath)
    }
    await call(older, "POST", MOD_ROUTE_EVENTS, naming(left), "mod-one")
    await writeSessionHandoff(handoffFile, sessionId)
    passes(MOD_POLL_HOLD_MS)
    await looksAgain()
    await asksToLeave(link.socketPath, "another session")
    await looksAgain()
    expect(paths).toEqual([older, older])
    await Promise.all([asksToLeave(link.socketPath, left), asksToLeave(link.socketPath, left)])
    await until("the link at its next socket", () => link.socketPath === next)
    await looksAgain()
    expect(paths).toEqual([older, older, next])
    void outcome(call(next, "POST", MOD_ROUTE_REQUESTS, {}, "mod-one"))
    await until(
      "the older socket to be free",
      async () => (await stat(older).catch(() => undefined)) === undefined,
    )
    expect(await readdir(dirname(next))).toEqual([basename(next)])
    left = sessionId
  }
})

test("a link without a mod goes to the free socket of its present session by itself, and leaves none behind", async () => {
  const { passes, timers } = heldClock({ holdsLooks: true })
  const dir = await directory()
  const handoffFile = join(dir, "session-id")
  const env = { XDG_RUNTIME_DIR: dir }
  const link = await startModLink({ timers, sessionId: "s37", env, handoffFile })
  links.push(link)
  const older = link.socketPath
  const path = sessionModSocket("s38", env)
  await writeSessionHandoff(handoffFile, "s38")
  passes(MOD_POLL_HOLD_MS)
  await until("the link at its next socket", () => link.socketPath === path)
  await until(
    "the older socket to be free",
    async () => (await stat(older).catch(() => undefined)) === undefined,
  )
  expect(await readdir(dirname(path))).toEqual([basename(path)])
})

test("two links at each other's sockets stay there and ask nobody, also where a third one asks", async () => {
  const { passes, timers } = heldClock({ holdsLooks: true })
  const dir = await directory()
  const env = { XDG_RUNTIME_DIR: dir }
  const swapped = [
    ["s39", "s40"],
    ["s40", "s39"],
  ] as const
  for (const [sessionId, next] of swapped) {
    const handoffFile = join(dir, sessionId)
    links.push(await startModLink({ timers, sessionId, env, handoffFile, warn: () => undefined }))
    await writeSessionHandoff(handoffFile, next)
  }
  const sockets = swapped.map(([sessionId]) => sessionModSocket(sessionId, env))
  const [path = ""] = sockets
  const asks = spyOn(globalThis, "fetch")
  try {
    passes(MOD_POLL_HOLD_MS)
    await asksToLeave(path, "s39")
    for (let probe = 0; probe < 40; probe += 1) await call(path, "GET", MOD_ROUTE_HEALTH)
    const asked = asks.mock.calls.filter(([url]) => String(url).endsWith(MOD_ROUTE_LEAVE))
    expect({ asked: asked.length, sockets: links.map((link) => link.socketPath) }).toEqual({
      asked: 0,
      sockets,
    })
  } finally {
    asks.mockRestore()
  }
})

async function linkBetweenSockets() {
  const { passes, timers } = heldClock({ holdsLooks: true })
  const dir = await directory()
  const file = join(dir, "session-id")
  await writeSessionHandoff(file, "s27")
  let reads = 0
  const link = await startModLink({
    timers,
    sessionId: "s27",
    env: { XDG_RUNTIME_DIR: dir },
    get handoffFile() {
      reads += 1
      return file
    },
  })
  links.push(link)
  const older = link.socketPath
  const posts = (mod: string, body: unknown) =>
    outcome(call(older, "POST", MOD_ROUTE_EVENTS, body, mod))
  await posts("mod-one", naming("s27"))
  await writeSessionHandoff(file, "s28")
  for (const look of ["a look at the file", "the next look, once that one has ended"]) {
    const before = reads
    await asksToLeave(older, "another session")
    await until(look, () => reads > before)
  }
  const early = await call(older, "POST", MOD_ROUTE_REQUESTS, {}, "mod-two")
  expect(early.status).toBe(MOD_STATUS_TAKEN)
  passes(MOD_POLL_HOLD_MS)
  await asksToLeave(older, "s27")
  await until("the link at its next socket", () => link.socketPath !== older)
  passes(MOD_POLL_HOLD_MS)
  await roundTrips(link.socketPath)
  return { link, older, posts }
}

test("a link that turns its mod away closes the socket that it leaves, so that mod cannot get it there again", async () => {
  const { older, posts } = await linkBetweenSockets()
  const poll = await outcome(call(older, "POST", MOD_ROUTE_REQUESTS, {}, "mod-one"))
  const again = await posts("mod-one", naming("s27"))
  expect({ poll, isServed: "value" in again }).toEqual({
    poll: { value: { status: MOD_STATUS_TAKEN, body: expect.anything() } },
    isServed: false,
  })
})

test("a link that takes another mod at the socket that it leaves reads the events which that mod posts there", async () => {
  const { link, posts } = await linkBetweenSockets()
  const taken = { value: { status: 200, body: { ok: true } } }
  expect(await posts("mod-two", naming("s28"))).toEqual(taken)
  const after: ModEvent = { kind: "turn-start", turnId: "after" }
  expect(await posts("mod-two", { events: [after] })).toEqual(taken)
  expect((await readEvents(link, 3)).at(-1)).toEqual(after)
})

test("a mod that names no session gets no link, and the save of its line is answered", async () => {
  const link = await startModLink({
    sessionId: "s29",
    env: { XDG_RUNTIME_DIR: await directory(), [MOD_POLL_HOLD_VARIABLE]: "50" },
    attribute: async () => ({ saved: true }),
  })
  links.push(link)
  const posts = async (route: string, body: unknown, mod = "mod-one") =>
    (await call(link.socketPath, "POST", route, body, mod)).status
  const row = { token: "owned", door: "note", phase: "before-write" }
  const statuses = {
    events: await posts(MOD_ROUTE_EVENTS, { events: [{ kind: "turn-start", turnId: "turn" }] }),
    poll: await posts(MOD_ROUTE_REQUESTS, {}),
    save: await posts(MOD_ROUTE_ROW_ATTRIBUTION, row),
    another: await posts(MOD_ROUTE_EVENTS, naming("s29"), "mod-two"),
  }
  expect(statuses).toEqual({
    events: MOD_STATUS_UNNAMED,
    poll: MOD_STATUS_UNNAMED,
    save: 200,
    another: 200,
  })
})

test("a link that can read no session hands a request to its mod, whatever session that mod named", async () => {
  const dir = await directory()
  const handoffFile = join(dir, "session-id")
  await mkdir(handoffFile)
  const link = await startModLink({ sessionId: "s21", env: { XDG_RUNTIME_DIR: dir }, handoffFile })
  links.push(link)
  await asksToLeave(link.socketPath, "s21")
  await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, naming("elsewhere"))
  void link.request("session.model", undefined).catch(() => undefined)
  const requests = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  expect(requests.map((request) => request.call)).toEqual(["session.model"])
})

async function linkApartFromItsMod() {
  const { looksSoon, passes, timers } = heldClock({ holdsLooks: true })
  const dir = await directory()
  const file = join(dir, "session-id")
  await writeSessionHandoff(file, "s41")
  let reads = 0
  const link = await startModLink({
    timers,
    sessionId: "s41",
    env: { XDG_RUNTIME_DIR: dir },
    get handoffFile() {
      reads += 1
      return file
    },
  })
  links.push(link)
  const { socketPath } = link
  const posts = (route: string, body: unknown) => call(socketPath, "POST", route, body, "mod-one")
  const readsInAHold = async ({ isShort = false } = {}): Promise<number> => {
    const before = reads
    for (let at = 0; at < MOD_POLL_HOLD_MS; at += MOD_APART_READ_MS) {
      passes(MOD_APART_READ_MS)
      if (isShort) await until("the link to wait for its next short look", looksSoon)
      else await call(socketPath, "GET", "/elsewhere")
    }
    await until("the hold's own look at the file", () => reads > before)
    await roundTrips(socketPath)
    return reads - before
  }
  const usual = await readsInAHold()
  const before = reads
  await asksToLeave(socketPath, "another session")
  await posts(MOD_ROUTE_EVENTS, naming("s42"))
  await until("a look for each of the two posts", () => reads >= before + 2 * usual)
  return {
    readsInAHold,
    usual,
    async asks(): Promise<void> {
      void outcome(link.request("session.model", undefined))
      await until("the link to wait for its next short look", looksSoon)
    },
    async polls(): Promise<readonly string[]> {
      const requests = polled(await posts(MOD_ROUTE_REQUESTS, {}))
      return requests.map((request) => request.call)
    },
    async fileNamesThatSession(): Promise<void> {
      await writeSessionHandoff(file, "s42")
      passes(MOD_APART_READ_MS)
      await roundTrips(socketPath)
    },
  }
}

test("a request that waits until the file names the session of the mod goes out at the next short look at that file", async () => {
  const { asks, fileNamesThatSession, polls } = await linkApartFromItsMod()
  const held = polls()
  await asks()
  await fileNamesThatSession()
  expect(await held).toEqual(["session.model"])
})

test("a request that waits goes out at the next short look where another mod posts while the body of a poll is on its way", async () => {
  const { looksSoon, passes, timers } = heldClock({ holdsLooks: true })
  const dir = await directory()
  const handoffFile = join(dir, "session-id")
  await writeSessionHandoff(handoffFile, "s43")
  const link = await startModLink({
    timers,
    sessionId: "s43",
    env: { XDG_RUNTIME_DIR: dir },
    handoffFile,
  })
  links.push(link)
  const { socketPath } = link
  await call(socketPath, "POST", MOD_ROUTE_EVENTS, naming("s44"), "mod-one")
  let sent = 0
  const taken = (): void => {
    sent += 1
  }
  void outcome(link.request("session.model", undefined, { taken }))
  await roundTrips(socketPath)
  const poll = createConnection(socketPath)
  poll.write(
    `POST ${MOD_ROUTE_REQUESTS} HTTP/1.1\r\nhost: claude-envoy\r\n${MOD_INSTANCE_HEADER}: mod-one\r\ncontent-length: 2\r\n\r\n`,
  )
  await roundTrips(socketPath)
  const second = await call(socketPath, "POST", MOD_ROUTE_EVENTS, naming("s43"), "mod-two")
  poll.write("{}")
  await roundTrips(socketPath)
  await until("the link to wait for its next short look", looksSoon)
  await writeSessionHandoff(handoffFile, "s44")
  const early = sent
  passes(MOD_APART_READ_MS)
  await until("the request to go out", () => sent > 0)
  poll.destroy()
  expect({ second: second.status, early, sent }).toEqual({
    second: MOD_STATUS_TAKEN,
    early: 0,
    sent: 1,
  })
})

test("a link whose mod is in another session reads its file more often only while a request waits", async () => {
  const { asks, readsInAHold, usual } = await linkApartFromItsMod()
  const quiet = await readsInAHold()
  await asks()
  const waiting = await readsInAHold({ isShort: true })
  expect({ quiet, isMore: waiting > usual }).toEqual({ quiet: usual, isMore: true })
})

test.each([
  ["the request goes out to a poll that waits", true],
  ["the sessions are the same and no poll waits", false],
] as const)("the short looks at the file end once %s", async (_, isHeld) => {
  const { asks, fileNamesThatSession, polls, readsInAHold, usual } = await linkApartFromItsMod()
  const held = isHeld ? polls() : undefined
  await asks()
  await fileNamesThatSession()
  const sent = await held
  const reads = await readsInAHold()
  const taken = sent ?? (await polls())
  expect({ reads, taken }).toEqual({ reads: usual, taken: ["session.model"] })
})

test("a save that runs at the socket that a link leaves gets its answer, and the next link's socket there stays", async () => {
  const dir = await directory()
  const handoffFile = join(dir, "session-id")
  const saved = Promise.withResolvers<void>()
  let isAsked = false
  const link = await startModLink({
    sessionId: "s22",
    env: { XDG_RUNTIME_DIR: dir },
    handoffFile,
    attribute: async () => {
      isAsked = true
      await saved.promise
      return { saved: true }
    },
  })
  links.push(link)
  const older = link.socketPath
  const posts = (path: string, route: string, body: unknown) =>
    call(path, "POST", route, body, "mod-one")
  await posts(older, MOD_ROUTE_EVENTS, naming("s22"))
  const row = { token: "owned", door: "note", phase: "before-write" }
  const answer = outcome(posts(older, MOD_ROUTE_ROW_ATTRIBUTION, row))
  await until("the save at the link", () => isAsked)
  await writeSessionHandoff(handoffFile, "s23")
  await asksToLeave(older, "s22")
  await until("the link at its next socket", () => link.socketPath !== older)
  expect(await posts(older, MOD_ROUTE_REQUESTS, {})).toEqual({
    status: 200,
    body: { requests: [], socketPath: link.socketPath },
  })
  void outcome(posts(link.socketPath, MOD_ROUTE_REQUESTS, {}))
  await until(
    "the older socket to be free",
    async () => (await stat(older).catch(() => undefined)) === undefined,
  )
  const next = await start(dir, "s22")
  saved.resolve()
  const answered = await settled("the answer to the save", answer)
  await link.close()
  const isThere = "value" in (await outcome(stat(older)))
  expect({ answered, path: next.socketPath, isThere }).toEqual({
    answered: { value: { status: 200, body: { saved: true } } },
    path: older,
    isThere: true,
  })
})

test("a link that closes while it reads its present session takes no event and leaves no socket", async () => {
  const dir = await directory()
  const handoffFile = join(dir, "session-id")
  expect(Bun.spawnSync(["mkfifo", handoffFile]).exitCode).toBe(0)
  const env = { XDG_RUNTIME_DIR: dir }
  const link = await startModLink({ sessionId: "s24", env, handoffFile })
  const { socketPath } = link
  void link.request("session.model", undefined).catch(() => undefined)
  const closing = link.close()
  const { status } = await call(socketPath, "POST", MOD_ROUTE_EVENTS, { events: [] })
  await writeFile(handoffFile, "s25\n")
  await closing
  const sockets = await readdir(dirname(socketPath))
  expect({ status, sockets }).toEqual({ status: 503, sockets: [] })
})

test("the liveness answer names the session of the handoff file at each probe, and none where that file is not there or can't be read", async () => {
  const dir = await directory()
  const handoffFile = join(dir, "session-id")
  const env = { XDG_RUNTIME_DIR: dir }
  const link = await startModLink({ sessionId: "s16", env, handoffFile })
  links.push(link)
  const probed = () => call(link.socketPath, "GET", MOD_ROUTE_HEALTH)
  const unnamed = { status: 200, body: { link: MOD_HEALTH_MARKER } }
  expect(await probed()).toEqual(unnamed)
  for (const sessionId of ["s16", "s17"]) {
    await writeSessionHandoff(handoffFile, sessionId)
    expect(await probed()).toEqual({ status: 200, body: { link: MOD_HEALTH_MARKER, sessionId } })
  }
  await rm(handoffFile)
  await mkdir(handoffFile)
  expect(await probed()).toEqual(unnamed)
})

test("a request is handed to the next poll and resolves with the value the mod answers", async () => {
  const dir = await directory()
  const link = await start(dir, "s4")
  const answered = link.request("session.model", undefined)
  const requests = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  expect(requests).toHaveLength(1)
  const [request] = requests
  expect(request?.call).toBe("session.model")
  expect(request?.args).toBeUndefined()
  const result: ModResult = { id: request?.id ?? "", ok: true, value: "claude-opus-5" }
  expect(await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, { results: [result] })).toEqual({
    status: 200,
    body: { ok: true },
  })
  expect(await answered).toBe("claude-opus-5")
})

// If this test fails because it is brittle, delete it.
test("a request the mod could not make rejects with the mod's own words", async () => {
  const dir = await directory()
  const link = await start(dir, "s5")
  const answered = rejection(link.request("command.run", { command: "nope" }))
  const [request] = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  expect(request?.args).toEqual({ command: "nope" })
  const result: ModResult = { id: request?.id ?? "", ok: false, error: "unknown command nope" }
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, { results: [result] })
  expect(await answered).toBe("the mod could not command.run: unknown command nope")
})

// If this test fails because it is brittle, delete it.
test("a request still unanswered when the link closes rejects", async () => {
  const dir = await directory()
  const link = await start(dir, "s6")
  const answered = rejection(link.request("config.list", undefined))
  const requests = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  expect(requests).toHaveLength(1)
  await link.close()
  expect(await answered).toBe("the mod link closed before the mod answered")
})

test("a poll with nothing to do answers an empty list once the hold is up, rather than hanging", async () => {
  const dir = await directory()
  const link = await start(dir, "s7")
  await onHeldPoll(link, async (poll) => {
    jest.advanceTimersByTime(MOD_POLL_HOLD_MS)
    const answer = unwrap(await settledInRealTime("the held poll's answer", poll, connection(link)))
    expect(answer).toEqual({ status: 200, body: { requests: [] } })
  })
})

// If this test fails because it is brittle, delete it.
test("a link whose environment names a shorter hold answers an empty poll once that hold is up", async () => {
  const dir = await directory()
  const link = await startModLink({
    sessionId: "s7",
    env: { XDG_RUNTIME_DIR: dir, [MOD_POLL_HOLD_VARIABLE]: "250" },
  })
  links.push(link)
  await onHeldPoll(link, async (poll) => {
    jest.advanceTimersByTime(250)
    const answer = unwrap(await settledInRealTime("the held poll's answer", poll, connection(link)))
    expect(answer).toEqual({ status: 200, body: { requests: [] } })
  })
})

// If this test fails because it is brittle, delete it.
test("a link whose environment names a shorter hold still counts the mod as connected for 10 s after its last poll", async () => {
  const dir = await directory()
  const link = await startModLink({
    sessionId: "s7",
    env: { XDG_RUNTIME_DIR: dir, [MOD_POLL_HOLD_VARIABLE]: "250" },
  })
  links.push(link)
  const window = MOD_POLL_HOLD_MS * 2
  await onHeldPoll(link, async (poll) => {
    jest.advanceTimersByTime(250)
    unwrap(await settledInRealTime("the held poll's answer", poll, connection(link)))
    jest.advanceTimersByTime(window - 100 - 250)
    expect(link.connected(), `${window - 100} ms after the mod's last poll`).toBe(true)
    jest.advanceTimersByTime(200)
    expect(link.connected(), `${window + 100} ms after the mod's last poll`).toBe(false)
  })
})

test("a turn's end answers the held poll at once and keeps the polls of the next second short, so a queued turn starts", async () => {
  const dir = await directory()
  const link = await start(dir, "s7")
  const none = { status: 200, body: { requests: [] } }
  await onHeldPoll(link, async (poll) => {
    await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, {
      events: [{ kind: "turn-complete", turnId: "t1", stopReason: "answer" }],
    })
    expect(
      unwrap(await settledInRealTime("the held poll's answer", poll, connection(link))),
    ).toEqual(none)
  })
  const askedAt = Date.now()
  expect(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {})).toEqual(none)
  expect(Date.now() - askedAt).toBeLessThan(MOD_POLL_HOLD_MS)
})

class TimersOfTheirOwn implements ModLinkTimers {
  readonly running = new Set<ReturnType<typeof setTimeout>>()
  setTimeout(look: () => void, ms: number): ReturnType<typeof setTimeout> {
    const timer = setTimeout(() => {
      this.running.delete(timer)
      look()
    }, ms)
    this.running.add(timer)
    return timer
  }
  clearTimeout(timer: ReturnType<typeof setTimeout> | undefined): void {
    if (timer !== undefined) this.running.delete(timer)
    clearTimeout(timer)
  }
  setInterval(look: () => void, ms: number): ReturnType<typeof setInterval> {
    return setInterval(look, ms)
  }
  clearInterval(timer: ReturnType<typeof setInterval>): void {
    clearInterval(timer)
  }
}

test.each([
  [
    "a turn's end",
    (link: ModLink) =>
      call(link.socketPath, "POST", MOD_ROUTE_EVENTS, {
        events: [{ kind: "turn-complete", turnId: "t1", stopReason: "answer" }],
      }),
  ],
  ["the link's close", (link: ModLink) => link.close()],
] as const)(
  "%s answers a held poll through timers whose methods use their own object, and stops that poll's timer",
  async (_, answers) => {
    const timers = new TimersOfTheirOwn()
    const link = await start(await directory(), "s31", { timers })
    await onHeldPoll(link, async (poll) => {
      const held = timers.running.size
      await answers(link)
      const answer = unwrap(
        await settledInRealTime("the held poll's answer", poll, connection(link)),
      )
      expect({ held, answer, running: timers.running.size }).toEqual({
        held: 1,
        answer: { status: 200, body: { requests: [] } },
        running: 0,
      })
    })
  },
)

test("a seat with no way of its own to stop timers stops a held poll's timer with the clearTimeout there is when it answers that poll", () => {
  const seat = createModSeat(() => undefined)
  const timer = setTimeout(() => undefined, MOD_POLL_HOLD_MS)
  const answers: (readonly ModRequest[])[] = []
  seat.holder.polls.add({ answer: (requests) => void answers.push(requests), timer })
  const stops = spyOn(globalThis, "clearTimeout")
  try {
    seat.answersPolls()
    expect({ stopped: stops.mock.calls.map(([each]) => each === timer), answers }).toEqual({
      stopped: [true],
      answers: [[]],
    })
  } finally {
    stops.mockRestore()
  }
})

test("a request made while a poll is held is answered at once, not after the hold", async () => {
  const dir = await directory()
  const link = await start(dir, "s8")
  const { poll } = await onHeldPoll(link, (sent) => {
    jest.advanceTimersByTime(MOD_POLL_HOLD_MS - 1)
    return { poll: sent }
  })
  const answered = outcome(link.request("command.list", undefined))
  const requests = polled(unwrap(await settled("the held poll's answer", poll)))
  expect(requests).toHaveLength(1)
  const [request] = requests
  expect(request?.call).toBe("command.list")
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: request?.id ?? "", ok: true, value: [] }],
  })
  expect(unwrap(await settled("command.list's answer", answered))).toEqual([])
})

test("the liveness probe is answered while a poll is held", async () => {
  const dir = await directory()
  const link = await start(dir, "s9")
  const { poll } = await onHeldPoll(link, (sent) => ({ poll: sent }))
  const probe = outcome(call(link.socketPath, "GET", MOD_ROUTE_HEALTH))
  expect(unwrap(await settled("the liveness probe's answer", probe))).toEqual({
    status: 200,
    body: { link: MOD_HEALTH_MARKER },
  })
  expect(link.connected()).toBe(true)
  const answered = outcome(link.request("session.model", undefined))
  const requests = polled(unwrap(await settled("the held poll's answer", poll)))
  expect(requests.map((request) => request.call)).toEqual(["session.model"])
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: requests[0]?.id ?? "", ok: true, value: "claude-opus-5" }],
  })
  expect(unwrap(await settled("session.model's answer", answered))).toBe("claude-opus-5")
})

test("events reach the owner in the order the mod posted them", async () => {
  const dir = await directory()
  const link = await start(dir, "s10")
  const first: ModEvent[] = [
    { kind: "hello", sessionId: "s10", claudeVersion: "2.1.310", interactive: true },
    { kind: "turn-start", turnId: "t1" },
  ]
  const second: ModEvent[] = [
    {
      kind: "step",
      turnId: "t1",
      index: 0,
      model: "claude-opus-5",
      parts: [{ type: "text", text: "hi" }],
      done: false,
    },
    { kind: "turn-complete", turnId: "t1", stopReason: "answer" },
  ]
  expect(await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, { events: first })).toEqual({
    status: 200,
    body: { ok: true },
  })
  await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, { events: second })
  expect(await readEvents(link, 4)).toEqual([...first, ...second])
})

test("a server that reads its events late reads the oldest one that a mod kept for it", async () => {
  const link = await start(await directory(), "s12")
  const named: ModEvent = { kind: "session-id", sessionId: "s12" }
  const kept = Array.from(
    { length: 2_048 },
    (_, turn): ModEvent => ({ kind: "turn-start", turnId: `turn-${turn}` }),
  )
  for (const events of [[named], kept]) {
    await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, { events })
  }
  expect(await readEvents(link, 1)).toEqual([named])
})

test("a request that a server makes while the mod posts what it kept is answered after it", async () => {
  const { clock, passes } = heldClock()
  const { directory: cwd, engine, events, run, server } = await startMod({ clock })
  await run("session.start", { cwd, isInteractive: true })
  await until("the start of the session", () => events.some(({ kind }) => kind === "hello"))
  losesOnePost(engine)
  const look = holdsRequest(engine, MOD_ROUTE_HEALTH, server.socketPath)
  await run("turn.start", { text: "go", turnId: "lost" })
  await until("the look after the lost post", look.isHeld)
  const post = holdsRequest(engine, MOD_ROUTE_EVENTS, server.socketPath, "kept")
  await run("turn.start", { text: "go", turnId: "kept" })
  look.goesOn()
  await until("the post of what the mod kept", post.isHeld)
  let isAnswered = false
  const answer = server.request("session.state", undefined).finally(() => {
    isAnswered = true
  })
  const isEarly = await comesWithinAMinute(passes, () => isAnswered)
  post.goesOn()
  const { turnId } = await settled("the mod's state", answer)
  expect({ isEarly, turnId }).toEqual({ isEarly: false, turnId: "kept" })
})

test("a mod whose session ends while it asks for a server posts nothing there", async () => {
  const { clock, passes } = heldClock()
  const { directory: cwd, engine, run, server } = await startMod({ clock })
  const look = holdsRequest(engine, MOD_ROUTE_HEALTH, server.socketPath)
  await run("session.start", { cwd, isInteractive: true })
  await until("the look for the server", look.isHeld)
  await run("session.end", { reason: "logout" })
  look.goesOn()
  const isTold = await comesWithinAMinute(passes, () => server.sessionId() !== undefined)
  expect(isTold).toBe(false)
})

test("the owner reads the session id the mod reports and is told when a clear moves it", async () => {
  const dir = await directory()
  const link = await start(dir, "s11")
  const moves: string[] = []
  link.onSessionId((sessionId) => moves.push(sessionId))
  expect(link.sessionId()).toBeUndefined()
  await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, {
    events: [{ kind: "hello", sessionId: "s11", claudeVersion: "2.1.310", interactive: false }],
  })
  expect(link.sessionId()).toBe("s11")
  await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, {
    events: [{ kind: "session-id", sessionId: "after-clear" }],
  })
  expect(link.sessionId()).toBe("after-clear")
  expect(moves).toEqual(["s11", "after-clear"])
})

// If this test fails because it is brittle, delete it.
test("a link nothing has polled is not connected, and a closed one serves nothing at all", async () => {
  const dir = await directory()
  const link = await start(dir, "s12")
  expect(link.connected()).toBe(false)
  await link.close()
  expect(link.connected()).toBe(false)
  expect(await stat(link.socketPath).catch(() => undefined)).toBeUndefined()
  expect(await rejection(link.request("session.model", undefined))).toBe("the mod link is closed")
  await link.close()
})

test("a body that is not JSON is refused, and a route the mod does not speak is not found", async () => {
  const dir = await directory()
  const link = await start(dir, "s13")
  const broken = await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, "{ not json")
  expect(broken.status).toBe(400)
  const empty = await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, { nothing: true })
  expect(empty.status).toBe(400)
  expect((await call(link.socketPath, "GET", "/elsewhere")).status).toBe(404)
  expect((await call(link.socketPath, "POST", "/elsewhere", {})).status).toBe(404)
})

test("one link serves one mod: a second instance is refused and said so, and the first goes on", async () => {
  const dir = await directory()
  const refusals: string[] = []
  const link = await start(dir, "s14", { warn: (text) => refusals.push(text) })
  const hello = await call(
    link.socketPath,
    "POST",
    MOD_ROUTE_EVENTS,
    { events: [{ kind: "hello", sessionId: "s14", claudeVersion: "2.1.310", interactive: true }] },
    "mod-one",
  )
  expect(hello.status).toBe(200)

  const second = await call(
    link.socketPath,
    "POST",
    MOD_ROUTE_EVENTS,
    {
      events: [
        { kind: "hello", sessionId: "s14-older", claudeVersion: "2.1.310", interactive: true },
      ],
    },
    "mod-two",
  )
  expect(second.status).toBe(MOD_STATUS_TAKEN)
  const refusedPoll = await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}, "mod-two")
  expect(refusedPoll.status).toBe(MOD_STATUS_TAKEN)
  expect(link.sessionId()).toBe("s14")
  expect(refusals).toEqual([expect.stringContaining("mod-two")])

  const answered = link.request("session.model", undefined)
  const [request] = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}, "mod-one"))
  await call(
    link.socketPath,
    "POST",
    MOD_ROUTE_RESULTS,
    { results: [{ id: request?.id ?? "", ok: true, value: "claude-opus-5" }] },
    "mod-one",
  )
  expect(await answered).toBe("claude-opus-5")
})

test("a request that timed out is not handed to a mod that polls afterwards", async () => {
  const dir = await directory()
  const link = await start(dir, "s15")
  const gone = link.request(
    "session.message",
    {
      content: [{ type: "text", text: "a message from Dispatch" }],
      message: { kind: "card", text: "a message from Dispatch" },
    },
    { timeoutMs: 20 },
  )
  await expect(gone).rejects.toBeInstanceOf(ModRequestNotSentError)

  const answered = link.request("session.model", undefined)
  const requests = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  expect(requests.map(({ call: name }) => name)).toEqual(["session.model"])
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: requests[0]?.id ?? "", ok: true, value: "claude-opus-5" }],
  })
  expect(await answered).toBe("claude-opus-5")
})

test("a request that no poll took is not sent where its limit passes on the link's own timers", async () => {
  const limit = 45_000
  const limits: (() => void)[] = []
  const timers: ModLinkTimers = {
    setTimeout: (look, ms) => {
      if (ms !== limit) return setTimeout(look, ms)
      limits.push(look)
      return setTimeout(() => undefined, ms)
    },
    clearTimeout: (timer) => clearTimeout(timer),
    setInterval: (look, ms) => setInterval(look, ms),
    clearInterval: (timer) => clearInterval(timer),
  }
  const link = await start(await directory(), "s45", { timers })
  const gone = link
    .request("session.model", undefined, { timeoutMs: limit })
    .catch((error: unknown) => error)
  expect(limits).toHaveLength(1)
  for (const reaches of limits) reaches()
  const error = await gone
  expect(error).toBeInstanceOf(ModRequestNotSentError)
  expect(String(error)).toContain(`was not sent before its ${limit} ms timeout`)

  const answered = link.request("session.model", undefined)
  const requests = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  expect(requests.map(({ call: name }) => name)).toEqual(["session.model"])
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: requests[0]?.id ?? "", ok: true, value: "claude-opus-5" }],
  })
  expect(await answered).toBe("claude-opus-5")
})

test("the link reports the first poll of a mod that never said hello, and only the first", async () => {
  const dir = await directory()
  const link = await start(dir, "s16")
  let rises = 0
  link.onConnected(() => {
    rises += 1
  })
  expect(link.connected()).toBe(false)

  const poll = call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {})
  await untilPolled(link)
  expect(rises).toBe(1)
  const answered = link.request("session.model", undefined)
  const [request] = polled(await poll)
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: request?.id ?? "", ok: true, value: "claude-opus-5" }],
  })
  expect(await answered).toBe("claude-opus-5")

  const answeredAgain = link.request("session.model", undefined)
  const [again] = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: again?.id ?? "", ok: true, value: "claude-opus-5" }],
  })
  expect(await answeredAgain).toBe("claude-opus-5")
  expect(rises).toBe(1)
})

test("a request that the mod took is late only where its limit passed, not where the link closed", async () => {
  const link = await start(await directory(), "s23")
  const failed = (limit: { readonly timeoutMs?: number }): Promise<unknown> =>
    link.request("model.fork", { prompt: "which file?" }, limit).catch((error: unknown) => error)
  const taken = async () => polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  const first = taken()
  await untilPolled(link)
  const late = failed({ timeoutMs: 20 })
  expect(await first).toHaveLength(1)
  expect(await late).toBeInstanceOf(ModRequestLateError)

  const cut = failed({})
  expect(await taken()).toHaveLength(1)
  await link.close()
  const error = await cut
  expect(error).toBeInstanceOf(ModRequestUnansweredError)
  expect(error).not.toBeInstanceOf(ModRequestLateError)
})

test("a request that a mod took fails once two looks in a row find that mod gone, and not at the first look after a sleep", async () => {
  const { passes, timers } = heldClock({ holdsLooks: true })
  const link = await start(await directory(), "s30", { timers })
  const posts = (route: string, body: unknown) =>
    call(link.socketPath, "POST", route, body, "mod-one")
  await posts(MOD_ROUTE_EVENTS, naming("s30"))
  const answer = outcome(link.request("session.model", undefined))
  expect(polled(await posts(MOD_ROUTE_REQUESTS, {}))).toHaveLength(1)
  let isOver = false
  void answer.then(() => {
    isOver = true
  })
  const seen: boolean[] = []
  const looksAfter = async (ms: number): Promise<void> => {
    passes(ms)
    await roundTrips(link.socketPath)
    seen.push(isOver)
  }
  await looksAfter(60_000)
  await posts(MOD_ROUTE_EVENTS, { events: [] })
  await looksAfter(MOD_POLL_HOLD_MS)
  await looksAfter(MOD_POLL_HOLD_MS)
  await looksAfter(MOD_POLL_HOLD_MS)
  expect(seen).toEqual([false, false, false, true])
  expect(await answer).toEqual({ error: expect.any(ModRequestGoneError) })
})

test("a mod that comes after two looks without one is kept at its first look after a sleep", async () => {
  const { passes, timers } = heldClock({ holdsLooks: true })
  const link = await start(await directory(), "s36", { timers })
  const named: (string | undefined)[] = []
  const looksAfter = async (ms: number): Promise<void> => {
    passes(ms)
    await roundTrips(link.socketPath)
    named.push(link.sessionId())
  }
  await looksAfter(MOD_POLL_HOLD_MS)
  await looksAfter(MOD_POLL_HOLD_MS)
  await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, naming("s36"), "mod-one")
  await looksAfter(60_000)
  await looksAfter(MOD_POLL_HOLD_MS)
  expect(named).toEqual([undefined, undefined, "s36", undefined])
})

test("the test's held clock, moved past a store's wait, leaves that wait to real time", async () => {
  const { passes } = heldClock({ holdsLooks: true })
  const refusals: string[] = []
  const hold = createStoreHold({
    awaitRetry: async () => undefined,
    refused: ({ reason }) => void refusals.push(reason),
  })
  const answer = Promise.withResolvers<{ readonly kind: "found" }>()
  const asked = hold.ask(
    () => answer.promise,
    (work) => work,
  )
  passes(MOD_POLL_HOLD_MS)
  passes(MOD_POLL_HOLD_MS)
  answer.resolve({ kind: "found" })
  expect(await asked).toEqual({ kind: "found" })
  expect(refusals).toEqual([])
})

test("the test's held clock, once it follows real time, reads it in whole milliseconds at every call and ends each wait and look at its time", async () => {
  let real = 0.5 - 6 * A_SECOND_MS
  let tick = (): void => undefined
  const { clock, follows, passes, timers, waiting } = heldClock({
    holdsLooks: true,
    monotonic: () => real,
    ticks: (each) => {
      tick = each
      return () => undefined
    },
  })
  let ended: string[] = []
  const ends = (what: string) => (): void => {
    ended.push(what)
  }
  void clock.sleep(MOD_ANSWER_MS).then(ends("an answer limit made before the minute"))
  passes(A_MINUTE_MS)
  real = 0.5
  const heldAt = Date.now()
  void clock.sleep(A_SECOND_MS).then(ends("a held wait"))
  void clock.sleep(MOD_APART_READ_MS).then(ends("a short sleep made before the switch"))
  follows()
  const switched = Date.now() - heldAt
  void clock.sleep(A_SECOND_MS / 10).then(ends("a short sleep"))
  void clock.sleep(MOD_ANSWER_MS).then(ends("an answer limit"))
  void clock.sleep(MOD_POLL_ANSWER_MS).then(ends("a poll answer limit"))
  timers.setTimeout(ends("a link look"), MOD_APART_READ_MS)
  const heartbeat = timers.setInterval(ends("a link heartbeat"), MOD_POLL_HOLD_MS)
  onTestFinished(() => timers.clearInterval(heartbeat))
  await turn()
  const held = waiting()
  const reads: number[] = []
  const steps = [ended]
  for (const at of [
    99.75, 100.25, 249.75, 250.25, 999.75, 1000.25, 4000.25, 4001.25, 4999.75, 5000.25, 9999.75,
    10000.25, 14999.75, 15000.25,
  ]) {
    ended = []
    real = at
    reads.push(Date.now() - heldAt)
    tick()
    await turn()
    steps.push(ended.toSorted())
  }
  expect({ switched, held, reads, steps }).toEqual({
    switched: 0,
    held: 6,
    reads: [99, 100, 249, 250, 999, 1000, 4000, 4001, 4999, 5000, 9999, 10000, 14999, 15000],
    steps: [
      [],
      [],
      ["a short sleep"],
      [],
      ["a link look", "a short sleep made before the switch"],
      [],
      ["a held wait"],
      [],
      ["an answer limit made before the minute"],
      [],
      ["a link heartbeat"],
      [],
      ["a link heartbeat", "an answer limit"],
      [],
      ["a link heartbeat", "a poll answer limit"],
    ],
  })
})

test("a cancelled sleep neither moves the held clock nor waits for the next tick", async () => {
  const { clock, follows, waiting } = heldClock({ ticks: () => () => undefined })
  const before = Date.now()
  const cancelled: unknown[] = []
  const records = (error: unknown): void => {
    cancelled.push(error)
  }
  const reply = new AbortController()
  void clock.sleep(MOD_ANSWER_MS, { signal: reply.signal }).catch(records)
  reply.abort()
  const session = new AbortController()
  void clock.sleep(MOD_APART_READ_MS, { signal: session.signal }).catch(records)
  session.abort()
  await turn()
  const elapsed = Date.now() - before
  follows()
  void clock.sleep(A_SECOND_MS, { signal: session.signal }).catch(records)
  await turn()
  const stopped = expect.objectContaining({ message: "the wait was aborted" })
  expect({ elapsed, waiting: waiting(), cancelled }).toEqual({
    elapsed: 0,
    waiting: 0,
    cancelled: [stopped, stopped, stopped],
  })
})

test("a batch that the link took is not refused where its repeat comes after the link gave its mod up", async () => {
  const { passes, timers } = heldClock({ holdsLooks: true })
  const link = await start(await directory(), "s37", { timers })
  const posts = (number: number, body: unknown) =>
    call(link.socketPath, "POST", MOD_ROUTE_EVENTS, body, "mod-one", number)
  const ends = { events: [{ kind: "session-end", reason: "clear" }] }
  await posts(1, naming("s37"))
  expect((await posts(2, ends)).status).toBe(200)
  for (const ms of [60_000, MOD_POLL_HOLD_MS]) {
    passes(ms)
    await roundTrips(link.socketPath)
  }
  expect(link.sessionId()).toBeUndefined()

  expect((await posts(2, ends)).status).toBe(200)
  expect((await posts(3, ends)).status).toBe(MOD_STATUS_UNNAMED)
  expect((await posts(4, naming("s37"))).status).toBe(200)
  const events = await readEvents(link, 3)
  expect(events.map(({ kind }) => kind)).toEqual(["session-id", "session-end", "session-id"])
})

function dyingPoll(socketPath: string): () => void {
  const sent = httpRequest({ socketPath, path: MOD_ROUTE_REQUESTS, method: "POST" })
  sent.on("error", () => undefined)
  sent.end("{}")
  return () => void sent.destroy()
}

test("a request goes to the next poll where the process of the poll that waited is dead", async () => {
  const link = await startModLink({
    sessionId: "s31",
    env: { XDG_RUNTIME_DIR: await directory(), [MOD_POLL_HOLD_VARIABLE]: "250" },
  })
  links.push(link)
  const dies = dyingPoll(link.socketPath)
  await untilPolled(link)
  dies()
  await roundTrips(link.socketPath)
  void outcome(link.request("session.model", undefined))
  const requests = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  expect(requests.map((request) => request.call)).toEqual(["session.model"])
})

test("a request goes to the next poll where the process of a poll died while the link read its session", async () => {
  const dir = await directory()
  const handoffFile = join(dir, "session-id")
  const link = await startModLink({
    sessionId: "s32",
    env: { XDG_RUNTIME_DIR: dir, [MOD_POLL_HOLD_VARIABLE]: "250" },
    handoffFile,
  })
  links.push(link)
  void outcome(link.request("session.model", undefined))
  await roundTrips(link.socketPath)
  expect(Bun.spawnSync(["mkfifo", handoffFile]).exitCode).toBe(0)
  const dies = dyingPoll(link.socketPath)
  await roundTrips(link.socketPath)
  let writer: FileHandle | undefined
  await until("the link to read its session", async () => {
    writer = await open(handoffFile, constants.O_WRONLY | constants.O_NONBLOCK).catch(
      () => undefined,
    )
    return writer !== undefined
  })
  await rm(handoffFile)
  dies()
  await roundTrips(link.socketPath)
  await writer?.writeFile("s32\n")
  await writer?.close()
  await roundTrips(link.socketPath)
  const requests = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  expect(requests.map((request) => request.call)).toEqual(["session.model"])
})

test("the queue goes with the link, so nothing of it waits for a later mod", async () => {
  const dir = await directory()
  const link = await start(dir, "s22")
  const gone = link.request("session.model", undefined).catch((error: unknown) => error)
  await link.close()
  expect(await gone).toBeInstanceOf(ModRequestNotSentError)

  const next = await start(dir, "s22")
  const answered = next.request("session.message", {
    content: [{ text: "the new session's own", type: "text" }],
    message: { kind: "card", text: "the new session's own" },
  })
  const requests = polled(await call(next.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  expect(requests.map((request) => request.call)).toEqual(["session.message"])
  await call(next.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: requests[0]?.id ?? "", ok: true, value: { as: "row", uuid: "row-1" } }],
  })
  expect(await answered).toEqual({ as: "row", uuid: "row-1" })
})

const CARD = "Dispatch message from alice: the migration is approved."
const SECOND_CARD = "Dispatch message from bob: the rollout is paused."
const BLOCKS = [{ text: CARD, type: "text" }]

function sessionOn(link: ModLink, showMs: number): ModSession {
  const session = modSession({ link, showMs, warn: () => undefined })
  void (async () => {
    for await (const event of link.events) session.observe(event)
  })()
  return session
}

function wrote(request: ModRequest): ModResult {
  return { id: request.id, ok: true, value: { as: "prompt" } }
}

test("a card no mod answered is written once, by its resend, when the mod finally polls", async () => {
  const dir = await directory()
  const link = await start(dir, "s23")
  const stopped = sessionOn(link, 300)

  await expect(
    stopped.show({ content: BLOCKS, eventId: "evt-1", text: CARD }),
  ).rejects.toBeInstanceOf(ModRequestNotSentError)

  const showing = outcome(
    modSession({ link, showMs: Math.floor(timeLeft()), warn: () => undefined }).show({
      content: BLOCKS,
      eventId: "evt-1",
      text: CARD,
    }),
  )
  const requests = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
  expect(requests.map((request) => request.call)).toEqual(["session.message"])
  const asked = requests[0]
  if (asked === undefined) throw new Error("the resend was handed over as no request")
  expect((asked.args as { eventId?: string }).eventId).toBe("evt-1")
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [wrote(asked)],
  })
  unwrap(await showing)

  const next = call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {})
  const model = link.request("session.model", undefined)
  const handed = polled(await next)
  expect(handed.map((request) => request.call)).toEqual(["session.model"])
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: handed[0]?.id ?? "", ok: true, value: "claude-opus-5" }],
  })
  expect(await model).toBe("claude-opus-5")
})

test("no card is answered as delivered while no mod has ever connected", async () => {
  const dir = await directory()
  const link = await start(dir, "s25")
  const session = sessionOn(link, 150)

  for (const text of [CARD, SECOND_CARD, CARD]) {
    await expect(session.show({ content: BLOCKS, text })).rejects.toBeInstanceOf(
      ModRequestNotSentError,
    )
  }

  const poll = call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {})
  await untilPolled(link)
  const model = link.request("session.model", undefined)
  const held = polled(await poll)
  expect(held.map((request) => request.call)).toEqual(["session.model"])
  await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
    results: [{ id: held[0]?.id ?? "", ok: true, value: "claude-opus-5" }],
  })
  expect(await model).toBe("claude-opus-5")
})

async function commandRouterOn(link: ModLink, dir: string, body: string, staleConnection = false) {
  const acceptingSessionId = "ses_command"
  let liveSessionId = acceptingSessionId
  const messageId = "33333333-3333-4333-8333-333333333333"
  const topic = `notifications.agent.${acceptingSessionId}`
  const replies: { result: DeliveryReplyArgs; sessionId: string | undefined }[] = []
  const session = modSession({ link, warn: () => undefined })
  const mode = "steer"
  const router = createUserTurnRouter({
    ...NO_TRANSCRIPT,
    tell: () => undefined,
    taken: async () => undefined,
    session: staleConnection ? { ...session, connected: () => true } : session,
    sessionId: () => liveSessionId,
    state: userTurnState(join(dir, "turns.json"), { handled: [], commands: [], rows: [] }),
    dispatch: async () =>
      ({
        acceptMessageDelivery: async () => ({ message_id: messageId, body, delivery: mode }),
      }) as unknown as DispatchClient,
    reply: async (_delivery, result, sessionId) => {
      replies.push({ result, sessionId })
    },
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
    warn: () => undefined,
  })
  const rendered = renderInbound(
    JSON.stringify({
      event_id: "evt-command",
      source: "dispatch",
      source_event_id: "src-command",
      topic,
      dedupe_key: `agent.${acceptingSessionId}.${messageId}:${mode}`,
      issued_at: 1_760_000_000_000,
      payload_summary: body,
      payload: JSON.stringify({
        event: {
          actor: { id: "alice", kind: "user" },
          issue_key: null,
          type: "message.created",
          payload: {
            author: { id: "alice", kind: "user" },
            body,
            created_at: "2026-09-30T00:00:00Z",
            deliveries: [],
            id: messageId,
            in_reply_to: null,
            issue_key: null,
            target: `session:${acceptingSessionId}`,
          },
        },
        delivery: { attempt: 1, mode },
      }),
      trace_id: "trace-command",
    }),
    acceptingSessionId,
    topic,
  )
  const prepared = await router.prepare(
    rendered,
    () => undefined,
    () => undefined,
  )
  if (prepared?.acceptedKind !== "command") throw new Error("Dispatch did not accept the command")
  return {
    handoff: prepared.handoff,
    replies,
    move: () => {
      liveSessionId = "ses_after_command"
    },
  }
}

const commandReplies = JSON.parse(
  readFileSync(
    new URL("../../contracts/fixtures/command-reply-outcomes.json", import.meta.url),
    "utf8",
  ),
) as readonly {
  name: string
  line: string
  reply: string
  outcome: "ran" | "refused" | "not_sent" | "not_known"
  mod?: (
    | { ending: "mod-refusal"; error: string }
    | {
        ending: "timeout" | "close" | "closed" | "queued-timeout" | "queued-close" | "model-refusal"
      }
  ) & {
    call: ModRequest["call"]
    args: unknown
    timeoutMs: number
  }
}[]

const offeredModels: ModConfigRow = {
  isLocked: false,
  key: "model",
  kind: "choice",
  label: "Model",
  options: ["sonnet", "opus", "haiku"],
  provider: { plugin: "engine", tier: "core" },
  value: "Default (recommended)",
}

for (const row of commandReplies) {
  if (row.mod === undefined) continue
  const scenario = row.mod
  test(`command reply fixture: ${row.name}`, async () => {
    jest.useFakeTimers()
    let link: ModLink | undefined
    try {
      const dir = await directory()
      link = await start(dir, "ses_command")
      await call(link.socketPath, "POST", MOD_ROUTE_EVENTS, { events: [] })
      const routed = await commandRouterOn(link, dir, row.line, scenario.ending === "closed")
      expect(routed.replies).toEqual([])
      if (scenario.ending === "closed") await link.close()
      await routed.handoff()
      let asked: ModRequest | undefined
      const handed = !scenario.ending.startsWith("queued-") && scenario.ending !== "closed"
      if (handed) {
        const requests = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
        expect(requests).toHaveLength(1)
        asked = requests[0]
        expect(asked).toMatchObject({ call: scenario.call, args: scenario.args })
      }
      routed.move()
      const waited = scenario.ending !== "closed" && scenario.ending !== "queued-close"
      if (waited) {
        jest.advanceTimersByTime(10_000)
        await turnsUntil("the command's waiting reply", () => routed.replies.length === 1)
        expect(routed.replies[0]?.result).toMatchObject({
          body: expect.stringContaining(`${row.line.split(" ")[0]} is still running`),
          followUp: false,
        })
        expect(routed.replies[0]?.result).not.toHaveProperty("command_outcome")
        expect(routed.replies[0]?.sessionId).toBeUndefined()
      }

      switch (scenario.ending) {
        case "timeout":
        case "queued-timeout":
          jest.advanceTimersByTime(scenario.timeoutMs - 10_000)
          break
        case "close":
        case "queued-close":
          await link.close()
          break
        case "mod-refusal":
        case "model-refusal":
          if (asked === undefined) throw new Error("the command was handed over as no request")
          await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
            results: [
              scenario.ending === "mod-refusal"
                ? { id: asked.id, ok: false, error: scenario.error }
                : { id: asked.id, ok: true, value: { deny: "model unavailable" } },
            ],
          })
          if (scenario.ending === "model-refusal") {
            const [listing] = polled(await call(link.socketPath, "POST", MOD_ROUTE_REQUESTS, {}))
            expect(listing).toMatchObject({ call: "config.list" })
            await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
              results: [{ id: listing?.id ?? "", ok: true, value: [offeredModels] }],
            })
          }
          break
        case "closed":
          break
      }
      const count = waited ? 2 : 1
      await turnsUntil("the command's final reply", () => routed.replies.length === count)
      expect(routed.replies[count - 1]).toEqual({
        result: {
          body: row.reply,
          followUp: waited,
          ...(row.outcome === "not_known" ? {} : { command_outcome: row.outcome }),
        },
        sessionId: "ses_command",
      })
      if (scenario.ending === "timeout" && asked !== undefined) {
        await call(link.socketPath, "POST", MOD_ROUTE_RESULTS, {
          results: [{ id: asked.id, ok: true, value: {} }],
        })
        await turn()
        expect(routed.replies).toHaveLength(count)
      }
    } finally {
      try {
        await link?.close()
      } finally {
        jest.useRealTimers()
      }
    }
  })
}

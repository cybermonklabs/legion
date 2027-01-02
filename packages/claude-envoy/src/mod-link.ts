import { randomUUID } from "node:crypto"
import { chmod, lstat, mkdir, stat, unlink } from "node:fs/promises"
import { createServer, type IncomingMessage, type Server, type ServerResponse } from "node:http"
import { dirname } from "node:path"
import { hasErrnoCode, messageFor, reachedNothing } from "@legion/envoy-client/errors"
import { z } from "zod"
import {
  MOD_APPEND_DOORS,
  MOD_EVENT_BUFFER,
  MOD_HEALTH_MARKER,
  MOD_INSTANCE_HEADER,
  MOD_NUMBER_HEADER,
  MOD_POLL_HOLD_MS,
  MOD_ROUTE_EVENTS,
  MOD_ROUTE_HEALTH,
  MOD_ROUTE_LEAVE,
  MOD_ROUTE_REQUESTS,
  MOD_ROUTE_RESULTS,
  MOD_ROUTE_ROW_ATTRIBUTION,
  MOD_SOCKET_PATH_MAX_BYTES,
  MOD_STATUS_TAKEN,
  MOD_STATUS_UNNAMED,
  MOD_URL_BASE,
  type ModAckBody,
  type ModCallArguments,
  type ModCallName,
  type ModCallResults,
  type ModEvent,
  type ModHealthBody,
  type ModLeaveBody,
  type ModRequest,
  type ModRequestsBody,
  type ModResult,
  type ModResultValue,
  type ModRowAttribution,
  type ModRowAttributionAnswer,
  resolveModSocketPath,
} from "../hooks/mod-protocol"
import {
  createModSeat,
  type HeldPoll,
  MOD_AWAY_MS,
  type ModHolder,
  type ModPost,
} from "./mod-holder"
import { readSessionHandoff } from "./session-identity"
import { shorterInterval } from "./shorter-interval"

const MOD_REQUEST_TIMEOUT_MS = 30_000

const MOD_LEAVE_TIMEOUT_MS = 1_000

export const MOD_APART_READ_MS = 250

const TURN_END_MS = 1_000
const TURN_END_HOLD_MS = 50

const CLOSED = { error: "the mod link is closed" } as const

export const MOD_POLL_HOLD_VARIABLE = "CLAUDE_ENVOY_MOD_POLL_HOLD_MS"

export class ModRequestUnansweredError extends Error {
  override readonly name = "ModRequestUnansweredError"
}

export class ModRequestLateError extends ModRequestUnansweredError {}

export class ModRequestGoneError extends ModRequestUnansweredError {}

class SocketInUseError extends Error {}

export class ModRequestNotSentError extends Error {
  override readonly name = "ModRequestNotSentError"
}

interface ModRequestOptions {
  readonly timeoutMs?: number
  readonly isStillAtWork?: () => Promise<boolean>
  readonly taken?: (olderEnds: number) => void
  readonly takenBy?: (holder: ModHolder) => void
}

export interface ModLink {
  readonly socketPath: string
  readonly events: AsyncIterableIterator<ModEvent>
  readonly request: <N extends ModCallName>(
    call: N,
    args: ModCallArguments[N],
    options?: ModRequestOptions,
  ) => Promise<ModCallResults[N]>
  readonly sessionId: () => string | undefined
  readonly onSessionId: (listener: (sessionId: string) => void) => void
  readonly connected: () => boolean
  readonly onConnected: (listener: () => void) => void
  readonly close: () => Promise<void>
}

export interface StartedModLink extends ModLink {
  readonly bound: Promise<void>
  readonly onGivenUp: (listener: () => void) => void
}

export interface ModLinkTimers {
  readonly setTimeout: (
    this: ModLinkTimers,
    look: () => void,
    ms: number,
  ) => ReturnType<typeof setTimeout>
  readonly clearTimeout: (
    this: ModLinkTimers,
    timer: ReturnType<typeof setTimeout> | undefined,
  ) => void
  readonly setInterval: (
    this: ModLinkTimers,
    look: () => void,
    ms: number,
  ) => ReturnType<typeof setInterval>
  readonly clearInterval: (this: ModLinkTimers, timer: ReturnType<typeof setInterval>) => void
}

const globalTimers: ModLinkTimers = {
  setTimeout: (look, ms) => setTimeout(look, ms),
  clearTimeout: (timer) => clearTimeout(timer),
  setInterval: (look, ms) => setInterval(look, ms),
  clearInterval: (timer) => clearInterval(timer),
}

export interface ModLinkOptions {
  readonly sessionId: string
  readonly env: Readonly<Record<string, string | undefined>>
  readonly handoffFile?: string
  readonly warn?: (text: string) => void
  readonly attribute?: (row: ModRowAttribution) => Promise<ModRowAttributionAnswer>
  readonly timers?: ModLinkTimers
}

interface PendingRequest {
  readonly call: ModCallName
  readonly settle: PromiseWithResolvers<ModResultValue>
  readonly options: ModRequestOptions
  readonly timer: ReturnType<typeof setTimeout>
  taker?: ModHolder
}

interface ModEventStream {
  readonly iterator: AsyncIterableIterator<ModEvent>
  readonly push: (event: ModEvent) => void
  readonly unread: () => readonly ModEvent[]
  readonly end: () => void
}

async function isInUse(socketPath: string, wanted: string | undefined): Promise<boolean> {
  const route = wanted === undefined ? MOD_ROUTE_HEALTH : MOD_ROUTE_LEAVE
  const question =
    wanted === undefined
      ? {}
      : {
          method: "POST",
          headers: { "content-type": "application/json" },
          body: JSON.stringify({ sessionId: wanted } satisfies ModLeaveBody),
        }
  try {
    const answer = await fetch(`${MOD_URL_BASE}${route}`, {
      unix: socketPath,
      signal: AbortSignal.timeout(MOD_LEAVE_TIMEOUT_MS),
      ...question,
    })
    await answer.text()
    return true
  } catch (error) {
    return !reachedNothing(error) && !hasErrnoCode(error, "ENOENT")
  }
}

function readEvents(body: unknown): readonly ModEvent[] | undefined {
  if (typeof body !== "object" || body === null || !("events" in body)) return undefined
  const events = body.events
  if (!Array.isArray(events)) return undefined
  return events.filter(
    (event: unknown): event is ModEvent =>
      typeof event === "object" &&
      event !== null &&
      "kind" in event &&
      typeof event.kind === "string",
  )
}

function readLeave(body: unknown): string | undefined {
  if (typeof body !== "object" || body === null || !("sessionId" in body)) return undefined
  return typeof body.sessionId === "string" ? body.sessionId : undefined
}

function readResults(body: unknown): readonly ModResult[] | undefined {
  if (typeof body !== "object" || body === null || !("results" in body)) return undefined
  const results = body.results
  if (!Array.isArray(results)) return undefined
  return results.filter(
    (result: unknown): result is ModResult =>
      typeof result === "object" &&
      result !== null &&
      "id" in result &&
      typeof result.id === "string" &&
      "ok" in result &&
      typeof result.ok === "boolean",
  )
}

const token = z.string().min(1)
const uuid = z.string().min(1)
const RowAttributionSchema = z.discriminatedUnion("phase", [
  z.object({ token, door: z.literal("note"), phase: z.literal("before-write") }),
  z.object({ token, door: z.literal("note"), phase: z.literal("after-write"), uuid }),
  z.object({
    token,
    uuid,
    door: z.enum(MOD_APPEND_DOORS),
    submitted: z.boolean(),
    phase: z.literal("before-next"),
  }),
])

function readRowAttribution(body: unknown): ModRowAttribution | undefined {
  return RowAttributionSchema.safeParse(body).data
}

function createEventStream(limit: number): ModEventStream {
  const buffered: ModEvent[] = []
  let waiting: ((result: IteratorResult<ModEvent>) => void) | undefined
  let ended = false
  const iterator: AsyncIterableIterator<ModEvent> = {
    [Symbol.asyncIterator]() {
      return iterator
    },
    next(): Promise<IteratorResult<ModEvent>> {
      const next = buffered.shift()
      if (next !== undefined) return Promise.resolve({ value: next, done: false })
      if (ended) return Promise.resolve({ value: undefined, done: true })
      const { promise, resolve } = Promise.withResolvers<IteratorResult<ModEvent>>()
      waiting = resolve
      return promise
    },
  }
  return {
    iterator,
    push(event: ModEvent): void {
      if (ended) return
      const settle = waiting
      if (settle !== undefined) {
        waiting = undefined
        settle({ value: event, done: false })
        return
      }
      buffered.push(event)
      if (buffered.length > limit) buffered.splice(0, buffered.length - limit)
    },
    unread: () => buffered,
    end(): void {
      if (ended) return
      ended = true
      const settle = waiting
      if (settle !== undefined) {
        waiting = undefined
        settle({ value: undefined, done: true })
      }
    },
  }
}

async function exists(path: string): Promise<boolean> {
  try {
    await stat(path)
    return true
  } catch {
    return false
  }
}

async function privateDirectory(path: string): Promise<void> {
  await mkdir(path, { recursive: true, mode: 0o700 })
  const directory = await lstat(path)
  if (!directory.isDirectory()) {
    throw new Error(`${path} is not a directory of its own, so the socket has no private home`)
  }
  const user = process.getuid?.()
  if (user !== undefined && directory.uid !== user) {
    throw new Error(`${path} belongs to uid ${directory.uid}, not to this user (uid ${user})`)
  }
  if ((directory.mode & 0o077) !== 0) {
    throw new Error(
      `${path} is mode ${(directory.mode & 0o777).toString(8)}, which lets another user into this session's socket; chmod 700 it`,
    )
  }
}

async function bind(server: Server, socketPath: string, wanted: string | undefined): Promise<void> {
  await privateDirectory(dirname(socketPath))
  if (await exists(socketPath)) {
    if (await isInUse(socketPath, wanted)) {
      throw new SocketInUseError(
        `another claude-envoy server already serves this session at ${socketPath}`,
      )
    }
    await unlink(socketPath).catch(() => undefined)
  }
  const { promise, resolve, reject } = Promise.withResolvers<void>()
  server.once("error", reject)
  server.listen(socketPath, () => {
    server.removeListener("error", reject)
    resolve()
  })
  await promise
  await chmod(socketPath, 0o600).catch((error: unknown) => {
    server.close()
    throw error
  })
}

export async function startModLink(options: ModLinkOptions): Promise<StartedModLink> {
  const warn =
    options.warn ??
    ((text: string): void => {
      process.stderr.write(`claude-envoy: ${text}\n`)
    })
  const places = new Map<string, Server>()
  const open = new Set<Server>()
  const bound = Promise.withResolvers<void>()
  let present: { readonly path: string; readonly sessionId: string } | undefined
  let movedAt = 0
  let said: string | undefined
  let looking: Promise<void> = Promise.resolve()
  let nextRead: ReturnType<typeof setTimeout> | undefined

  const stream = createEventStream(MOD_EVENT_BUFFER)
  const queued: ModRequest[] = []
  const pending = new Map<string, PendingRequest>()
  const sessionIdListeners: ((sessionId: string) => void)[] = []
  const connectedListeners: (() => void)[] = []
  const givenUpListeners: (() => void)[] = []
  const holdMs = shorterInterval(options.env, MOD_POLL_HOLD_VARIABLE, MOD_POLL_HOLD_MS, warn)
  const timers = options.timers ?? globalTimers
  const seat = createModSeat(
    () => {
      for (const listener of givenUpListeners) listener()
    },
    (timer) => timers.clearTimeout(timer),
  )
  const refusedMods = new Set<string>()
  const takenBatches = new Map<string, number>()
  let handedOut:
    | { readonly mod: string; readonly poll: number; readonly requests: readonly ModRequest[] }
    | undefined
  let turnEndedAt = Number.NEGATIVE_INFINITY
  let closed = false

  const heard = (): void => {
    const before = seat.isConnected()
    seat.hears()
    if (!before) for (const listener of connectedListeners) listener()
  }

  const reportSessionId = (sessionId: string): void => {
    if (sessionId === seat.holder.session) return
    seat.names(sessionId)
    for (const listener of sessionIdListeners) listener(sessionId)
    void look()
  }

  const givesUpGone = (): void => {
    const gone = seat.holder
    seat.givesUp()
    for (const [id, { call, settle, taker, timer }] of pending) {
      if (taker !== gone) continue
      pending.delete(id)
      timers.clearTimeout(timer)
      settle.reject(new ModRequestGoneError(`the mod that took ${call} is gone`))
    }
  }

  const takeQueued = (): readonly ModRequest[] => {
    const olderEnds = stream.unread().filter(({ kind }) => kind === "session-end").length
    for (const { id } of queued) {
      const request = pending.get(id)
      if (request === undefined) continue
      request.taker = seat.holder
      request.options.takenBy?.(seat.holder)
      request.options.taken?.(olderEnds)
    }
    return queued.splice(0, queued.length)
  }

  const wake = (): void => {
    const { apartSince, polls } = seat.holder
    const [poll] = polls
    if (poll === undefined || queued.length === 0 || apartSince !== undefined) return
    polls.delete(poll)
    timers.clearTimeout(poll.timer)
    poll.answer(takeQueued())
  }

  const turnEnded = (): void => {
    turnEndedAt = Date.now()
    seat.answersPolls()
  }

  const namedSession = async (): Promise<string | undefined> =>
    options.handoffFile === undefined
      ? undefined
      : await readSessionHandoff(options.handoffFile).catch(() => undefined)

  const say = (text: string): void => {
    if (text === said) return
    said = text
    warn(text)
  }

  const end = (server: Server): Promise<void> => {
    const { promise, resolve } = Promise.withResolvers<void>()
    server.close(() => {
      open.delete(server)
      resolve()
    })
    return promise
  }

  const leaveOthers = (): void => {
    for (const [path, server] of places) {
      if (path === present?.path) continue
      places.delete(path)
      void end(server)
    }
  }

  const take = async (sessionId: string): Promise<void> => {
    const resolved = resolveModSocketPath(sessionId, options.env)
    const { path } = resolved
    const without =
      present === undefined
        ? "no link to this session's Claude Code mod; the session runs on without one"
        : `the link to Claude Code stays at ${present.path}, the socket of an earlier session`
    if (path === undefined) {
      say(`${without} — no socket path for this session: ${resolved.refusal}`)
      return
    }
    if (path === present?.path) return
    if (!places.has(path)) {
      const server = serverAt(path)
      try {
        await bind(server, path, present === undefined ? sessionId : undefined)
      } catch (error) {
        if (error instanceof SocketInUseError) seat.shares()
        say(`${without}, and tries again every ${holdMs / 1_000} s — ${messageFor(error)}`)
        return
      }
      open.add(server)
      places.set(path, server)
    }
    if (present === undefined && resolved.passedOver.length > 0) {
      const passed = resolved.passedOver.map((each) => `${each} (${Buffer.byteLength(each)} bytes)`)
      warn(
        `this session's mod socket is ${path}, since ${passed.join(" and ")} would pass the ${MOD_SOCKET_PATH_MAX_BYTES} bytes Claude Code takes`,
      )
    }
    said = undefined
    present = { path, sessionId }
    movedAt = Date.now()
    bound.resolve()
    seat.answersPolls()
    if (seat.holder.name === undefined) leaveOthers()
  }

  const inTurn = (step: () => Promise<void>): Promise<void> => {
    looking = looking.then(step).catch((error: unknown) => {
      say(
        `the link to Claude Code could not look for its session, and tries again every ${holdMs / 1_000} s — ${messageFor(error)}`,
      )
    })
    return looking
  }

  const isHeldBack = (): boolean => queued.length > 0 && seat.holder.apartSince !== undefined

  const readsSoon = (): void => {
    if (nextRead !== undefined || !isHeldBack()) return
    nextRead = timers.setTimeout(() => {
      void inTurn(async () => {
        nextRead = undefined
        if (!isHeldBack()) return
        seat.serves(await namedSession())
        wake()
        readsSoon()
      })
    }, MOD_APART_READ_MS)
    nextRead.unref()
  }

  const follow = async (wanted?: string): Promise<void> => {
    const session = await namedSession()
    seat.serves(session)
    if (closed) return
    if (Date.now() - movedAt >= MOD_AWAY_MS) leaveOthers()
    const mayMove = seat.holder.name === undefined || wanted === present?.sessionId
    if (present === undefined) await take(session ?? options.sessionId)
    else if (mayMove && session !== undefined) await take(session)
    wake()
    readsSoon()
  }

  const look = (wanted?: string): Promise<void> => inTurn(() => follow(wanted))

  const refuses = (mod: string, post: ModPost, path: string): number | undefined => {
    const admission = seat.admits(mod, post)
    if (admission === "admitted") return undefined
    if (admission === "unnamed") return MOD_STATUS_UNNAMED
    if (admission === "dismissed") {
      leaveOthers()
      return MOD_STATUS_TAKEN
    }
    if (!refusedMods.has(mod)) {
      refusedMods.add(mod)
      warn(
        `a second Claude Code mod (${mod}) posted to a link mod ${seat.holder.name} holds, so two processes booted on one session id; it is refused (${path})`,
      )
    }
    return MOD_STATUS_TAKEN
  }

  const answerJson = (response: ServerResponse, status: number, body: unknown): void => {
    const text = JSON.stringify(body)
    response.writeHead(status, {
      "content-type": "application/json",
      "content-length": Buffer.byteLength(text),
      connection: "close",
    })
    response.end(text)
  }

  const readBody = (incoming: IncomingMessage): Promise<string> => {
    const { promise, resolve, reject } = Promise.withResolvers<string>()
    let body = ""
    incoming.setEncoding("utf8")
    incoming.on("data", (chunk: string) => {
      body += chunk
    })
    incoming.on("end", () => resolve(body))
    incoming.on("error", reject)
    return promise
  }

  const serve = async (
    path: string,
    incoming: IncomingMessage,
    response: ServerResponse,
  ): Promise<void> => {
    const route = (incoming.url ?? "").split("?")[0]
    if (closed) {
      answerJson(response, 503, CLOSED)
      return
    }
    if (route === MOD_ROUTE_HEALTH && incoming.method === "GET") {
      const sessionId = await namedSession()
      answerJson(response, 200, { link: MOD_HEALTH_MARKER, sessionId } satisfies ModHealthBody)
      return
    }
    if (
      incoming.method !== "POST" ||
      (route !== MOD_ROUTE_EVENTS &&
        route !== MOD_ROUTE_RESULTS &&
        route !== MOD_ROUTE_REQUESTS &&
        route !== MOD_ROUTE_ROW_ATTRIBUTION &&
        route !== MOD_ROUTE_LEAVE)
    ) {
      answerJson(response, 404, { error: `no route ${incoming.method ?? ""} ${route ?? ""}` })
      return
    }
    const named = incoming.headers[MOD_INSTANCE_HEADER]
    const mod = typeof named === "string" ? named : undefined
    const [text] = await Promise.all([
      readBody(incoming),
      route === MOD_ROUTE_REQUESTS ? look() : undefined,
    ])
    if (closed) {
      answerJson(response, 503, CLOSED)
      return
    }
    if (route === MOD_ROUTE_REQUESTS && response.destroyed) return
    let body: unknown
    try {
      body = text.length === 0 ? {} : JSON.parse(text)
    } catch {
      answerJson(response, 400, { error: "the body is not JSON" })
      return
    }
    if (route === MOD_ROUTE_LEAVE) {
      seat.shares()
      void look(readLeave(body))
      answerJson(response, 200, { ok: true } satisfies ModAckBody)
      return
    }
    const events = route === MOD_ROUTE_EVENTS ? readEvents(body) : undefined
    const number = Number(incoming.headers[MOD_NUMBER_HEADER])
    if (mod !== undefined && events !== undefined && number <= (takenBatches.get(mod) ?? 0)) {
      answerJson(response, 200, { ok: true } satisfies ModAckBody)
      return
    }
    const isFree = route === MOD_ROUTE_ROW_ATTRIBUTION && seat.holder.name === undefined
    if (mod !== undefined && route !== MOD_ROUTE_RESULTS && !isFree) {
      const namesSession = events?.some(({ kind }) => kind === "hello" || kind === "session-id")
      const post = { isPoll: route === MOD_ROUTE_REQUESTS, namesSession: namesSession === true }
      const status = refuses(mod, post, path)
      if (status !== undefined) {
        answerJson(response, status, { error: "this link does not serve this mod" })
        return
      }
    }
    if (route === MOD_ROUTE_ROW_ATTRIBUTION) {
      if (!isFree || mod === undefined) heard()
      const row = readRowAttribution(body)
      if (row === undefined) {
        answerJson(response, 400, { error: "the body names no row" })
        return
      }
      const answer = (await options.attribute?.(row)) ?? { saved: false }
      answerJson(response, 200, answer satisfies ModRowAttributionAnswer)
      return
    }
    if (route === MOD_ROUTE_EVENTS) {
      heard()
      if (events === undefined) {
        answerJson(response, 400, { error: "the body carries no events" })
        return
      }
      if (mod !== undefined && Number.isSafeInteger(number)) takenBatches.set(mod, number)
      for (const event of events) {
        if (event.kind === "session-id" && event.sessionId === seat.holder.session) continue
        if (event.kind === "hello" || event.kind === "session-id") reportSessionId(event.sessionId)
        if (event.kind === "turn-complete") turnEnded()
        stream.push(event)
      }
      answerJson(response, 200, { ok: true } satisfies ModAckBody)
      return
    }
    if (route === MOD_ROUTE_RESULTS) {
      const results = readResults(body)
      if (results === undefined) {
        answerJson(response, 400, { error: "the body carries no results" })
        return
      }
      for (const result of results) {
        const waiting = pending.get(result.id)
        if (waiting === undefined) continue
        pending.delete(result.id)
        timers.clearTimeout(waiting.timer)
        if (result.ok) waiting.settle.resolve(result.value)
        else waiting.settle.reject(new Error(`the mod could not ${waiting.call}: ${result.error}`))
      }
      answerJson(response, 200, { ok: true } satisfies ModAckBody)
      return
    }
    heard()
    seat.answersPolls()
    const again = (): readonly ModRequest[] =>
      handedOut?.mod === mod && handedOut?.poll === number
        ? handedOut.requests.filter(({ id }) => pending.has(id))
        : []
    const answer = (taken: readonly ModRequest[]): void => {
      const requests = [...again(), ...taken]
      if (mod !== undefined) handedOut = { mod, poll: number, requests }
      answerJson(response, 200, {
        requests,
        ...(present === undefined || path === present.path ? {} : { socketPath: present.path }),
      } satisfies ModRequestsBody)
    }
    if (path !== present?.path) {
      answer([])
      return
    }
    leaveOthers()
    const { apartSince, polls } = seat.holder
    if (queued.length > 0 && apartSince === undefined) {
      answer(takeQueued())
      return
    }
    if (again().length > 0) {
      answer([])
      return
    }
    const afterTurn = Date.now() - turnEndedAt < TURN_END_MS
    const poll: HeldPoll = {
      answer,
      timer: timers.setTimeout(
        () => {
          polls.delete(poll)
          answer([])
        },
        afterTurn ? Math.min(holdMs, TURN_END_HOLD_MS) : holdMs,
      ),
    }
    poll.timer.unref()
    polls.add(poll)
    readsSoon()
    response.on("close", () => {
      if (polls.delete(poll)) timers.clearTimeout(poll.timer)
    })
  }

  const serverAt = (path: string): Server =>
    createServer((incoming, response) => {
      void serve(path, incoming, response).catch(() => {
        if (response.headersSent) response.end()
        else answerJson(response, 500, { error: "the mod link failed" })
      })
    })
  const timer = timers.setInterval(() => {
    if (seat.missedTwoLooks()) givesUpGone()
    void look()
  }, holdMs)
  timer.unref()

  const close = async (): Promise<void> => {
    if (closed) return
    closed = true
    timers.clearInterval(timer)
    timers.clearTimeout(nextRead)
    for (const request of queued) {
      const waiting = pending.get(request.id)
      if (waiting === undefined) continue
      timers.clearTimeout(waiting.timer)
      waiting.settle.reject(
        new ModRequestNotSentError("the mod link closed before the request was sent"),
      )
      pending.delete(request.id)
    }
    for (const waiting of pending.values()) {
      timers.clearTimeout(waiting.timer)
      waiting.settle.reject(
        new ModRequestUnansweredError("the mod link closed before the mod answered"),
      )
    }
    pending.clear()
    queued.length = 0
    seat.answersPolls()
    stream.end()
    await looking
    await Promise.all(
      [...open].map((server) => {
        const ended = end(server)
        server.closeAllConnections()
        return ended
      }),
    )
  }

  looking = take(options.sessionId)
  await looking
  return {
    bound: bound.promise,
    get socketPath() {
      return present?.path ?? ""
    },
    events: stream.iterator,
    request<N extends ModCallName>(
      call: N,
      args: ModCallArguments[N],
      requestOptions: ModRequestOptions = {},
    ): Promise<ModCallResults[N]> {
      if (closed) return Promise.reject(new ModRequestNotSentError("the mod link is closed"))
      if (present === undefined) {
        return Promise.reject(new ModRequestNotSentError("this session has no link to Claude Code"))
      }
      const { timeoutMs = MOD_REQUEST_TIMEOUT_MS } = requestOptions
      const id = randomUUID()
      const settle = Promise.withResolvers<ModResultValue>()
      const request = { id, call, args } as ModRequest
      const reachesLimit = async (): Promise<void> => {
        const waiting = queued.indexOf(request)
        if (waiting !== -1) {
          queued.splice(waiting, 1)
          pending.delete(id)
          settle.reject(
            new ModRequestNotSentError(
              `the mod request ${call} was not sent before its ${timeoutMs} ms timeout`,
            ),
          )
          return
        }
        if ((await requestOptions.isStillAtWork?.()) === true || !pending.delete(id)) return
        settle.reject(
          new ModRequestLateError(`the mod did not answer ${call} within ${timeoutMs} ms`),
        )
      }
      const timer = timers.setTimeout(() => void reachesLimit(), timeoutMs)
      timer.unref()
      pending.set(id, { call, settle, options: requestOptions, timer })
      queued.push(request)
      void look()
      return settle.promise as Promise<ModCallResults[N]>
    },
    sessionId: () => seat.holder.session,
    onSessionId(listener: (sessionId: string) => void): void {
      sessionIdListeners.push(listener)
    },
    connected: () => !closed && seat.isConnected(),
    onConnected(listener: () => void): void {
      connectedListeners.push(listener)
    },
    onGivenUp(listener: () => void): void {
      givenUpListeners.push(listener)
    },
    close,
  }
}

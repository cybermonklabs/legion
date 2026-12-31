import { randomUUID } from "node:crypto"
import { rmSync } from "node:fs"
import { chmod, lstat, mkdir, stat, unlink } from "node:fs/promises"
import {
  createServer,
  type IncomingMessage,
  type Server,
  type ServerResponse,
} from "node:http"
import { connect } from "node:net"
import { dirname } from "node:path"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { z } from "zod"
import {
  MOD_APPEND_DOORS,
  MOD_HEALTH_MARKER,
  MOD_INSTANCE_HEADER,
  MOD_POLL_HOLD_MS,
  MOD_ROUTE_EVENTS,
  MOD_ROUTE_HEALTH,
  MOD_ROUTE_REQUESTS,
  MOD_ROUTE_RESULTS,
  MOD_ROUTE_ROW_ATTRIBUTION,
  MOD_SOCKET_PATH_MAX_BYTES,
  MOD_STATUS_TAKEN,
  type ModAckBody,
  type ModCallArguments,
  type ModCallName,
  type ModCallResults,
  type ModEvent,
  type ModHealthBody,
  type ModRequest,
  type ModRequestsBody,
  type ModResult,
  type ModResultValue,
  type ModRowAttribution,
  type ModRowAttributionAnswer,
  resolveModSocketPath,
} from "../hooks/mod-protocol"
import { readSessionHandoff } from "./session-identity"
import { shorterInterval } from "./shorter-interval"

const takesOut = (name: string): boolean => process.env["LEGION_CONTROL"] === name

const MOD_REQUEST_TIMEOUT_MS = 30_000

const MOD_AWAY_MS = MOD_POLL_HOLD_MS * 2

const TURN_END_MS = 1_000
const TURN_END_HOLD_MS = 50

const MOD_EVENT_BUFFER = 4_096

const CLOSED = { error: "the mod link is closed" } as const

export const MOD_POLL_HOLD_VARIABLE = "CLAUDE_ENVOY_MOD_POLL_HOLD_MS"

export class ModRequestUnansweredError extends Error {
  override readonly name = "ModRequestUnansweredError"
}

export class ModRequestLateError extends ModRequestUnansweredError {}

export class ModRequestNotSentError extends Error {
  override readonly name = "ModRequestNotSentError"
}

interface ModRequestOptions {
  readonly timeoutMs?: number
  readonly taken?: (olderEnds: number) => void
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
}

export interface ModLinkOptions {
  readonly sessionId: string
  readonly env: Readonly<Record<string, string | undefined>>
  readonly handoffFile?: string
  readonly warn?: (text: string) => void
  readonly attribute?: (row: ModRowAttribution) => Promise<ModRowAttributionAnswer>
}

interface HeldPoll {
  readonly answer: (requests: readonly ModRequest[]) => void
  readonly timer: ReturnType<typeof setTimeout>
}

interface PendingRequest {
  readonly call: ModCallName
  readonly settle: PromiseWithResolvers<ModResultValue>
  readonly taken: ModRequestOptions["taken"]
  readonly timer: ReturnType<typeof setTimeout>
}

interface ModEventStream {
  readonly iterator: AsyncIterableIterator<ModEvent>
  readonly push: (event: ModEvent) => void
  readonly unread: () => readonly ModEvent[]
  readonly end: () => void
}

function isInUse(socketPath: string): Promise<boolean> {
  const { promise, resolve } = Promise.withResolvers<boolean>()
  const probe = connect(socketPath)
  probe.on("connect", () => resolve(!takesOut("held-is-free")))
  probe.on("error", (error) =>
    resolve(!hasErrnoCode(error, "ECONNREFUSED") && !hasErrnoCode(error, "ENOENT")),
  )
  return promise.finally(() => probe.destroy())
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

async function bind(server: Server, socketPath: string): Promise<void> {
  await privateDirectory(dirname(socketPath))
  if (await exists(socketPath)) {
    if (await isInUse(socketPath)) {
      throw new Error(`another claude-envoy server already serves this session at ${socketPath}`)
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
  let present: string | undefined
  let movedAt = 0
  let session: string | undefined
  let apartSince: number | undefined
  let said: string | undefined
  let looking: Promise<void> = Promise.resolve()

  const stream = createEventStream(MOD_EVENT_BUFFER)
  const queued: ModRequest[] = []
  const held = new Set<HeldPoll>()
  const pending = new Map<string, PendingRequest>()
  const sessionIdListeners: ((sessionId: string) => void)[] = []
  const connectedListeners: (() => void)[] = []
  const holdMs = shorterInterval(options.env, MOD_POLL_HOLD_VARIABLE, MOD_POLL_HOLD_MS, warn)
  let instance: string | undefined
  const refusedMods = new Set<string>()
  let reportedSessionId: string | undefined
  let lastPollAt = 0
  let lastAnswerAt = 0
  let turnEndedAt = Number.NEGATIVE_INFINITY
  let closed = false

  const isConnected = (): boolean =>
    !closed && (held.size > 0 || Date.now() - lastPollAt < MOD_AWAY_MS)

  const isGone = (): boolean => !isConnected() && Date.now() - lastAnswerAt >= MOD_AWAY_MS

  const heard = (): void => {
    const before = isConnected()
    lastPollAt = Date.now()
    if (!before) for (const listener of connectedListeners) listener()
  }

  const compare = (): void => {
    const isRead = session !== undefined || takesOut("unread-apart")
    const isApart =
      isRead &&
      reportedSessionId !== undefined &&
      reportedSessionId !== session &&
      !takesOut("compares-nothing")
    apartSince = isApart ? (apartSince ?? Date.now()) : undefined
  }

  const reportSessionId = (sessionId: string): void => {
    if (sessionId === reportedSessionId) return
    reportedSessionId = sessionId
    compare()
    for (const listener of sessionIdListeners) listener(sessionId)
    void look()
  }

  const takeQueued = (): readonly ModRequest[] => {
    const olderEnds = stream.unread().filter(({ kind }) => kind === "session-end").length
    for (const { id } of queued) pending.get(id)?.taken?.(olderEnds)
    return queued.splice(0, queued.length)
  }

  const wake = (): void => {
    const [poll] = held
    if (poll === undefined || queued.length === 0 || apartSince !== undefined) return
    held.delete(poll)
    clearTimeout(poll.timer)
    poll.answer(takeQueued())
  }

  const answerHeld = (): void => {
    for (const poll of held) {
      clearTimeout(poll.timer)
      poll.answer([])
    }
    held.clear()
  }

  const turnEnded = (): void => {
    turnEndedAt = Date.now()
    answerHeld()
  }

  const namedSession = async (): Promise<string | undefined> =>
    options.handoffFile === undefined
      ? undefined
      : await readSessionHandoff(options.handoffFile).catch(() => undefined)

  const say = (text: string): void => {
    if (text === said && !takesOut("said-each-try")) return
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
      if (path === present || takesOut("older-kept")) continue
      places.delete(path)
      const ended = end(server)
      if (takesOut("cuts-running")) server.closeAllConnections()
      if (takesOut("deletes-late")) void ended.then(() => rmSync(path, { force: true }))
    }
  }

  const take = async (sessionId: string): Promise<void> => {
    const resolved = resolveModSocketPath(sessionId, options.env)
    const { path } = resolved
    const without =
      present === undefined
        ? "no link to this session's Claude Code mod; the session runs on without one"
        : `the link to Claude Code stays at ${present}, the socket of an earlier session`
    if (path === undefined) {
      say(`${without} — no socket path for this session: ${resolved.refusal}`)
      return
    }
    if (path === present) return
    if (!places.has(path)) {
      const server = serverAt(path)
      try {
        await bind(server, path)
      } catch (error) {
        say(`${without}, and tries again every ${holdMs / 1_000} s — ${messageFor(error)}`)
        if (takesOut("given-up-unfound")) {
          for (const [each, left] of places) {
            places.delete(each)
            void end(left)
          }
        }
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
    present = path
    movedAt = Date.now()
    if (takesOut("left-at-once")) leaveOthers()
    bound.resolve()
    answerHeld()
  }

  const follow = async (): Promise<void> => {
    session = await namedSession()
    compare()
    if (closed) return
    if (Date.now() - movedAt >= MOD_AWAY_MS && !takesOut("gone-kept")) leaveOthers()
    if (session !== undefined || present === undefined) await take(session ?? options.sessionId)
    wake()
  }

  const look = (): Promise<void> => {
    looking = looking.then(follow)
    return looking
  }

  const admits = (mod: string, route: string): boolean => {
    const isHolder = mod === instance
    const isApart =
      apartSince !== undefined &&
      Date.now() - apartSince >= MOD_AWAY_MS &&
      !takesOut("never-dismissed")
    const isOver = isHolder
      ? isApart && route === MOD_ROUTE_REQUESTS
      : instance !== undefined && (isApart || (isGone() && !takesOut("holder-kept")))
    if (isOver) {
      if (!takesOut("poll-kept")) answerHeld()
      instance = undefined
      reportedSessionId = undefined
      lastPollAt = 0
      lastAnswerAt = 0
      compare()
      leaveOthers()
      if (isHolder) return false
    }
    instance ??= mod
    return instance === mod
  }

  const answerJson = (response: ServerResponse, status: number, body: unknown): void => {
    const text = JSON.stringify(body)
    response.writeHead(status, {
      "content-type": "application/json",
      "content-length": Buffer.byteLength(text),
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
    if (closed && !takesOut("served-closed")) {
      answerJson(response, 503, CLOSED)
      return
    }
    if (route === MOD_ROUTE_HEALTH && incoming.method === "GET") {
      const sessionId = await namedSession()
      if (takesOut("health-moves")) await look()
      answerJson(response, 200, { link: MOD_HEALTH_MARKER, sessionId } satisfies ModHealthBody)
      return
    }
    if (
      incoming.method !== "POST" ||
      (route !== MOD_ROUTE_EVENTS &&
        route !== MOD_ROUTE_RESULTS &&
        route !== MOD_ROUTE_REQUESTS &&
        route !== MOD_ROUTE_ROW_ATTRIBUTION)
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
    if (closed && !takesOut("served-closed")) {
      answerJson(response, 503, CLOSED)
      return
    }
    const isJudged = route !== MOD_ROUTE_RESULTS || takesOut("results-refused")
    if (mod !== undefined && isJudged && !admits(mod, route)) {
      if (instance !== undefined && !refusedMods.has(mod)) {
        refusedMods.add(mod)
        warn(
          `a second Claude Code mod (${mod}) posted to a link mod ${instance} holds, so two processes booted on one session id; it is refused (${path})`,
        )
      }
      const holder = instance === undefined ? "a mod in another session" : `mod ${instance}`
      answerJson(response, MOD_STATUS_TAKEN, { error: `this session's link belongs to ${holder}` })
      return
    }
    let body: unknown
    try {
      body = text.length === 0 ? {} : JSON.parse(text)
    } catch {
      answerJson(response, 400, { error: "the body is not JSON" })
      return
    }
    if (route === MOD_ROUTE_ROW_ATTRIBUTION) {
      heard()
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
      const events = readEvents(body)
      if (events === undefined) {
        answerJson(response, 400, { error: "the body carries no events" })
        return
      }
      for (const event of events) {
        if (event.kind === "session-id" && event.sessionId === reportedSessionId) continue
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
        clearTimeout(waiting.timer)
        if (result.ok) waiting.settle.resolve(result.value)
        else waiting.settle.reject(new Error(`the mod could not ${waiting.call}: ${result.error}`))
      }
      answerJson(response, 200, { ok: true } satisfies ModAckBody)
      return
    }
    heard()
    const answer = (requests: readonly ModRequest[]): void =>
      answerJson(response, 200, {
        requests,
        ...(path === present || present === undefined ? {} : { socketPath: present }),
      } satisfies ModRequestsBody)
    if (path !== present) {
      answer(takesOut("compares-nothing") ? takeQueued() : [])
      return
    }
    leaveOthers()
    if (queued.length > 0 && apartSince === undefined) {
      answer(takeQueued())
      return
    }
    const afterTurn = Date.now() - turnEndedAt < TURN_END_MS
    const poll: HeldPoll = {
      answer: (requests) => {
        lastAnswerAt = Date.now()
        answer(requests)
      },
      timer: setTimeout(
        () => {
          held.delete(poll)
          poll.answer([])
        },
        afterTurn ? Math.min(holdMs, TURN_END_HOLD_MS) : holdMs,
      ),
    }
    poll.timer.unref()
    held.add(poll)
    incoming.on("close", () => {
      if (held.delete(poll)) clearTimeout(poll.timer)
    })
  }

  const serverAt = (path: string): Server =>
    createServer((incoming, response) => {
      void serve(path, incoming, response).catch(() => {
        if (response.headersSent) response.end()
        else answerJson(response, 500, { error: "the mod link failed" })
      })
    })
  const timer = setInterval(() => {
    if (!takesOut("tries-once")) void look()
  }, holdMs)
  timer.unref()

  const close = async (): Promise<void> => {
    if (closed) return
    closed = true
    clearInterval(timer)
    for (const request of queued) {
      const waiting = pending.get(request.id)
      if (waiting === undefined) continue
      clearTimeout(waiting.timer)
      waiting.settle.reject(
        new ModRequestNotSentError("the mod link closed before the request was sent"),
      )
      pending.delete(request.id)
    }
    for (const waiting of pending.values()) {
      clearTimeout(waiting.timer)
      waiting.settle.reject(
        new ModRequestUnansweredError("the mod link closed before the mod answered"),
      )
    }
    pending.clear()
    queued.length = 0
    answerHeld()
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
      return present ?? ""
    },
    events: stream.iterator,
    request<N extends ModCallName>(
      call: N,
      args: ModCallArguments[N],
      requestOptions?: ModRequestOptions,
    ): Promise<ModCallResults[N]> {
      if (closed) return Promise.reject(new ModRequestNotSentError("the mod link is closed"))
      if (present === undefined) {
        return Promise.reject(new ModRequestNotSentError("this session has no link to Claude Code"))
      }
      const timeoutMs = requestOptions?.timeoutMs ?? MOD_REQUEST_TIMEOUT_MS
      const id = randomUUID()
      const settle = Promise.withResolvers<ModResultValue>()
      const request = { id, call, args } as ModRequest
      const timer = setTimeout(() => {
        pending.delete(id)
        const waiting = queued.indexOf(request)
        if (waiting !== -1) queued.splice(waiting, 1)
        settle.reject(
          waiting !== -1
            ? new ModRequestNotSentError(
                `the mod request ${call} was not sent before its ${timeoutMs} ms timeout`,
              )
            : new ModRequestLateError(`the mod did not answer ${call} within ${timeoutMs} ms`),
        )
      }, timeoutMs)
      timer.unref()
      pending.set(id, { call, settle, taken: requestOptions?.taken, timer })
      queued.push(request)
      void look()
      return settle.promise as Promise<ModCallResults[N]>
    },
    sessionId: () => reportedSessionId,
    onSessionId(listener: (sessionId: string) => void): void {
      sessionIdListeners.push(listener)
    },
    connected: isConnected,
    onConnected(listener: () => void): void {
      connectedListeners.push(listener)
    },
    close,
  }
}

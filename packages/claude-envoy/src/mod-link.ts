import { randomUUID } from "node:crypto"
import { rmSync } from "node:fs"
import { chmod, lstat, mkdir, stat, unlink } from "node:fs/promises"
import {
  createServer,
  request as httpRequest,
  type IncomingMessage,
  type Server,
  type ServerResponse,
} from "node:http"
import { dirname } from "node:path"
import { messageFor } from "@legion/envoy-client/errors"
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
  MOD_URL_BASE,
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

const MOD_PROBE_TIMEOUT_MS = 1_000

const TURN_END_MS = 1_000
const TURN_END_HOLD_MS = 50

const MOD_EVENT_BUFFER = 4_096

const MOD_HOST = new URL(MOD_URL_BASE).host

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

function probeHealth(socketPath: string, timeoutMs: number): Promise<boolean> {
  const { promise, resolve } = Promise.withResolvers<boolean>()
  const probe = httpRequest(
    {
      socketPath,
      path: MOD_ROUTE_HEALTH,
      method: "GET",
      headers: { host: MOD_HOST },
    },
    (response: IncomingMessage) => {
      let body = ""
      response.setEncoding("utf8")
      response.on("data", (chunk: string) => {
        body += chunk
      })
      response.on("end", () => {
        if (response.statusCode !== 200) {
          resolve(false)
          return
        }
        let parsed: unknown
        try {
          parsed = JSON.parse(body)
        } catch {
          resolve(false)
          return
        }
        if (typeof parsed !== "object" || parsed === null || !("link" in parsed)) {
          resolve(false)
          return
        }
        resolve(parsed.link === MOD_HEALTH_MARKER)
      })
    },
  )
  probe.on("error", () => resolve(false))
  const limit = setTimeout(() => {
    probe.destroy()
    resolve(false)
  }, timeoutMs)
  probe.end()
  return promise.finally(() => clearTimeout(limit))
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
    if (await probeHealth(socketPath, MOD_PROBE_TIMEOUT_MS)) {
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
  await chmod(socketPath, 0o600)
}

async function unbind(server: Server, socketPath: string): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>()
  rmSync(socketPath, { force: true })
  server.closeAllConnections()
  server.close(() => resolve())
  await promise
}

export async function startModLink(options: ModLinkOptions): Promise<ModLink> {
  const warn =
    options.warn ??
    ((text: string): void => {
      process.stderr.write(`claude-envoy: ${text}\n`)
    })
  const resolved = resolveModSocketPath(options.sessionId, options.env)
  if (resolved.path === undefined) {
    throw new Error(`no socket path for this session: ${resolved.refusal}`)
  }
  const places = new Map<string, Server>()
  let present = resolved.path
  let told = present
  let refused: { readonly path: string; readonly retryAt: number } | undefined
  let following: Promise<void> | undefined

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
  let turnEndedAt = Number.NEGATIVE_INFINITY
  let closed = false

  const isConnected = (): boolean =>
    !closed && (held.size > 0 || Date.now() - lastPollAt < MOD_POLL_HOLD_MS * 2)

  const heard = (): void => {
    const before = isConnected()
    lastPollAt = Date.now()
    if (!before) for (const listener of connectedListeners) listener()
  }

  const reportSessionId = (sessionId: string): void => {
    if (sessionId === reportedSessionId) return
    reportedSessionId = sessionId
    for (const listener of sessionIdListeners) listener(sessionId)
    follow()
  }

  const takeQueued = (): readonly ModRequest[] => {
    const olderEnds = stream.unread().filter(({ kind }) => kind === "session-end").length
    for (const { id } of queued) pending.get(id)?.taken?.(olderEnds)
    return queued.splice(0, queued.length)
  }

  const wake = (): void => {
    const [poll] = held
    if (poll === undefined || queued.length === 0) return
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

  const presentSession = async (): Promise<string | undefined> =>
    options.handoffFile === undefined
      ? undefined
      : await readSessionHandoff(options.handoffFile).catch(() => undefined)

  const leaveOthers = (): void => {
    for (const [path, server] of places) {
      if (path === present || takesOut("older-kept")) continue
      places.delete(path)
      void unbind(server, path).catch(() => undefined)
    }
  }

  const move = async (): Promise<void> => {
    const sessionId = await presentSession()
    if (sessionId === undefined || closed) return
    const { path } = resolveModSocketPath(sessionId, options.env)
    if (path === undefined || (path === present && places.size === 1)) return
    if (!places.has(path)) {
      if (refused?.path === path && Date.now() < refused.retryAt) return
      const server = serverAt(path)
      try {
        await bind(server, path)
      } catch (error) {
        if (refused?.path !== path || takesOut("told-each-try")) {
          warn(
            `the link to Claude Code stays at ${present}, the socket of an earlier session — ${messageFor(error)}`,
          )
        }
        refused = { path, retryAt: Date.now() + MOD_POLL_HOLD_MS }
        if (takesOut("given-up-unfound")) {
          for (const [each, left] of places) {
            places.delete(each)
            void unbind(left, each).catch(() => undefined)
          }
        }
        return
      }
      places.set(path, server)
    }
    refused = undefined
    present = path
    if ((!isConnected() && !takesOut("gone-kept")) || takesOut("left-at-once")) leaveOthers()
    else if (held.size > 0 && told !== path) {
      told = path
      answerHeld()
    }
  }

  const follow = (): void => {
    following ??= move().finally(() => {
      following = undefined
    })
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
    if (route === MOD_ROUTE_HEALTH && incoming.method === "GET") {
      const sessionId = await presentSession()
      answerJson(response, 200, { link: MOD_HEALTH_MARKER, sessionId } satisfies ModHealthBody)
      follow()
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
    if (mod !== undefined) {
      instance ??= mod
      if (instance !== mod) {
        if (!refusedMods.has(mod)) {
          refusedMods.add(mod)
          warn(
            `a second Claude Code mod (${mod}) posted to a link mod ${instance} holds, so two processes booted on one session id; it is refused (${path})`,
          )
        }
        answerJson(response, MOD_STATUS_TAKEN, {
          error: `this session's link belongs to mod ${instance}`,
        })
        return
      }
    }
    const text = await readBody(incoming)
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
    follow()
    if (path === present) leaveOthers()
    const answer = (requests: readonly ModRequest[]): void =>
      answerJson(response, 200, {
        requests,
        ...(path === present ? {} : { socketPath: present }),
      } satisfies ModRequestsBody)
    const isTelling = path !== present && told !== present
    if (isTelling) told = present
    if (queued.length > 0 || closed || isTelling) {
      answer(takeQueued())
      return
    }
    const afterTurn = Date.now() - turnEndedAt < TURN_END_MS
    const poll: HeldPoll = {
      answer,
      timer: setTimeout(
        () => {
          held.delete(poll)
          answer([])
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
  const first = serverAt(present)
  places.set(present, first)
  await bind(first, present)
  if (resolved.passedOver.length > 0) {
    const passed = resolved.passedOver.map((path) => `${path} (${Buffer.byteLength(path)} bytes)`)
    warn(
      `this session's mod socket is ${present}, since ${passed.join(" and ")} would pass the ${MOD_SOCKET_PATH_MAX_BYTES} bytes Claude Code takes`,
    )
  }

  const close = async (): Promise<void> => {
    if (closed) return
    closed = true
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
    await following
    await Promise.all(
      [...places].map(([path, server]) => unbind(server, path).catch(() => undefined)),
    )
  }

  return {
    get socketPath() {
      return present
    },
    events: stream.iterator,
    request<N extends ModCallName>(
      call: N,
      args: ModCallArguments[N],
      requestOptions?: ModRequestOptions,
    ): Promise<ModCallResults[N]> {
      if (closed) return Promise.reject(new ModRequestNotSentError("the mod link is closed"))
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
      wake()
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

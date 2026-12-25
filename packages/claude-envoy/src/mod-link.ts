import { randomUUID } from "node:crypto"
import { chmod, lstat, mkdir, stat, unlink } from "node:fs/promises"
import {
  createServer,
  request as httpRequest,
  type IncomingMessage,
  type Server,
  type ServerResponse,
} from "node:http"
import { dirname } from "node:path"
import {
  MOD_HEALTH_MARKER,
  MOD_INBOX_HEADER,
  MOD_INBOX_VARIABLE,
  MOD_INSTANCE_HEADER,
  MOD_POLL_HOLD_MS,
  MOD_ROUTE_EVENTS,
  MOD_ROUTE_HEALTH,
  MOD_ROUTE_REQUESTS,
  MOD_ROUTE_RESULTS,
  MOD_SOCKET_PATH_MAX_BYTES,
  MOD_STATUS_TAKEN,
  MOD_URL_BASE,
  type ModAckBody,
  type ModCallArguments,
  type ModCallName,
  type ModCallResults,
  type ModEvent,
  type ModEventPiece,
  type ModHealthBody,
  type ModPostRefusal,
  type ModQueueDrop,
  type ModRecordState,
  type ModRequest,
  type ModRequestsBody,
  type ModResult,
  type ModResultValue,
  type ModWriteClass,
  resolveModSocketPath,
} from "../hooks/mod-protocol"
import { shorterInterval } from "./shorter-interval"

const MOD_REQUEST_TIMEOUT_MS = 30_000

const MOD_PROBE_TIMEOUT_MS = 1_000

const MOD_EVENT_BUFFER = 2_048

const MOD_HOST = new URL(MOD_URL_BASE).host

export const MOD_POLL_HOLD_VARIABLE = "CLAUDE_ENVOY_MOD_POLL_HOLD_MS"

export class ModRequestUnansweredError extends Error {
  override readonly name = "ModRequestUnansweredError"
}

export class ModRequestNotSentError extends Error {
  override readonly name = "ModRequestNotSentError"
}

export class ModRequestFailedError extends Error {
  override readonly name = "ModRequestFailedError"
  readonly wrote: ModWriteClass | undefined

  constructor(message: string, wrote: ModWriteClass | undefined) {
    super(message)
    this.wrote = wrote
  }
}

export function writeClass(answer: object): ModWriteClass {
  return "wrote" in answer && answer.wrote === "nothing" ? "nothing" : "maybe"
}

export function recordState(answer: object): ModRecordState {
  return "record" in answer && answer.record === "saved" ? "saved" : "unsaved"
}

export interface ModLink {
  readonly socketPath: string
  readonly events: AsyncIterableIterator<ModEvent>
  readonly request: <N extends ModCallName>(
    call: N,
    args: ModCallArguments[N],
    options?: { readonly timeoutMs?: number },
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
  readonly warn?: (text: string) => void
}

interface HeldPoll {
  readonly answer: (requests: readonly ModRequest[]) => void
  readonly timer: ReturnType<typeof setTimeout>
}

interface PendingRequest {
  readonly call: ModCallName
  readonly settle: PromiseWithResolvers<ModResultValue>
  readonly timer: ReturnType<typeof setTimeout>
}

interface ModEventStream {
  readonly iterator: AsyncIterableIterator<ModEvent>
  readonly push: (event: ModEvent) => void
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

function isEvent(item: unknown): item is ModEvent {
  return (
    typeof item === "object" && item !== null && "kind" in item && typeof item.kind === "string"
  )
}

function readEvents(body: unknown): readonly ModEvent[] | undefined {
  if (typeof body !== "object" || body === null || !("events" in body)) return undefined
  const events = body.events
  if (!Array.isArray(events)) return undefined
  return events.filter(isEvent)
}

function readPiece(body: unknown): ModEventPiece | undefined {
  if (typeof body !== "object" || body === null || !("piece" in body)) return undefined
  const piece: unknown = body.piece
  if (typeof piece !== "object" || piece === null) return undefined
  const { index, last, text } = piece as Partial<Record<keyof ModEventPiece, unknown>>
  return typeof index === "number" && typeof last === "boolean" && typeof text === "string"
    ? { index, last, text }
    : undefined
}

function eventOf(text: string): ModEvent | undefined {
  try {
    const event: unknown = JSON.parse(text)
    return isEvent(event) ? event : undefined
  } catch {
    return undefined
  }
}

function readRefusal(body: unknown): ModPostRefusal | undefined {
  if (typeof body !== "object" || body === null || !("refused" in body)) return undefined
  const refused: unknown = body.refused
  if (typeof refused !== "object" || refused === null) return undefined
  const { posts, carried, chars, limit, error } = refused as Partial<
    Record<keyof ModPostRefusal, unknown>
  >
  return typeof posts === "number" &&
    typeof carried === "number" &&
    typeof chars === "number" &&
    typeof limit === "number" &&
    typeof error === "string"
    ? { posts, carried, chars, limit, error }
    : undefined
}

function refusalLine({ posts, carried, chars, limit, error }: ModPostRefusal): string {
  const failed =
    posts === 1
      ? `a post of ${chars} characters from this session's mod failed`
      : `${posts} posts from this session's mod failed, the longest of ${chars} characters`
  const over = chars > limit ? `, over Claude Code's limit of ${limit}` : ""
  return `${failed}${over}, so the ${carried} events or answers ${posts === 1 ? "it" : "they"} carried are lost: ${error}`
}

function readDrop(body: unknown): ModQueueDrop | undefined {
  if (typeof body !== "object" || body === null || !("dropped" in body)) return undefined
  const dropped: unknown = body.dropped
  if (typeof dropped !== "object" || dropped === null) return undefined
  const { events, kinds, limit } = dropped as Partial<Record<keyof ModQueueDrop, unknown>>
  if (typeof events !== "number" || typeof limit !== "number") return undefined
  if (typeof kinds !== "object" || kinds === null) return undefined
  const counts: Record<string, number> = {}
  for (const [kind, count] of Object.entries(kinds)) {
    if (typeof count === "number") counts[kind] = count
  }
  return { events, kinds: counts, limit }
}

function dropLine({ events, kinds, limit }: ModQueueDrop): string {
  const byKind = Object.entries(kinds)
    .map(([kind, count]) => `${kind} ${count}`)
    .join(", ")
  return `this session's mod dropped the ${events} oldest events of its queue unposted, past the ${limit} it holds (by kind: ${byKind}), so they are lost`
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
  const socketPath = resolved.path

  const stream = createEventStream(MOD_EVENT_BUFFER)
  const queued: ModRequest[] = []
  const held = new Set<HeldPoll>()
  const pending = new Map<string, PendingRequest>()
  const sessionIdListeners: ((sessionId: string) => void)[] = []
  const connectedListeners: (() => void)[] = []
  const holdMs = shorterInterval(options.env, MOD_POLL_HOLD_VARIABLE, MOD_POLL_HOLD_MS, warn)
  let instance: string | undefined
  const inbox = options.env[MOD_INBOX_VARIABLE] || undefined
  let reportedSessionId: string | undefined
  let lastPollAt = 0
  let closed = false
  let pieces: { readonly next: number; readonly text: string } | undefined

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
  }

  const joinPiece = (piece: ModEventPiece | undefined): ModEvent | undefined => {
    const held = pieces
    pieces = undefined
    if (piece === undefined) return undefined
    const before = piece.index === 0 ? "" : held?.next === piece.index ? held.text : undefined
    if (before === undefined) {
      warn(
        `this session's mod posted piece ${piece.index} of an event with no piece before it, so that event is lost (${socketPath})`,
      )
      return undefined
    }
    if (!piece.last) {
      pieces = { next: piece.index + 1, text: before + piece.text }
      return undefined
    }
    return eventOf(before + piece.text)
  }

  const wake = (): void => {
    const [poll] = held
    if (poll === undefined || queued.length === 0) return
    held.delete(poll)
    clearTimeout(poll.timer)
    poll.answer(queued.splice(0, queued.length))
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

  const serve = async (incoming: IncomingMessage, response: ServerResponse): Promise<void> => {
    const route = (incoming.url ?? "").split("?")[0]
    if (route === MOD_ROUTE_HEALTH && incoming.method === "GET") {
      answerJson(response, 200, { link: MOD_HEALTH_MARKER } satisfies ModHealthBody)
      return
    }
    if (
      incoming.method !== "POST" ||
      (route !== MOD_ROUTE_EVENTS && route !== MOD_ROUTE_RESULTS && route !== MOD_ROUTE_REQUESTS)
    ) {
      answerJson(response, 404, { error: `no route ${incoming.method ?? ""} ${route ?? ""}` })
      return
    }
    const named = incoming.headers[MOD_INSTANCE_HEADER]
    const mod = typeof named === "string" ? named : undefined
    const theirs = incoming.headers[MOD_INBOX_HEADER]
    const theirInbox = typeof theirs === "string" && theirs !== "" ? theirs : undefined
    if (
      mod !== undefined &&
      inbox !== undefined &&
      theirInbox !== undefined &&
      theirInbox !== inbox
    ) {
      warn(
        `a Claude Code mod (${mod}) of another run of the Legion bridge (inbox ${theirInbox}, this server's ${inbox}) posted to this session's link; it is refused and stops (${socketPath})`,
      )
      answerJson(response, MOD_STATUS_TAKEN, {
        error: `this session's link belongs to the Claude Code of inbox ${inbox}`,
      })
      return
    }
    if (mod !== undefined) {
      instance ??= mod
      if (instance !== mod) {
        warn(
          `a second Claude Code mod (${mod}) posted to a link mod ${instance} holds, so two processes booted on one session id; it is refused and stops (${socketPath})`,
        )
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
    if (route === MOD_ROUTE_EVENTS) {
      heard()
      const events = readEvents(body)
      if (events === undefined) {
        answerJson(response, 400, { error: "the body carries no events" })
        return
      }
      const refusal = readRefusal(body)
      if (refusal !== undefined) warn(refusalLine(refusal))
      const drop = readDrop(body)
      if (drop !== undefined) warn(dropLine(drop))
      const joined = joinPiece(readPiece(body))
      for (const event of joined === undefined ? events : [...events, joined]) {
        if (event.kind === "hello" || event.kind === "session-id") reportSessionId(event.sessionId)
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
        if (!result.ok && result.storeRefusal !== undefined) {
          warn(
            `this session's mod wrote nothing for a message, since the plugin's store refused to read the message's write-once record: ${result.storeRefusal}`,
          )
        }
        const waiting = pending.get(result.id)
        if (waiting === undefined) continue
        pending.delete(result.id)
        clearTimeout(waiting.timer)
        if (result.ok) waiting.settle.resolve(result.value)
        else {
          waiting.settle.reject(
            new ModRequestFailedError(
              `the mod could not ${waiting.call}: ${result.error}`,
              result.wrote,
            ),
          )
        }
      }
      answerJson(response, 200, { ok: true } satisfies ModAckBody)
      return
    }
    heard()
    if (queued.length > 0 || closed) {
      answerJson(response, 200, {
        requests: queued.splice(0, queued.length),
      } satisfies ModRequestsBody)
      return
    }
    const poll: HeldPoll = {
      answer: (requests) => answerJson(response, 200, { requests } satisfies ModRequestsBody),
      timer: setTimeout(() => {
        held.delete(poll)
        answerJson(response, 200, { requests: [] } satisfies ModRequestsBody)
      }, holdMs),
    }
    poll.timer.unref()
    held.add(poll)
    incoming.on("close", () => {
      if (held.delete(poll)) clearTimeout(poll.timer)
    })
  }

  const server = createServer((incoming, response) => {
    void serve(incoming, response).catch(() => {
      if (response.headersSent) response.end()
      else answerJson(response, 500, { error: "the mod link failed" })
    })
  })
  await bind(server, socketPath)
  if (resolved.passedOver.length > 0) {
    const passed = resolved.passedOver.map((path) => `${path} (${Buffer.byteLength(path)} bytes)`)
    warn(
      `this session's mod socket is ${socketPath}, since ${passed.join(" and ")} would pass the ${MOD_SOCKET_PATH_MAX_BYTES} bytes Claude Code takes`,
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
    for (const poll of held) {
      clearTimeout(poll.timer)
      poll.answer([])
    }
    held.clear()
    stream.end()
    server.closeAllConnections()
    const { promise, resolve } = Promise.withResolvers<void>()
    server.close(() => resolve())
    await promise
    await unlink(socketPath).catch(() => undefined)
  }

  return {
    socketPath,
    events: stream.iterator,
    request<N extends ModCallName>(
      call: N,
      args: ModCallArguments[N],
      requestOptions?: { readonly timeoutMs?: number },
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
            : new ModRequestUnansweredError(
                `the mod did not answer ${call} within ${timeoutMs} ms`,
              ),
        )
      }, timeoutMs)
      timer.unref()
      pending.set(id, { call, settle, timer })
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

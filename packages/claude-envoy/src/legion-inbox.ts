import { createHash, randomUUID } from "node:crypto"
import { createConnection, type Socket } from "node:net"
import type { DeliveryCapability } from "@legion/contracts"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import type {
  ChannelNotification,
  ChannelNotificationOutcome,
  ChannelNotifier,
} from "./envoy-channel-server"

export const INBOX_VARIABLE = "LEGION_CLAUDE_INBOX"

export const INBOX_STOP_VARIABLE = "LEGION_CLAUDE_INBOX_STOP"

export const INBOX_CAPABILITIES = [
  "aside",
  "steer",
] as const satisfies readonly DeliveryCapability[]

const STOP_ANSWER_MS = 3_500
const WATCH_FIRST_ANSWER_MS = 3_500
const WATCH_RECONNECT_MS = 250
const MAX_ANSWER_CHARS = 64 * 1024
const BRIDGE_PENDING_LINES = 64

export type BridgeStopOutcome =
  | {
      readonly outcome: "stopped"
      readonly withdrawn: readonly string[]
      readonly withdrawnInputs?: readonly string[]
    }
  | { readonly outcome: "nothing" | "not_taken" }

export type BridgeTurn =
  | { readonly running: false }
  | { readonly running: true; readonly turn: string }

function isId(value: unknown): value is string {
  return typeof value === "string" && value.trim() !== ""
}

function areIds(value: unknown): value is readonly string[] {
  return Array.isArray(value) && value.every(isId)
}

function answerFor(
  line: string,
  ...ids: readonly string[]
): Record<string, unknown> & { readonly id: string } {
  const parsed: unknown = JSON.parse(line)
  if (
    parsed === null ||
    typeof parsed !== "object" ||
    !("id" in parsed) ||
    !ids.some((id) => id === parsed.id)
  ) {
    throw new Error(`the Legion inbox did not answer with id ${ids.join(" or ")}`)
  }
  return parsed as Record<string, unknown> & { readonly id: string }
}

function connectInbox(
  socketPath: string,
  line: (text: string) => void,
  failed: (error: Error) => void,
): Socket {
  const socket = createConnection(socketPath)
  let buffered = ""
  let ended = false
  const fail = (error: Error): void => {
    if (ended) return
    ended = true
    socket.destroy()
    failed(error)
  }
  socket.setEncoding("utf8")
  socket.on("data", (chunk: string) => {
    if (socket.destroyed) return
    buffered += chunk
    try {
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        if (end > MAX_ANSWER_CHARS) throw new Error("the Legion inbox answer is too long")
        const text = buffered.slice(0, end)
        buffered = buffered.slice(end + 1)
        line(text)
        if (socket.destroyed) return
      }
      if (buffered.length > MAX_ANSWER_CHARS) throw new Error("the Legion inbox answer is too long")
    } catch (error) {
      fail(error instanceof Error ? error : new Error(String(error)))
    }
  })
  socket.on("error", (error) => fail(new Error(`the Legion inbox ${socketPath}: ${error.message}`)))
  socket.on("close", () =>
    fail(new Error(`the Legion inbox ${socketPath} closed before it answered`)),
  )
  return socket
}

export interface InboxCapabilities {
  readonly inputUuid: boolean
  readonly correlatedAnswers: boolean
}

interface InboxNotification extends ChannelNotification {
  readonly inputUuid?: string
}

interface InboxNotKnown {
  readonly outcome: "not-known"
  readonly reason: string
}

interface InboxRepeatPending {
  readonly outcome: "repeat-pending"
  readonly reason: string
  readonly inputUuid: string
}

type InboxNotificationOutcome = ChannelNotificationOutcome | InboxNotKnown | InboxRepeatPending

export class InboxCapabilityMissingError extends Error {
  override readonly name = "InboxCapabilityMissingError"

  constructor(readonly capability: keyof InboxCapabilities) {
    super(`the Legion inbox does not offer ${capability}`)
  }
}

export class MessageUnsaidError extends Error {
  override readonly name = "MessageUnsaidError"
}

export interface InboxNotifier {
  capabilities(): Promise<InboxCapabilities>
  notification(notification: InboxNotification): Promise<InboxNotificationOutcome>
  stopTurn(turn: string, signal?: AbortSignal): Promise<BridgeStopOutcome>
}

function offeredCapabilities(answer: Record<string, unknown>): InboxCapabilities {
  const offered = answer["ok"] === true ? answer["capabilities"] : undefined
  const named =
    offered !== null && typeof offered === "object" ? (offered as Record<string, unknown>) : {}
  return {
    inputUuid: named["inputUuid"] === true,
    correlatedAnswers: named["correlatedAnswers"] === true,
  }
}

function deliveryOutcome(
  answer: Record<string, unknown>,
  inputUuid: string | undefined,
): InboxNotificationOutcome | undefined {
  if (answer["ok"] === true) return "taken"
  if (answer["ok"] !== false) return undefined
  const reason = isId(answer["error"]) ? answer["error"] : "the bridge gave no reason"
  switch (answer["code"]) {
    case "withdrawn":
      return { outcome: "withdrawn", reason }
    case "not_known":
      return { outcome: "not-known", reason }
    case "repeat_pending":
      return inputUuid === undefined ? undefined : { outcome: "repeat-pending", reason, inputUuid }
    default:
      return undefined
  }
}

function stopOutcome(answer: Record<string, unknown>, line: string): BridgeStopOutcome {
  if (answer["ok"] !== true) {
    const reason = typeof answer["error"] === "string" ? answer["error"] : line
    throw new Error(`the Legion inbox refused the stop: ${reason}`)
  }
  const outcome = answer["outcome"]
  const withdrawn: unknown = answer["withdrawn"]
  const withdrawnInputs: unknown = answer["withdrawnInputs"] ?? []
  if (outcome === "stopped" && areIds(withdrawn) && areIds(withdrawnInputs)) {
    return {
      outcome,
      withdrawn,
      ...(withdrawnInputs.length === 0 ? {} : { withdrawnInputs }),
    }
  }
  if ((outcome === "nothing" || outcome === "not_taken") && withdrawn === undefined) {
    return { outcome }
  }
  throw new Error("the Legion inbox answered the stop with an invalid outcome")
}

function askStop(
  turn: string,
  signal: AbortSignal | undefined,
  ask: (id: string, result: PromiseWithResolvers<BridgeStopOutcome>) => () => void,
): Promise<BridgeStopOutcome> {
  if (!isId(turn)) return Promise.reject(new Error("a Legion inbox stop needs a turn id"))
  if (signal?.aborted === true) {
    return Promise.reject(new Error("the channel server is shutting down"))
  }
  const result = Promise.withResolvers<BridgeStopOutcome>()
  const close = ask(randomUUID(), result)
  const timer = setTimeout(() => result.resolve({ outcome: "not_taken" }), STOP_ANSWER_MS)
  const abort = (): void => result.reject(new Error("the channel server is shutting down"))
  signal?.addEventListener("abort", abort)
  return result.promise.finally(() => {
    clearTimeout(timer)
    signal?.removeEventListener("abort", abort)
    close()
  })
}

export function createInboxNotifier(socketPath: string): InboxNotifier {
  interface Waiting {
    readonly answered: (answer: Record<string, unknown>, line: string) => void
    readonly failed: (error: Error) => void
  }
  interface Delivery {
    readonly notification: InboxNotification
    readonly settle: PromiseWithResolvers<InboxNotificationOutcome>
  }
  interface Connection {
    readonly socket: Socket
    readonly waiting: Map<string, Waiting>
    readonly held: Delivery[]
    stops: number
    handshake?: Promise<InboxCapabilities>
    capabilities?: InboxCapabilities
  }
  let current: Connection | undefined
  let negotiates = false

  const write = (connection: Connection, id: string, body: object, waiting: Waiting): void => {
    connection.waiting.set(id, waiting)
    connection.socket.write(`${JSON.stringify({ id, ...body })}\n`)
  }

  const send = (connection: Connection, delivery: Delivery): void => {
    const { notification, settle } = delivery
    const { inputUuid, messageId, readsNotSaid } = notification
    const awaitsCapabilities =
      connection.capabilities === undefined &&
      (inputUuid !== undefined || (negotiates && messageId !== undefined))
    if (
      awaitsCapabilities ||
      connection.held.length > 0 ||
      connection.waiting.size >= BRIDGE_PENDING_LINES - 1
    ) {
      connection.held.push(delivery)
      if (awaitsCapabilities) void negotiate(connection)
      return
    }
    if (inputUuid !== undefined && connection.capabilities?.inputUuid !== true) {
      settle.reject(new InboxCapabilityMissingError("inputUuid"))
      return
    }
    const named = notification.eventId ?? randomUUID()
    const id = connection.waiting.has(named) ? randomUUID() : named
    write(
      connection,
      id,
      {
        content: notification.content,
        blocks: notification.blocks,
        message: notification.messageId,
        carried: notification.carried,
        inputUuid,
        repeats: notification.repeats,
        ...(process.env["LEGION_CONTROL"] === "unsaid-flag" ? {} : { notSaid: readsNotSaid }),
      },
      {
        answered: (answer, line) => {
          const outcome = deliveryOutcome(answer, inputUuid)
          if (outcome !== undefined) {
            settle.resolve(outcome)
            return
          }
          const reason = typeof answer["error"] === "string" ? answer["error"] : `answered ${line}`
          const refusal = `the Legion inbox refused delivery ${id}: ${reason}`
          settle.reject(
            !(process.env["LEGION_CONTROL"] === "unsaid-code") && answer["code"] === "not_said" ? new MessageUnsaidError(refusal) : new Error(refusal),
          )
        },
        failed: (error) =>
          settle.reject(!(process.env["LEGION_CONTROL"] === "unsaid-link") && readsNotSaid === true ? new MessageUnsaidError(error.message) : error),
      },
    )
  }

  const release = (connection: Connection): void => {
    if (connection.stops > 0) return
    for (const delivery of connection.held.splice(0)) send(connection, delivery)
  }

  const negotiate = (connection: Connection): Promise<InboxCapabilities> => {
    negotiates = true
    if (connection.handshake !== undefined) return connection.handshake
    const settle = Promise.withResolvers<InboxCapabilities>()
    settle.promise.catch(() => undefined)
    connection.handshake = settle.promise
    write(
      connection,
      randomUUID(),
      { kind: "capabilities" },
      {
        answered: (answer) => {
          const capabilities = offeredCapabilities(answer)
          connection.capabilities = capabilities
          settle.resolve(capabilities)
        },
        failed: settle.reject,
      },
    )
    return connection.handshake
  }

  const connected = (): Connection => {
    if (current !== undefined && !current.socket.destroyed) return current
    const waiting: Connection["waiting"] = new Map()
    const held: Connection["held"] = []
    const socket = connectInbox(
      socketPath,
      (line) => {
        const [next] = waiting.keys()
        if (next === undefined) throw new Error("the Legion inbox sent an unsolicited answer")
        const ids = connection.capabilities?.correlatedAnswers === true ? waiting.keys() : [next]
        const answer = answerFor(line, ...ids)
        const pending = waiting.get(answer.id)
        waiting.delete(answer.id)
        pending?.answered(answer, line)
        release(connection)
      },
      (error) => {
        if (current === connection) current = undefined
        const unanswered = [...waiting.values()]
        waiting.clear()
        for (const pending of unanswered) pending.failed(error)
        for (const delivery of held.splice(0)) delivery.settle.reject(error)
      },
    )
    const connection: Connection = { socket, waiting, held, stops: 0 }
    current = connection
    if (negotiates) void negotiate(connection)
    return connection
  }

  const stopBehindDeliveries = (
    connection: Connection,
    turn: string,
    signal: AbortSignal | undefined,
  ): Promise<BridgeStopOutcome> =>
    askStop(turn, signal, (id, result) => {
      write(
        connection,
        id,
        { kind: "stop", turn },
        {
          answered: (answer, line) => {
            try {
              result.resolve(stopOutcome(answer, line))
            } catch (error) {
              result.reject(error)
            }
          },
          failed: result.reject,
        },
      )
      return () => undefined
    })

  const takeBack = (
    connection: Connection,
    waited: ReadonlySet<Delivery>,
    withdrawn: Set<string>,
    withdrawnInputs: readonly string[],
  ): void => {
    for (const delivery of connection.held.splice(0)) {
      const { messageId, repeats } = delivery.notification
      if (messageId === undefined || !waited.has(delivery)) {
        connection.held.push(delivery)
        continue
      }
      if (repeats !== undefined && !withdrawnInputs.includes(repeats)) {
        delivery.settle.resolve({
          outcome: "not-known",
          reason: "a Stop found an earlier copy of the message with the Legion bridge",
        })
        continue
      }
      withdrawn.add(messageId)
      delivery.settle.resolve({
        outcome: "withdrawn",
        reason: "a Stop withdrew the message before the Legion bridge got it",
      })
    }
  }

  return {
    capabilities: async () => await negotiate(connected()),
    notification(notification) {
      const settle = Promise.withResolvers<InboxNotificationOutcome>()
      send(connected(), { notification, settle })
      return settle.promise
    },
    async stopTurn(turn, signal) {
      const connection = current
      if (connection === undefined || connection.socket.destroyed) {
        return await stopTurn(socketPath, turn, signal)
      }
      const waited = new Set(connection.held)
      connection.stops += 1
      try {
        const result =
          connection.capabilities?.correlatedAnswers === true
            ? await stopBehindDeliveries(connection, turn, signal)
            : await stopTurn(socketPath, turn, signal)
        if (result.outcome !== "stopped") return result
        const withdrawn = new Set(result.withdrawn)
        takeBack(connection, waited, withdrawn, result.withdrawnInputs ?? [])
        return { ...result, withdrawn: [...withdrawn] }
      } finally {
        connection.stops -= 1
        release(connection)
      }
    },
  }
}

export function stopTurn(
  socketPath: string,
  turn: string,
  signal?: AbortSignal,
): Promise<BridgeStopOutcome> {
  return askStop(turn, signal, (id, result) => {
    const socket = connectInbox(
      socketPath,
      (line) => result.resolve(stopOutcome(answerFor(line, id), line)),
      result.reject,
    )
    socket.write(`${JSON.stringify({ id, kind: "stop", turn })}\n`)
    return () => socket.destroy()
  })
}

export function watchTurns(
  socketPath: string,
  report: (turn: BridgeTurn | undefined) => void,
  signal?: AbortSignal,
): () => void {
  let socket: Socket | undefined
  let firstAnswer: ReturnType<typeof setTimeout> | undefined
  let reconnect: ReturnType<typeof setTimeout> | undefined
  let hasState = false
  const open = (): void => {
    const id = randomUUID()
    const lost = (): void => {
      if (socket !== opened) return
      socket = undefined
      clearTimeout(firstAnswer)
      opened.destroy()
      reconnect = setTimeout(open, WATCH_RECONNECT_MS)
      if (hasState) {
        hasState = false
        report(undefined)
      }
    }
    const opened = connectInbox(
      socketPath,
      (line) => {
        const answer = answerFor(line, id)
        const running = answer["running"]
        const turn = answer["turn"]
        if (running === true && isId(turn)) {
          clearTimeout(firstAnswer)
          hasState = true
          report({ running, turn })
        } else if (running === false && turn === undefined) {
          clearTimeout(firstAnswer)
          hasState = true
          report({ running })
        } else {
          throw new Error("the Legion inbox answered the watch with an invalid turn state")
        }
      },
      lost,
    )
    socket = opened
    firstAnswer = setTimeout(lost, WATCH_FIRST_ANSWER_MS)
    opened.write(`${JSON.stringify({ id, kind: "turns" })}\n`)
  }
  const close = (): void => {
    signal?.removeEventListener("abort", close)
    clearTimeout(reconnect)
    clearTimeout(firstAnswer)
    const opened = socket
    socket = undefined
    opened?.destroy()
  }
  if (signal?.aborted !== true) {
    signal?.addEventListener("abort", close)
    open()
  }
  return close
}

export interface PaneCard {
  readonly text: string
  readonly dispatchMessageId?: string
}

export interface PaneCardInbox extends ChannelNotifier {
  readonly card: NonNullable<ChannelNotifier["card"]>
  readonly take: (event: ModEvent) => PaneCard | undefined
  readonly move: (sessionId: string | undefined) => void
}

const PANE_CARD_PREFIX = "envoy:\n"
const PANE_CARD_LIMIT = 64
const PANE_CARD_ECHO_MS = 30_000

export function paneCardText(content: readonly ModContentBlock[]): string | undefined {
  if (content.length !== 2) return undefined
  const [head, tail] = content
  const first = head?.type === "text" ? head["text"] : undefined
  const last = tail?.type === "text" ? tail["text"] : undefined
  if (
    typeof first !== "string" ||
    !first.startsWith(PANE_CARD_PREFIX) ||
    typeof last !== "string" ||
    last === "" ||
    last.includes("\n")
  ) {
    return undefined
  }
  return `${first}\n${last}`
}

export function trackPaneCards(inbox: ChannelNotifier, sessionId: string): PaneCardInbox {
  type Expected = {
    readonly digest: string
    readonly dispatchMessageId?: string
    expiry?: NodeJS.Timeout
  }
  let session: string | undefined = sessionId
  const waiting = new Set<Expected>()
  const remove = (entry: Expected): void => {
    waiting.delete(entry)
    clearTimeout(entry.expiry)
  }

  return {
    notification: (input) => inbox.notification(input),
    async card(input) {
      const { content } = input
      const split = content.lastIndexOf("\n")
      if (
        session === undefined ||
        !content.startsWith(PANE_CARD_PREFIX) ||
        split < PANE_CARD_PREFIX.length ||
        split === content.length - 1
      ) {
        return (await inbox.notification(input)) ?? undefined
      }
      const entry: Expected = {
        digest: createHash("sha256").update(content).digest("base64"),
        ...(input.dispatchMessageId === undefined
          ? {}
          : { dispatchMessageId: input.dispatchMessageId }),
      }
      if (waiting.size === PANE_CARD_LIMIT) {
        const oldest = waiting.values().next().value
        if (oldest !== undefined) remove(oldest)
      }
      waiting.add(entry)
      let outcome: ChannelNotificationOutcome | undefined
      try {
        outcome =
          (await inbox.notification({
            ...input,
            blocks: [
              { type: "text", text: content.slice(0, split) },
              { type: "text", text: content.slice(split + 1) },
            ],
          })) ?? undefined
      } catch (error) {
        remove(entry)
        throw error
      }
      if (waiting.has(entry)) {
        entry.expiry = setTimeout(() => remove(entry), PANE_CARD_ECHO_MS).unref()
      }
      return outcome
    },
    take(event) {
      if (
        waiting.size === 0 ||
        event.kind !== "append" ||
        event.door !== "prompt" ||
        event.origin.kind !== "unclassified" ||
        event.message.type !== "user" ||
        event.message.isMeta === true
      ) {
        return undefined
      }
      const text = paneCardText(event.message.content)
      if (text === undefined) return undefined
      const digest = createHash("sha256").update(text).digest("base64")
      for (const entry of waiting) {
        if (entry.digest !== digest) continue
        remove(entry)
        return entry.dispatchMessageId === undefined
          ? { text }
          : { text, dispatchMessageId: entry.dispatchMessageId }
      }
      return undefined
    },
    move(next) {
      if (next === session) return
      session = next
      for (const entry of waiting) remove(entry)
    },
  }
}

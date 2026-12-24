import { afterEach, expect, spyOn, test } from "bun:test"
import { once } from "node:events"
import { mkdir, open, readFile, rm, stat, writeFile } from "node:fs/promises"
import { connect, createServer, type Server, type Socket } from "node:net"
import { basename, dirname, join } from "node:path"
import {
  IDEMPOTENCY_KEY_HEADER,
  TAKEN_TOOL_NAME_MAX_BYTES,
  TAKEN_TOOL_NAMES_MAX,
} from "@legion/contracts"
import { bearerCredential } from "@legion/envoy-client/bearer"
import {
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  DispatchServiceError,
} from "@legion/envoy-client/dispatch-http"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { actOnAttempt, resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { span, until } from "@legion/test-fixtures/wait"
import {
  claudeTranscriptRowSync,
  type NativeRowSync,
  type RowSyncFiles,
} from "../src/claude-transcript"
import { DELIVERY_FAILED_LINE, startChannelSession } from "../src/envoy-channel-server"
import { inboxAttemptUUID, inboxUserUUID } from "../src/inbox-uuid"
import { createInboxNotifier, INBOX_CAPABILITIES } from "../src/legion-inbox"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import type { TakenMessage } from "../src/taken-messages"
import {
  bridgeWithdrewReply,
  createUserTurnRouter,
  HANDOFF_ROUTE_RECHECK_MS,
  NATIVE_WRITE_REFUSED_REPLY,
  NATIVE_WRITE_UNKNOWN_REPLY,
  TAKE_WAIT_RECOVERS,
  type UserTurnRouter,
} from "../src/user-turn-router"
import {
  type LateWrite,
  type ReceiptTurnState,
  type RecordTurnState,
  readUserTurnState,
  UNKNOWN_SEND_BOUND_MS,
  type UserTurnState,
  userTurnState,
  userTurnStateFile,
} from "../src/user-turn-state"
import {
  deliveryRaw,
  directSubject,
  FakeNats,
  liveRow,
  noInterest,
  personSend,
  recordingClient,
  sessionOptions,
  waitFor,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const prefix = "inbox-receipts-send"
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("inbox-receipts-send.test.ts's inbox", (root) =>
    socketPathRefusal(join(root, `${prefix}-XXXXXX`, "inbox.sock")),
  ),
})
const servers: Server[] = []
const sockets = new Set<Socket>()
afterEach(() => {
  for (const socket of sockets) socket.destroy()
  sockets.clear()
  for (const server of servers.splice(0)) server.close()
})
afterEach(resetUserTurnAcceptsForTests)

const SESSION = "ses_claude"
const MESSAGE = "33333333-3333-4333-8333-333333333333"
const KEY = `${MESSAGE}#1`
const OTHER_MESSAGE = "44444444-4444-4444-8444-444444444444"
const THIRD_MESSAGE = "55555555-5555-4555-8555-555555555555"

interface Line {
  readonly id: string
  readonly uuid: string
  readonly kind?: string
  readonly message?: string
  readonly content?: string
  readonly of?: string
  readonly legacy_uuid?: string
  readonly published_at?: string
  readonly stored_at?: string
  readonly reads?: readonly string[]
  readonly handoff_record?: boolean
}

async function bridge(
  path: string,
  code: string | undefined,
  answered?: Promise<void>,
  cardCode?: string,
) {
  let answering = code
  let gate = answered
  let stopGate: Promise<void> | undefined
  let dropping: string | undefined
  let refusingOthers = false
  let askingHandoffs = false
  let losingHandoffAck = false
  let takenReport: object | undefined
  let refusalText = "Claude Code did not take this delivery"
  let takeRow: string | undefined
  let takes = 0
  const lines: Line[] = []
  const written: Line[] = []
  const receipts: Socket[] = []
  const reading = new Map<Socket, readonly string[]>()
  const owed: Record<string, unknown>[] = []
  const reads = (socket: Socket, receipt: Record<string, unknown>): boolean =>
    receipt["kind"] !== "taken" || (reading.get(socket)?.includes("taken") ?? false)
  let queue = Promise.resolve()
  const handoffAcks = new Map<string, (of: string) => void>()
  const server = createServer((socket) => {
    sockets.add(socket)
    let buffered = ""
    socket.setEncoding("utf8")
    socket.on("data", (chunk: string) => {
      buffered += chunk
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = JSON.parse(buffered.slice(0, end)) as Line
        buffered = buffered.slice(end + 1)
        lines.push(line)
        if (line.kind === "receipts") {
          receipts.push(socket)
          reading.set(socket, line.reads ?? [])
          for (const receipt of owed) {
            if (reads(socket, receipt)) socket.write(`${JSON.stringify(receipt)}\n`)
          }
        }
        if (line.kind === "ack") {
          if (losingHandoffAck && (line.of === "handoff" || line.of === "handoff_refused")) {
            losingHandoffAck = false
            socket.destroy()
            return
          }
          const acked = owed.findIndex(
            (receipt) =>
              receipt["id"] === line.id &&
              receipt["uuid"] === line.uuid &&
              (receipt["kind"] === line.of ||
                (receipt["kind"] === "handoff" && line.of === "handoff_refused")),
          )
          if (acked >= 0) owed.splice(acked, 1)
          if (line.of === "handoff" || line.of === "handoff_refused") {
            handoffAcks.get(`${line.id}\n${line.uuid}`)?.(line.of)
          }
        }
        if (line.kind === "stop") {
          const withdrawn = answering === "withdrawn" ? [MESSAGE] : []
          const text = `${JSON.stringify({ id: line.id, ok: true, outcome: "stopped", withdrawn })}\n`
          if (stopGate === undefined) socket.write(text)
          else void stopGate.then(() => socket.write(text))
        }
        if (line.kind !== undefined) continue
        if (line.message !== undefined && answering === "hangup") {
          socket.destroy()
          return
        }
        const cardRefused =
          cardCode !== undefined && line.message === undefined && line.legacy_uuid !== undefined
        const notice = line.content?.includes("message not shown") === true
        const card = line.legacy_uuid !== undefined
        const take =
          !cardRefused &&
          (line.message === undefined
            ? !(refusingOthers && !notice) && !((notice || card) && dropping !== undefined)
            : answering === "ok")
        if (take && line.message !== undefined) takes += 1
        const notTaken = {
          ok: false,
          error: refusalText,
          ...(dropping === undefined ? {} : { drop: dropping }),
        }
        const answer = take
          ? { ok: true, ...(takeRow === undefined ? {} : { row_uuid: takeRow }) }
          : cardRefused
            ? { ok: false, code: cardCode }
            : line.message !== undefined && answering === "malformed"
              ? {}
              : answering === undefined || line.message === undefined
                ? notTaken
                : {
                    ok: false,
                    code: answering,
                    ...(takenReport === undefined ? {} : { taken: takenReport }),
                  }
        const text = `${JSON.stringify({ id: line.id, ...answer })}\n`
        if (askingHandoffs) {
          const queued = line
          queue = queue.then(async () => {
            if (queued.handoff_record === true && (await handedOver(queued)) !== "handoff") {
              const refused = { id: queued.id, ok: false, error: "the handoff record was refused" }
              if (socket.writable) socket.write(`${JSON.stringify(refused)}\n`)
              return
            }
            if (take) written.push(queued)
            if (socket.writable) socket.write(text)
          })
          continue
        }
        if (line.message === undefined || gate === undefined) socket.write(text)
        else void gate.then(() => socket.write(text))
      }
    })
  })
  servers.push(server)
  server.listen(path)
  await once(server, "listening")
  const receipt = async (
    fields: Record<string, unknown>,
    about = lines.find((line) => line.message === MESSAGE),
  ) => {
    const socket = await until("the receipts connection", () => receipts.at(-1))
    const line = { ...fields, id: about?.id ?? "evt-saved", uuid: about?.uuid ?? "uuid-saved" }
    owed.push(line)
    if (socket.writable && reads(socket, line)) socket.write(`${JSON.stringify(line)}\n`)
  }
  const handedOver = async (about: Line): Promise<string> => {
    const acked = Promise.withResolvers<string>()
    handoffAcks.set(`${about.id}\n${about.uuid}`, acked.resolve)
    await receipt({ kind: "handoff" }, about)
    return await acked.promise
  }
  return {
    lines,
    written,
    receipts,
    send: () => lines.find((line) => line.message === MESSAGE),
    sends: () => lines.filter((line) => line.message === MESSAGE),
    notices: () => lines.filter((line) => line.content?.includes("message not shown")),
    cards: () =>
      lines.filter((line) => line.message === undefined && line.legacy_uuid !== undefined),
    takes: () => takes,
    answerWith: (next: string | undefined, after?: Promise<void>) => {
      answering = next
      gate = after
    },
    holdStops: (held: Promise<void> | undefined) => {
      stopGate = held
    },
    dropEach: (drop: string | undefined) => {
      dropping = drop
    },
    refuseOthers: () => {
      refusingOthers = true
    },
    askHandoffs: () => {
      askingHandoffs = true
    },
    loseNextHandoffAck: () => {
      losingHandoffAck = true
    },
    reportTake: (taken: object) => {
      takenReport = taken
    },
    takeUnder: (row: string) => {
      takeRow = row
    },
    refuseWith: (text: string) => {
      refusalText = text
    },
    settle: (about?: Line, row?: string) =>
      receipt({ kind: "settled", ...(row === undefined ? {} : { row_uuid: row }) }, about),
    refuse: (count: number, error = "the bridge proved the Send not taken", drop?: string) =>
      receipt({ kind: "refused", count, error, ...(drop === undefined ? {} : { drop }) }),
    withdraw: (count: number, error: string) =>
      receipt({ kind: "refused", count, error, withdrawn: true }),
    unread: (error = "no sync of the transcript has covered its row", taken?: object) =>
      receipt({ kind: "transcript_unread", error, ...(taken === undefined ? {} : { taken }) }),
    taken: (about?: Line) => receipt({ kind: "taken", taken: TAKEN_ROW_UNSAVED }, about),
    takenAcks: () => lines.filter((line) => line.kind === "ack" && line.of === "taken"),
    handoff: () => receipt({ kind: "handoff" }),
  }
}

class SaveGate {
  mode: "pass" | "hang" | "save, then hang" = "pass"
  held = 0

  run(save: () => Promise<void>): Promise<void> {
    if (this.mode === "pass") return save()
    this.held += 1
    const never = new Promise<void>(() => undefined)
    return this.mode === "hang" ? never : save().then(() => never)
  }
}

class ReplyPosts {
  mode: "pass" | "hang" | "land, then hang" | "refuse" | "wait" = "pass"
  held = 0
  readonly gate = Promise.withResolvers<void>()
}

const failedAtDispatch = new Map<string, string>()

const reasonAtDispatch = new Map<string, string>()

const acceptedAtDispatch = new Set<string>()

const acceptedWithoutReceiptAtDispatch = new Set<string>()

const acceptedAsNoUserTurnAtDispatch = new Set<string>()

const writtenAtDispatch = new Set<string>()

const acceptingAtDispatch = new Map<string, string>()

async function pane(
  directory: string,
  nativeRows?: ReadonlySet<string> | (() => Promise<ReadonlySet<string>>),
  {
    stops = false,
    takeSaves,
    writeSaves,
    writePosts,
    holdSaves,
    replyPosts,
    rowSync,
    dispatchReplies = false,
    staleAccepts = false,
    unanswered = false,
    noAcceptance = false,
    threadFails = false,
    handoffPending = false,
    manualRetries = false,
    clock,
    postsAs,
  }: {
    readonly stops?: boolean
    readonly takeSaves?: SaveGate
    readonly writeSaves?: SaveGate
    readonly writePosts?: { readonly before?: Promise<void>; readonly after?: Promise<void> }
    readonly holdSaves?: SaveGate
    readonly replyPosts?: ReplyPosts
    readonly rowSync?: () => NativeRowSync
    readonly dispatchReplies?: boolean
    readonly staleAccepts?: boolean
    readonly unanswered?: boolean
    readonly noAcceptance?: boolean
    readonly threadFails?: boolean
    readonly handoffPending?: boolean
    readonly manualRetries?: boolean
    readonly clock?: () => number
    readonly postsAs?: string
  } = {},
) {
  const lifetime = new AbortController()
  const path = join(directory, "inbox.sock")
  const notifier = createInboxNotifier(path, path, path, {
    signal: lifetime.signal,
    log: (line) => warnings.push(line),
  })
  const nats = new FakeNats()
  const dispatchCalls: unknown[][] = []
  const posts: unknown[][] = []
  const acceptOptions: unknown[] = []
  let handoffRefusals = 0
  let handoffAnswer:
    | ((path: string) => Response | undefined | Promise<Response | undefined>)
    | undefined
  const handoffsRecorded: unknown[][] = []
  let pendingHandoffs = handoffPending
  let withoutReceipts = false
  const retries: (() => void)[] = []
  let currentSession = postsAs ?? SESSION
  let takenRefusal: { readonly error: () => Error; left: number } | undefined
  let writtenRefusal: { readonly error: () => Error; left: number } | undefined
  const accepted = (id: string) => ({
    message_id: id,
    body: "stored words",
    delivery: "steer",
    write_receipt: "required",
  })
  const dispatch = {
    acceptMessageDelivery: async (
      id: string,
      attempt: number,
      input: { readonly actor?: { readonly id?: string } },
      options?: { readonly handled?: string },
    ) => {
      dispatchCalls.push(["accept", id, attempt])
      acceptOptions.push(options)
      if (unanswered) throw new Error("Dispatch gave no answer")
      if (staleAccepts && options?.handled === undefined) {
        throw new DispatchServiceError(
          "ACCEPT_STALE",
          409,
          "attempt 1 was requested more than a minute ago",
        )
      }
      if (!acceptingAtDispatch.has(directory) && input.actor?.id !== undefined) {
        acceptingAtDispatch.set(directory, input.actor.id)
      }
      if (withoutReceipts) {
        acceptedWithoutReceiptAtDispatch.add(directory)
        const { write_receipt: _receipt, ...legacy } = accepted(id)
        return legacy
      }
      acceptedAtDispatch.add(directory)
      return pendingHandoffs ? { ...accepted(id), handoff: "pending" } : accepted(id)
    },
    recoverMessageDelivery: async (id: string, attempt: number) => {
      dispatchCalls.push(["recover", id, attempt])
      if (unanswered) throw new Error("Dispatch gave no answer")
      if (noAcceptance) {
        throw new DispatchServiceError(
          "RECOVER_NO_ACCEPTANCE",
          409,
          "this session has no acceptance of this attempt to recover",
        )
      }
      if (acceptedWithoutReceiptAtDispatch.has(directory)) {
        const { write_receipt: _receipt, ...legacy } = accepted(id)
        return { ...legacy, accepted_as: "user_turn" }
      }
      if (acceptedAsNoUserTurnAtDispatch.has(directory)) {
        const { write_receipt: _receipt, ...legacy } = accepted(id)
        return { ...legacy, accepted_as: null }
      }
      return writtenAtDispatch.has(directory)
        ? { ...accepted(id), write_receipt: "written" }
        : pendingHandoffs
          ? { ...accepted(id), handoff: "pending" }
          : accepted(id)
    },
    confirmMessageDeliveryWritten: async (
      id: string,
      attempt: number,
      input?: { readonly actor?: { readonly id?: string }; readonly taken?: unknown },
    ) => {
      await writePosts?.before
      const acceptingSession = acceptingAtDispatch.get(directory)
      if (acceptingSession !== undefined && input?.actor?.id !== acceptingSession) {
        throw new DispatchServiceError(
          "ACCEPT_FORBIDDEN",
          403,
          "only the accepting session may confirm its transcript write",
        )
      }
      if (input?.taken !== undefined) {
        if (takenRefusal !== undefined && takenRefusal.left > 0) {
          takenRefusal.left -= 1
          throw takenRefusal.error()
        }
        dispatchCalls.push(["taken", id, attempt])
        posts.push(["taken", id, attempt, input.taken])
        return { ...accepted(id), write_receipt: "taken", taken: input.taken }
      }
      if (writtenRefusal !== undefined && writtenRefusal.left > 0) {
        writtenRefusal.left -= 1
        throw writtenRefusal.error()
      }
      dispatchCalls.push(["written", id, attempt])
      posts.push(["written", id, attempt])
      writtenAtDispatch.add(directory)
      await writePosts?.after
      return { ...accepted(id), write_receipt: "written" }
    },
    recordMessageDeliveryHandoff: async (
      id: string,
      attempt: number,
      input: Parameters<DispatchClient["recordMessageDeliveryHandoff"]>[2],
    ) => {
      dispatchCalls.push(["handoff", id, attempt])
      const acceptingSession = acceptingAtDispatch.get(directory)
      if (acceptingSession !== undefined && input.actor.id !== acceptingSession) {
        throw new DispatchServiceError(
          "ACCEPT_FORBIDDEN",
          403,
          "only the accepting session may record its handoff",
        )
      }
      if (handoffRefusals > 0) {
        handoffRefusals -= 1
        throw new Error("Dispatch is not answering")
      }
      const answer = handoffAnswer
      if (answer !== undefined) {
        return new DispatchClient(
          "http://dispatch.test",
          bearerCredential(fixtureSecret("dsp")),
          keyedLayer(async (request: Request | string | URL) => {
            const answered = await answer(
              new URL(request instanceof Request ? request.url : request).pathname,
            )
            if (answered !== undefined) return answered
            handoffsRecorded.push([id, attempt])
            return Response.json({ ...accepted(id), write_receipt: "pending", handoff: "recorded" })
          }) as typeof fetch,
          { writeRetry: { ...DISPATCH_WRITE_RETRY, pausesMs: [] } },
        ).recordMessageDeliveryHandoff(id, attempt, input)
      }
      handoffsRecorded.push([id, attempt])
      return { ...accepted(id), handoff: "recorded" }
    },
    getMessageThread: async (id: string) => {
      if (threadFails) throw new Error("Dispatch could not read the thread")
      return threadOf(id)
    },
  } as unknown as DispatchClient
  function threadOf(id: string) {
    return {
      message: {
        id,
        created_at: "2026-12-14T23:59:00Z",
        deliveries: [
          {
            attempt: 1,
            state: failedAtDispatch.has(directory) ? "failed" : "sent",
            error: failedAtDispatch.get(directory) ?? null,
            reply_id: null,
            accepted_at:
              acceptedAtDispatch.has(directory) ||
              acceptedWithoutReceiptAtDispatch.has(directory) ||
              acceptedAsNoUserTurnAtDispatch.has(directory)
                ? "2026-12-15T00:00:00Z"
                : null,
            ...(acceptedAtDispatch.has(directory)
              ? { accepted_as: "user_turn", write_receipt: "pending" }
              : acceptedWithoutReceiptAtDispatch.has(directory)
                ? { accepted_as: "user_turn" }
                : acceptedAsNoUserTurnAtDispatch.has(directory)
                  ? { accepted_as: null }
                  : {}),
            ...(reasonAtDispatch.has(directory)
              ? { reply_reason: reasonAtDispatch.get(directory) }
              : {}),
          },
        ],
      },
    }
  }
  const replies: unknown[] = []
  const takes: TakenMessage[] = []
  const warnings: string[] = []
  let router: UserTurnRouter | undefined
  let turnState: UserTurnState | undefined
  let stopWaits = 0
  const client = recordingClient([], {
    subscribe: async () => ({
      ...noInterest(),
      delivery: consumerDelivery(SESSION, { streamID: "stream-1" }),
    }),
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, directory), directory, {
      connection: nats,
      notifier,
      capabilities: () => INBOX_CAPABILITIES,
      client,
      ...(nativeRows === undefined
        ? {}
        : {
            nativeUserRows: typeof nativeRows === "function" ? nativeRows : async () => nativeRows,
          }),
      ...(stops ? { claudeStop: { inboxSocket: path, stopSocket: path } } : {}),
      ...(rowSync === undefined ? {} : { nativeRowSync: rowSync }),
      router: (state, channelReply, taken, stopsSettled) => {
        if (state.kind !== "receipt") throw new Error("this pane's bridge takes receipts")
        turnState = state
        router = createUserTurnRouter({
          state:
            takeSaves === undefined &&
            holdSaves === undefined &&
            writeSaves === undefined &&
            clock === undefined
              ? state
              : Object.assign(Object.create(state) as ReceiptTurnState, {
                  saveLateWrites: (watches: readonly LateWrite[]) =>
                    (takeSaves ?? new SaveGate()).run(() => state.saveLateWrites(watches)),
                  confirmTake: (key: string) =>
                    (takeSaves ?? new SaveGate()).run(() => state.confirmTake(key)),
                  recordNativeWrite: (key: string) =>
                    (writeSaves ?? new SaveGate()).run(() => state.recordNativeWrite(key)),
                  saveInboxHolds: (...args: Parameters<ReceiptTurnState["saveInboxHolds"]>) =>
                    (holdSaves ?? new SaveGate()).run(() => state.saveInboxHolds(...args)),
                  ...(clock === undefined ? {} : { now: clock }),
                }),
          reply: async (target, result, acceptingSessionId) => {
            if (dispatchReplies) return channelReply(target, result, acceptingSessionId)
            if (replyPosts !== undefined && replyPosts.mode !== "pass" && "error" in result) {
              replyPosts.held += 1
              if (replyPosts.mode === "hang") return new Promise<undefined>(() => undefined)
              if (replyPosts.mode === "refuse") throw new Error("Dispatch gave no answer")
              if (replyPosts.mode === "wait") await replyPosts.gate.promise
            }
            replies.push({ target, result })
            posts.push(["reply", result])
            if ("error" in result && !failedAtDispatch.has(directory)) {
              if (result.reason !== undefined) reasonAtDispatch.set(directory, result.reason)
              else {
                failedAtDispatch.set(directory, result.error)
                reasonAtDispatch.delete(directory)
              }
            }
            if (replyPosts?.mode === "land, then hang" && "error" in result) {
              return new Promise<undefined>(() => undefined)
            }
            return undefined
          },
          taken: async (take) => {
            takes.push(take)
            await taken(take)
          },
          sessionId: () => currentSession,
          dispatch: async () => dispatch,
          session: modSession({
            link: {
              connected: () => false,
              request: async () => {
                throw new Error("the bridge must deliver the Send")
              },
            },
            warn: () => undefined,
          }),
          inbox: notifier,
          refreshSettings: () => undefined,
          effortPicked: () => undefined,
          warn: (line) => warnings.push(line),
          stopsSettled: () => {
            stopWaits += 1
            return stopsSettled()
          },
          signal: lifetime.signal,
          ...(manualRetries
            ? {
                retryAfter: (retry: () => void) => {
                  retries.push(retry)
                },
              }
            : {}),
        })
        return router
      },
    }),
  )
  return {
    nats,
    dispatchCalls,
    posts,
    replies,
    takes,
    warnings,
    acceptOptions,
    stopWaits: () => stopWaits,
    refuseHandoffs: (count: number) => {
      handoffRefusals = count
    },
    answerHandoffsWith: (
      answer: ((path: string) => Response | undefined | Promise<Response | undefined>) | undefined,
    ) => {
      handoffAnswer = answer
    },
    handoffsRecorded,
    holdHandoffsPending: (pending: boolean) => {
      pendingHandoffs = pending
    },
    acceptWithoutReceipts: (legacy: boolean) => {
      withoutReceipts = legacy
    },
    retriesWaiting: () => retries.length,
    tryAgain: async (): Promise<void> => {
      const asking = dispatchCalls.filter(([call]) => call === "handoff").length
      for (const retry of retries.splice(0)) retry()
      await until(
        "the handoff record asked again",
        () => dispatchCalls.filter(([call]) => call === "handoff").length > asking,
      )
    },
    retryNow: () => {
      for (const retry of retries.splice(0)) retry()
    },
    stop: () => {
      lifetime.abort()
    },
    clearSession: (next: string) => {
      currentSession = next
    },
    refuseTaken: (error: () => Error, times: number) => {
      takenRefusal = { error, left: times }
    },
    refuseWritten: (error: () => Error, times: number) => {
      writtenRefusal = { error, left: times }
    },
    attemptAtDispatch: async () =>
      (await dispatch.getMessageThread(MESSAGE, SESSION)).message.deliveries?.[0],
    router: () => {
      if (router === undefined) throw new Error("the session built no router")
      return router
    },
    state: () => {
      if (turnState === undefined) throw new Error("the session built no turn state")
      return turnState
    },
    turnStop: () => {
      if (session.turnStop === undefined) throw new Error("the session has no turn stop")
      return session.turnStop
    },
    deliver: (delivered: number): Promise<string> => {
      const reply = `_INBOX.send-${delivered}`
      nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply, delivered })
      return nats.settled(reply)
    },
    savedHolds: async () =>
      (await readUserTurnState(userTurnStateFile(directory, SESSION))).inbox_holds,
    savedLateWrites: async () =>
      (await readUserTurnState(userTurnStateFile(directory, SESSION))).late_writes,
    close: async () => {
      await session.shutdown()
      lifetime.abort()
    },
  }
}
test("a receipt-capable bridge's take of a person's Send records the take but no write receipt until the Send's own row is read", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the Send's frame settling", () =>
      session.nats.repliesOn("_INBOX.send").includes("done"),
    )
    expect(session.takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    expect(session.dispatchCalls).toEqual([["accept", MESSAGE, 1]])
    const uuid = inbox.send()?.uuid
    if (uuid === undefined) throw new Error("the bridge has no line of the Send")
    session.router().observe(liveRow(uuid))
    await until("the write receipt", () =>
      session.dispatchCalls.some(([write]) => write === "written"),
    )
    expect(session.dispatchCalls).toEqual([
      ["accept", MESSAGE, 1],
      ["written", MESSAGE, 1],
    ])
  } finally {
    await session.close()
  }
})

test("a person's Send a receipt-capable bridge answers taken gets one write receipt at the bridge's settled line, though no event of its row ever comes", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the Send's frame settling", () =>
      session.nats.repliesOn("_INBOX.send").includes("done"),
    )
    await actOnAttempt(KEY, () => undefined)
    expect(session.dispatchCalls).toEqual([["accept", MESSAGE, 1]])

    await inbox.settle()
    await until("the write receipt", () =>
      session.dispatchCalls.some(([write]) => write === "written"),
    )
    await until("the watch's end saved", async () => (await session.savedHolds()) === undefined)
    await actOnAttempt(KEY, () => undefined)
    expect(session.dispatchCalls).toEqual([
      ["accept", MESSAGE, 1],
      ["written", MESSAGE, 1],
    ])
    expect((await readUserTurnState(userTurnStateFile(directory, SESSION))).receipt_states).toEqual(
      [[KEY, "confirmed"]],
    )
    await session.router().recover()
    expect(session.dispatchCalls).toEqual([
      ["accept", MESSAGE, 1],
      ["written", MESSAGE, 1],
    ])
    expect(session.replies).toEqual([])
  } finally {
    await session.close()
  }
})

for (const stopped of [false, true]) {
  test(`a person's Send the bridge takes under a row this session cannot save keeps its take${stopped ? ", is withdrawn by no Stop," : ""} and shows taken with its row unsaved until the settled line saves the row`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "ok")
    inbox.takeUnder("row-rehanded")
    const session = await pane(directory, undefined, { stops: true })
    const state = session.state()
    const saveRowUuid = state.saveRowUuid
    let failing = true
    state.saveRowUuid = (key, row) => {
      if (!failing) return saveRowUuid(key, row)
      failing = false
      return Promise.reject(new Error("the disk is full"))
    }
    try {
      session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
      await until("the Send's frame settling", () =>
        session.nats.repliesOn("_INBOX.send").includes("done"),
      )
      await until("the taken status", () =>
        session.dispatchCalls.some(([call]) => call === "taken"),
      )
      expect(session.takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
      expect(session.posts).toContainEqual(["taken", MESSAGE, 1, { reason: "row_unsaved" }])
      if (stopped) {
        expect(await session.turnStop().stopTurn("bridge-turn")).toEqual({
          outcome: "stopped",
          withdrawn: [],
          withdrawn_attempts: [],
        })
        expect(session.state().withdrawal(KEY)).toBeUndefined()
        expect(session.replies).toEqual([])
      }
      await inbox.settle(undefined, "row-rehanded")
      await until("the write receipt", () =>
        session.dispatchCalls.some(([call]) => call === "written"),
      )
      expect(session.dispatchCalls.filter(([call]) => call !== "handoff")).toEqual([
        ["accept", MESSAGE, 1],
        ["taken", MESSAGE, 1],
        ["written", MESSAGE, 1],
      ])
    } finally {
      await session.close()
    }
  })
}

test("a person's Send a receipt-capable bridge answers taken whose row's event comes gets one write receipt at that row, and none more at the bridge's settled line", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the Send's frame settling", () =>
      session.nats.repliesOn("_INBOX.send").includes("done"),
    )
    const uuid = inbox.send()?.uuid
    if (uuid === undefined) throw new Error("the bridge has no line of the Send")
    session.router().observe(liveRow(uuid))
    await until("the write receipt", () =>
      session.dispatchCalls.some(([write]) => write === "written"),
    )

    await inbox.settle()
    await until("the settled line acknowledged", () =>
      inbox.lines.some((line) => line.kind === "ack" && line.of === "settled"),
    )
    await actOnAttempt(KEY, () => undefined)
    expect(session.dispatchCalls).toEqual([
      ["accept", MESSAGE, 1],
      ["written", MESSAGE, 1],
    ])
    expect(session.replies).toEqual([])
  } finally {
    await session.close()
  }
})

test("a person's Send's line gives the bridge the time of the frame's envelope as published_at, to the second as the frame's card writes it", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory)
  try {
    const frame = personSend(MESSAGE, 1)
    session.nats.emitRelay(SESSION, {
      ...frame,
      raw: JSON.stringify({ ...JSON.parse(frame.raw), issued_at: 1_760_000_000_750 }),
      seq: 1,
      reply: "_INBOX.send",
    })
    await until("the Send's frame settling", () =>
      session.nats.repliesOn("_INBOX.send").includes("done"),
    )
    expect(inbox.send()?.published_at).toBe("2025-10-09T08:53:20Z")
  } finally {
    await session.close()
  }
})

test("an agent's message's line gives the bridge the time Envoy's stream stored its frame as stored_at", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory)
  try {
    const storedAt = new Date().toISOString().replace("Z", "456789Z")
    session.nats.emitRelay(SESSION, {
      subject: directSubject,
      raw: deliveryRaw,
      seq: 1,
      storedAt,
      reply: "_INBOX.agent",
    })
    await until("the agent's frame settling", () =>
      session.nats.repliesOn("_INBOX.agent").includes("done"),
    )
    const line = inbox.lines.find((each) => each.id === "evt-42")
    expect(line?.message).toBeUndefined()
    expect(line?.stored_at).toBe(storedAt)
  } finally {
    await session.close()
  }
})

test("a person's Send whose hold the bridge's settled line ends gets one write receipt at that line, though no event of its row ever comes", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "take_unrecorded")
  const session = await pane(directory)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the receipts connection", () => inbox.receipts[0])
    await actOnAttempt(KEY, () => undefined)
    expect(session.dispatchCalls).toEqual([["accept", MESSAGE, 1]])

    await inbox.settle()
    await until("the Send's frame settling", () =>
      session.nats.repliesOn("_INBOX.send").includes("done"),
    )
    await actOnAttempt(KEY, () => undefined)
    expect(session.dispatchCalls).toEqual([
      ["accept", MESSAGE, 1],
      ["written", MESSAGE, 1],
    ])
    expect((await readUserTurnState(userTurnStateFile(directory, SESSION))).receipt_states).toEqual(
      [[KEY, "confirmed"]],
    )

    await session.router().recover()
    expect(session.dispatchCalls).toEqual([
      ["accept", MESSAGE, 1],
      ["written", MESSAGE, 1],
    ])
    expect(session.replies).toEqual([])
  } finally {
    await session.close()
  }
})

test("a person's Send the bridge answers undecided stays not yet known: no refusal, no answer on Dispatch and no write receipt, then one take and one write receipt at the settled line, and its row's event after it posts no second one", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const session = await pane(directory)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the receipts connection", () => inbox.receipts[0])
    expect(session.nats.repliesOn("_INBOX.send")).toEqual(["received"])
    expect(session.dispatchCalls).toEqual([["accept", MESSAGE, 1]])
    expect(session.replies).toEqual([])
    expect(session.takes).toEqual([])

    await inbox.settle()
    await until("the Send's frame settling", () =>
      session.nats.repliesOn("_INBOX.send").includes("done"),
    )
    expect(session.nats.repliesOn("_INBOX.send")).toEqual(["received", "done"])
    expect(session.takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    expect(session.dispatchCalls).toEqual([
      ["accept", MESSAGE, 1],
      ["written", MESSAGE, 1],
    ])

    const uuid = inbox.send()?.uuid
    if (uuid === undefined) throw new Error("the bridge has no line of the Send")
    session.router().observe(liveRow(uuid))
    await until("the row recorded as the Send's", async () =>
      (await readUserTurnState(userTurnStateFile(directory, SESSION))).rows.some(
        ({ row, message_id }) => row === uuid && message_id === MESSAGE,
      ),
    )
    await actOnAttempt(KEY, () => undefined)
    expect(session.dispatchCalls).toEqual([
      ["accept", MESSAGE, 1],
      ["written", MESSAGE, 1],
    ])
    expect(session.replies).toEqual([])
  } finally {
    await session.close()
  }
})

function watchedFiles(events: string[]): RowSyncFiles {
  return {
    stat: (path) => stat(path),
    async open(path) {
      const handle = await open(path, "r")
      events.push(`open ${basename(path)}`)
      return {
        stat: () => handle.stat(),
        read: (buffer, offset, length, position) => handle.read(buffer, offset, length, position),
        sync: async () => {
          events.push(`fsync ${basename(path)}`)
          await handle.sync()
        },
        close: () => handle.close(),
      }
    },
  }
}

test("a receipt-capable bridge that reports no take, as when its fsync failed, leaves the Send held: the plugin makes no fsync of the transcript and posts no write receipt", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const transcript = join(directory, "transcript.jsonl")
  const events: string[] = []
  const session = await pane(directory, undefined, {
    rowSync: () => claudeTranscriptRowSync(async () => transcript, watchedFiles(events)),
  })
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the receipts connection", () => inbox.receipts[0])
    const uuid = inbox.send()?.uuid
    if (uuid === undefined) throw new Error("the bridge has no line of the Send")
    await writeFile(
      transcript,
      `${JSON.stringify({ type: "user", uuid, message: { role: "user" } })}\n`,
    )
    session.router().observe(liveRow(uuid))
    await until("the Send's write saved", async () =>
      (await readUserTurnState(userTurnStateFile(directory, SESSION))).receipt_states?.some(
        ([key, status]) => key === KEY && status === "written",
      ),
    )
    expect(events).toEqual([])
    expect(session.dispatchCalls).toEqual([["accept", MESSAGE, 1]])
    expect(session.nats.repliesOn("_INBOX.send")).toEqual(["received"])
    expect(session.replies).toEqual([])
  } finally {
    await session.close()
  }
})

test("a receipt-capable bridge's hold of a person's Send whose take it could not save posts no write receipt on the Send's own row, and exactly one at the bridge's settled line", async () => {
  const directory = scratch()
  const answer = Promise.withResolvers<void>()
  const inbox = await bridge(join(directory, "inbox.sock"), "take_unrecorded", answer.promise)
  const session = await pane(directory)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    const sent = await until("the bridge's line of the Send", () => inbox.send())
    session.router().observe(liveRow(sent.uuid))
    answer.resolve()
    await until("the receipts connection", () => inbox.receipts[0])
    await actOnAttempt(KEY, () => undefined)
    expect(session.dispatchCalls).toEqual([["accept", MESSAGE, 1]])

    await inbox.settle()
    await until("the write receipt", () =>
      session.dispatchCalls.some(([write]) => write === "written"),
    )
    await until("the Send's frame settling", () =>
      session.nats.repliesOn("_INBOX.send").includes("done"),
    )
    await actOnAttempt(KEY, () => undefined)
    expect(session.dispatchCalls).toEqual([
      ["accept", MESSAGE, 1],
      ["written", MESSAGE, 1],
    ])
  } finally {
    await session.close()
  }
})

test("a receipt-capable bridge's take of a person's Send that comes after the Send's own row posts the write receipt then, and none on the row alone", async () => {
  const directory = scratch()
  const answer = Promise.withResolvers<void>()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok", answer.promise)
  const session = await pane(directory)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    const sent = await until("the bridge's line of the Send", () => inbox.send())
    session.router().observe(liveRow(sent.uuid))
    await actOnAttempt(KEY, () => undefined)
    expect(session.dispatchCalls).toEqual([["accept", MESSAGE, 1]])

    answer.resolve()
    await until("the write receipt", () =>
      session.dispatchCalls.some(([write]) => write === "written"),
    )
    await until("the Send's frame settling", () =>
      session.nats.repliesOn("_INBOX.send").includes("done"),
    )
    await actOnAttempt(KEY, () => undefined)
    expect(session.dispatchCalls).toEqual([
      ["accept", MESSAGE, 1],
      ["written", MESSAGE, 1],
    ])
  } finally {
    await session.close()
  }
})

test("a receipt-capable bridge's refusal of a held person's Send whose own row came posts no write receipt", async () => {
  const directory = scratch()
  const answer = Promise.withResolvers<void>()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided", answer.promise)
  const session = await pane(directory)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    const sent = await until("the bridge's line of the Send", () => inbox.send())
    session.router().observe(liveRow(sent.uuid))
    answer.resolve()
    await until("the receipts connection", () => inbox.receipts[0])
    await inbox.refuse(1)
    await until("the refusal's acknowledgement", () =>
      inbox.lines.some((line) => line.kind === "ack"),
    )
    await actOnAttempt(KEY, () => undefined)
    expect(session.dispatchCalls).toEqual([["accept", MESSAGE, 1]])
  } finally {
    await session.close()
  }
})

const CANNOT_TELL = {
  target: expect.objectContaining({ id: MESSAGE, attempt: 1 }),
  result: { error: NATIVE_WRITE_UNKNOWN_REPLY, reason: "transcript_unread", followUp: false },
}

type Pane = Awaited<ReturnType<typeof pane>>
type Bridge = Awaited<ReturnType<typeof bridge>>

async function answeredUnread(session: Pane, inbox: Bridge, watched = true): Promise<Line> {
  expect(await session.deliver(1)).toBe("nak")
  if (watched) await until("the receipts connection of the watch", () => inbox.receipts[0])
  await session.router().recover()
  expect(session.replies).toEqual([CANNOT_TELL])
  const sent = inbox.send()
  if (sent === undefined) throw new Error("the bridge has no line of the Send")
  return sent
}

async function attemptQuiet(inbox: Bridge, acks: number) {
  await until(
    "the acknowledgement",
    () => inbox.lines.filter((line) => line.kind === "ack").length >= acks,
  )
  await actOnAttempt(KEY, () => undefined)
}

for (const order of ["the settled line, then the row", "the row, then the settled line"] as const) {
  test(`a Send the bridge answered transcript_unread gets one write receipt at the bridge's late settled line, after the cannot-tell reply that ended its reservation (${order})`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
    const session = await pane(directory)
    try {
      const sent = await answeredUnread(session, inbox)
      if (order === "the settled line, then the row") {
        await inbox.settle()
        await attemptQuiet(inbox, 1)
        expect(session.dispatchCalls.filter(([call]) => call === "written")).toEqual([
          ["written", MESSAGE, 1],
        ])
        session.router().observe(liveRow(sent.uuid))
      } else {
        session.router().observe(liveRow(sent.uuid))
        await actOnAttempt(KEY, () => undefined)
        expect(session.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
        await inbox.settle()
      }
      await attemptQuiet(inbox, 1)
      await session.router().recover()
      expect(session.posts).toEqual([
        ["reply", CANNOT_TELL.result],
        ["written", MESSAGE, 1],
      ])
    } finally {
      await session.close()
    }
  })
}

test("a Send whose own row comes before the cannot-tell reply gets the write receipt at the bridge's late settled line, and no cannot-tell reply", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
  const session = await pane(directory)
  try {
    expect(await session.deliver(1)).toBe("nak")
    const sent = await until("the bridge's line of the Send", () => inbox.send())
    session.router().observe(liveRow(sent.uuid))
    await session.router().recover()
    expect(session.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
    await inbox.settle()
    await until("the write receipt", () =>
      session.dispatchCalls.some(([call]) => call === "written"),
    )
    await attemptQuiet(inbox, 1)
    await session.router().recover()
    expect(session.dispatchCalls.filter(([call]) => call === "written")).toEqual([
      ["written", MESSAGE, 1],
    ])
    expect(session.replies).toEqual([])
  } finally {
    await session.close()
  }
})

test("a late settled line of a Send answered transcript_unread whose own row never comes posts one write receipt, after the cannot-tell reply, which stays as posted", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
  const session = await pane(directory)
  try {
    await answeredUnread(session, inbox)
    expect(session.posts).toEqual([["reply", CANNOT_TELL.result]])
    await inbox.settle()
    await attemptQuiet(inbox, 1)
    expect(session.posts).toEqual([
      ["reply", CANNOT_TELL.result],
      ["written", MESSAGE, 1],
    ])
    await until(
      "the watch's end saved",
      async () => (await session.savedLateWrites()) === undefined,
    )
    await session.router().recover()
    expect(session.posts).toEqual([
      ["reply", CANNOT_TELL.result],
      ["written", MESSAGE, 1],
    ])
  } finally {
    await session.close()
  }
})

test("a late settled line that comes before the cannot-tell reply of a Send answered transcript_unread posts one write receipt once that reply is recorded, after it", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
  const session = await pane(directory)
  try {
    expect(await session.deliver(1)).toBe("nak")
    await until("the receipts connection of the watch", () => inbox.receipts[0])
    await inbox.settle()
    await attemptQuiet(inbox, 1)
    expect(session.posts).toEqual([])
    await session.router().recover()
    await actOnAttempt(KEY, () => undefined)
    expect(session.posts).toEqual([
      ["reply", CANNOT_TELL.result],
      ["written", MESSAGE, 1],
    ])
    await session.router().recover()
    expect(session.posts).toEqual([
      ["reply", CANNOT_TELL.result],
      ["written", MESSAGE, 1],
    ])
  } finally {
    await session.close()
  }
})

test("control: a Send answered transcript_unread whose bridge sends no late line posts no write receipt on its own row, and the cannot-tell reply stands", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
  const session = await pane(directory)
  try {
    const sent = await answeredUnread(session, inbox, false)
    session.router().observe(liveRow(sent.uuid))
    await actOnAttempt(KEY, () => undefined)
    await session.router().recover()
    expect(session.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
    expect(session.replies).toEqual([CANNOT_TELL])
  } finally {
    await session.close()
  }
})

test("a late refused line of a Send answered transcript_unread posts the refusal in place of the cannot-tell reply, and no write receipt", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
  const session = await pane(directory)
  try {
    await answeredUnread(session, inbox)
    await inbox.refuse(1)
    await until("the refusal", () => session.replies.length === 2)
    await attemptQuiet(inbox, 1)
    await session.router().recover()
    expect(session.replies).toEqual([
      CANNOT_TELL,
      {
        target: expect.objectContaining({ id: MESSAGE, attempt: 1 }),
        result: { error: NATIVE_WRITE_REFUSED_REPLY, followUp: true },
      },
    ])
    expect(session.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
  } finally {
    await session.close()
  }
})

test("a late refused line naming a lasting drop of a Send answered transcript_unread posts the drop's given-up reply, and no write receipt", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
  const session = await pane(directory)
  try {
    await answeredUnread(session, inbox)
    await inbox.refuse(1, "a UserPromptSubmit hook blocked it", "hook")
    await until("the refusal", () => session.replies.length === 2)
    await attemptQuiet(inbox, 1)
    expect(session.replies).toEqual([
      CANNOT_TELL,
      {
        target: expect.objectContaining({ id: MESSAGE, attempt: 1 }),
        result: { error: GIVEN_UP_REPLIES.hook, followUp: true },
      },
    ])
    expect(session.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
  } finally {
    await session.close()
  }
})

test("a held person's Send the bridge's transcript_unread line names gets the cannot-tell reply once, no failure notice and no second hand-over, and the line is acknowledged with no count", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const session = await pane(directory)
  try {
    const sent = await unreadAtBridge(session, inbox)
    expect(inbox.lines.filter((line) => line.kind === "ack")).toEqual([
      { kind: "ack", id: sent.id, uuid: sent.uuid, of: "transcript_unread" },
    ])
    await session.router().recover()
    expect(session.replies).toEqual([CANNOT_TELL])
    expect(session.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
    expect(inbox.sends()).toHaveLength(1)
    expect(inbox.notices()).toEqual([])
  } finally {
    await session.close()
  }
})

for (const row of ["its own row came", "no event of its row came"] as const) {
  test(`a Send the bridge's transcript_unread line names gets one write receipt at the bridge's later settled line, after the cannot-tell reply (${row})`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
    const session = await pane(directory)
    try {
      const sent = await unreadAtBridge(session, inbox)
      if (row === "its own row came") session.router().observe(liveRow(sent.uuid))
      await inbox.settle()
      await attemptQuiet(inbox, 2)
      await session.router().recover()
      expect(session.posts).toEqual([
        ["reply", CANNOT_TELL.result],
        ["written", MESSAGE, 1],
      ])
    } finally {
      await session.close()
    }
  })
}

test("a held Send whose own row comes while the cannot-tell reply of the bridge's transcript_unread line is posted gets one write receipt at the bridge's later settled line, after that reply", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const replyPosts = new ReplyPosts()
  replyPosts.mode = "wait"
  const session = await pane(directory, undefined, { replyPosts })
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the receipts connection", () => inbox.receipts[0])
    const sent = await until("the bridge's line of the Send", () => inbox.send())
    await inbox.unread()
    await until("the cannot-tell reply's post", () => replyPosts.held === 1)
    session.router().observe(liveRow(sent.uuid))
    replyPosts.gate.resolve()
    await until("the acknowledgement", () => inbox.lines.some((line) => line.kind === "ack"))
    expect(session.posts).toEqual([["reply", CANNOT_TELL.result]])
    await inbox.settle()
    await attemptQuiet(inbox, 2)
    await session.router().recover()
    expect(session.posts).toEqual([
      ["reply", CANNOT_TELL.result],
      ["written", MESSAGE, 1],
    ])
  } finally {
    await session.close()
  }
})

test("a held Send whose own row a failure saved by an earlier run holds gets the cannot-tell reply at the next recovery pass after the bridge's settled line, which is taken, and no write receipt", async () => {
  const directory = scratch()
  const transcript = await savedDirectoryFailure(directory)
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const session = await pane(directory, undefined, {
    rowSync: () => claudeTranscriptRowSync(async () => transcript, watchedFiles([])),
  })
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the receipts connection", () => inbox.receipts[0])
    const sent = await until("the bridge's line of the Send", () => inbox.send())
    await writeFile(transcript, userRow(sent.uuid))
    session.router().observe(liveRow(sent.uuid))
    await until("the Send's row held", () => session.state().rowUnsynced(KEY))
    await inbox.settle()
    await until("the settled line's acknowledgement", () =>
      inbox.lines.some((line) => line.kind === "ack"),
    )
    expect(await session.nats.settled("_INBOX.send")).toBe("nak")
    await actOnAttempt(KEY, () => undefined)
    expect(session.posts).toEqual([])
    await session.router().recover()
    expect(session.posts).toEqual([["reply", CANNOT_TELL.result]])
    expect(inbox.lines.filter((line) => line.kind === "ack")).toEqual([
      { kind: "ack", id: sent.id, uuid: sent.uuid, of: "settled" },
    ])
    await session.router().recover()
    expect(session.posts).toEqual([["reply", CANNOT_TELL.result]])
  } finally {
    await session.close()
  }
})

for (const source of ["the answer to its line", "a receipts line"] as const) {
  test(`a Send the bridge said transcript_unread of in ${source}, whose own row a failure saved by an earlier run holds, gets no write receipt at the bridge's later settled line, and the cannot-tell reply stands`, async () => {
    const directory = scratch()
    const transcript = await savedDirectoryFailure(directory)
    const answered = source === "the answer to its line"
    const inbox = await bridge(
      join(directory, "inbox.sock"),
      answered ? "transcript_unread" : "undecided",
    )
    const session = await pane(directory, undefined, {
      rowSync: () => claudeTranscriptRowSync(async () => transcript, watchedFiles([])),
    })
    try {
      const sent = answered
        ? await answeredUnread(session, inbox)
        : await unreadAtBridge(session, inbox)
      await writeFile(transcript, userRow(sent.uuid))
      await inbox.settle()
      await attemptQuiet(inbox, answered ? 1 : 2)
      await until(
        "the watch's end saved",
        async () => (await session.savedLateWrites()) === undefined,
      )
      await session.router().recover()
      expect(session.posts).toEqual([["reply", CANNOT_TELL.result]])
      expect(session.warnings).toContainEqual(expect.stringContaining("proves no write"))
    } finally {
      await session.close()
    }
  })
}

async function savedDirectoryFailure(directory: string): Promise<string> {
  const transcript = join(directory, "transcript.jsonl")
  await writeFile(transcript, "")
  const { dev, ino } = await stat(transcript)
  const file = userTurnStateFile(directory, SESSION)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    JSON.stringify({
      handled: [],
      commands: [],
      rows: [],
      row_sync_failures: [{ file: `${dev}:${ino}`, size: 0, directory: true }],
    }),
  )
  return transcript
}

function userRow(uuid: string): string {
  return `${JSON.stringify({ type: "user", uuid, message: { role: "user" } })}\n`
}

test("a held Send whose own row the plugin recorded gets the cannot-tell reply once at the bridge's transcript_unread line, and one write receipt at its later settled line", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const session = await pane(directory)
  try {
    await unreadAtBridge(session, inbox, (sent) => rowRecorded(session, directory, sent))
    await inbox.settle()
    await until("the write receipt", () =>
      session.dispatchCalls.some(([call]) => call === "written"),
    )
    await attemptQuiet(inbox, 2)
    await session.router().recover()
    expect(session.dispatchCalls.filter(([call]) => call === "written")).toEqual([
      ["written", MESSAGE, 1],
    ])
    expect(session.replies).toEqual([CANNOT_TELL])
  } finally {
    await session.close()
  }
})

test("a Send whose own row the plugin recorded before the bridge answered its line transcript_unread gets the cannot-tell reply once, and one write receipt at the bridge's later settled line", async () => {
  const directory = scratch()
  const answered = Promise.withResolvers<void>()
  const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread", answered.promise)
  const session = await pane(directory)
  try {
    const delivered = session.deliver(1)
    const sent = await until("the Send's line", () => inbox.send())
    await rowRecorded(session, directory, sent)
    answered.resolve()
    expect(await delivered).toBe("nak")
    await until("the receipts connection of the watch", () => inbox.receipts[0])
    const held = Promise.withResolvers<void>()
    const holding = actOnAttempt(KEY, () => held.promise)
    await session.router().recover()
    held.resolve()
    await holding
    await actOnAttempt(KEY, () => undefined)
    expect(session.replies).toEqual([CANNOT_TELL])
    await inbox.settle()
    await until("the write receipt", () =>
      session.dispatchCalls.some(([call]) => call === "written"),
    )
    await attemptQuiet(inbox, 1)
    await session.router().recover()
    expect(session.dispatchCalls.filter(([call]) => call === "written")).toEqual([
      ["written", MESSAGE, 1],
    ])
    expect(session.replies).toEqual([CANNOT_TELL])
  } finally {
    await session.close()
  }
})

async function rowRecorded(session: Pane, directory: string, sent: Line): Promise<void> {
  session.router().observe(liveRow(sent.uuid))
  await until("the Send's write saved", async () =>
    (await readUserTurnState(userTurnStateFile(directory, SESSION))).receipt_states?.some(
      ([key, status]) => key === KEY && status === "written",
    ),
  )
}

async function unreadAtBridge(
  session: Pane,
  inbox: Bridge,
  before?: (sent: Line) => Promise<void>,
): Promise<Line> {
  session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
  await until("the receipts connection", () => inbox.receipts[0])
  expect(inbox.lines.find((line) => line.kind === "receipts")?.reads).toEqual([
    "transcript_unread",
    "taken",
    "rehand",
    "handoff",
  ])
  const sent = inbox.send()
  if (sent === undefined) throw new Error("the bridge has no line of the Send")
  await before?.(sent)
  await inbox.unread()
  await until("the acknowledgement", () => inbox.lines.some((line) => line.kind === "ack"))
  expect(session.replies).toEqual([CANNOT_TELL])
  return sent
}

const TAKEN_ROW_UNSAVED = { reason: "row_unsaved" }

const LATE_TAKES = [
  [
    "answer",
    "a Send the bridge answered transcript_unread with no report, whose echo then proves its take,",
  ],
  [
    "line",
    "a held Send whose transcript_unread line at its row's stalled sync carried no report, whose take a result naming it then proves,",
  ],
] as const

async function unreadUnreported(surface: "answer" | "line", options?: Parameters<typeof pane>[2]) {
  const directory = scratch()
  const inbox = await bridge(
    join(directory, "inbox.sock"),
    surface === "answer" ? "transcript_unread" : "take_unrecorded",
  )
  const session = await pane(directory, undefined, options)
  try {
    const sent =
      surface === "answer"
        ? await answeredUnread(session, inbox)
        : await unreadAtBridge(session, inbox)
    return { inbox, session, sent }
  } catch (error) {
    await session.close()
    throw error
  }
}

for (const [surface, send] of LATE_TAKES) {
  test(`${send} gets one taken receipt with the report row_unsaved over the cannot-tell reply at the bridge's taken line, which is acknowledged`, async () => {
    const { inbox, session } = await unreadUnreported(surface)
    try {
      await inbox.taken()
      await until("the taken receipt", () => session.posts.some(([post]) => post === "taken"))
      await until("the taken line's acknowledgement", () => inbox.takenAcks().length === 1)
      await session.router().recover()
      await actOnAttempt(KEY, () => undefined)
      expect(session.posts).toEqual([
        ["reply", CANNOT_TELL.result],
        ["taken", MESSAGE, 1, TAKEN_ROW_UNSAVED],
      ])
    } finally {
      await session.close()
    }
  })

  test(`${send} and whose row then syncs gets one write receipt at the bridge's settled line, after the taken receipt, and no second`, async () => {
    const { inbox, session } = await unreadUnreported(surface)
    try {
      await inbox.taken()
      await until("the taken receipt", () => session.posts.some(([post]) => post === "taken"))
      await inbox.settle()
      await until("the write receipt", () => session.posts.some(([post]) => post === "written"))
      await until(
        "the watch's end saved",
        async () => (await session.savedLateWrites()) === undefined,
      )
      await session.router().recover()
      await actOnAttempt(KEY, () => undefined)
      expect(session.posts).toEqual([
        ["reply", CANNOT_TELL.result],
        ["taken", MESSAGE, 1, TAKEN_ROW_UNSAVED],
        ["written", MESSAGE, 1],
      ])
    } finally {
      await session.close()
    }
  })
}

test("a taken line that comes again, as after an ack the bridge lost, posts no second taken receipt", async () => {
  const { inbox, session } = await unreadUnreported("answer")
  try {
    await inbox.taken()
    await inbox.taken()
    await until("both taken lines' acknowledgements", () => inbox.takenAcks().length === 2)
    await session.router().recover()
    await actOnAttempt(KEY, () => undefined)
    expect(session.posts).toEqual([
      ["reply", CANNOT_TELL.result],
      ["taken", MESSAGE, 1, TAKEN_ROW_UNSAVED],
    ])
  } finally {
    await session.close()
  }
})

for (const [report, order] of [
  ["the report", "recovery, then the taken line"],
  ["the report", "the taken line, then recovery"],
  ["no report", "the taken line, then recovery"],
] as const) {
  test(`a Send the bridge answered transcript_unread with ${report} gets one taken receipt, and no cannot-tell reply, at ${order}`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
    if (report === "the report") inbox.reportTake(TAKEN_ROW_UNSAVED)
    const session = await pane(directory)
    try {
      expect(await session.deliver(1)).toBe("nak")
      await until("the receipts connection of the watch", () => inbox.receipts[0])
      if (order === "recovery, then the taken line") {
        await session.router().recover()
        expect(session.posts).toEqual([["taken", MESSAGE, 1, TAKEN_ROW_UNSAVED]])
      }
      await inbox.taken()
      await until("the taken line's acknowledgement", () => inbox.takenAcks().length === 1)
      await session.router().recover()
      await actOnAttempt(KEY, () => undefined)
      expect(session.posts).toEqual([["taken", MESSAGE, 1, TAKEN_ROW_UNSAVED]])
      expect(session.replies).toEqual([])
    } finally {
      await session.close()
    }
  })
}

async function handoffAcknowledged(inbox: Bridge): Promise<void> {
  await inbox.handoff()
  await until("the handoff line's acknowledgement", () =>
    inbox.lines.some((line) => line.kind === "ack" && line.of === "handoff"),
  )
}

for (const [surface, send] of LATE_TAKES) {
  test(`${send} gets its taken receipt from the session that accepted it at a taken line after a /clear, which is acknowledged once, as a handoff line after it is`, async () => {
    const { inbox, session } = await unreadUnreported(surface)
    try {
      session.clearSession("ses_cleared")
      await inbox.taken()
      await until("the taken line's acknowledgement", () => inbox.takenAcks().length === 1)
      await handoffAcknowledged(inbox)
      await actOnAttempt(KEY, () => undefined)
      expect(session.posts).toEqual([
        ["reply", CANNOT_TELL.result],
        ["taken", MESSAGE, 1, TAKEN_ROW_UNSAVED],
      ])
      expect(inbox.takenAcks()).toHaveLength(1)
      expect(inbox.receipts).toHaveLength(1)
    } finally {
      await session.close()
    }
  })
}

const FINAL_REFUSALS = [
  [
    "403 ACCEPT_FORBIDDEN",
    () =>
      new DispatchServiceError(
        "ACCEPT_FORBIDDEN",
        403,
        "only the accepting session may confirm its transcript write",
      ),
  ],
  ["404 MESSAGE_NOT_FOUND", () => new DispatchServiceError("MESSAGE_NOT_FOUND", 404, "not found")],
] as const

for (const [refusal, error] of [
  ...FINAL_REFUSALS,
  [
    "its own 400 MESSAGE_INPUT",
    () =>
      new DispatchServiceError(
        "MESSAGE_INPUT",
        400,
        "taken with reason row_unsaved carries no other field",
      ),
  ],
] as const) {
  test(`a taken line whose taken receipt Dispatch refuses with ${refusal} is acknowledged once with nothing posted, as a handoff line after it is`, async () => {
    const { inbox, session } = await unreadUnreported("answer")
    try {
      session.refuseTaken(error, Number.POSITIVE_INFINITY)
      await inbox.taken()
      await until(
        "the taken line's acknowledgement, or a reopened receipts connection",
        () => inbox.takenAcks().length === 1 || inbox.receipts.length > 1,
      )
      expect(inbox.receipts).toHaveLength(1)
      await handoffAcknowledged(inbox)
      await actOnAttempt(KEY, () => undefined)
      expect(session.posts).toEqual([["reply", CANNOT_TELL.result]])
      expect(session.warnings).toContainEqual(
        expect.stringContaining(`Dispatch refused the taken receipt of attempt ${KEY} for good`),
      )
      expect(inbox.takenAcks()).toHaveLength(1)
      expect(inbox.receipts).toHaveLength(1)
    } finally {
      await session.close()
    }
  })
}

test("a taken line whose taken receipt Dispatch's router answers 404 NO_ROUTE waits on the open receipts connection, which acknowledges a handoff line after it, and its receipt posts once the route answers", async () => {
  const { inbox, session } = await unreadUnreported("answer", { manualRetries: true })
  try {
    session.refuseTaken(() => new DispatchServiceError("NO_ROUTE", 404, "no route for POST"), 2)
    await inbox.taken()
    await until(
      "the taken receipt's next try, or a reopened receipts connection",
      () => session.retriesWaiting() > 0 || inbox.receipts.length > 1,
    )
    expect(inbox.receipts).toHaveLength(1)
    await handoffAcknowledged(inbox)
    expect(inbox.takenAcks()).toEqual([])
    session.retryNow()
    await until("the taken receipt's next try", () => session.retriesWaiting() > 0)
    expect(inbox.takenAcks()).toEqual([])
    session.retryNow()
    await until("the taken line's acknowledgement", () => inbox.takenAcks().length === 1)
    await actOnAttempt(KEY, () => undefined)
    expect(session.posts).toEqual([
      ["reply", CANNOT_TELL.result],
      ["taken", MESSAGE, 1, TAKEN_ROW_UNSAVED],
    ])
    expect(inbox.takenAcks()).toHaveLength(1)
    expect(inbox.receipts).toHaveLength(1)
    expect(
      session.warnings.filter((line) =>
        line.includes(`has no route for the taken receipt of attempt ${KEY}`),
      ),
    ).toHaveLength(1)
  } finally {
    await session.close()
  }
})

test("a taken line whose taken receipt fails short of Dispatch's answer comes again on the reopened connection and posts its receipt once", async () => {
  const { inbox, session } = await unreadUnreported("answer")
  try {
    session.refuseTaken(() => new Error("Dispatch gave no answer"), 1)
    await inbox.taken()
    await until("the taken receipt", () => session.posts.some(([post]) => post === "taken"))
    await until("the taken line's acknowledgement", () => inbox.takenAcks().length === 1)
    await actOnAttempt(KEY, () => undefined)
    expect(session.posts).toEqual([
      ["reply", CANNOT_TELL.result],
      ["taken", MESSAGE, 1, TAKEN_ROW_UNSAVED],
    ])
    expect(inbox.receipts).toHaveLength(2)
  } finally {
    await session.close()
  }
})

test("a taken line of a restored Send whose write no answer of the restarted plugin left unknown is acknowledged once, and the receipts connection stays open", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
  const first = await pane(directory)
  try {
    expect(await first.deliver(1)).toBe("nak")
    await until("the receipts connection of the watch", () => inbox.receipts[0])
    await until("the watch saved", async () => (await first.savedLateWrites())?.length === 1)
    await until("the watch's hold saved", async () => (await first.savedHolds())?.length === 1)
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
  const opened = inbox.receipts.length
  const second = await pane(directory)
  try {
    await until("the reopened receipts connection", () => inbox.receipts.length > opened)
    await inbox.taken()
    await until("the taken line's acknowledgement", () => inbox.takenAcks().length === 1)
    await actOnAttempt(KEY, () => undefined)
    expect(inbox.receipts).toHaveLength(opened + 1)
    expect([...first.posts, ...second.posts]).toEqual([])
  } finally {
    await second.close()
  }
})

test("a held Send whose transcript_unread line comes after a /clear gets one write receipt from the session that accepted it at the bridge's settled line, and its watch ends", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "take_unrecorded")
  const session = await pane(directory)
  try {
    await unreadAtBridge(session, inbox, async () => session.clearSession("ses_cleared"))
    await inbox.settle()
    await until("the write receipt", () => session.posts.some(([post]) => post === "written"))
    await until(
      "the watch's end saved",
      async () => (await session.savedLateWrites()) === undefined,
    )
    await session.router().recover()
    await actOnAttempt(KEY, () => undefined)
    expect(session.posts).toEqual([
      ["reply", CANNOT_TELL.result],
      ["written", MESSAGE, 1],
    ])
  } finally {
    await session.close()
  }
})

test("a Send the bridge answered taken whose settled line comes after a /clear gets one write receipt from the session that accepted it", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the Send's frame settling", () =>
      session.nats.repliesOn("_INBOX.send").includes("done"),
    )
    await actOnAttempt(KEY, () => undefined)
    session.clearSession("ses_cleared")
    await inbox.settle()
    await until("the write receipt", () => session.posts.some(([post]) => post === "written"))
    await until("the watch's end saved", async () => (await session.savedHolds()) === undefined)
    await session.router().recover()
    await actOnAttempt(KEY, () => undefined)
    expect(session.posts).toEqual([["written", MESSAGE, 1]])
  } finally {
    await session.close()
  }
})

for (const [refusal, error] of FINAL_REFUSALS) {
  test(`a watched Send whose write receipt Dispatch refuses with ${refusal} at the bridge's settled line posts none, says so, and its watch ends`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "take_unrecorded")
    const session = await pane(directory)
    try {
      await unreadAtBridge(session, inbox)
      session.refuseWritten(error, Number.POSITIVE_INFINITY)
      await inbox.settle()
      await until(
        "the watch's end saved",
        async () => (await session.savedLateWrites()) === undefined,
      )
      await attemptQuiet(inbox, 2)
      expect(session.warnings).toContainEqual(
        expect.stringContaining(`Dispatch refused the write receipt of attempt ${KEY} for good`),
      )
      expect(session.posts).toEqual([["reply", CANNOT_TELL.result]])
      expect(
        inbox.lines.filter((line) => line.kind === "ack" && line.of === "settled"),
      ).toHaveLength(1)
    } finally {
      await session.close()
    }
  })
}

for (const postsAs of [undefined, "ses_cleared"] as const) {
  test(`a watched Send whose write receipt fails short of Dispatch's answer at the bridge's settled line keeps its watch saved, and the restarted plugin${postsAs === undefined ? "" : " that posts as another session"} posts the receipt once`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "take_unrecorded")
    const first = await pane(directory)
    try {
      await unreadAtBridge(first, inbox)
      first.refuseWritten(() => new Error("Dispatch gave no answer"), 1)
      await inbox.settle()
      await until("the failed write receipt", () =>
        first.warnings.some((line) =>
          line.includes(`could not confirm the native write of attempt ${KEY}`),
        ),
      )
      await actOnAttempt(KEY, () => undefined)
      expect(await first.savedLateWrites()).toEqual([
        expect.objectContaining({ key: KEY, actor: SESSION, take: true }),
      ])
    } finally {
      await first.close()
      resetUserTurnAcceptsForTests()
    }
    const second = await pane(directory, undefined, postsAs === undefined ? {} : { postsAs })
    try {
      await until(
        "the write receipt, or its failure",
        () =>
          second.posts.some(([post]) => post === "written") ||
          second.warnings.some((line) => line.includes("could not confirm the native write")),
      )
      expect(
        second.warnings.filter((line) => line.includes("could not confirm the native write")),
      ).toEqual([])
      await until(
        "the watch's end saved",
        async () => (await second.savedLateWrites()) === undefined,
      )
      expect([...first.posts, ...second.posts]).toEqual([
        ["reply", CANNOT_TELL.result],
        ["written", MESSAGE, 1],
      ])
    } finally {
      await second.close()
    }
  })
}

const STOP_WORDS = "withdrawn by a stop of turn turn-1"
const WITHDREW = {
  target: expect.objectContaining({ id: MESSAGE, attempt: 1 }),
  result: { error: bridgeWithdrewReply(STOP_WORDS), followUp: true },
}

for (const withdrawn of [true, false] as const) {
  test(
    withdrawn
      ? "a late refused line that says a Stop withdrew a Send answered transcript_unread posts the bridge's withdrawal with the Stop's words in place of the cannot-tell reply, and no write receipt"
      : "control: a late refused line with a Stop's words and no word that a Stop withdrew the Send posts that Claude Code never took it",
    async () => {
      const directory = scratch()
      const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
      const session = await pane(directory)
      try {
        await answeredUnread(session, inbox)
        if (withdrawn) await inbox.withdraw(1, STOP_WORDS)
        else await inbox.refuse(1, STOP_WORDS)
        await until("the refusal", () => session.replies.length === 2)
        await attemptQuiet(inbox, 1)
        await session.router().recover()
        expect(session.replies).toEqual([
          CANNOT_TELL,
          withdrawn
            ? WITHDREW
            : {
                target: expect.objectContaining({ id: MESSAGE, attempt: 1 }),
                result: { error: NATIVE_WRITE_REFUSED_REPLY, followUp: true },
              },
        ])
        expect(session.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
      } finally {
        await session.close()
      }
    },
  )
}

const ROW_FIRST = "the row before the restart, the settled line after"
for (const order of [ROW_FIRST, "the settled line before the restart, the row after"] as const) {
  test(`a Send the bridge answered transcript_unread gets one write receipt at the bridge's late settled line, across a restart of the plugin (${order})`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
    const first = await pane(directory)
    let sent: Line
    try {
      sent = await answeredUnread(first, inbox)
      if (order === ROW_FIRST) {
        first.router().observe(liveRow(sent.uuid))
        await until("the row's arrival saved", async () =>
          (await first.savedLateWrites())?.some(({ row }) => row),
        )
        await attemptQuiet(inbox, 0)
        expect(first.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
      } else {
        await inbox.settle()
        await attemptQuiet(inbox, 1)
        expect(first.dispatchCalls.filter(([call]) => call === "written")).toEqual([
          ["written", MESSAGE, 1],
        ])
        await until(
          "the watch's end saved",
          async () => (await first.savedLateWrites()) === undefined,
        )
      }
    } finally {
      await first.close()
      resetUserTurnAcceptsForTests()
    }
    const opened = inbox.receipts.length
    const second = await pane(directory)
    try {
      if (order === ROW_FIRST) {
        await until("the reopened receipts connection", () => inbox.receipts.length > opened)
        await inbox.settle()
        await until("the write receipt", () =>
          second.dispatchCalls.some(([call]) => call === "written"),
        )
        await attemptQuiet(inbox, 1)
        await until(
          "the watch's end saved",
          async () => (await second.savedLateWrites()) === undefined,
        )
      } else {
        second.router().observe(liveRow(sent.uuid))
        await actOnAttempt(KEY, () => undefined)
      }
      await second.router().recover()
      expect([...first.posts, ...second.posts]).toEqual([
        ["reply", CANNOT_TELL.result],
        ["written", MESSAGE, 1],
      ])
    } finally {
      await second.close()
    }
  })
}

test("a server restarted after the cannot-tell reply posts the bridge's withdrawal at a late refused line that says a Stop withdrew the Send, and no write receipt", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
  const first = await pane(directory)
  try {
    const sent = await answeredUnread(first, inbox)
    expect(await first.savedLateWrites()).toEqual([
      { key: KEY, uuid: sent.uuid, actor: SESSION, row: false, take: false },
    ])
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
  const opened = inbox.receipts.length
  const second = await pane(directory)
  try {
    await until("the reopened receipts connection", () => inbox.receipts.length > opened)
    await inbox.withdraw(1, STOP_WORDS)
    await until("the withdrawal reply", () => second.replies.length === 1)
    await attemptQuiet(inbox, 1)
    await second.router().recover()
    expect(second.replies).toEqual([WITHDREW])
    expect(second.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
    expect(await second.savedLateWrites()).toBeUndefined()
  } finally {
    await second.close()
  }
})

test("a Stop whose bridge answer withdrew a Send answered transcript_unread names its watched attempt, and the bridge's later refused line posts nothing more", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
  const session = await pane(directory, undefined, { stops: true })
  try {
    await answeredUnread(session, inbox)
    inbox.answerWith("withdrawn")
    expect(await session.turnStop().stopTurn("bridge-turn")).toEqual({
      outcome: "stopped",
      withdrawn: [MESSAGE],
      withdrawn_attempts: [1],
    })
    expect(
      (await readUserTurnState(userTurnStateFile(directory, SESSION))).withdrawn?.map(
        ([key]) => key,
      ),
    ).toEqual([KEY])
    await inbox.withdraw(1, STOP_WORDS)
    await attemptQuiet(inbox, 1)
    await until(
      "the watch's end saved",
      async () => (await session.savedLateWrites()) === undefined,
    )
    await session.router().recover()
    expect(session.replies).toEqual([CANNOT_TELL])
    expect(session.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
  } finally {
    await session.close()
  }
})

test("a refused line that says a Stop withdrew a watched Send waits for that Stop's answer, which names the Send", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
  const session = await pane(directory, undefined, { stops: true })
  try {
    await answeredUnread(session, inbox)
    const answered = Promise.withResolvers<void>()
    inbox.holdStops(answered.promise)
    inbox.answerWith("withdrawn")
    const stopped = session.turnStop().stopTurn("bridge-turn")
    await until("the Stop on the bridge", () => inbox.lines.some((line) => line.kind === "stop"))
    await inbox.withdraw(1, STOP_WORDS)
    await until(
      "the refused line read",
      () => session.stopWaits() > 0 || session.replies.length > 1,
    )
    expect(session.replies).toEqual([CANNOT_TELL])
    answered.resolve()
    expect(await stopped).toEqual({
      outcome: "stopped",
      withdrawn: [MESSAGE],
      withdrawn_attempts: [1],
    })
    await attemptQuiet(inbox, 1)
    await until(
      "the watch's end saved",
      async () => (await session.savedLateWrites()) === undefined,
    )
    await session.router().recover()
    expect(session.replies).toEqual([CANNOT_TELL])
  } finally {
    await session.close()
  }
})

test("a message a Stop could not take gets the bridge's withdrawal reply once, from the bridge's refused line after the plugin restarts", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
  const first = await pane(directory, undefined, { stops: true })
  try {
    const sent = await answeredUnread(first, inbox)
    first.router().observe(liveRow(sent.uuid))
    await until("the row's arrival saved", async () =>
      (await first.savedLateWrites())?.some(({ row }) => row),
    )
    inbox.answerWith("withdrawn")
    expect(await first.turnStop().stopTurn("bridge-turn")).toEqual({
      outcome: "stopped",
      withdrawn: [],
      withdrawn_attempts: [],
    })
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
  const opened = inbox.receipts.length
  const second = await pane(directory, undefined, { stops: true })
  try {
    await until("the reopened receipts connection", () => inbox.receipts.length > opened)
    await inbox.withdraw(1, STOP_WORDS)
    await until("the withdrawal reply", () => second.replies.length === 1)
    await attemptQuiet(inbox, 1)
    await second.router().recover()
    expect([...first.replies, ...second.replies]).toEqual([CANNOT_TELL, WITHDREW])
    expect(second.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
    expect(await second.savedLateWrites()).toBeUndefined()
  } finally {
    await second.close()
  }
})

test("a Stop of a restarted pane whose bridge withdrew no line names nothing of the restored Send that bridge holds, nor does a second Stop, and the bridge's settled line posts one write receipt", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const first = await pane(directory)
  try {
    first.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the saved hold", async () => (await first.savedHolds()) !== undefined)
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
  const opened = inbox.receipts.length
  const second = await pane(directory, new Set(), { stops: true })
  try {
    await until("the reopened receipts connection", () => inbox.receipts.length > opened)
    for (const turn of ["bridge-turn", "bridge-turn-2"]) {
      expect(await second.turnStop().stopTurn(turn)).toEqual({
        outcome: "stopped",
        withdrawn: [],
        withdrawn_attempts: [],
      })
      expect(second.state().withdrawal(KEY)).toBeUndefined()
    }
    await inbox.settle()
    await until("the write receipt", () =>
      second.dispatchCalls.some(([call]) => call === "written"),
    )
    await actOnAttempt(KEY, () => undefined)
    await second.router().recover()
    expect(second.dispatchCalls.filter(([call]) => call === "written")).toEqual([
      ["written", MESSAGE, 1],
    ])
    expect(second.takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    expect(second.replies).toEqual([])
  } finally {
    await second.close()
  }
})

test("in a pane whose bridge takes receipts, a Send whose line's connection ended before the bridge answered is named by no Stop, its frame hands the bridge no second line, and its cannot-tell reply comes at its bound", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "hangup")
  let clock = Date.now()
  const session = await pane(directory, undefined, { stops: true, clock: () => clock })
  const cannotTell = () =>
    session.posts.filter(
      ([kind, result]) =>
        kind === "reply" &&
        typeof result === "object" &&
        result !== null &&
        "error" in result &&
        result.error === NATIVE_WRITE_UNKNOWN_REPLY,
    ).length
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await session.nats.settled("_INBOX.send")
    expect(inbox.sends()).toHaveLength(1)
    expect(await session.turnStop().stopTurn("bridge-turn")).toEqual({
      outcome: "stopped",
      withdrawn: [],
      withdrawn_attempts: [],
    })
    expect(session.state().withdrawal(KEY)).toBeUndefined()
    inbox.answerWith("ok")
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 2, reply: "_INBOX.again" })
    await session.nats.settled("_INBOX.again")
    expect(inbox.sends()).toHaveLength(1)
    clock = Date.now() + UNKNOWN_SEND_BOUND_MS - 1_000
    await session.router().recover()
    expect(cannotTell()).toBe(0)
    clock = Date.now() + UNKNOWN_SEND_BOUND_MS + 1
    await session.router().recover()
    expect(cannotTell()).toBe(1)
    await session.router().recover()
    expect(cannotTell()).toBe(1)
  } finally {
    await session.close()
  }
})

async function cannotTellAtBound(session: Pane, inbox: Bridge, advance: () => void): Promise<Line> {
  session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
  await session.nats.settled("_INBOX.send")
  const sent = inbox.send()
  if (sent === undefined) throw new Error("the bridge has no line of the Send")
  expect(await session.turnStop().stopTurn("bridge-turn")).toEqual({
    outcome: "stopped",
    withdrawn: [],
    withdrawn_attempts: [],
  })
  inbox.answerWith("ok")
  advance()
  await session.router().recover()
  expect(session.posts).toEqual([["reply", CANNOT_TELL.result]])
  return sent
}

test("beside a bridge that takes receipts, a Send a Stop left unknown whose cannot-tell reply posted at its bound gets one write receipt when its own row then comes, which supersedes that reply", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "hangup")
  let clock = Date.now()
  const session = await pane(directory, undefined, { stops: true, clock: () => clock })
  try {
    const sent = await cannotTellAtBound(session, inbox, () => {
      clock = Date.now() + UNKNOWN_SEND_BOUND_MS + 1
    })
    session.router().observe(liveRow(inboxUserUUID(MESSAGE)))
    await session.router().recover()
    await actOnAttempt(KEY, () => undefined)
    expect(session.posts).toEqual([["reply", CANNOT_TELL.result]])
    expect(inbox.sends()).toEqual([sent])
    session.router().observe(liveRow(sent.uuid))
    await until("the write receipt", () => session.posts.some(([kind]) => kind === "written"))
    await actOnAttempt(KEY, () => undefined)
    session.router().observe(liveRow(sent.uuid))
    await actOnAttempt(KEY, () => undefined)
    await session.router().recover()
    expect(session.posts).toEqual([
      ["reply", CANNOT_TELL.result],
      ["written", MESSAGE, 1],
    ])
    expect(inbox.sends()).toEqual([
      sent,
      expect.objectContaining({ uuid: sent.uuid, row_seen: true }),
    ])
    expect(inbox.sends()[1]?.content).toBeUndefined()
  } finally {
    await session.close()
  }
})

test("in a pane whose bridge takes receipts, a Send whose line's connection ended unanswered before a restart, which a Stop then left unknown, gets its cannot-tell reply at the bound from the wait start its hand-over saved", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "hangup")
  const first = await pane(directory)
  try {
    await first.deliver(1)
    expect(inbox.sends()).toHaveLength(1)
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
  let clock = Date.now()
  const second = await pane(directory, new Set(), { stops: true, clock: () => clock })
  try {
    expect(await second.turnStop().stopTurn("bridge-turn")).toEqual({
      outcome: "stopped",
      withdrawn: [],
      withdrawn_attempts: [],
    })
    clock = Date.now() + UNKNOWN_SEND_BOUND_MS - 1_000
    await second.router().recover()
    expect(second.posts).toEqual([])
    clock = Date.now() + UNKNOWN_SEND_BOUND_MS + 1
    await second.router().recover()
    expect(second.posts).toEqual([["reply", CANNOT_TELL.result]])
    expect(inbox.sends()).toHaveLength(1)
  } finally {
    await second.close()
  }
})

for (const read of [
  "the first pass after a restart",
  "a later pass of the same process",
] as const) {
  test(`beside a bridge that takes receipts, a Send a Stop left unknown whose cannot-tell reply posted at its bound gets one write receipt when ${read} reads its own row, which supersedes that reply`, async () => {
    const directory = scratch()
    const transcript = join(directory, "transcript.jsonl")
    await writeFile(transcript, "")
    const rowSync = () => claudeTranscriptRowSync(async () => transcript)
    const inbox = await bridge(join(directory, "inbox.sock"), "hangup")
    const restart = read === "the first pass after a restart"
    let clock = Date.now()
    const first = await pane(directory, undefined, {
      stops: true,
      clock: () => clock,
      ...(restart ? {} : { rowSync }),
    })
    let open: Pane | undefined = first
    try {
      const sent = await cannotTellAtBound(first, inbox, () => {
        clock = Date.now() + UNKNOWN_SEND_BOUND_MS + 1
      })
      if (restart) {
        open = undefined
        await first.close()
        resetUserTurnAcceptsForTests()
      }
      await writeFile(
        transcript,
        `${JSON.stringify({ type: "user", uuid: sent.uuid, message: { role: "user" } })}\n`,
      )
      const reading = restart ? await pane(directory, undefined, { rowSync }) : first
      open = reading
      await reading.router().recover()
      await until("the write receipt", () => reading.posts.some(([kind]) => kind === "written"))
      await actOnAttempt(KEY, () => undefined)
      await reading.router().recover()
      await actOnAttempt(KEY, () => undefined)
      expect(restart ? [...first.posts, ...reading.posts] : first.posts).toEqual([
        ["reply", CANNOT_TELL.result],
        ["written", MESSAGE, 1],
      ])
      expect(inbox.sends()).toEqual([
        sent,
        expect.objectContaining({ uuid: sent.uuid, row_seen: true }),
      ])
    } finally {
      await open?.close()
    }
  })
}

test("a Send whose cannot-tell reply an earlier process posted while the bridge held its line gets one write receipt at the bridge's settled line of the hold the restart restored", async () => {
  const directory = scratch()
  const uuid = inboxAttemptUUID({ messageId: MESSAGE, attempt: 1 })
  const file = userTurnStateFile(directory, SESSION)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    JSON.stringify({
      handled: [KEY],
      handled_before_receipts: [],
      commands: [],
      rows: [],
      receipt_states: [[KEY, "confirmed"]],
      cannot_tell_own_row: [KEY],
      take_pending: [KEY],
      inbox_holds: [[MESSAGE, uuid]],
    }),
  )
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const session = await pane(directory)
  try {
    await until("the reopened receipts connection", () => inbox.receipts[0])
    await session.router().recover()
    expect(session.posts).toEqual([])
    await inbox.settle({ id: MESSAGE, uuid })
    await until("the write receipt", () => session.posts.some(([kind]) => kind === "written"))
    await until("the hold's end saved", async () => (await session.savedHolds()) === undefined)
    await actOnAttempt(KEY, () => undefined)
    await session.router().recover()
    expect(session.posts).toEqual([["written", MESSAGE, 1]])
    expect(session.takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
  } finally {
    await session.close()
  }
})

test("a watched Send a Stop left unknown after a restart gets one write receipt, at the bridge's settled line, after its cannot-tell reply, and none on its own row", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
  const first = await pane(directory)
  try {
    expect(await first.deliver(1)).toBe("nak")
    await until("the saved watch", async () => (await first.savedLateWrites())?.length === 1)
    expect(first.posts).toEqual([])
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
  const sent = inbox.send()
  if (sent === undefined) throw new Error("the bridge has no line of the Send")
  const opened = inbox.receipts.length
  let clock = Date.now()
  const second = await pane(directory, new Set(), { stops: true, clock: () => clock })
  try {
    await until("the reopened receipts connection", () => inbox.receipts.length > opened)
    expect(await second.turnStop().stopTurn("bridge-turn")).toEqual({
      outcome: "stopped",
      withdrawn: [],
      withdrawn_attempts: [],
    })
    clock = Date.now() + UNKNOWN_SEND_BOUND_MS - 1_000
    await second.router().recover()
    expect(second.posts).toEqual([])
    clock = Date.now() + UNKNOWN_SEND_BOUND_MS + 1
    await second.router().recover()
    expect(second.posts).toEqual([["reply", CANNOT_TELL.result]])
    inbox.answerWith("ok")
    second.router().observe(liveRow(sent.uuid))
    await until("the row's arrival saved", async () =>
      (await second.savedLateWrites())?.some(({ row }) => row),
    )
    await actOnAttempt(KEY, () => undefined)
    expect(second.posts).toEqual([["reply", CANNOT_TELL.result]])
    await inbox.settle()
    await until("the write receipt", () => second.posts.some(([kind]) => kind === "written"))
    await until("the watch's end saved", async () => (await second.savedLateWrites()) === undefined)
    await actOnAttempt(KEY, () => undefined)
    await second.router().recover()
    expect(second.posts).toEqual([
      ["reply", CANNOT_TELL.result],
      ["written", MESSAGE, 1],
    ])
    expect(inbox.sends()).toEqual([sent])
  } finally {
    await second.close()
  }
})

for (const kind of ["a watched Send answered transcript_unread", "a held Send"] as const) {
  for (const crash of [
    "while the take's save runs",
    "after the take's save, before the ack",
  ] as const) {
    test(`${kind} whose plugin dies ${crash} gets its settled line again after the restart, and one write receipt`, async () => {
      const directory = scratch()
      const watched = kind === "a watched Send answered transcript_unread"
      const inbox = await bridge(
        join(directory, "inbox.sock"),
        watched ? "transcript_unread" : "undecided",
      )
      const takeSaves = new SaveGate()
      const first = await pane(directory, undefined, { takeSaves })
      let sent: Line
      try {
        if (watched) sent = await answeredUnread(first, inbox)
        else {
          first.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
          await until("the saved hold", async () => (await first.savedHolds()) !== undefined)
          sent = await until("the bridge's line of the Send", () => inbox.send())
          first.router().observe(liveRow(sent.uuid))
          await actOnAttempt(KEY, () => undefined)
        }
        takeSaves.mode = crash === "while the take's save runs" ? "hang" : "save, then hang"
        await inbox.settle()
        await until("the take's save", () => takeSaves.held === 1)
        if (crash === "after the take's save, before the ack") {
          await until("the saved take", async () => {
            const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
            return watched
              ? saved.late_writes?.some(({ take }) => take) === true
              : saved.take_pending === undefined
          })
        }
        expect(inbox.lines.filter((line) => line.kind === "ack")).toEqual([])
        expect(first.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
      } finally {
        await first.close()
        resetUserTurnAcceptsForTests()
      }
      const opened = inbox.receipts.length
      const second = await pane(directory, watched ? undefined : new Set([sent.uuid]))
      try {
        await until("the reopened receipts connection", () => inbox.receipts.length > opened)
        await until("the acknowledgement", () => inbox.lines.some((line) => line.kind === "ack"))
        if (watched) second.router().observe(liveRow(sent.uuid))
        await until("the write receipt", () =>
          second.dispatchCalls.some(([call]) => call === "written"),
        )
        await actOnAttempt(KEY, () => undefined)
        await second.router().recover()
        expect(second.dispatchCalls.filter(([call]) => call === "written")).toEqual([
          ["written", MESSAGE, 1],
        ])
        expect(second.replies).toEqual([])
      } finally {
        await second.close()
      }
    })
  }
}

for (const source of ["a held frame", "a restored hold", "no hold or reservation"] as const) {
  test(`a settled line of ${source} is acked with a saved receipt retry, and a fresh plugin posts it once with only that state file`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
    const row =
      source === "no hold or reservation" ? "66666666-6666-4666-8666-666666666666" : undefined
    if (source === "a restored hold") await heldThenClosed(directory, inbox.send)
    if (source === "no hold or reservation") {
      const file = userTurnStateFile(directory, SESSION)
      await mkdir(dirname(file), { recursive: true })
      await writeFile(
        file,
        JSON.stringify({
          inbox_holds: [["other", "other-row"]],
          handled: [],
          commands: [],
          rows: [],
        }),
      )
      acceptedAtDispatch.add(directory)
    }
    const before = new Promise<void>(() => undefined)
    const first = await pane(directory, undefined, { writePosts: { before } })
    let saved: Buffer
    try {
      if (source === "a held frame") {
        first.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
        await until("the saved hold", async () => (await first.savedHolds()) !== undefined)
      }
      await inbox.settle(
        source === "no hold or reservation"
          ? { id: MESSAGE, uuid: inboxAttemptUUID({ messageId: MESSAGE, attempt: 1 }) }
          : undefined,
        row,
      )
      await until("the settled ack before the POST", () =>
        inbox.lines.some((line) => line.kind === "ack" && line.of === "settled"),
      )
      const file = userTurnStateFile(directory, SESSION)
      const state = await readUserTurnState(file)
      expect(state.receipt_states).toContainEqual([KEY, "written"])
      expect(state.take_pending ?? []).not.toContain(KEY)
      if (row !== undefined) {
        expect(state.row_uuids).toEqual([[KEY, row]])
        expect(first.state().messageOf(row)).toBe(MESSAGE)
      }
      expect(first.posts.filter(([call]) => call === "written")).toEqual([])
      saved = await readFile(file)
    } finally {
      await first.close()
      resetUserTurnAcceptsForTests()
    }
    const restartedDirectory = scratch()
    const file = userTurnStateFile(restartedDirectory, SESSION)
    await mkdir(dirname(file), { recursive: true })
    await writeFile(file, saved)
    const restartedInbox = await bridge(join(restartedDirectory, "inbox.sock"), "ok")
    const second = await pane(restartedDirectory, new Set())
    try {
      if (row !== undefined) {
        expect(second.state().rowUuid(KEY)).toBe(row)
        expect(second.state().messageOf(row)).toBe(MESSAGE)
      }
      await second.router().recover()
      await until("the replayed receipt's POST", () =>
        second.posts.some(([call]) => call === "written"),
      )
      await actOnAttempt(KEY, () => undefined)
      await second.router().recover()
      expect(second.posts.filter(([call]) => call === "written")).toEqual([["written", MESSAGE, 1]])
      expect((await readUserTurnState(file)).receipt_states).toContainEqual([KEY, "confirmed"])
      if (row !== undefined) expect((await readUserTurnState(file)).row_uuids).toEqual([[KEY, row]])
      expect(restartedInbox.sends()).toEqual([])
      expect(second.replies).toEqual([])
    } finally {
      await second.close()
    }
  })
}

test("a settled hold cannot be acked while its native-write retry is not saved", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const writeSaves = new SaveGate()
  const session = await pane(directory, undefined, { writeSaves })
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the saved hold", async () => (await session.savedHolds()) !== undefined)
    writeSaves.mode = "hang"
    await inbox.settle()
    await until("the native-write save held", () => writeSaves.held > 0)
    await inbox.handoff()
    await until("the later handoff ack on the same connection", () =>
      inbox.lines.some((line) => line.kind === "ack" && line.of === "handoff"),
    )
    expect(inbox.lines.filter((line) => line.kind === "ack" && line.of === "settled")).toEqual([])
    expect(session.posts.filter(([call]) => call === "written")).toEqual([])
  } finally {
    await session.close()
  }
})

test("a receipt posted before a plugin dies with its retry uncleared is not posted again after recovery", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const first = await pane(directory, undefined, {
    writePosts: { after: new Promise<void>(() => undefined) },
  })
  let saved: Buffer
  try {
    first.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the saved hold", async () => (await first.savedHolds()) !== undefined)
    await inbox.settle()
    await until(
      "the posted receipt and the settled ack",
      () =>
        first.posts.some(([call]) => call === "written") &&
        inbox.lines.some((line) => line.kind === "ack" && line.of === "settled"),
    )
    const file = userTurnStateFile(directory, SESSION)
    expect((await readUserTurnState(file)).receipt_states).toContainEqual([KEY, "written"])
    saved = await readFile(file)
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
  const restartedDirectory = scratch()
  const file = userTurnStateFile(restartedDirectory, SESSION)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, saved)
  acceptedAtDispatch.add(restartedDirectory)
  writtenAtDispatch.add(restartedDirectory)
  await bridge(join(restartedDirectory, "inbox.sock"), "ok")
  const second = await pane(restartedDirectory, new Set())
  try {
    await second.router().recover()
    await actOnAttempt(KEY, () => undefined)
    expect(second.posts.filter(([call]) => call === "written")).toEqual([])
    expect((await readUserTurnState(file)).receipt_states).toContainEqual([KEY, "confirmed"])
  } finally {
    await second.close()
  }
})

test("a settled line with no hold and no attempt identity is not acked or saved as a guessed attempt", async () => {
  const directory = scratch()
  const file = userTurnStateFile(directory, SESSION)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    JSON.stringify({ inbox_holds: [["other", "other-row"]], handled: [], commands: [], rows: [] }),
  )
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory)
  try {
    await inbox.settle(
      { id: MESSAGE, uuid: inboxUserUUID(MESSAGE) },
      "66666666-6666-4666-8666-666666666666",
    )
    await until("the missing attempt identity reported", () =>
      session.warnings.some(
        (line) => line.includes("settled") && line.includes("names no attempt"),
      ),
    )
    expect(inbox.lines.filter((line) => line.kind === "ack" && line.of === "settled")).toEqual([])
    const saved = await readUserTurnState(file)
    expect(saved.receipt_states).toBeUndefined()
    expect(saved.row_uuids).toBeUndefined()
    expect(session.posts).toEqual([])
  } finally {
    await session.close()
  }
})

for (const withdrawn of [true, false] as const) {
  for (const crash of [
    "while the reply's post runs",
    "after Dispatch took the reply, before its record",
  ] as const) {
    test(`a late refused line ${withdrawn ? "that says a Stop withdrew" : "of"} a Send answered transcript_unread whose plugin dies ${crash} gets its reply posted once after the restart`, async () => {
      const directory = scratch()
      const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
      const replyPosts = new ReplyPosts()
      const first = await pane(directory, undefined, { replyPosts })
      try {
        await answeredUnread(first, inbox)
        replyPosts.mode = crash === "while the reply's post runs" ? "hang" : "land, then hang"
        if (withdrawn) await inbox.withdraw(1, STOP_WORDS)
        else await inbox.refuse(1)
        await until("the reply's post", () => replyPosts.held === 1)
      } finally {
        await first.close()
        resetUserTurnAcceptsForTests()
      }
      const opened = inbox.receipts.length
      const second = await pane(directory)
      try {
        await until("the reopened receipts connection", () => inbox.receipts.length > opened)
        await until("the acknowledgement", () => inbox.lines.some((line) => line.kind === "ack"))
        expect(await second.savedLateWrites()).toBeUndefined()
        await second.router().recover()
        expect([...first.replies.slice(1), ...second.replies]).toEqual([
          withdrawn
            ? WITHDREW
            : {
                target: expect.objectContaining({ id: MESSAGE, attempt: 1 }),
                result: { error: NATIVE_WRITE_REFUSED_REPLY, followUp: true },
              },
        ])
        expect(second.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
      } finally {
        await second.close()
      }
    })
  }
}

for (const where of [
  "a hold of this process's frame",
  "a hold restored after a plugin restart",
] as const) {
  test(`a Stop's refused line of a held person's Send whose plugin dies while the hold's end is saved comes again after the restart, which ends the hold (${where})`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
    if (where === "a hold restored after a plugin restart")
      await heldThenClosed(directory, inbox.send)
    const holdSaves = new SaveGate()
    let opened = inbox.receipts.length
    const first = await pane(directory, undefined, { holdSaves })
    try {
      if (where === "a hold of this process's frame") {
        first.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
        await until("the saved hold", async () => (await first.savedHolds()) !== undefined)
      } else {
        await until("the reopened receipts connection", () => inbox.receipts.length > opened)
      }
      holdSaves.mode = "hang"
      await inbox.withdraw(1, STOP_WORDS)
      await until("the save of the hold's end", () => holdSaves.held === 1)
    } finally {
      await first.close()
      resetUserTurnAcceptsForTests()
    }
    opened = inbox.receipts.length
    const second = await pane(directory)
    try {
      await until("the reopened receipts connection", () => inbox.receipts.length > opened)
      await until("the acknowledgement", () => inbox.lines.some((line) => line.kind === "ack"))
      await until("the hold's end saved", async () => (await second.savedHolds()) === undefined)
      expect(inbox.lines.filter((line) => line.kind === "ack")).toHaveLength(1)
      expect(second.replies).toEqual([])
      expect(second.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
    } finally {
      await second.close()
    }
  })
}

test("a late refused line that says a Stop withdrew a Send answered transcript_unread, which comes after a plugin restart whose plugin then dies while the reply's post runs, gets its reply posted once after the next restart", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
  const first = await pane(directory)
  try {
    await answeredUnread(first, inbox)
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
  const replyPosts = new ReplyPosts()
  let opened = inbox.receipts.length
  const second = await pane(directory, undefined, { replyPosts })
  try {
    await until("the reopened receipts connection", () => inbox.receipts.length > opened)
    replyPosts.mode = "hang"
    await inbox.withdraw(1, STOP_WORDS)
    await until("the reply's post", () => replyPosts.held === 1)
  } finally {
    await second.close()
    resetUserTurnAcceptsForTests()
  }
  opened = inbox.receipts.length
  const third = await pane(directory)
  try {
    await until("the reopened receipts connection", () => inbox.receipts.length > opened)
    await until("the acknowledgement", () => inbox.lines.some((line) => line.kind === "ack"))
    expect(await third.savedLateWrites()).toBeUndefined()
    await third.router().recover()
    expect([...first.replies.slice(1), ...second.replies, ...third.replies]).toEqual([WITHDREW])
    expect(third.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
  } finally {
    await third.close()
  }
})

test("65 Sends the bridge answered transcript_unread are all watched, and each gets one write receipt at the bridge's settled line", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
  const session = await pane(directory)
  const messages = Array.from(
    { length: 65 },
    (_, index) => `33333333-3333-4333-8333-${String(index + 1).padStart(12, "0")}`,
  )
  try {
    for (const [index, message] of messages.entries()) {
      const reply = `_INBOX.send-${index}`
      session.nats.emitRelay(SESSION, {
        ...personSend(message, 1),
        seq: index + 1,
        reply,
        delivered: 1,
      })
      expect(await session.nats.settled(reply)).toBe("nak")
      await session.router().recover()
    }
    expect(session.replies).toHaveLength(65)
    expect(await session.savedLateWrites()).toHaveLength(65)
    for (const message of messages) {
      const sent = inbox.lines.find((line) => line.message === message)
      if (sent === undefined) throw new Error(`the bridge has no line of ${message}`)
      await inbox.settle(sent)
      session.router().observe(liveRow(sent.uuid))
    }
    await until(
      "65 write receipts",
      () => session.dispatchCalls.filter(([call]) => call === "written").length === 65,
    )
    await until(
      "the watches' end saved",
      async () => (await session.savedLateWrites()) === undefined,
    )
  } finally {
    await session.close()
  }
})

for (const order of [
  "the settled line after the restart",
  "the settled line before the restart",
  "the restore's read fails and a recovery pass's read finds the row",
] as const) {
  test(`a Send the bridge answered transcript_unread whose own row was written while no plugin watched gets one write receipt at the bridge's settled line, and none more for the row the restart reads (${order})`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
    const first = await pane(directory)
    const settledFirst = order !== "the settled line after the restart"
    let sent: Line
    try {
      sent = await answeredUnread(first, inbox)
      if (settledFirst) {
        await inbox.settle()
        await attemptQuiet(inbox, 1)
        expect(first.dispatchCalls.filter(([call]) => call === "written")).toEqual([
          ["written", MESSAGE, 1],
        ])
        await until(
          "the watch's end saved",
          async () => (await first.savedLateWrites()) === undefined,
        )
      }
    } finally {
      await first.close()
      resetUserTurnAcceptsForTests()
    }
    const row = new Set([sent.uuid])
    let reads = 0
    const opened = inbox.receipts.length
    const second = await pane(
      directory,
      order === "the restore's read fails and a recovery pass's read finds the row"
        ? async () => {
            reads += 1
            if (reads === 1) throw new Error("the transcript cannot be read")
            return row
          }
        : row,
    )
    try {
      if (!settledFirst) {
        await until("the reopened receipts connection", () => inbox.receipts.length > opened)
        await inbox.settle()
        await until("the write receipt", () =>
          second.dispatchCalls.some(([call]) => call === "written"),
        )
      }
      await attemptQuiet(inbox, 1)
      await second.router().recover()
      await second.router().recover()
      expect([...first.posts, ...second.posts]).toEqual([
        ["reply", CANNOT_TELL.result],
        ["written", MESSAGE, 1],
      ])
    } finally {
      await second.close()
    }
  })
}

test("a person's Send the bridge refuses frame_unrecorded past the third time gets no failure notice, stays owned, and is written once when the bridge takes it", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "frame_unrecorded")
  const session = await pane(directory)
  try {
    for (let delivered = 1; delivered <= 5; delivered += 1) {
      const settled = await session.deliver(delivered)
      expect(inbox.notices()).toEqual([])
      expect(settled).toBe("nak")
    }
    expect(inbox.sends()).toHaveLength(5)
    expect(inbox.notices()).toEqual([])
    await until("every receipts connection closed", () =>
      inbox.receipts.every((socket) => socket.destroyed),
    )
    expect(session.takes).toEqual([])
    expect(session.replies).toEqual([])

    inbox.answerWith("ok")
    expect(await session.deliver(6)).toBe("done")
    expect(await session.deliver(7)).toBe("done")
    expect(inbox.takes()).toBe(1)
    expect(inbox.sends()).toHaveLength(6)
    expect(new Set(inbox.sends().map((line) => line.uuid)).size).toBe(1)
    expect(session.takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    expect(inbox.notices()).toEqual([])
    expect(session.replies).toEqual([])
  } finally {
    await session.close()
  }
})

for (const when of ["between two offers", "while an offer waits on the bridge"] as const) {
  test(`a person's Send the bridge refused frame_unrecorded three times is offered no more once a Stop names it ${when}, nor after a restart: it never runs, and no failure notice is shown`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "frame_unrecorded")
    let session = await pane(directory, undefined, { stops: true })
    let delivered = 0
    const offer = () => {
      delivered += 1
      return session.deliver(delivered)
    }
    const named = { outcome: "stopped", withdrawn: [MESSAGE], withdrawn_attempts: [1] } as const
    try {
      for (let refused = 0; refused < 3; refused += 1) expect(await offer()).toBe("nak")
      if (when === "between two offers") {
        inbox.answerWith("withdrawn")
        expect(await session.turnStop().stopTurn("bridge-turn")).toEqual(named)
      } else {
        const landed = Promise.withResolvers<void>()
        inbox.answerWith("withdrawn", landed.promise)
        const waiting = offer()
        await until("the fourth offer on the bridge", () => inbox.sends().length === 4)
        const stopped = session.turnStop().stopTurn("bridge-turn")
        await until("the Stop on the bridge", () =>
          inbox.lines.some((line) => line.kind === "stop"),
        )
        landed.resolve()
        expect(await stopped).toEqual(named)
        expect(await waiting).toBe("done")
      }
      expect(
        (await readUserTurnState(userTurnStateFile(directory, SESSION))).withdrawn?.map(
          ([key]) => key,
        ),
      ).toEqual([KEY])
      const offered = inbox.sends().length
      for (const restart of [false, false, true]) {
        if (restart) {
          await session.close()
          resetUserTurnAcceptsForTests()
          session = await pane(directory, undefined, { stops: true })
        }
        const settled = await offer()
        expect(inbox.sends()).toHaveLength(offered)
        expect(settled).toBe("done")
      }
      expect(inbox.takes()).toBe(0)
      expect(inbox.notices()).toEqual([])
      expect(session.takes).toEqual([])
    } finally {
      await session.close()
    }
  })
}

async function savedReceipt(directory: string) {
  const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
  return saved.receipt_states?.find(([key]) => key === KEY)?.[1]
}

test("a person's Send this session holds reserved that the bridge refuses with no code is answered nak past the third time, with no failure notice, and stays reserved", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), undefined)
  const session = await pane(directory)
  try {
    for (let delivered = 1; delivered <= 5; delivered += 1) {
      expect(await session.deliver(delivered)).toBe("nak")
    }
    expect(inbox.sends()).toHaveLength(5)
    expect(inbox.notices()).toEqual([])
    expect(inbox.takes()).toBe(0)
    expect(session.replies).toEqual([])
    expect(await savedReceipt(directory)).toBe("reserved")
  } finally {
    await session.close()
  }
})

test("a person's Send this session holds reserved that the bridge refuses in a released bridge's not-taken words is handed over again at each frame, stays reserved, and a Stop withdraws it", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), undefined)
  inbox.refuseWith("Claude Code ended the step without taking the delivery")
  const session = await pane(directory, undefined, { stops: true })
  try {
    for (let delivered = 1; delivered <= 2; delivered += 1) {
      expect(await session.deliver(delivered)).toBe("nak")
    }
    expect(inbox.sends()).toHaveLength(2)
    expect(inbox.takes()).toBe(0)
    expect(session.replies).toEqual([])
    expect(await savedReceipt(directory)).toBe("reserved")
    expect(await session.turnStop().stopTurn("bridge-turn")).toEqual({
      outcome: "stopped",
      withdrawn: [MESSAGE],
      withdrawn_attempts: [1],
    })
  } finally {
    await session.close()
  }
})

test("a person's Send this session holds reserved whose inbox socket never opens is answered nak past the third time, never given up, and stays reserved", async () => {
  const directory = scratch()
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  const session = await pane(directory)
  try {
    for (let delivered = 1; delivered <= 5; delivered += 1) {
      expect(await session.deliver(delivered)).toBe("nak")
    }
    expect(written.filter((line) => line.includes("does not come again"))).toEqual([])
    expect(await savedReceipt(directory)).toBe("reserved")
    const inbox = await bridge(join(directory, "inbox.sock"), "ok")
    expect(await session.deliver(6)).toBe("done")
    expect(inbox.takes()).toBe(1)
    expect(inbox.notices()).toEqual([])
  } finally {
    await session.close()
    stderr.mockRestore()
  }
})

test("a person's Send this session holds reserved whose line the bridge answers malformed is answered nak past the third time, with no failure notice, and stays reserved", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "malformed")
  const session = await pane(directory)
  try {
    for (let delivered = 1; delivered <= 5; delivered += 1) {
      expect(await session.deliver(delivered)).toBe("nak")
    }
    expect(inbox.sends()).toHaveLength(5)
    expect(inbox.notices()).toEqual([])
    expect(session.replies).toEqual([])
    expect(await savedReceipt(directory)).toBe("reserved")
  } finally {
    await session.close()
  }
})

test("an agent's message the bridge refuses with no code counts toward the give-up: its third refusal shows the failure notice naming it", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  inbox.refuseOthers()
  const session = await pane(directory)
  const deliver = (delivered: number): Promise<string> => {
    const reply = `_INBOX.agent-${delivered}`
    session.nats.emitRelay(SESSION, {
      subject: directSubject,
      raw: deliveryRaw,
      seq: 1,
      reply,
      delivered,
    })
    return session.nats.settled(reply)
  }
  try {
    expect(await deliver(1)).toBe("nak")
    expect(await deliver(2)).toBe("nak")
    expect(inbox.notices()).toEqual([])
    expect(await deliver(3)).toBe("done")
    expect(inbox.notices()).toHaveLength(1)
    expect(inbox.notices()[0]?.content).toContain("evt-42")
  } finally {
    await session.close()
  }
})

test("a card of a person's Send whose reservation Dispatch's refusal retired counts toward the give-up: its third refusal shows the failure notice naming the Send", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  inbox.refuseOthers()
  const session = await pane(directory, undefined, { staleAccepts: true })
  try {
    expect(await session.deliver(1)).toBe("nak")
    expect(session.dispatchCalls).toEqual([["accept", MESSAGE, 1]])
    expect(await savedReceipt(directory)).toBeUndefined()
    expect(await session.deliver(2)).toBe("nak")
    expect(inbox.notices()).toEqual([])
    expect(await session.deliver(3)).toBe("done")
    expect(inbox.cards()).toHaveLength(3)
    expect(inbox.sends()).toEqual([])
    expect(inbox.notices()).toHaveLength(1)
    expect(inbox.notices()[0]?.content).toContain(MESSAGE)
  } finally {
    await session.close()
  }
})

test("the failure notice of a person's Send names its Dispatch message and attempt in the fields right after its event id", async () => {
  const directory = scratch()
  await handledWithNoReservation(directory)
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  inbox.refuseOthers()
  const session = await pane(directory)
  try {
    for (let delivered = 1; delivered <= 3; delivered += 1) await session.deliver(delivered)
    expect(inbox.notices()).toHaveLength(1)
    const [notice] = inbox.notices()
    expect(notice?.message).toBeUndefined()
    expect(notice?.content?.split("\n").slice(0, 5)).toEqual([
      "envoy:",
      "  notice: message not shown",
      `  event_id: evt-${MESSAGE}-1`,
      `  message_id: ${MESSAGE}`,
      '  attempt: "1"',
    ])
  } finally {
    await session.close()
  }
})

test("a frame of a restored Send whose write the restore's failed read leaves unknown is answered nak past the third time, with no failure notice and no line", async () => {
  const directory = scratch()
  const file = userTurnStateFile(directory, SESSION)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, JSON.stringify({ handled: [KEY], receipt_states: [[KEY, "reserved"]] }))
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory, async () => {
    throw new Error("the transcript cannot be read")
  })
  try {
    await until("the restore's failed read", () => session.state().nativeUnknown(KEY))
    for (let delivered = 1; delivered <= 5; delivered += 1) {
      expect(await session.deliver(delivered)).toBe("nak")
    }
    expect(inbox.notices()).toEqual([])
    expect(inbox.sends()).toEqual([])
    expect(session.state().nativeUnknown(KEY)).toBe(true)
    expect(session.dispatchCalls.filter(([call]) => call === "accept")).toEqual([])
    expect(session.replies).toEqual([])
  } finally {
    await session.close()
  }
})

test("in a pane whose bridge takes receipts, a Stop while a restored read is pending leaves the restored Send unknown, whose frame then hands the bridge no line, and its cannot-tell reply comes once", async () => {
  const directory = scratch()
  const file = userTurnStateFile(directory, SESSION)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, JSON.stringify({ handled: [KEY], receipt_states: [[KEY, "reserved"]] }))
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  let readable = false
  const session = await pane(
    directory,
    async () => {
      if (!readable) throw new Error("the transcript cannot be read")
      return new Set()
    },
    { stops: true },
  )
  try {
    await until("the restore's failed read", () => session.state().transcriptUnread(KEY))
    expect(await session.turnStop().stopTurn("bridge-turn")).toEqual({
      outcome: "stopped",
      withdrawn: [],
      withdrawn_attempts: [],
    })
    expect(session.state().withdrawal(KEY)).toBeUndefined()
    expect((await readUserTurnState(file)).unknown_writes).toEqual([KEY])
    expect(await session.deliver(1)).toBe("nak")
    readable = true
    await session.router().recover()
    expect(session.state().transcriptUnread(KEY)).toBe(false)
    expect(session.replies).toEqual([CANNOT_TELL])
    expect(await session.deliver(2)).toBe("done")
    expect(inbox.sends()).toEqual([])
  } finally {
    await session.close()
  }
})

test("a frame of a Send recorded handled before write receipts whose thread cannot be read is answered nak past the third time, with no failure notice and no line", async () => {
  const directory = scratch()
  const file = userTurnStateFile(directory, SESSION)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, JSON.stringify({ handled: [KEY], commands: [], rows: [] }))
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory, new Set(), { noAcceptance: true, threadFails: true })
  try {
    for (let delivered = 1; delivered <= 5; delivered += 1) {
      expect(await session.deliver(delivered)).toBe("nak")
    }
    expect(inbox.notices()).toEqual([])
    expect(inbox.sends()).toEqual([])
    expect(inbox.cards()).toEqual([])
    expect(session.dispatchCalls.filter(([call]) => call === "accept")).toEqual([])
    expect(session.replies).toEqual([])
    expect(await savedReceipt(directory)).toBeUndefined()
  } finally {
    await session.close()
  }
})

test("a frame of a Send this session holds reserved whose accept and recovery Dispatch gives no answer to is answered nak past the third time, with no failure notice and no line", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory, undefined, { unanswered: true })
  try {
    for (let delivered = 1; delivered <= 5; delivered += 1) {
      expect(await session.deliver(delivered)).toBe("nak")
    }
    expect(inbox.notices()).toEqual([])
    expect(inbox.sends()).toEqual([])
    expect(inbox.cards()).toEqual([])
    expect(session.dispatchCalls.filter(([call]) => call === "accept")).toHaveLength(1)
    expect(session.dispatchCalls.some(([call]) => call === "recover")).toBe(true)
    expect(session.replies).toEqual([])
    expect(await savedReceipt(directory)).toBe("reserved")
  } finally {
    await session.close()
  }
})

const GIVEN_UP_REPLIES = {
  hook: "Claude Code did not run this message: a hook in the session blocked it. Send it again to run it.",
  prompt_check:
    "Claude Code did not run this message: it refused it before the turn began. Send it again to run it.",
} as const

const LATER = "44444444-4444-4444-8444-444444444444"

for (const drop of ["hook", "prompt_check"] as const) {
  test(`a person's Send the bridge answers not taken with a lasting ${drop} drop at each of three offers gets the error reply that names the drop at the give-up, and never runs`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), undefined)
    inbox.dropEach(drop)
    const session = await pane(directory)
    try {
      expect(await session.deliver(1)).toBe("nak")
      expect(await session.deliver(2)).toBe("nak")
      expect(session.replies).toEqual([])
      expect(await session.deliver(3)).toBe("done")
      const reply = GIVEN_UP_REPLIES[drop]
      expect(session.posts).toEqual([["reply", { error: reply, followUp: false }]])
      expect(inbox.notices()).toHaveLength(1)
      expect(inbox.lines.filter((line) => line.content?.includes(reply))).toEqual([])
      expect(inbox.sends()).toHaveLength(3)
      expect(inbox.takes()).toBe(0)
      const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
      expect(saved.receipt_states).toContainEqual([KEY, "confirmed"])

      expect(await session.deliver(4)).toBe("done")
      expect(inbox.sends()).toHaveLength(3)
      expect(session.posts).toHaveLength(1)

      inbox.dropEach(undefined)
      inbox.answerWith("ok")
      session.nats.emitRelay(SESSION, { ...personSend(LATER, 1), seq: 2, reply: "_INBOX.later" })
      expect(await session.nats.settled("_INBOX.later")).toBe("done")
      expect(inbox.lines.filter((line) => line.message === LATER)).toHaveLength(1)
      expect(inbox.takes()).toBe(1)
    } finally {
      await session.close()
    }
  })
}

for (const drop of ["hook", undefined] as const) {
  test(`a person's Send the bridge holds undecided and then refuses ${drop === undefined ? "naming no drop" : `naming a lasting ${drop} drop`} at each of three offers ${drop === undefined ? "gets no error reply and no failure notice, and stays reserved" : "gets the error reply that names the drop at the give-up"}`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
    if (drop !== undefined) inbox.dropEach(drop)
    const session = await pane(directory)
    try {
      for (const offer of [1, 2, 3]) {
        const settled = session.deliver(offer)
        await until(`offer ${offer}'s hold saved`, async () => {
          const holds = await session.savedHolds()
          return inbox.sends().length >= offer && holds !== undefined && holds.length > 0
        })
        await inbox.refuse(offer, "Claude Code did not take this delivery", drop)
        expect(await settled).toBe(offer < 3 || drop === undefined ? "nak" : "done")
        await until(
          `offer ${offer}'s hold's end saved`,
          async () => (await session.savedHolds()) === undefined,
        )
      }
      expect(inbox.takes()).toBe(0)
      if (drop === undefined) {
        expect(session.replies).toEqual([])
        expect(inbox.notices()).toEqual([])
        expect(await savedReceipt(directory)).toBe("reserved")
        return
      }
      expect(session.posts).toEqual([["reply", { error: GIVEN_UP_REPLIES[drop], followUp: false }]])
      expect(inbox.notices()).toHaveLength(1)
      const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
      expect(saved.receipt_states).toContainEqual([KEY, "confirmed"])
    } finally {
      await session.close()
    }
  })
}

for (const then of [
  "a later pass posts it once",
  "the next start posts it once",
  "a written receipt cancels it",
] as const) {
  test(`a give-up's error reply Dispatch does not answer is owed in the turn file, and ${then}`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), undefined)
    inbox.dropEach("hook")
    const replyPosts = new ReplyPosts()
    let session = await pane(directory, undefined, { replyPosts })
    try {
      expect(await session.deliver(1)).toBe("nak")
      expect(await session.deliver(2)).toBe("nak")
      replyPosts.mode = "refuse"
      expect(await session.deliver(3)).toBe("nak")
      expect(replyPosts.held).toBe(1)
      expect(session.replies).toEqual([])
      replyPosts.mode = "pass"
      if (then === "the next start posts it once") {
        const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
        expect(saved.given_up).toEqual([[KEY, "hook"]])
        await session.close()
        resetUserTurnAcceptsForTests()
        session = await pane(directory, undefined, { replyPosts })
      }
      if (then === "a written receipt cancels it") writtenAtDispatch.add(directory)
      await session.router().recover()
      await session.router().recover()
      const replies = session.posts.filter(([kind]) => kind === "reply")
      if (then === "a written receipt cancels it") expect(replies).toEqual([])
      else {
        expect(replies).toEqual([
          ["reply", { error: GIVEN_UP_REPLIES.hook, followUp: expect.any(Boolean) }],
        ])
      }
      const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
      expect(saved.given_up).toBeUndefined()
      expect(saved.receipt_states).toContainEqual([KEY, "confirmed"])
      expect(inbox.takes()).toBe(0)
    } finally {
      await session.close()
    }
  })
}

test("a person's Send the bridge answers not taken with a hook's drop at two offers and takes at the third runs once, with no error reply", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), undefined)
  inbox.dropEach("hook")
  const session = await pane(directory)
  try {
    expect(await session.deliver(1)).toBe("nak")
    expect(await session.deliver(2)).toBe("nak")
    inbox.answerWith("ok")
    expect(await session.deliver(3)).toBe("done")
    expect(inbox.sends()).toHaveLength(3)
    expect(inbox.takes()).toBe(1)
    expect(session.replies).toEqual([])
    expect(inbox.notices()).toEqual([])
  } finally {
    await session.close()
  }
})

async function handledWithNoReservation(
  directory: string,
  release: "this" | "before receipts" = "this",
): Promise<void> {
  const file = userTurnStateFile(directory, SESSION)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    JSON.stringify({
      handled: [KEY],
      ...(release === "this" ? { handled_before_receipts: [] } : {}),
      receipt_states: [],
      commands: [],
      rows: [],
    }),
  )
}

for (const drop of ["hook", "prompt_check"] as const) {
  test(`a card of a person's Send the bridge answers not taken with a lasting ${drop} drop at each of three offers gets the error reply that names the drop at the give-up, which fails the attempt at Dispatch`, async () => {
    const directory = scratch()
    await handledWithNoReservation(directory)
    const inbox = await bridge(join(directory, "inbox.sock"), undefined)
    inbox.dropEach(drop)
    const session = await pane(directory, new Set<string>())
    try {
      expect(await session.deliver(1)).toBe("nak")
      expect(await session.deliver(2)).toBe("nak")
      expect(session.posts).toEqual([])
      expect(await session.deliver(3)).toBe("done")
      const reply = GIVEN_UP_REPLIES[drop]
      expect(session.posts).toEqual([["reply", { error: reply, followUp: false }]])
      expect(await session.attemptAtDispatch()).toMatchObject({
        state: "failed",
        error: reply,
        accepted_at: null,
      })
      expect(inbox.cards()).toHaveLength(3)
      expect(inbox.sends()).toEqual([])
      expect(inbox.notices()).toHaveLength(1)
      expect(inbox.lines.filter((line) => line.content?.includes(reply))).toEqual([])
      const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
      expect(saved.receipt_states).toContainEqual([KEY, "confirmed"])

      expect(await session.deliver(4)).toBe("done")
      await session.router().recover()
      expect(inbox.cards()).toHaveLength(3)
      expect(session.posts).toHaveLength(1)
      expect(session.dispatchCalls.filter(([call]) => call === "accept")).toEqual([])
    } finally {
      await session.close()
    }
  })
}

test("a card of a person's Send the bridge answers not taken with a hook's drop at two offers and takes at the third gets no error reply", async () => {
  const directory = scratch()
  await handledWithNoReservation(directory)
  const inbox = await bridge(join(directory, "inbox.sock"), undefined)
  inbox.dropEach("hook")
  const session = await pane(directory, new Set<string>())
  try {
    expect(await session.deliver(1)).toBe("nak")
    expect(session.posts).toEqual([])
    expect(await session.deliver(2)).toBe("nak")
    inbox.dropEach(undefined)
    expect(await session.deliver(3)).toBe("done")
    await session.router().recover()
    expect(inbox.cards()).toHaveLength(3)
    expect(inbox.notices()).toEqual([])
    expect(session.posts).toEqual([])
    expect(await session.attemptAtDispatch()).toMatchObject({ state: "sent", error: null })
  } finally {
    await session.close()
  }
})

test("a card's give-up error reply Dispatch does not answer is owed in the turn file, and the next start posts it once with no recover or accept call", async () => {
  const directory = scratch()
  await handledWithNoReservation(directory)
  const inbox = await bridge(join(directory, "inbox.sock"), undefined)
  inbox.dropEach("hook")
  const replyPosts = new ReplyPosts()
  let session = await pane(directory, new Set<string>(), { replyPosts })
  try {
    expect(await session.deliver(1)).toBe("nak")
    expect(await session.deliver(2)).toBe("nak")
    replyPosts.mode = "refuse"
    expect(await session.deliver(3)).toBe("nak")
    expect(replyPosts.held).toBe(1)
    expect(session.posts).toEqual([])
    expect((await readUserTurnState(userTurnStateFile(directory, SESSION))).card_replies).toEqual([
      [KEY, "hook"],
    ])
    replyPosts.mode = "pass"
    await session.close()
    resetUserTurnAcceptsForTests()
    session = await pane(directory, new Set<string>(), { replyPosts })
    await session.router().recover()
    await session.router().recover()
    expect(session.posts).toEqual([
      ["reply", { error: GIVEN_UP_REPLIES.hook, followUp: expect.any(Boolean) }],
    ])
    expect(session.dispatchCalls).toEqual([])
    expect(await session.attemptAtDispatch()).toMatchObject({
      state: "failed",
      error: GIVEN_UP_REPLIES.hook,
    })
    const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
    expect(saved.card_replies).toBeUndefined()
    expect(saved.receipt_states).toContainEqual([KEY, "confirmed"])

    const cards = inbox.cards().length
    expect(await session.deliver(4)).toBe("done")
    expect(inbox.cards()).toHaveLength(cards)
    expect(session.posts).toHaveLength(1)
  } finally {
    await session.close()
  }
})

test("a card of a person's Send whose attempt Dispatch's thread shows accepted gets no error reply at the give-up, and owes none", async () => {
  const directory = scratch()
  await handledWithNoReservation(directory)
  acceptedAtDispatch.add(directory)
  const inbox = await bridge(join(directory, "inbox.sock"), undefined)
  inbox.dropEach("hook")
  const session = await pane(directory, new Set<string>())
  try {
    expect(await session.deliver(1)).toBe("nak")
    expect(await session.deliver(2)).toBe("nak")
    expect(await session.deliver(3)).toBe("nak")
    await session.router().recover()
    expect(inbox.cards()).toHaveLength(3)
    expect(session.posts).toEqual([])
    expect(await session.attemptAtDispatch()).toMatchObject({ state: "sent", error: null })
    expect(
      (await readUserTurnState(userTurnStateFile(directory, SESSION))).card_replies,
    ).toBeUndefined()
  } finally {
    await session.close()
  }
})

test("a card of a person's Send the bridge answers transcript_unread gets the cannot-tell reply once, which Dispatch records as the attempt's reason", async () => {
  const directory = scratch()
  await handledWithNoReservation(directory)
  const inbox = await bridge(join(directory, "inbox.sock"), "ok", undefined, "transcript_unread")
  const session = await pane(directory, new Set<string>())
  try {
    expect(await session.deliver(1)).toBe("done")
    expect(session.posts).toEqual([["reply", CANNOT_TELL.result]])
    expect(await session.attemptAtDispatch()).toMatchObject({
      state: "sent",
      error: null,
      accepted_at: null,
      reply_reason: "transcript_unread",
    })
    expect(inbox.cards()).toHaveLength(1)
    expect(inbox.notices()).toEqual([])
    const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
    expect(saved.receipt_states).toContainEqual([KEY, "confirmed"])

    expect(await session.deliver(2)).toBe("done")
    await session.router().recover()
    expect(inbox.cards()).toHaveLength(1)
    expect(session.posts).toHaveLength(1)
    expect(session.dispatchCalls.filter(([call]) => call === "accept")).toEqual([])
  } finally {
    await session.close()
  }
})

test("a card's cannot-tell reply Dispatch does not answer is owed in the turn file, and the next start posts it once with no recover or accept call", async () => {
  const directory = scratch()
  await handledWithNoReservation(directory)
  const inbox = await bridge(join(directory, "inbox.sock"), "ok", undefined, "transcript_unread")
  const replyPosts = new ReplyPosts()
  replyPosts.mode = "refuse"
  let session = await pane(directory, new Set<string>(), { replyPosts })
  try {
    expect(await session.deliver(1)).toBe("nak")
    expect(replyPosts.held).toBe(1)
    expect(session.posts).toEqual([])
    expect((await readUserTurnState(userTurnStateFile(directory, SESSION))).card_replies).toEqual([
      [KEY, "transcript_unread"],
    ])
    replyPosts.mode = "pass"
    await session.close()
    resetUserTurnAcceptsForTests()
    session = await pane(directory, new Set<string>(), { replyPosts })
    await session.router().recover()
    await session.router().recover()
    expect(session.posts).toEqual([
      ["reply", { ...CANNOT_TELL.result, followUp: expect.any(Boolean) }],
    ])
    expect(session.dispatchCalls).toEqual([])
    expect(await session.attemptAtDispatch()).toMatchObject({
      state: "sent",
      reply_reason: "transcript_unread",
    })
    const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
    expect(saved.card_replies).toBeUndefined()
    expect(saved.receipt_states).toContainEqual([KEY, "confirmed"])

    const cards = inbox.cards().length
    expect(await session.deliver(2)).toBe("done")
    expect(inbox.cards()).toHaveLength(cards)
    expect(session.posts).toHaveLength(1)
  } finally {
    await session.close()
  }
})

test("a card of a person's Send the bridge answers transcript_unread whose attempt Dispatch's thread shows accepted with a write receipt gets no reply, and owes none", async () => {
  const directory = scratch()
  await handledWithNoReservation(directory)
  acceptedAtDispatch.add(directory)
  const inbox = await bridge(join(directory, "inbox.sock"), "ok", undefined, "transcript_unread")
  const session = await pane(directory, new Set<string>())
  try {
    expect(await session.deliver(1)).toBe("nak")
    await session.router().recover()
    expect(inbox.cards()).toHaveLength(1)
    expect(session.posts).toEqual([])
    expect(await session.attemptAtDispatch()).not.toHaveProperty("reply_reason")
    expect(
      (await readUserTurnState(userTurnStateFile(directory, SESSION))).card_replies,
    ).toBeUndefined()
  } finally {
    await session.close()
  }
})

test("a card of a person's Send an earlier release accepted with no write receipt gets the cannot-tell reply once when the bridge answers it transcript_unread, and nothing records the Send written or taken", async () => {
  const directory = scratch()
  await handledWithNoReservation(directory, "before receipts")
  acceptedWithoutReceiptAtDispatch.add(directory)
  const inbox = await bridge(join(directory, "inbox.sock"), "ok", undefined, "transcript_unread")
  const session = await pane(directory, new Set<string>())
  try {
    expect(await session.deliver(1)).toBe("done")
    expect(session.posts).toEqual([["reply", CANNOT_TELL.result]])
    expect(await session.attemptAtDispatch()).toMatchObject({
      state: "sent",
      error: null,
      accepted_as: "user_turn",
      reply_reason: "transcript_unread",
    })
    expect(inbox.cards()).toHaveLength(1)
    expect(inbox.sends()).toEqual([])
    expect(inbox.notices()).toEqual([])
    expect(session.takes).toEqual([])
    expect(session.dispatchCalls.filter(([call]) => call !== "recover")).toEqual([])

    expect(await session.deliver(2)).toBe("done")
    await session.router().recover()
    expect(inbox.cards()).toHaveLength(1)
    expect(session.posts).toHaveLength(1)
    expect(session.takes).toEqual([])
  } finally {
    await session.close()
  }
})

test("a card of a person's Send the bridge answers transcript_unread whose attempt Dispatch already holds the cannot-tell reply for is recorded answered with no second post", async () => {
  const directory = scratch()
  await handledWithNoReservation(directory)
  reasonAtDispatch.set(directory, "transcript_unread")
  const inbox = await bridge(join(directory, "inbox.sock"), "ok", undefined, "transcript_unread")
  const session = await pane(directory, new Set<string>())
  try {
    expect(await session.deliver(1)).toBe("done")
    expect(session.posts).toEqual([])
    expect(inbox.cards()).toHaveLength(1)
    const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
    expect(saved.receipt_states).toContainEqual([KEY, "confirmed"])
    expect(saved.card_replies).toBeUndefined()
  } finally {
    await session.close()
  }
})

test("a card of a person's Send the bridge holds back legacy_unknown gets the cannot-tell reply once, which Dispatch records as the attempt's reason", async () => {
  const directory = scratch()
  await handledWithNoReservation(directory)
  const inbox = await bridge(join(directory, "inbox.sock"), "ok", undefined, "legacy_unknown")
  const session = await pane(directory, new Set<string>())
  try {
    expect(await session.deliver(1)).toBe("done")
    expect(session.posts).toEqual([["reply", CANNOT_TELL.result]])
    expect(await session.attemptAtDispatch()).toMatchObject({
      state: "sent",
      error: null,
      accepted_at: null,
      reply_reason: "transcript_unread",
    })
    expect(inbox.cards()).toHaveLength(1)
    expect(inbox.notices()).toEqual([])

    expect(await session.deliver(2)).toBe("done")
    expect(inbox.cards()).toHaveLength(1)
    expect(session.posts).toHaveLength(1)
  } finally {
    await session.close()
  }
})

async function cutFirstConnection(
  port: number,
): Promise<{ readonly url: string; readonly cut: () => number }> {
  let first = true
  let cut = 0
  const front = createServer((socket) => {
    sockets.add(socket)
    if (first) {
      first = false
      socket.once("data", () => {
        cut += 1
        socket.destroy()
      })
      return
    }
    const upstream = connect(port, "127.0.0.1")
    sockets.add(upstream)
    socket.pipe(upstream).pipe(socket)
  })
  servers.push(front)
  front.listen(0, "127.0.0.1")
  await once(front, "listening")
  const address = front.address()
  if (address === null || typeof address === "string") throw new Error("the front has no port")
  return { url: `http://127.0.0.1:${address.port}`, cut: () => cut }
}

for (const failure of ["answers 503", "cuts the connection"] as const) {
  test(`the give-up's error reply to which Dispatch first ${failure} is asked again under its key until it lands`, async () => {
    const posted: { readonly path: string; readonly key: string | null; readonly body: unknown }[] =
      []
    const dispatch = Bun.serve({
      port: 0,
      fetch: keyedLayer(async (request: Request) => {
        const body = (await request.json()) as Record<string, unknown>
        posted.push({
          path: new URL(request.url).pathname,
          key: request.headers.get(IDEMPOTENCY_KEY_HEADER),
          body,
        })
        if (failure === "answers 503" && posted.length === 1) {
          return Response.json({ error: "Dispatch is restarting" }, { status: 503 })
        }
        return Response.json({
          message_id: MESSAGE,
          attempt: 1,
          state: "failed",
          error: body["error"],
        })
      }),
    })
    try {
      const { port } = dispatch
      if (port === undefined) throw new Error("the Dispatch stand-in has no port")
      const front = failure === "cuts the connection" ? await cutFirstConnection(port) : undefined
      process.env["DISPATCH_URL"] = front?.url ?? `http://127.0.0.1:${port}`
      process.env["DISPATCH_TOKEN"] = fixtureSecret("dsp")
      const directory = scratch()
      const inbox = await bridge(join(directory, "inbox.sock"), undefined)
      inbox.dropEach("hook")
      const session = await pane(directory, undefined, { dispatchReplies: true })
      try {
        expect(await session.deliver(1)).toBe("nak")
        expect(await session.deliver(2)).toBe("nak")
        expect(await session.deliver(3)).toBe("done")
        const reply = {
          path: `/api/v1/messages/${MESSAGE}/reply`,
          body: {
            actor: { kind: "session", id: SESSION },
            attempt: 1,
            error: GIVEN_UP_REPLIES.hook,
          },
        }
        expect(posted.map(({ path, body }) => ({ path, body }))).toEqual(
          failure === "answers 503" ? [reply, reply] : [reply],
        )
        expect(new Set(posted.map(({ key }) => key)).size).toBe(1)
        expect(front?.cut() ?? 0).toBe(failure === "cuts the connection" ? 1 : 0)
        const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
        expect(saved.receipt_states).toContainEqual([KEY, "confirmed"])
      } finally {
        await session.close()
      }
    } finally {
      dispatch.stop(true)
    }
  })
}

test("a Send the bridge held back legacy_unknown is answered nak past the third time with no failure notice and none of its words in the session, until recovery's cannot-tell reply settles it", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "legacy_unknown")
  const session = await pane(directory, new Set<string>())
  try {
    for (let delivered = 1; delivered <= 5; delivered += 1) {
      expect(await session.deliver(delivered)).toBe("nak")
    }
    expect(inbox.sends()).toHaveLength(1)
    expect(inbox.notices()).toEqual([])
    expect(await savedReceipt(directory)).toBe("reserved")
    await session.router().recover()
    expect(session.replies).toContainEqual(CANNOT_TELL)
    expect(await session.deliver(6)).toBe("done")
    expect(inbox.sends()).toHaveLength(1)
    expect(inbox.notices()).toEqual([])
    expect(
      inbox.lines.filter(
        (line) => line.message !== MESSAGE && /frame words|stored words/.test(line.content ?? ""),
      ),
    ).toEqual([])
  } finally {
    await session.close()
  }
})

test("on a bridge that takes receipts, a tag row with an unreadable thread gets the final cannot-tell reply", async () => {
  const directory = scratch()
  const file = userTurnStateFile(directory, SESSION)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, JSON.stringify({ handled: [KEY], receipt_states: [[KEY, "reserved"]] }))
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory, new Set([inboxUserUUID(MESSAGE)]), { threadFails: true })
  const final = { ...CANNOT_TELL, result: { error: NATIVE_WRITE_UNKNOWN_REPLY, followUp: false } }
  try {
    await session.router().recover()
    expect(session.replies).toEqual([final])
    expect(await savedReceipt(directory)).toBe("confirmed")
    await session.router().recover()
    expect(session.replies).toEqual([final])
    expect(await session.deliver(1)).toBe("done")
    expect(inbox.sends()).toEqual([])
  } finally {
    await session.close()
  }
})

for (const transcript of ["holds the Send's row", "holds no row of the Send"] as const) {
  test(`the give-up of a card of a Send the bridge held back legacy_unknown writes none of the Send's words into the session where the transcript ${transcript}`, async () => {
    const directory = scratch()
    await handledWithNoReservation(directory, "before receipts")
    acceptedAsNoUserTurnAtDispatch.add(directory)
    const inbox = await bridge(join(directory, "inbox.sock"), "ok", undefined, "legacy_unknown")
    const held = transcript === "holds the Send's row"
    const session = await pane(directory, new Set(held ? [inboxUserUUID(MESSAGE)] : []))
    try {
      expect(await session.deliver(1)).toBe("nak")
      expect(await session.deliver(2)).toBe("nak")
      expect(await session.deliver(3)).toBe("done")
      expect(inbox.cards()).not.toEqual([])
      expect(inbox.sends()).toEqual([])
      expect(
        inbox.lines.filter(
          (line) =>
            line.legacy_uuid === undefined && /frame words|stored words/.test(line.content ?? ""),
        ),
      ).toEqual([])
      if (held) {
        expect(inbox.notices()).toEqual([])
        expect(await session.deliver(4)).toBe("done")
        expect(inbox.notices()).toEqual([])
      } else {
        expect(inbox.notices()).toHaveLength(1)
        expect(inbox.notices()[0]?.content).toContain(MESSAGE)
      }
    } finally {
      await session.close()
    }
  })
}

test("the give-up of a card of a Send whose words the first-start rule matched writes none of the Send's words into the session", async () => {
  const directory = scratch()
  await handledWithNoReservation(directory, "before receipts")
  acceptedAsNoUserTurnAtDispatch.add(directory)
  const inbox = await bridge(join(directory, "inbox.sock"), "ok", undefined, "transcript_unread")
  const session = await pane(directory, new Set<string>())
  try {
    expect(await session.deliver(1)).toBe("nak")
    expect(await session.deliver(2)).toBe("nak")
    expect(await session.deliver(3)).toBe("done")
    expect(inbox.cards()).not.toEqual([])
    expect(inbox.sends()).toEqual([])
    expect(inbox.notices()).toHaveLength(1)
    expect(inbox.notices()[0]?.content).toContain(MESSAGE)
    expect(
      inbox.lines.filter(
        (line) =>
          line.legacy_uuid === undefined && /frame words|stored words/.test(line.content ?? ""),
      ),
    ).toEqual([])
  } finally {
    await session.close()
  }
})

async function heldThenClosed(directory: string, sent: () => Line | undefined): Promise<Line> {
  const first = await pane(directory)
  try {
    first.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the saved hold", async () => (await first.savedHolds()) !== undefined)
    const line = sent()
    if (line === undefined) throw new Error("the bridge has no line of the Send")
    expect(await first.savedHolds()).toEqual([[line.id, line.uuid]])
    return line
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
}

for (const row of ["read", "live"] as const) {
  test(`a restarted server reopens the receipts connection by itself for the hold its turn state saved, posts no write receipt on the restored Send's own row while the hold waits, and exactly one once the settled line it acknowledges ends the hold (${row})`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
    const sent = await heldThenClosed(directory, inbox.send)
    const opened = inbox.receipts.length
    const second = await pane(directory, new Set(row === "read" ? [sent.uuid] : []))
    try {
      await until("the reopened receipts connection", () => inbox.receipts.length > opened)
      await second.router().recover()
      if (row === "live") second.router().observe(liveRow(sent.uuid))
      await second.router().recover()
      expect(second.dispatchCalls.filter(([call]) => call === "written")).toEqual([])

      await inbox.settle()
      await until("the acknowledgement", () => inbox.lines.some((line) => line.kind === "ack"))
      await until("the hold's end saved", async () => (await second.savedHolds()) === undefined)
      await until("the write receipt", () =>
        second.dispatchCalls.some(([call]) => call === "written"),
      )
      await second.router().recover()
      expect(second.dispatchCalls.filter(([call]) => call !== "recover")).toEqual([
        ["written", MESSAGE, 1],
      ])
    } finally {
      await second.close()
    }
  })

  test(`a restarted server posts no write receipt on the restored Send's own row when the bridge refuses the hold its turn state saved, nor does the next restart (${row})`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
    const sent = await heldThenClosed(directory, inbox.send)
    const opened = inbox.receipts.length
    const second = await pane(directory, new Set(row === "read" ? [sent.uuid] : []))
    try {
      await until("the reopened receipts connection", () => inbox.receipts.length > opened)
      await second.router().recover()
      if (row === "live") second.router().observe(liveRow(sent.uuid))
      await inbox.refuse(1)
      await until("the acknowledgement", () => inbox.lines.some((line) => line.kind === "ack"))
      await until("the hold's end saved", async () => (await second.savedHolds()) === undefined)
      await second.router().recover()
      expect(second.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
    } finally {
      await second.close()
      resetUserTurnAcceptsForTests()
    }
    const third = await pane(directory, new Set([sent.uuid]))
    try {
      await third.router().recover()
      expect(third.dispatchCalls.some(([call]) => call === "recover")).toBe(true)
      expect(third.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
    } finally {
      await third.close()
    }
  })
}

test("a restarted server posts one write receipt at the settled line that ends the hold its turn state saved, with no row of the Send read or reported, and none more for the row event after it", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const sent = await heldThenClosed(directory, inbox.send)
  const opened = inbox.receipts.length
  const second = await pane(directory, new Set())
  try {
    await until("the reopened receipts connection", () => inbox.receipts.length > opened)
    await second.router().recover()
    expect(second.posts).toEqual([])

    await inbox.settle()
    await until("the acknowledgement", () => inbox.lines.some((line) => line.kind === "ack"))
    await actOnAttempt(KEY, () => undefined)
    expect(second.posts).toEqual([["written", MESSAGE, 1]])
    expect(second.takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
    await until("the hold's end saved", async () => (await second.savedHolds()) === undefined)

    second.router().observe(liveRow(sent.uuid))
    await actOnAttempt(KEY, () => undefined)
    await second.router().recover()
    expect(second.posts).toEqual([["written", MESSAGE, 1]])
    expect(second.replies).toEqual([])
  } finally {
    await second.close()
  }
})

test("after a restart, a Send a Stop left unknown whose line the bridge still holds gets no cannot-tell reply while the hold stands, past its bound too, and one write receipt at the bridge's settled line", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  await heldThenClosed(directory, inbox.send)
  const opened = inbox.receipts.length
  let clock = Date.now()
  const second = await pane(directory, new Set(), { stops: true, clock: () => clock })
  try {
    await until("the reopened receipts connection", () => inbox.receipts.length > opened)
    expect(await second.turnStop().stopTurn("bridge-turn")).toEqual({
      outcome: "stopped",
      withdrawn: [],
      withdrawn_attempts: [],
    })
    clock = Date.now() + UNKNOWN_SEND_BOUND_MS + 1
    await second.router().recover()
    await actOnAttempt(KEY, () => undefined)
    expect(second.posts).toEqual([])
    await inbox.settle()
    await until("the write receipt", () => second.posts.some(([kind]) => kind === "written"))
    await until("the hold's end saved", async () => (await second.savedHolds()) === undefined)
    await actOnAttempt(KEY, () => undefined)
    await second.router().recover()
    expect(second.posts).toEqual([["written", MESSAGE, 1]])
  } finally {
    await second.close()
  }
})

async function sendBehindSavedHold(delivered: number, heldFor: number | undefined) {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const agentLine = ["evt-agent", "uuid-agent"] as const
  await userTurnState(
    userTurnStateFile(directory, SESSION),
    { handled: [], commands: [], rows: [] },
    undefined,
    undefined,
    undefined,
    { receiptBridge: true },
  ).saveInboxHolds(
    [agentLine],
    heldFor === undefined ? undefined : { since: Date.now() - heldFor, lines: [agentLine] },
  )
  const session = await pane(directory, undefined, { staleAccepts: true })
  try {
    session.nats.emitRelay(SESSION, {
      ...personSend(MESSAGE, 1),
      seq: 1,
      reply: "_INBOX.send",
      delivered,
      storedAt: new Date(Date.now() - 90_000).toISOString(),
    })
    await until("the Send's frame settling", () =>
      session.nats.repliesOn("_INBOX.send").includes("done"),
    )
    const [options] = session.acceptOptions as ({ readonly handled?: string } | undefined)[]
    return {
      statement: options?.handled ?? "none",
      sends: inbox.sends().length,
      cards: inbox.cards().length,
    }
  } finally {
    await session.close()
    resetUserTurnAcceptsForTests()
  }
}

test("a person's Send kept back behind lines the bridge held since before its store reaches a restarted plugin past the minute as the person's own turn", async () => {
  expect(await sendBehindSavedHold(1, 120_000)).toEqual({
    statement: "behind_bridge_hold",
    sends: 1,
    cards: 0,
  })
})

test("a late copy, a turn state with no held line, or a hold that began after the store states nothing, and the Send keeps its card", async () => {
  for (const [delivered, heldFor] of [
    [2, 120_000],
    [1, undefined],
    [1, 60_000],
  ] as const) {
    expect({ delivered, heldFor, ...(await sendBehindSavedHold(delivered, heldFor)) }).toEqual({
      delivered,
      heldFor,
      statement: "none",
      sends: 0,
      cards: 1,
    })
  }
})

async function writtenThenKilled(directory: string): Promise<Line> {
  const killed = await bridge(
    join(directory, "inbox.sock"),
    "ok",
    new Promise<void>(() => undefined),
  )
  const first = await pane(directory)
  try {
    first.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    const sent = await until("the Send's line", killed.send)
    first.router().observe(liveRow(sent.uuid))
    await until("the Send's native write saved", async () => {
      const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
      return saved.receipt_states?.some(([key, receipt]) => key === KEY && receipt === "written")
    })
    const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
    expect(saved.take_pending).toEqual([KEY])
    expect(saved.inbox_holds).toBeUndefined()
    expect(first.dispatchCalls.filter(([call]) => call === "written")).toEqual([])
    for (const socket of sockets) socket.destroy()
    sockets.clear()
    for (const server of servers.splice(0)) server.close()
    return sent
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
}

function seenAgainState(inbox: Bridge, session: Pane): string {
  const state = session.state()
  const take =
    state.kind === "receipt"
      ? `take pending ${state.takePending(KEY)}, write recorded ${state.nativeWritten(KEY)}, holds ${Bun.inspect(state.inboxHolds())}`
      : "the turn state keeps records"
  return `the bridge got ${Bun.inspect(inbox.sends())}; the plugin warned ${Bun.inspect(session.warnings)}; Dispatch was asked ${Bun.inspect(session.dispatchCalls)}; ${take}`
}

for (const resumedBridge of ["knows the mark", "predates the mark"] as const) {
  test(`a Send whose row Claude Code wrote while the bridge that took its line was killed before its take is handed to a resumed bridge that ${resumedBridge} once more, marked row_seen, and Dispatch is asked to recover it a bounded number of times`, async () => {
    const directory = scratch()
    const path = join(directory, "inbox.sock")
    const sent = await writtenThenKilled(directory)
    await rm(path, { force: true })
    const knows = resumedBridge === "knows the mark"
    const resumed = await bridge(path, knows ? "ok" : undefined)
    const second = await pane(directory, new Set([sent.uuid]))
    try {
      for (let heartbeat = 0; heartbeat < 5; heartbeat++) await second.router().recover()
      if (!knows) {
        expect(
          second.dispatchCalls.filter(([call]) => call === "recover").length,
        ).toBeLessThanOrEqual(TAKE_WAIT_RECOVERS)
        await waitFor(
          async () =>
            second.warnings.some((line) => line.includes(`attempt ${KEY} marked row_seen`)),
          "the plugin's read of the bridge's refusal of the restore's line",
          () => seenAgainState(resumed, second),
        )
      }
      expect(await second.deliver(2)).toBe("done")
      const recovers = second.dispatchCalls.filter(([call]) => call === "recover")
      expect(recovers.length).toBeLessThanOrEqual(TAKE_WAIT_RECOVERS + 1)
      const legacy = sent.legacy_uuid
      if (legacy === undefined) throw new Error("the Send's first line names no legacy_uuid")
      const seen = {
        id: MESSAGE,
        uuid: sent.uuid,
        legacy_uuid: legacy,
        message: MESSAGE,
        take_receipts: true,
        row_seen: true,
      }
      await waitFor(
        async () => resumed.sends().length >= (knows ? 1 : 2),
        "the bridge's answers",
        () => seenAgainState(resumed, second),
      )
      expect(resumed.sends()).toEqual(knows ? [seen] : [seen, seen])
      if (knows) {
        await until("the write receipt", () =>
          second.dispatchCalls.some(([call]) => call === "written"),
        )
      }
      await second.router().recover()
      expect(second.dispatchCalls.filter(([call]) => call === "written")).toEqual(
        knows ? [["written", MESSAGE, 1]] : [],
      )
      expect(second.dispatchCalls.filter(([call]) => call === "recover")).toEqual(recovers)
      expect(resumed.sends()).toHaveLength(knows ? 1 : 2)
    } finally {
      await second.close()
    }
  })
}

test("a retry whose earlier attempt's row the turn file holds by identity is handed to a receipt-capable bridge with its words, and that row decides nothing for it", async () => {
  const directory = scratch()
  const path = join(directory, "inbox.sock")
  const held = await bridge(path, "ok", new Promise<void>(() => undefined))
  const first = await pane(directory)
  try {
    first.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    const sent = await until("J's line", held.send)
    await first.state().delivered(sent.uuid, MESSAGE, "identity")
    await first.state().withdraw(KEY, "")
    for (const socket of sockets) socket.destroy()
    sockets.clear()
    for (const server of servers.splice(0)) server.close()
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
  await rm(path, { force: true })
  const resumed = await bridge(path, "ok")
  const second = await pane(directory)
  const retryRow = inboxAttemptUUID({ messageId: MESSAGE, attempt: 2 })
  try {
    second.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 2), seq: 2, reply: "_INBOX.retry" })
    const retry = await until("N's line", () =>
      resumed.sends().find((line) => line.uuid === retryRow),
    )
    expect(retry.content).toBe("stored words")
    expect(Object.hasOwn(retry, "row_seen")).toBe(false)
    expect(
      second.dispatchCalls.filter(([call, , attempt]) => call === "written" && attempt === 2),
    ).toEqual([])
  } finally {
    await second.close()
  }
})

test("beside a bridge that takes receipts, a retry after a card whose row names its message alone is handed over once", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory)
  const retryRow = inboxAttemptUUID({ messageId: MESSAGE, attempt: 2 })
  try {
    await session.state().delivered("row-card", MESSAGE, "identity")
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 2), seq: 1, reply: "_INBOX.retry" })
    await session.nats.settled("_INBOX.retry")
    expect(inbox.sends().filter((line) => line.uuid === retryRow)).toHaveLength(1)
    expect(session.replies).toEqual([])
  } finally {
    await session.close()
  }
})

async function recordSessionFile(
  directory: string,
  setup: (state: RecordTurnState) => Promise<void>,
  syncRow?: NativeRowSync,
): Promise<void> {
  const file = userTurnStateFile(directory, SESSION)
  await mkdir(dirname(file), { recursive: true })
  const state = userTurnState(
    file,
    { handled: [], commands: [], rows: [] },
    undefined,
    undefined,
    syncRow,
  )
  await setup(state)
  await state.idle()
}

async function recordPassReplies(directory: string): Promise<unknown[]> {
  const file = userTurnStateFile(scratch(), SESSION)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, await readFile(userTurnStateFile(directory, SESSION), "utf8"))
  const replies: unknown[] = []
  const router = createUserTurnRouter({
    state: userTurnState(file, await readUserTurnState(file)),
    reply: async (_target, result) => {
      replies.push(result)
      return undefined
    },
    taken: async () => undefined,
    sessionId: () => SESSION,
    dispatch: async () =>
      ({
        recoverMessageDelivery: async (id: string) => ({
          message_id: id,
          body: "stored words",
          delivery: "steer",
          write_receipt: "required",
        }),
      }) as unknown as DispatchClient,
    session: modSession({
      link: {
        connected: () => false,
        request: async () => {
          throw new Error("a pass hands nothing over")
        },
      },
      warn: () => undefined,
    }),
    refreshSettings: () => undefined,
    effortPicked: () => undefined,
    warn: () => undefined,
  })
  await router.recover()
  return replies
}

test.each([
  ["message", new Set(["released-bridge-row"])],
  ["attempt", new Set<string>()],
] as const)(
  "a Send handed over in a pane whose rows are named by %s before its upgrade to a bridge that takes receipts gets one cannot-tell reply after the restart, and is not handed over again",
  async (_rows, transcriptRows) => {
    const directory = scratch()
    await recordSessionFile(directory, async (state) => {
      await state.handle(KEY)
      await state.handOver(KEY)
    })
    const inbox = await bridge(join(directory, "inbox.sock"), "ok")
    const session = await pane(directory, transcriptRows)
    try {
      await session.router().recover()
      await session.deliver(1)
      await session.router().recover()
      expect(session.posts).toEqual([
        ["reply", expect.objectContaining({ error: NATIVE_WRITE_UNKNOWN_REPLY })],
      ])
      expect(inbox.sends()).toEqual([])
    } finally {
      await session.close()
    }
  },
)

test("after a pane's upgrade to a bridge that takes receipts, an owed cannot-tell reply and an owed give-up reply its earlier session saved each post once", async () => {
  const directory = scratch()
  const other = "44444444-4444-4444-8444-444444444444"
  await recordSessionFile(directory, async (state) => {
    await state.handle(KEY)
    await state.handOver(KEY)
    await state.oweCannotTell(KEY, "unguarded")
    await state.handle(`${other}#1`)
    await state.oweGivenUpReply(`${other}#1`, "hook")
  })
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory, new Set<string>())
  try {
    await session.router().recover()
    await session.deliver(1)
    await session.router().recover()
    expect(
      session.replies.map((reply) => {
        const { target, result } = reply as {
          readonly target: { readonly id: string }
          readonly result: { readonly error?: string }
        }
        return [target.id, result.error]
      }),
    ).toEqual(
      expect.arrayContaining([
        [MESSAGE, NATIVE_WRITE_UNKNOWN_REPLY],
        [other, GIVEN_UP_REPLIES.hook],
      ]),
    )
    expect(session.replies).toHaveLength(2)
    expect(inbox.sends()).toEqual([])
  } finally {
    await session.close()
  }
})

test("a Send whose write's sync was still reading when its pane's file was saved gets one cannot-tell reply after an upgrade to a bridge that takes receipts, and is not handed over again", async () => {
  const directory = scratch()
  const reading: NativeRowSync = {
    sync: () => new Promise(() => undefined),
    held: async () => false,
    holds: async () => false,
    close: async () => undefined,
  }
  await recordSessionFile(
    directory,
    async (state) => {
      await state.handle(KEY)
      await state.handOver(KEY)
      await state.delivered("words-row", MESSAGE, "words", KEY)
      void state.recordNativeWrite(KEY).catch(() => undefined)
      await state.handle(`${OTHER_MESSAGE}#1`)
    },
    reading,
  )
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory, new Set(["words-row"]))
  try {
    await session.router().recover()
    await session.deliver(1)
    await session.router().recover()
    expect(session.posts).toEqual([
      ["reply", expect.objectContaining({ error: NATIVE_WRITE_UNKNOWN_REPLY })],
    ])
    expect(inbox.sends()).toEqual([])
  } finally {
    await session.close()
  }
})

test("a Send saved written on a row of its words, whose receipt had not posted when its pane's process ended, gets its write receipt once after an upgrade to a bridge that takes receipts", async () => {
  const directory = scratch()
  const synced: NativeRowSync = {
    sync: async () => "synced",
    held: async () => false,
    holds: async () => false,
    close: async () => undefined,
  }
  await recordSessionFile(
    directory,
    async (state) => {
      await state.handle(KEY)
      await state.handOver(KEY)
      await state.delivered("words-row", MESSAGE, "words", KEY)
      await state.recordNativeWrite(KEY)
    },
    synced,
  )
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const session = await pane(directory, new Set(["words-row"]))
  try {
    await session.router().recover()
    await session.deliver(1)
    await session.router().recover()
    expect(session.posts).toEqual([["written", MESSAGE, 1]])
    expect(inbox.sends()).toEqual([])
  } finally {
    await session.close()
  }
})

test("a Send whose refusal reply was owed when its pane's process ended gets the reply that it did not run after an upgrade to a bridge that takes receipts, posted as the refusal's, and is not handed over", async () => {
  const directory = scratch()
  await recordSessionFile(directory, async (state) => {
    await state.handle(KEY)
    await state.handOver(KEY)
    await state.oweRefusal(KEY)
  })
  const [refusal] = await recordPassReplies(directory)
  expect(refusal).toEqual({ error: NATIVE_WRITE_REFUSED_REPLY, followUp: false })
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory, new Set<string>())
  try {
    await session.router().recover()
    await session.deliver(1)
    await session.router().recover()
    expect(session.posts).toEqual([
      ["reply", { error: GIVEN_UP_REPLIES.prompt_check, followUp: false }],
    ])
    for (const words of [NATIVE_WRITE_REFUSED_REPLY, GIVEN_UP_REPLIES.prompt_check]) {
      expect(words).toMatch(/^Claude Code did not run this message: .* Send it again to run it\.$/)
    }
    expect((await session.attemptAtDispatch())?.state).toBe("failed")
    expect(inbox.sends()).toEqual([])
  } finally {
    await session.close()
  }
})

test("beside a bridge that takes receipts, a row of a Send's words that lands while the bridge holds the Send's line unanswered links nothing, so after a restart no cannot-tell reply comes and the bridge's answer decides the Send", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok", new Promise(() => undefined))
  const first = await pane(directory)
  try {
    void first.deliver(1).catch(() => undefined)
    await until("the Send's line", () => inbox.send())
    first.router().observe(liveRow("words-row"))
    await first.router().idle()
  } finally {
    await first.close()
  }
  resetUserTurnAcceptsForTests()
  inbox.answerWith("ok")
  const second = await pane(directory, new Set(["words-row"]))
  try {
    await second.router().recover()
    expect(second.posts).toEqual([])
    await second.deliver(2)
    await second.router().recover()
    expect(second.posts).toEqual([])
    expect(inbox.sends()).toHaveLength(2)
    expect(second.takes).toEqual([{ sessionId: SESSION, messageId: MESSAGE }])
  } finally {
    await second.close()
  }
})

test("a Send a held row was linked to in an earlier release's file gets the cannot-tell reply at once beside a bridge that takes receipts, and is not handed over", async () => {
  const directory = scratch()
  const file = userTurnStateFile(directory, SESSION)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    JSON.stringify({
      handled: [KEY],
      handled_before_receipts: [],
      commands: [],
      rows: [],
      receipt_states: [[KEY, "reserved"]],
      held_links: [[KEY, "words-row"]],
    }),
  )
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory, new Set(["words-row"]))
  try {
    await session.router().recover()
    expect(session.posts).toEqual([
      [
        "reply",
        expect.objectContaining({ error: NATIVE_WRITE_UNKNOWN_REPLY, reason: "transcript_unread" }),
      ],
    ])
    await session.deliver(1)
    expect(inbox.sends()).toEqual([])
    expect(session.posts).toHaveLength(1)
  } finally {
    await session.close()
  }
})

test("beside a bridge that takes receipts, a Send a Stop left unknown gets the cannot-tell reply naming the unread transcript after a restart, so it reads as not yet known, and is not handed over", async () => {
  const directory = scratch()
  const file = userTurnStateFile(directory, SESSION)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    JSON.stringify({
      handled: [KEY],
      commands: [],
      rows: [],
      receipt_states: [[KEY, "reserved"]],
      unknown_writes: [KEY],
    }),
  )
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory, new Set<string>())
  try {
    await session.router().recover()
    await session.deliver(1)
    await session.router().recover()
    expect(session.posts).toEqual([
      [
        "reply",
        expect.objectContaining({ error: NATIVE_WRITE_UNKNOWN_REPLY, reason: "transcript_unread" }),
      ],
    ])
    expect((await session.attemptAtDispatch())?.state).not.toBe("failed")
    expect(inbox.sends()).toEqual([])
  } finally {
    await session.close()
  }
})

test("the bridge's handoff line of an accepted Send records its handoff in Dispatch before its ack, also after a record Dispatch did not take", async () => {
  const directory = scratch()
  const answer = Promise.withResolvers<void>()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok", answer.promise)
  const session = await pane(directory)
  try {
    session.refuseHandoffs(1)
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    const sent = await until("the bridge's line of the Send", () => inbox.send())
    expect(sent.handoff_record).toBe(true)
    expect(session.acceptOptions[0]).toMatchObject({
      writeReceipt: "required",
      handoff: "required",
    })
    await until("the receipts connection", () => inbox.receipts[0])
    await inbox.handoff()
    await until("the refused record", () =>
      session.dispatchCalls.some(([call]) => call === "handoff"),
    )
    expect(inbox.lines.filter((line) => line.kind === "ack")).toEqual([])
    await until("the handoff's acknowledgement", () =>
      inbox.lines.some((line) => line.kind === "ack" && line.of === "handoff"),
    )
    expect(session.dispatchCalls.filter(([call]) => call === "handoff")).toEqual([
      ["handoff", MESSAGE, 1],
      ["handoff", MESSAGE, 1],
    ])
    answer.resolve()
    await until("the Send's frame settling", () =>
      session.nats.repliesOn("_INBOX.send").includes("done"),
    )
  } finally {
    await session.close()
  }
})

test("a held person's Send the bridge asks for its handoff record after a plugin restart gets the record before the ack", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  await heldThenClosed(directory, inbox.send)
  const opened = inbox.receipts.length
  const second = await pane(directory, new Set())
  try {
    await until("the reopened receipts connection", () => inbox.receipts.length > opened)
    second.refuseHandoffs(1)
    await inbox.handoff()
    await until("the refused record", () =>
      second.dispatchCalls.some(([call]) => call === "handoff"),
    )
    expect(inbox.lines.filter((line) => line.kind === "ack" && line.of === "handoff")).toEqual([])
    await until("the handoff's acknowledgement", () =>
      inbox.lines.some((line) => line.kind === "ack" && line.of === "handoff"),
    )
    expect(second.dispatchCalls.filter(([call]) => call === "handoff")).toEqual([
      ["handoff", MESSAGE, 1],
      ["handoff", MESSAGE, 1],
    ])
  } finally {
    await second.close()
  }
})

function noHandoffRoute(path: string): Response {
  return Response.json(
    { code: "NO_ROUTE", error: `no route for POST ${path}`, hint: "GET /api/v2 lists every route" },
    { status: 404 },
  )
}

const HANDOFF_FALLBACK = "has no route for a Send's handoff record"
const HANDOFF_HELD = "waits for its handoff record"
const HANDOFF_TAKEN = "took the handoff record"
const HANDOFF_REFUSED = "refused the handoff record"

function handoffAcks(inbox: Bridge): Line[] {
  return inbox.lines.filter((line) => line.kind === "ack" && line.of === "handoff")
}

function handoffCalls(session: Pane): unknown[][] {
  return session.dispatchCalls.filter(([call]) => call === "handoff")
}

function writtenLines(inbox: Bridge): string[] {
  return inbox.written.map((line) => line.message ?? line.id)
}

test("a Send accepted with no write receipt whose handoff record Dispatch's router answers 404 NO_ROUTE is written once with no record, the lines behind it in order, and the plugin says so once", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  inbox.askHandoffs()
  const session = await pane(directory)
  session.acceptWithoutReceipts(true)
  session.answerHandoffsWith(noHandoffRoute)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    session.nats.emitRelay(SESSION, {
      subject: directSubject,
      raw: deliveryRaw,
      seq: 2,
      reply: "_INBOX.agent",
    })
    session.nats.emitRelay(SESSION, {
      ...personSend(OTHER_MESSAGE, 1),
      seq: 3,
      reply: "_INBOX.other",
    })
    await until(
      "the first handoff line's acknowledgement, or its record asked again",
      () => handoffAcks(inbox).length > 0 || handoffCalls(session).length > 1,
    )
    expect(handoffCalls(session)).toEqual([["handoff", MESSAGE, 1]])
    for (const reply of ["_INBOX.send", "_INBOX.agent", "_INBOX.other"]) {
      expect(await session.nats.settled(reply)).toBe("done")
    }
    expect(writtenLines(inbox)).toEqual([MESSAGE, "evt-42", OTHER_MESSAGE])
    expect(
      inbox.lines.filter((line) => line.kind === undefined && line.message !== undefined),
    ).toHaveLength(2)
    expect(handoffAcks(inbox)).toHaveLength(2)
    expect(handoffCalls(session)).toEqual([["handoff", MESSAGE, 1]])
    expect(session.handoffsRecorded).toEqual([])
    expect(session.warnings.filter((line) => line.includes(HANDOFF_FALLBACK))).toHaveLength(1)
  } finally {
    await session.close()
  }
})

test("the first Send accepted with no write receipt HANDOFF_ROUTE_RECHECK_MS after Dispatch's router answered 404 NO_ROUTE asks for its handoff record again, and gets it once Dispatch serves the route", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  inbox.askHandoffs()
  let now = Date.now()
  const session = await pane(directory, undefined, { clock: () => now })
  session.acceptWithoutReceipts(true)
  session.answerHandoffsWith(noHandoffRoute)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until(
      "the handoff line's acknowledgement, or its record asked again",
      () => handoffAcks(inbox).length > 0 || handoffCalls(session).length > 1,
    )
    expect(handoffAcks(inbox)).toHaveLength(1)
    expect(await session.nats.settled("_INBOX.send")).toBe("done")
    now += HANDOFF_ROUTE_RECHECK_MS - 1
    session.nats.emitRelay(SESSION, {
      ...personSend(OTHER_MESSAGE, 1),
      seq: 2,
      reply: "_INBOX.other",
    })
    expect(await session.nats.settled("_INBOX.other")).toBe("done")
    expect(handoffCalls(session)).toEqual([["handoff", MESSAGE, 1]])
    now += 1
    session.answerHandoffsWith(undefined)
    session.nats.emitRelay(SESSION, {
      ...personSend(THIRD_MESSAGE, 1),
      seq: 3,
      reply: "_INBOX.third",
    })
    expect(await session.nats.settled("_INBOX.third")).toBe("done")
    expect(handoffCalls(session)).toEqual([
      ["handoff", MESSAGE, 1],
      ["handoff", THIRD_MESSAGE, 1],
    ])
    expect(session.handoffsRecorded).toEqual([[THIRD_MESSAGE, 1]])
    expect(writtenLines(inbox)).toEqual([MESSAGE, OTHER_MESSAGE, THIRD_MESSAGE])
    expect(session.warnings.filter((line) => line.includes(HANDOFF_FALLBACK))).toHaveLength(1)
  } finally {
    await session.close()
  }
})

async function nextTryOrAnswer(session: Pane, inbox: Bridge): Promise<void> {
  await until(
    "the held record's next try, the handoff line's ack, or a reopened receipts connection",
    () =>
      session.retriesWaiting() > 0 ||
      inbox.lines.some((line) => line.kind === "ack" && line.of?.startsWith("handoff")) ||
      inbox.receipts.length > 1,
  )
}

async function heldUntilRecorded(answer: (path: string) => Response) {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  inbox.askHandoffs()
  const session = await pane(directory, undefined, { manualRetries: true })
  session.answerHandoffsWith(answer)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    session.nats.emitRelay(SESSION, {
      subject: directSubject,
      raw: deliveryRaw,
      seq: 2,
      reply: "_INBOX.agent",
    })
    await nextTryOrAnswer(session, inbox)
    await session.tryAgain()
    await nextTryOrAnswer(session, inbox)
    expect(handoffCalls(session)).toHaveLength(2)
    expect(handoffAcks(inbox)).toEqual([])
    expect(inbox.written).toEqual([])
    expect(session.warnings.filter((line) => line.includes(HANDOFF_FALLBACK))).toEqual([])
    session.answerHandoffsWith(undefined)
    await session.tryAgain()
    for (const reply of ["_INBOX.send", "_INBOX.agent"]) {
      expect(await session.nats.settled(reply)).toBe("done")
    }
    expect(writtenLines(inbox)).toEqual([MESSAGE, "evt-42"])
    expect(session.handoffsRecorded).toEqual([[MESSAGE, 1]])
  } finally {
    await session.close()
  }
}

test("a Send whose handoff record Dispatch answers 500 stays held with the line behind it until Dispatch takes the record", () =>
  heldUntilRecorded(() =>
    Response.json({ code: "INTERNAL", error: "internal server error" }, { status: 500 }),
  ))

test("a Send whose handoff record is refused with a proxy's 404 page stays held with the line behind it until Dispatch takes the record", () =>
  heldUntilRecorded(
    () =>
      new Response("404 page not found\n", {
        status: 404,
        headers: { "content-type": "text/plain; charset=utf-8" },
      }),
  ))

test("a Send whose owed handoff record Dispatch's router answers 404 NO_ROUTE holds its place with a later Send behind it, goes at HANDOFF_ROUTE_RECHECK_MS with the later Send after it, and gets its record late once the route answers", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  inbox.askHandoffs()
  let now = Date.now()
  const session = await pane(directory, undefined, { clock: () => now, manualRetries: true })
  session.answerHandoffsWith(noHandoffRoute)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    session.nats.emitRelay(SESSION, {
      ...personSend(OTHER_MESSAGE, 1),
      seq: 2,
      reply: "_INBOX.other",
    })
    await nextTryOrAnswer(session, inbox)
    expect(handoffAcks(inbox)).toEqual([])
    expect(inbox.written).toEqual([])
    const held = session.warnings.filter((line) => line.includes(HANDOFF_HELD))
    expect(held).toHaveLength(1)
    expect(held[0]).toContain(MESSAGE)
    now += HANDOFF_ROUTE_RECHECK_MS - 1
    await session.tryAgain()
    await nextTryOrAnswer(session, inbox)
    expect(handoffAcks(inbox)).toEqual([])
    expect(inbox.written).toEqual([])
    now += 1
    await session.tryAgain()
    for (const reply of ["_INBOX.send", "_INBOX.other"]) {
      expect(await session.nats.settled(reply)).toBe("done")
    }
    expect(writtenLines(inbox)).toEqual([MESSAGE, OTHER_MESSAGE])
    expect(session.handoffsRecorded).toEqual([])
    expect(session.warnings.filter((line) => line.includes(HANDOFF_HELD))).toHaveLength(1)
    session.answerHandoffsWith(undefined)
    await session.tryAgain()
    await until("both late records", () => session.handoffsRecorded.length === 2)
    expect(session.handoffsRecorded).toEqual(
      expect.arrayContaining([
        [MESSAGE, 1],
        [OTHER_MESSAGE, 1],
      ]),
    )
    const late = session.warnings.filter((line) => line.includes(HANDOFF_TAKEN))
    expect(late.filter((line) => line.includes(MESSAGE))).toHaveLength(1)
  } finally {
    await session.close()
  }
})

for (const [refusal, answer] of [
  [
    "404 MESSAGE_NOT_FOUND",
    () => Response.json({ code: "MESSAGE_NOT_FOUND", error: "message not found" }, { status: 404 }),
  ],
  [
    "403 ACCEPT_FORBIDDEN",
    () =>
      Response.json(
        {
          code: "ACCEPT_FORBIDDEN",
          error: "only the session that accepted this attempt records its handoff",
        },
        { status: 403 },
      ),
  ],
] as const) {
  test(`a Send whose handoff record Dispatch refuses with its own ${refusal} has its handoff line acknowledged handoff_refused, is given up with no reply, its frame settled at its first offer with no notice, and the line behind it goes on`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "ok")
    inbox.askHandoffs()
    const written: string[] = []
    const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
      written.push(String(chunk))
      return true
    })
    const session = await pane(directory, undefined, { manualRetries: true })
    session.answerHandoffsWith(answer)
    try {
      session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
      session.nats.emitRelay(SESSION, {
        subject: directSubject,
        raw: deliveryRaw,
        seq: 2,
        reply: "_INBOX.agent",
      })
      await nextTryOrAnswer(session, inbox)
      const sent = await until("the bridge's line of the Send", () => inbox.send())
      expect(
        inbox.lines.filter((line) => line.kind === "ack" && line.of?.startsWith("handoff")),
      ).toEqual([{ kind: "ack", id: sent.id, uuid: sent.uuid, of: "handoff_refused" }])
      expect(await session.nats.settled("_INBOX.agent")).toBe("done")
      const offers = [
        await session.nats.settled("_INBOX.send"),
        await session.deliver(2),
        await session.deliver(3),
      ]
      expect({
        offers,
        lines: inbox.sends().length,
        accepts: session.dispatchCalls.filter(([call]) => call === "accept").length,
        records: handoffCalls(session).length,
        notices: inbox.notices().length,
        stderr: written.filter(
          (line) => line.startsWith(DELIVERY_FAILED_LINE) || line.includes("does not come again"),
        ),
      }).toEqual({
        offers: ["done", "done", "done"],
        lines: 1,
        accepts: 1,
        records: 1,
        notices: 0,
        stderr: [],
      })
      expect(writtenLines(inbox)).toEqual(["evt-42"])
      expect(session.retriesWaiting()).toBe(0)
      expect(session.state().canRecover(KEY)).toBe(false)
      expect(session.replies).toEqual([])
      const said = session.warnings.filter((line) => line.includes(HANDOFF_REFUSED))
      expect(said).toHaveLength(1)
      expect(said[0]).toContain(MESSAGE)
    } finally {
      await session.close()
      stderr.mockRestore()
    }
  })
}

test("a Send whose handoff record Dispatch refused for good, whose handoff_refused ack the bridge lost with its connection, is answered handoff_refused again, asking Dispatch nothing, and never written", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  inbox.askHandoffs()
  inbox.loseNextHandoffAck()
  const session = await pane(directory)
  session.answerHandoffsWith((path) =>
    handoffCalls(session).length === 1
      ? Response.json(
          {
            code: "ACCEPT_FORBIDDEN",
            error: "only the session that accepted this attempt records its handoff",
          },
          { status: 403 },
        )
      : noHandoffRoute(path),
  )
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    session.nats.emitRelay(SESSION, {
      subject: directSubject,
      raw: deliveryRaw,
      seq: 2,
      reply: "_INBOX.agent",
    })
    expect(await session.nats.settled("_INBOX.agent")).toBe("done")
    const sent = await until("the bridge's line of the Send", () => inbox.send())
    expect(inbox.receipts).toHaveLength(2)
    expect(
      inbox.lines.filter((line) => line.kind === "ack" && line.of?.startsWith("handoff")),
    ).toEqual([
      { kind: "ack", id: sent.id, uuid: sent.uuid, of: "handoff_refused" },
      { kind: "ack", id: sent.id, uuid: sent.uuid, of: "handoff_refused" },
    ])
    expect(writtenLines(inbox)).toEqual(["evt-42"])
    expect(handoffCalls(session)).toEqual([["handoff", MESSAGE, 1]])
    expect(session.state().canRecover(KEY)).toBe(false)
  } finally {
    await session.close()
  }
})

test("a Send whose handoff record a transient failure held gets it at the next try after a /clear, asked as the session that accepted it, and is written once", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  inbox.askHandoffs()
  const session = await pane(directory, undefined, { manualRetries: true })
  session.refuseHandoffs(1)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await nextTryOrAnswer(session, inbox)
    expect(handoffAcks(inbox)).toEqual([])
    session.clearSession("ses_cleared")
    await session.tryAgain()
    expect(await session.nats.settled("_INBOX.send")).toBe("done")
    expect(writtenLines(inbox)).toEqual([MESSAGE])
    expect(session.handoffsRecorded).toEqual([[MESSAGE, 1]])
    expect(handoffAcks(inbox)).toHaveLength(1)
    expect(session.warnings.filter((line) => line.includes(HANDOFF_REFUSED))).toEqual([])
  } finally {
    await session.close()
  }
})

for (const when of ["armed before the stop", "in flight at the stop"] as const) {
  test(`a Send held for its handoff record has it asked no more after the plugin's stop, with its try ${when}`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "ok")
    inbox.askHandoffs()
    const session = await pane(directory, undefined, { manualRetries: true })
    const answering = Promise.withResolvers<void>()
    session.answerHandoffsWith(async () => {
      if (handoffCalls(session).length === 2) await answering.promise
      return Response.json({ code: "INTERNAL", error: "internal server error" }, { status: 500 })
    })
    try {
      session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
      await nextTryOrAnswer(session, inbox)
      expect(session.retriesWaiting()).toBe(1)
      if (when === "armed before the stop") {
        session.stop()
        session.retryNow()
      } else {
        await session.tryAgain()
        session.stop()
        answering.resolve()
      }
      await span(200, "an ask or a next try that never comes leaves no state to wait for")
      expect(handoffCalls(session)).toHaveLength(when === "armed before the stop" ? 1 : 2)
      expect(session.retriesWaiting()).toBe(0)
      expect(handoffAcks(inbox)).toEqual([])
    } finally {
      answering.resolve()
      await session.close()
    }
  })
}

test("a held person's Send whose transcript_unread line carries the bridge's report of its take gets one taken receipt with that report, no cannot-tell reply, then the write receipt at the settled line", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const session = await pane(directory)
  const taken = { reason: "row_unsaved" }
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the receipts connection", () => inbox.receipts[0])
    const sent = inbox.send()
    if (sent === undefined) throw new Error("the bridge has no line of the Send")
    await inbox.unread("its row's sync failed", taken)
    await until("the acknowledgement", () => inbox.lines.some((line) => line.kind === "ack"))
    await session.router().recover()
    expect(session.replies).toEqual([])
    expect(session.posts).toEqual([["taken", MESSAGE, 1, taken]])
    await inbox.settle(sent)
    await attemptQuiet(inbox, 2)
    await session.router().recover()
    expect(session.posts).toEqual([
      ["taken", MESSAGE, 1, taken],
      ["written", MESSAGE, 1],
    ])
  } finally {
    await session.close()
  }
})

const toolNames = (count: number): string[] =>
  Array.from({ length: count }, (_, index) => `Tool${index}`)
const LONGEST_TOOL_NAME = "é".repeat(TAKEN_TOOL_NAME_MAX_BYTES / 2)

const TAKEN_REPORTS = [
  [
    "at Dispatch's bounds",
    {
      reason: "turn_incomplete",
      tool_record: "named",
      tools: [...toolNames(TAKEN_TOOL_NAMES_MAX - 1), LONGEST_TOOL_NAME],
    },
    "taken",
  ],
  [
    "of more tool names than Dispatch takes",
    { reason: "turn_incomplete", tool_record: "named", tools: toolNames(TAKEN_TOOL_NAMES_MAX + 1) },
    "cannot tell",
  ],
  [
    "naming a tool longer than Dispatch takes",
    { reason: "turn_incomplete", tool_record: "named", tools: [`x${LONGEST_TOOL_NAME}`] },
    "cannot tell",
  ],
  ["of a reason Dispatch does not take", { reason: "row_lost" }, "cannot tell"],
  [
    "of a tool record Dispatch does not take",
    { reason: "turn_incomplete", tool_record: "partial" },
    "cannot tell",
  ],
] as const

async function postsOfReportedTake(
  surface: "answer" | "line",
  taken: object,
): Promise<unknown[][]> {
  const directory = scratch()
  const inbox = await bridge(
    join(directory, "inbox.sock"),
    surface === "answer" ? "transcript_unread" : "undecided",
  )
  if (surface === "answer") inbox.reportTake(taken)
  const session = await pane(directory)
  try {
    if (surface === "answer") {
      expect(await session.deliver(1)).toBe("nak")
      await until("the receipts connection of the watch", () => inbox.receipts[0])
    } else {
      session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
      await until("the receipts connection", () => inbox.receipts[0])
      await inbox.unread("its row's sync failed", taken)
      await until("the acknowledgement", () => inbox.lines.some((line) => line.kind === "ack"))
    }
    await session.router().recover()
    await actOnAttempt(KEY, () => undefined)
    return [...session.posts]
  } finally {
    await session.close()
  }
}

for (const [surface, send] of [
  ["answer", "a person's Send the bridge answers transcript_unread with"],
  ["line", "a held person's Send whose transcript_unread line carries"],
] as const) {
  for (const [bounds, taken, posted] of TAKEN_REPORTS) {
    test(`${send} a report of its take ${bounds} gets ${posted === "taken" ? "one taken receipt with that report, and no cannot-tell reply" : "the cannot-tell reply, and no taken receipt"}`, async () => {
      expect(await postsOfReportedTake(surface, taken)).toEqual(
        posted === "taken" ? [["taken", MESSAGE, 1, taken]] : [["reply", CANNOT_TELL.result]],
      )
    })
  }
}

test("a late first accept stating the bridge's hold that Dispatch fails uncommitted states it again on a restarted plugin's retry, and the Send runs as the person's own line", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const agentLine = ["evt-agent", "uuid-agent"] as const
  await userTurnState(
    userTurnStateFile(directory, SESSION),
    { handled: [], commands: [], rows: [] },
    undefined,
    undefined,
    undefined,
    { receiptBridge: true },
  ).saveInboxHolds([agentLine], { since: Date.now() - 120_000, lines: [agentLine] })
  const storedAt = new Date(Date.now() - 90_000).toISOString()
  const first = await pane(directory, undefined, { unanswered: true })
  try {
    first.nats.emitRelay(SESSION, {
      ...personSend(MESSAGE, 1),
      seq: 1,
      reply: "_INBOX.send-1",
      delivered: 1,
      storedAt,
    })
    expect(await first.nats.settled("_INBOX.send-1")).toBe("nak")
    expect(first.acceptOptions).toEqual([
      expect.objectContaining({ handled: "behind_bridge_hold" }),
    ])
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
  const second = await pane(directory, new Set(), { staleAccepts: true, noAcceptance: true })
  try {
    second.nats.emitRelay(SESSION, {
      ...personSend(MESSAGE, 1),
      seq: 1,
      reply: "_INBOX.send-2",
      delivered: 2,
      storedAt,
    })
    expect(await second.nats.settled("_INBOX.send-2")).toBe("done")
    expect(second.acceptOptions).not.toEqual([])
    for (const options of second.acceptOptions) {
      expect(options).toMatchObject({ handled: "behind_bridge_hold" })
    }
    expect(inbox.sends()).toHaveLength(1)
    expect(inbox.cards()).toEqual([])
  } finally {
    await second.close()
  }
})

test("a settled line of a Send this session handled and holds no reservation of, as behind a Dispatch with no receipt routes, reserves nothing, and no recovery pass asks to recover it", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const file = userTurnStateFile(directory, SESSION)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    JSON.stringify({
      inbox_holds: [["other", "other-row"]],
      handled: [KEY],
      handled_before_receipts: [],
      commands: [],
      rows: [],
    }),
  )
  const noReceiptRoute = Promise.reject(
    new DispatchServiceError("NO_ROUTE", 404, "no route for POST /api/v1/messages/written"),
  )
  noReceiptRoute.catch(() => undefined)
  const session = await pane(directory, new Set(), { writePosts: { before: noReceiptRoute } })
  try {
    await inbox.settle({ id: MESSAGE, uuid: inboxAttemptUUID({ messageId: MESSAGE, attempt: 1 }) })
    await until("the settled line's acknowledgement", () =>
      inbox.lines.some((line) => line.kind === "ack" && line.of === "settled"),
    )
    await actOnAttempt(KEY, () => undefined)
    expect((await readUserTurnState(file)).receipt_states ?? []).toEqual([])
    await session.router().recover()
    await session.router().recover()
    expect(session.dispatchCalls).toEqual([])
    expect(session.posts).toEqual([])
  } finally {
    await session.close()
  }
})

test("a Send accepted within HANDOFF_ROUTE_RECHECK_MS of Dispatch's router answering a handoff record 404 NO_ROUTE asks for no handoff record, and the first accept after it asks again", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  inbox.askHandoffs()
  let now = Date.now()
  const session = await pane(directory, undefined, { clock: () => now })
  session.acceptWithoutReceipts(true)
  session.answerHandoffsWith(noHandoffRoute)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    expect(await session.nats.settled("_INBOX.send")).toBe("done")
    now += HANDOFF_ROUTE_RECHECK_MS - 1
    session.nats.emitRelay(SESSION, {
      ...personSend(OTHER_MESSAGE, 1),
      seq: 2,
      reply: "_INBOX.other",
    })
    expect(await session.nats.settled("_INBOX.other")).toBe("done")
    now += 1
    session.answerHandoffsWith(undefined)
    session.nats.emitRelay(SESSION, {
      ...personSend(THIRD_MESSAGE, 1),
      seq: 3,
      reply: "_INBOX.third",
    })
    expect(await session.nats.settled("_INBOX.third")).toBe("done")
    expect(
      session.acceptOptions.map((options) =>
        typeof options === "object" && options !== null && "handoff" in options
          ? options.handoff
          : undefined,
      ),
    ).toEqual(["required", undefined, "required"])
    expect(session.handoffsRecorded).toEqual([[THIRD_MESSAGE, 1]])
  } finally {
    await session.close()
  }
})

test("a Send whose accept answered its handoff pending stays held, with the line behind it, while its record is answered 404 NO_ROUTE, until Dispatch records it, and no fallback starts", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  inbox.askHandoffs()
  const session = await pane(directory, undefined, { handoffPending: true })
  session.answerHandoffsWith(noHandoffRoute)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    session.nats.emitRelay(SESSION, {
      subject: directSubject,
      raw: deliveryRaw,
      seq: 2,
      reply: "_INBOX.agent",
    })
    await until(
      "the handoff line's acknowledgement, or its record asked again",
      () => handoffAcks(inbox).length > 0 || handoffCalls(session).length > 1,
    )
    expect(handoffAcks(inbox)).toEqual([])
    expect(inbox.written).toEqual([])
    expect(session.warnings.filter((line) => line.includes(HANDOFF_FALLBACK))).toEqual([])
    session.answerHandoffsWith(undefined)
    for (const reply of ["_INBOX.send", "_INBOX.agent"]) {
      expect(await session.nats.settled(reply)).toBe("done")
    }
    session.nats.emitRelay(SESSION, {
      ...personSend(OTHER_MESSAGE, 1),
      seq: 3,
      reply: "_INBOX.other",
    })
    expect(await session.nats.settled("_INBOX.other")).toBe("done")
    expect(writtenLines(inbox)).toEqual([MESSAGE, "evt-42", OTHER_MESSAGE])
    expect(session.handoffsRecorded).toEqual([
      [MESSAGE, 1],
      [OTHER_MESSAGE, 1],
    ])
    expect(session.acceptOptions).toEqual([
      expect.objectContaining({ handoff: "required" }),
      expect.objectContaining({ handoff: "required" }),
    ])
  } finally {
    await session.close()
  }
})

test("after a plugin restart, the handoff record of a held Send whose accept answered its handoff pending is asked again on 404 NO_ROUTE, and the line stays held until Dispatch records it", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const first = await pane(directory, undefined, { handoffPending: true })
  try {
    first.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the saved hold", async () => (await first.savedHolds()) !== undefined)
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
  const opened = inbox.receipts.length
  const second = await pane(directory, new Set())
  second.answerHandoffsWith(noHandoffRoute)
  try {
    await until("the reopened receipts connection", () => inbox.receipts.length > opened)
    await inbox.handoff()
    await until(
      "the handoff line's acknowledgement, or its record asked again",
      () => handoffAcks(inbox).length > 0 || handoffCalls(second).length > 1,
    )
    expect(handoffAcks(inbox)).toEqual([])
    expect(second.warnings.filter((line) => line.includes(HANDOFF_FALLBACK))).toEqual([])
    second.answerHandoffsWith(undefined)
    await until("the handoff's acknowledgement", () => handoffAcks(inbox).length > 0)
    expect(second.handoffsRecorded).toEqual([[MESSAGE, 1]])
  } finally {
    await second.close()
  }
})

test("a Send whose accept answered its handoff pending is written with no record, the line behind it in order, once Dispatch's router has answered its record 404 NO_ROUTE for HANDOFF_ROUTE_RECHECK_MS, and the plugin says so once", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  inbox.askHandoffs()
  let now = Date.now()
  const session = await pane(directory, undefined, {
    handoffPending: true,
    clock: () => now,
    manualRetries: true,
  })
  session.answerHandoffsWith(noHandoffRoute)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    session.nats.emitRelay(SESSION, {
      subject: directSubject,
      raw: deliveryRaw,
      seq: 2,
      reply: "_INBOX.agent",
    })
    await nextTryOrAnswer(session, inbox)
    expect(handoffAcks(inbox)).toEqual([])
    now += HANDOFF_ROUTE_RECHECK_MS - 1
    await session.tryAgain()
    await nextTryOrAnswer(session, inbox)
    expect(handoffAcks(inbox)).toEqual([])
    expect(inbox.written).toEqual([])
    now += 1
    await session.tryAgain()
    await until("the handoff line's acknowledgement", () => handoffAcks(inbox).length > 0)
    expect(handoffAcks(inbox)).toHaveLength(1)
    for (const reply of ["_INBOX.send", "_INBOX.agent"]) {
      expect(await session.nats.settled(reply)).toBe("done")
    }
    expect(writtenLines(inbox)).toEqual([MESSAGE, "evt-42"])
    expect(session.handoffsRecorded).toEqual([])
    const said = session.warnings.filter((line) => line.includes(HANDOFF_FALLBACK))
    expect(said).toHaveLength(1)
    expect(said[0]).toContain(MESSAGE)
  } finally {
    await session.close()
  }
})

test("a second Send whose accept answered its handoff pending is written with no record at its record's first 404 NO_ROUTE once Dispatch's router has answered handoff records so for HANDOFF_ROUTE_RECHECK_MS", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  inbox.askHandoffs()
  let now = Date.now()
  const session = await pane(directory, undefined, {
    handoffPending: true,
    clock: () => now,
    manualRetries: true,
  })
  session.answerHandoffsWith(noHandoffRoute)
  const askedOf = (message: string) =>
    handoffCalls(session).filter(([, id]) => id === message).length
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    session.nats.emitRelay(SESSION, {
      ...personSend(OTHER_MESSAGE, 1),
      seq: 2,
      reply: "_INBOX.other",
    })
    await until("both accepts", () => session.acceptOptions.length === 2)
    await nextTryOrAnswer(session, inbox)
    expect(handoffAcks(inbox)).toEqual([])
    now += HANDOFF_ROUTE_RECHECK_MS
    await session.tryAgain()
    await until("the second handoff line's acknowledgement", () => handoffAcks(inbox).length > 1)
    expect(handoffAcks(inbox)).toHaveLength(2)
    for (const reply of ["_INBOX.send", "_INBOX.other"]) {
      expect(await session.nats.settled(reply)).toBe("done")
    }
    expect(writtenLines(inbox)).toEqual([MESSAGE, OTHER_MESSAGE])
    expect(askedOf(OTHER_MESSAGE)).toBe(1)
    expect(session.handoffsRecorded).toEqual([])
    const said = session.warnings.filter((line) => line.includes(HANDOFF_FALLBACK))
    expect(said).toHaveLength(2)
    expect(said[0]).toContain(MESSAGE)
    expect(said[1]).toContain(OTHER_MESSAGE)
  } finally {
    await session.close()
  }
})

test("a Send whose accept answered its handoff pending after HANDOFF_ROUTE_RECHECK_MS of 404 NO_ROUTE answers stays held at its record's 404 NO_ROUTE until Dispatch records it", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  inbox.askHandoffs()
  let now = Date.now()
  const session = await pane(directory, undefined, { clock: () => now })
  session.acceptWithoutReceipts(true)
  session.answerHandoffsWith(noHandoffRoute)
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    expect(await session.nats.settled("_INBOX.send")).toBe("done")
    now += HANDOFF_ROUTE_RECHECK_MS
    session.acceptWithoutReceipts(false)
    session.holdHandoffsPending(true)
    session.nats.emitRelay(SESSION, {
      ...personSend(OTHER_MESSAGE, 1),
      seq: 2,
      reply: "_INBOX.other",
    })
    await until(
      "the second handoff line's acknowledgement, or its record asked again",
      () => handoffAcks(inbox).length > 1 || handoffCalls(session).length > 2,
    )
    expect(handoffAcks(inbox)).toHaveLength(1)
    expect(writtenLines(inbox)).toEqual([MESSAGE])
    session.answerHandoffsWith(undefined)
    expect(await session.nats.settled("_INBOX.other")).toBe("done")
    expect(writtenLines(inbox)).toEqual([MESSAGE, OTHER_MESSAGE])
    expect(session.handoffsRecorded).toEqual([[OTHER_MESSAGE, 1]])
    expect(session.acceptOptions).toEqual([
      expect.objectContaining({ handoff: "required" }),
      expect.objectContaining({ handoff: "required" }),
    ])
    expect(session.warnings.filter((line) => line.includes(HANDOFF_FALLBACK))).toHaveLength(1)
  } finally {
    await session.close()
  }
})

test("a second Send whose accept answered its handoff pending stays held at its record's 404 NO_ROUTE until Dispatch records it, once Dispatch took the first's record after nearly HANDOFF_ROUTE_RECHECK_MS of 404 NO_ROUTE answers", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  inbox.askHandoffs()
  let now = Date.now()
  const session = await pane(directory, undefined, { handoffPending: true, clock: () => now })
  session.answerHandoffsWith(noHandoffRoute)
  const askedOf = (message: string) =>
    handoffCalls(session).filter(([, id]) => id === message).length
  try {
    session.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    session.nats.emitRelay(SESSION, {
      ...personSend(OTHER_MESSAGE, 1),
      seq: 2,
      reply: "_INBOX.other",
    })
    await until("both accepts", () => session.acceptOptions.length === 2)
    await until(
      "the first handoff line's acknowledgement, or its record asked again",
      () => handoffAcks(inbox).length > 0 || askedOf(MESSAGE) > 1,
    )
    expect(handoffAcks(inbox)).toEqual([])
    now += HANDOFF_ROUTE_RECHECK_MS - 1
    session.answerHandoffsWith((path) =>
      path.includes(`/messages/${MESSAGE}/`) ? undefined : noHandoffRoute(path),
    )
    await until("the first's record taken", () => session.handoffsRecorded.length > 0)
    now += 1
    await until(
      "the second handoff line's acknowledgement, or its record asked again",
      () => handoffAcks(inbox).length > 1 || askedOf(OTHER_MESSAGE) > 1,
    )
    expect(handoffAcks(inbox)).toHaveLength(1)
    expect(writtenLines(inbox)).toEqual([MESSAGE])
    session.answerHandoffsWith(undefined)
    for (const reply of ["_INBOX.send", "_INBOX.other"]) {
      expect(await session.nats.settled(reply)).toBe("done")
    }
    expect(session.warnings.filter((line) => line.includes(HANDOFF_FALLBACK))).toEqual([])
    expect(writtenLines(inbox)).toEqual([MESSAGE, OTHER_MESSAGE])
    expect(session.handoffsRecorded).toEqual([
      [MESSAGE, 1],
      [OTHER_MESSAGE, 1],
    ])
  } finally {
    await session.close()
  }
})

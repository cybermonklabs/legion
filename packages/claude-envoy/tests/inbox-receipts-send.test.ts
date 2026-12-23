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

// The inbox's unix socket stands in for `legion claude-bridge`'s, which Go binds and so holds to
// the 107 bytes a socket path holds on Linux (`socketPathRefusal`). The maker names a directory
// <prefix>-XXXXXX, which also holds the session's state.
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

/** `legion claude-bridge`'s inbox, answering every line of a person's Send with `code` (`ok` for a
 *  take, undefined for a refusal that carries no code, `malformed` for an answer that names the
 *  line and says nothing of it, `hangup` for none: the connection the line came on ends unanswered),
 *  receipts connection. `answerWith` changes the answer of the lines after it, and when they are
 *  answered. A stop line is answered stopped, once the gate `holdStops` sets settles where one is
 *  set, and names the Send only while the bridge answers its line `withdrawn`. A card of an
 *  attempt, a line that names its rows and no message, is taken, or refused with `cardCode` where
 *  that is given. `refuseOthers` has every line that names no message but a failure notice, an
 *  agent's message or a card, refused with no code. `dropEach` has Claude Code drop every prompt
 *  for good, as a hook that blocks each one does: a refusal with no code names that lasting drop
 *  (`drop`), and a card and the failure notice are refused so too. `askHandoffs` has the bridge
 *  answer the lines in the order they came, as its queue writes them, and ask for the handoff of
 *  each line marked handoff_record when it reaches that line, answering the line and every line
 *  behind it only once that handoff line is acknowledged; a line acknowledged handoff_refused is
 *  retired unwritten and refused with no code. `written` lists the lines it handed to
 *  Claude Code, in that order. `reportTake` adds the bridge's report of the take (`taken`) to each
 *  answer with a code, as an answer coded transcript_unread carries it where evidence other than
 *  the Send's row proves the take. As the bridge does, it sends a taken line only on a receipts
 *  connection whose opening line lists taken in its reads. `refuseWith` sets the words of a
 *  refusal with no code. `loseNextHandoffAck` has the connection the next ack of a handoff line
 *  comes on end before the bridge reads that ack, as a dropped connection loses it, so the line
 *  stays owed. */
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
  /** The row id the bridge takes a person's Send's line under, where not the line's own. */
  let takeRow: string | undefined
  let takes = 0
  const lines: Line[] = []
  const written: Line[] = []
  const receipts: Socket[] = []
  /** What each receipts connection's opening line lists in its reads. */
  const reading = new Map<Socket, readonly string[]>()
  // The receipts lines not acknowledged yet, which the bridge's journal owes and writes again on
  // each new receipts connection (`Journal.Receipts`).
  const owed: Record<string, unknown>[] = []
  const reads = (socket: Socket, receipt: Record<string, unknown>): boolean =>
    receipt["kind"] !== "taken" || (reading.get(socket)?.includes("taken") ?? false)
  /** The end of the bridge's queue while it asks for handoffs: each line is answered after it. */
  let queue = Promise.resolve()
  /** What each handoff line still unacknowledged lets go of once its ack comes, with what the ack
   *  names, by id and uuid. */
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
  /** Writes a receipts line about `about`, the Send's line by default, on the latest receipts
   *  connection, and on each later one until the line is acknowledged. */
  const receipt = async (
    fields: Record<string, unknown>,
    about = lines.find((line) => line.message === MESSAGE),
  ) => {
    const socket = await until("the receipts connection", () => receipts.at(-1))
    const line = { ...fields, id: about?.id ?? "evt-saved", uuid: about?.uuid ?? "uuid-saved" }
    owed.push(line)
    if (socket.writable && reads(socket, line)) socket.write(`${JSON.stringify(line)}\n`)
  }
  /** Asks for the handoff of `about` on the receipts connection, and resolves with what the
   *  plugin's ack of that handoff line names once it comes. */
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
    /** The lines of the relay's failure notice, which name no Dispatch message. */
    notices: () => lines.filter((line) => line.content?.includes("message not shown")),
    /** The cards of an attempt the bridge got: lines that name its rows and no message. */
    cards: () =>
      lines.filter((line) => line.message === undefined && line.legacy_uuid !== undefined),
    /** How many lines of the Send the bridge answered taken. */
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
    /** A refused line, naming `drop` as the lasting drop it shows where that is given. */
    refuse: (count: number, error = "the bridge proved the Send not taken", drop?: string) =>
      receipt({ kind: "refused", count, error, ...(drop === undefined ? {} : { drop }) }),
    /** A refused line that says a Stop withdrew the Send, with the Stop's words. */
    withdraw: (count: number, error: string) =>
      receipt({ kind: "refused", count, error, withdrawn: true }),
    /** A transcript_unread line: the take is durable, and no sync has covered the Send's row;
     *  `taken` is the bridge's report of a take evidence other than its row proves. */
    unread: (error = "no sync of the transcript has covered its row", taken?: object) =>
      receipt({ kind: "transcript_unread", error, ...(taken === undefined ? {} : { taken }) }),
    /** A taken line, of the Send's line or of `about`: evidence other than the Send's row, its echo
     *  or a result naming it alone, proved its take after its transcript_unread answer or line went
     *  out. */
    taken: (about?: Line) => receipt({ kind: "taken", taken: TAKEN_ROW_UNSAVED }, about),
    /** The acknowledgements of the Send's taken lines. */
    takenAcks: () => lines.filter((line) => line.kind === "ack" && line.of === "taken"),
    /** A handoff line: the bridge hands the Send over once its handoff is recorded. */
    handoff: () => receipt({ kind: "handoff" }),
  }
}

/** Holds the turn state's saves it gates in the pane it is given to, once its mode is set: `hang`
 *  never makes the save, and `save, then hang` makes it and never answers, as a process that dies
 *  there does. */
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

/** Holds the error replies the pane it is given to posts, once its mode is set: `hang` never posts
 *  one, `land, then hang` posts it, so Dispatch holds it, and never answers, as a process that dies
 *  there does, `refuse` fails it unposted, as a post Dispatch gave no answer past the reply
 *  route's retries does, and `wait` posts it once `gate` settles. */
class ReplyPosts {
  mode: "pass" | "hang" | "land, then hang" | "refuse" | "wait" = "pass"
  held = 0
  readonly gate = Promise.withResolvers<void>()
}

/** The error each scratch directory's Send's attempt holds at Dispatch, which an error reply
 *  without a reason set there, as Dispatch's answer to that reply records
 *  (`message_delivery.go`), across the panes of one directory: the first such reply fails the
 *  attempt, and Dispatch leaves a failed attempt as it is. */
const failedAtDispatch = new Map<string, string>()

/** The reason each scratch directory's Send's attempt holds at Dispatch, which an error reply
 *  with a reason set there while the attempt was unsettled: Dispatch stores only the reason then,
 *  keeps the attempt's state, and clears the reason when a later error reply fails the attempt. */
const reasonAtDispatch = new Map<string, string>()

/** The scratch directories whose Send's attempt Dispatch holds accepted with a write receipt: a
 *  pane's accept of it, or an accept a process before it made. */
const acceptedAtDispatch = new Set<string>()

/** The scratch directories whose Send's attempt Dispatch holds accepted with no write receipt, as
 *  a release before write receipts accepted each Send, keeping no reservation of it. */
const acceptedWithoutReceiptAtDispatch = new Set<string>()

/** The scratch directories whose Send's attempt Dispatch holds accepted as no user turn, with no
 *  write receipt: such an acceptance keeps the Send's card (`handledTurn`), and its thread does not
 *  show the attempt accepted as a user turn with no write receipt, so the card gets no cannot-tell
 *  reply. */
const acceptedAsNoUserTurnAtDispatch = new Set<string>()

/** The scratch directories whose Send's attempt Dispatch holds written, which its answer to a
 *  recovery of the attempt then says. */
const writtenAtDispatch = new Set<string>()

/** The session whose accept of each scratch directory's Send Dispatch took first, across the
 *  panes of one directory: as Dispatch does, it takes that attempt's handoff record, write receipt
 *  and taken receipt only from it. */
const acceptingAtDispatch = new Map<string, string>()

/** A pane session behind the bridge's inbox at `directory`, with a Dispatch that records each
 *  write of the Send's attempt. `nativeRows` are the user row ids the restore's read of Claude
 *  Code's transcript finds, or the read itself; `rowSync`, where given, is the server's sync of a
 *  Send's transcript row (`nativeRowSync`). With `dispatchReplies`, the router posts each reply
 *  through the session's own reply route, to the Dispatch `DISPATCH_URL` names, and records none.
 *  With `staleAccepts`, Dispatch refuses `ACCEPT_STALE` each accept that states no reason it comes
 *  late (`handled`), as for an attempt opened more than a minute before. With `unanswered`, each
 *  accept and each recovery fails as one Dispatch gives no answer to does; with `noAcceptance`,
 *  Dispatch answers each recovery that this session holds no acceptance of the attempt
 *  (`RECOVER_NO_ACCEPTANCE`); and with `threadFails`, each read of the Send's thread fails.
 *  `clock`, where given, is the turn state's clock as the router reads it (`UserTurnState.now`).
 *  With `handoffPending`, the accept's and the recovery's answer hold the attempt's handoff
 *  pending, as a Dispatch that serves the handoff record answers a session that records its
 *  handoffs; `holdHandoffsPending` changes that for the answers after it. `acceptWithoutReceipts`
 *  has each accept after it answered with no write receipt, as a Dispatch older than write
 *  receipts answers it. With `manualRetries`, the router's retry timer of a handoff record or a
 *  taken receipt that waits tries again only at `tryAgain` or `retryNow`; otherwise each is its
 *  own. `postsAs`, where given, is the session the router posts as from its start, as after a
 *  /clear before a restart; it is the session the pane's identity names otherwise. */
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
    /** Gates the saves of a bridge's take (`saveLateWrites`, `confirmTake`). */
    readonly takeSaves?: SaveGate
    readonly writeSaves?: SaveGate
    readonly writePosts?: { readonly before?: Promise<void>; readonly after?: Promise<void> }
    /** Gates the saves of the inbox's held deliveries (`saveInboxHolds`). */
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
  /** What the plugin posted to the attempt, in order: each reply, each write receipt and each
   *  taken receipt. */
  const posts: unknown[][] = []
  /** The options of each accept the plugin asked for. */
  const acceptOptions: unknown[] = []
  /** How many handoff records Dispatch refuses before it takes one. */
  let handoffRefusals = 0
  /** What Dispatch answers each handoff record with, to the request's path, through the real
   *  client's write (`answerHandoffsWith`), taking the record where that answer is undefined;
   *  undefined while it takes each record. */
  let handoffAnswer:
    | ((path: string) => Response | undefined | Promise<Response | undefined>)
    | undefined
  /** Each handoff record Dispatch took. */
  const handoffsRecorded: unknown[][] = []
  let pendingHandoffs = handoffPending
  let withoutReceipts = false
  /** The tries of owed handoff records and taken receipts that wait for `tryAgain` or
   *  `retryNow`, with manual retries. */
  const retries: (() => void)[] = []
  /** The session the router posts as, which a /clear moves (`clearSession`). */
  let currentSession = postsAs ?? SESSION
  /** Dispatch's refusal of the next `left` taken receipts (`refuseTaken`). */
  let takenRefusal: { readonly error: () => Error; left: number } | undefined
  /** Dispatch's refusal of the next `left` write receipts (`refuseWritten`). */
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
        // No pause between attempts: a 5xx ends the write at once, unsettled, as its last does.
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
  /** How many times the router waited for the session's Stops (`stopsSettled`). */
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
    /** How many tries of handoff records wait for `tryAgain`. */
    retriesWaiting: () => retries.length,
    /** Makes each try of a handoff record that waits, and resolves once a record is asked again,
     *  by those tries or by the bridge's line sent again on a reopened receipts connection. */
    tryAgain: async (): Promise<void> => {
      const asking = dispatchCalls.filter(([call]) => call === "handoff").length
      for (const retry of retries.splice(0)) retry()
      await until(
        "the handoff record asked again",
        () => dispatchCalls.filter(([call]) => call === "handoff").length > asking,
      )
    },
    /** Makes each try of a handoff record or a taken receipt that waits, and waits for nothing. */
    retryNow: () => {
      for (const retry of retries.splice(0)) retry()
    },
    /** Aborts the plugin's stop signal, the first step of its stop. */
    stop: () => {
      lifetime.abort()
    },
    /** Moves the session the router posts as to `next`, as Claude Code's /clear does. */
    clearSession: (next: string) => {
      currentSession = next
    },
    /** Has Dispatch answer the next `times` taken receipts with `error`, and take none of them. */
    refuseTaken: (error: () => Error, times: number) => {
      takenRefusal = { error, left: times }
    },
    /** Has Dispatch answer the next `times` write receipts with `error`, and take none of them. */
    refuseWritten: (error: () => Error, times: number) => {
      writtenRefusal = { error, left: times }
    },
    /** The Send's attempt as Dispatch's thread of its message holds it. */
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
    /** The relay hands the Send's frame over for the `delivered`th time, and answers how the
     *  session settled it. */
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

// The bridge sends a settled line of every take of a person's Send's line, also one it answers
// taken because a sync already covered the Send's row, and that line proves the write: the Send is
// watched from its taken answer for it, and its write receipt posts once at that line where the
// mod has no link to the session and so reports no row of it.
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

// A person's Send the bridge takes under a row id of its own, whose row this session cannot save:
// Claude Code has the Send, so its take stands, a Stop withdraws nothing of it and posts no error
// reply, and it shows taken with its row unsaved until the bridge's settled line saves the row,
// whose written receipt then replaces that status. Control: today's failure, which records no take
// and lets a Stop withdraw the Send (`row-unsaved-no-take`).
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

// A bridge that found no journal of the session takes a person's Send on a restored row of its
// words that Claude Code wrote under a row id of its own only where the row came after the
// message, less a skew of clocks: the line gives the time of the frame's envelope as published_at,
// to the second as the frame's card writes it.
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

// After a restart whose read of the restored transcript keeps failing, the bridge lets a line that
// names no Dispatch message past the delivery that read left owed only on a time no sending host
// set: the time Envoy's stream stored its frame, which the NATS server stamps and the relay's
// header carries. The line gives it as the header carries it, to the nanosecond.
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

// The bridge sends a settled line only once a read of the transcript found the Send's row and an
// fsync covered it, so the line that ends a person's Send's hold is the Send's native write: its
// write receipt posts once there, whether the mod's event of the row came before the line, comes
// after it, or never comes, as where the mod cannot bind its socket and so has no link.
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

/** Real files, each open and fsync of which `events` records by the file's name. */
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

// Where the bridge takes receipts it is the transcript's one syncer: it reports a take only once
// it has synced the Send's row. A bridge whose fsync failed reports no take and holds the Send,
// and the plugin makes no fsync of the row itself, since a second syncer's handle could see a
// success where the writeback error went to the bridge's (lib/errseq.c). No write receipt posts.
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
    // Every action queued on the attempt before this one, a write receipt's among them, has ended.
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

// The bridge answers a marked person's Send `transcript_unread` once no read of the transcript
// decided it within its bound. The plugin rejects the frame, posts the cannot-tell reply, which
// ends the reservation, and watches the line: the bridge's later evidence sends one settled or
// refused line of it on the receipts connection.
const CANNOT_TELL = {
  target: expect.objectContaining({ id: MESSAGE, attempt: 1 }),
  result: { error: NATIVE_WRITE_UNKNOWN_REPLY, reason: "transcript_unread", followUp: false },
}

type Pane = Awaited<ReturnType<typeof pane>>
type Bridge = Awaited<ReturnType<typeof bridge>>

/** Hands the pane the Send, which the bridge answers `transcript_unread`, where `watched` the
 *  watch's receipts connection opening, and lets recovery post the cannot-tell reply; answers the
 *  bridge's line of the Send. */
async function answeredUnread(session: Pane, inbox: Bridge, watched = true): Promise<Line> {
  expect(await session.deliver(1)).toBe("nak")
  if (watched) await until("the receipts connection of the watch", () => inbox.receipts[0])
  await session.router().recover()
  expect(session.replies).toEqual([CANNOT_TELL])
  const sent = inbox.send()
  if (sent === undefined) throw new Error("the bridge has no line of the Send")
  return sent
}

/** Every action queued on the attempt, a write receipt's or a reply's among them, has ended. */
async function attemptQuiet(inbox: Bridge, acks: number) {
  await until(
    "the acknowledgement",
    () => inbox.lines.filter((line) => line.kind === "ack").length >= acks,
  )
  await actOnAttempt(KEY, () => undefined)
}

// The bridge sends a settled line only once a read of the transcript found the Send's row and an
// fsync covered it, so a watched Send's settled line posts its write receipt, after the cannot-tell
// reply, which stays as posted, whether the Send's own row came before the line, comes after it,
// or never comes.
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

// The settled line of a Send answered transcript_unread can come before recovery has posted its
// cannot-tell reply. The watch keeps the line, and the write receipt posts once that reply is
// recorded, after it.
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

// The same where the refused line names a lasting drop the bridge classified: the refusal posts
// that drop's given-up reply over the cannot-tell reply, the text of what the refusal proves.
// Control: a lasting drop answered with the never-took reply (`late-drop-never-took`).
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

// The bridge sends a held Send's line coded transcript_unread in place of its settled line where
// the take is durable and no sync has covered the row, and only on a receipts connection whose
// opening line reads it. The plugin answers the Send with the cannot-tell reply once, counts no
// refusal, hands the Send over no more, and acknowledges the line with no count.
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

// The bridge sends that line also where a sync has not covered the row within its bound yet, and
// keeps the take owed: once a sync covers the row it sends the settled line too. The plugin takes
// that settled line as the take of the Send it watches after the cannot-tell reply, and posts the
// write receipt once, whether or not a row event of the Send came.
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

// The Send's own row can also come while that cannot-tell reply is on its way. The bridge's line
// left the Send's write unknown, so the row counts no write, and the watch stays for the settled
// line, which posts the write receipt after the reply as it would for a row after it.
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

// A failed fsync of the transcript's directory, saved by a run beside no bridge that takes
// receipts, holds every row of the file after a restart beside one: the bridge's handle cannot see
// that error, so the settled line of a held Send no watch names proves no write of it. The line is
// still taken, which ends the hold and the Send's frame, and the next recovery pass, which passes
// over an attempt a frame holds, posts the cannot-tell reply; no write receipt posts.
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

// The settled line of a watched Send, answered transcript_unread, proves no write of a row such a
// saved failure holds either: the cannot-tell reply that ended its reservation stands, and no write
// receipt posts, whether that transcript_unread was the answer to the Send's line or a receipts
// line of it.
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

/** Writes, in `directory`, an empty transcript and a turn file holding a failed fsync of that
 *  transcript's directory, as a run beside no bridge that takes receipts saves one; answers the
 *  transcript's path. */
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

/** Claude Code's user row of the line `uuid`, as its transcript holds it. */
function userRow(uuid: string): string {
  return `${JSON.stringify({ type: "user", uuid, message: { role: "user" } })}\n`
}

// Beside a bridge that takes receipts the plugin syncs no row, so a Send's own row it recorded is
// no durable write: only the bridge's synced take makes one. A bridge's transcript_unread of such a
// Send, as the receipts line or as the answer to its line, gets the cannot-tell reply once, as for
// a Send whose row the plugin has not seen, and the bridge's later settled line, sent once a sync
// covers the row, posts the write receipt once.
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
    // The row's write queued an action on the attempt behind the frame's (`nativeWrite`), and a
    // recovery pass does not wait for its step where another action holds the attempt: the step
    // takes its turn after the pass returns. An action held across the pass makes that so every
    // time, and the reply is read once the step has had its turn.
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

/** Reports the Send's own row `sent` names live, and waits until the turn file saves its write. */
async function rowRecorded(session: Pane, directory: string, sent: Line): Promise<void> {
  session.router().observe(liveRow(sent.uuid))
  await until("the Send's write saved", async () =>
    (await readUserTurnState(userTurnStateFile(directory, SESSION))).receipt_states?.some(
      ([key, status]) => key === KEY && status === "written",
    ),
  )
}

/** Sends the person's Send, which the bridge holds undecided, runs `before` with its line, then
 *  writes the bridge's transcript_unread line of it, on a receipts connection whose opening line
 *  reads that line, and waits for its acknowledgement, by which the cannot-tell reply is recorded;
 *  answers the Send's line. */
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

// The bridge sends a taken line of a Send whose transcript_unread answer or line went out with no
// report of its take, since only the Send's row proved the take then, once its echo or a result
// naming it alone proves it: after the answer at the bridge's bound, its echo, or after a stalled
// sync of its row, whose bound sends the line, a result. The plugin posts that line's report as the
// taken receipt over the cannot-tell reply, so the person reads that the session took the Send and
// that its transcript record is not saved yet, and acknowledges the line once the receipt is
// posted. The Send's row, once a sync covers it, still sends the settled line, whose write receipt
// replaces the taken one.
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

/** The pane and the bridge of a Send the bridge says transcript_unread of with no report, on
 *  `surface`: the answer to its line, or the receipts line of the Send it held take_unrecorded,
 *  once recovery has posted the cannot-tell reply; and the Send's line. */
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

// The bridge sends a taken line once on each receipts connection until its ack, so a line whose
// ack the bridge lost comes again: the receipt it posted stands, and nothing more is posted.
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

// A Send the bridge answers transcript_unread after the late take carries the bridge's report on
// that answer, and the bridge sends the taken line too: the report is posted once, in place of the
// cannot-tell reply, whether recovery posts it before the taken line comes or the line comes
// first. A taken line that comes before recovery has posted the cannot-tell reply of an answer
// with no report puts its report in that reply's place.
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

/** Has the bridge ask for the handoff of the Send's line on the receipts connection, and waits
 *  until the plugin acknowledges it. */
async function handoffAcknowledged(inbox: Bridge): Promise<void> {
  await inbox.handoff()
  await until("the handoff line's acknowledgement", () =>
    inbox.lines.some((line) => line.kind === "ack" && line.of === "handoff"),
  )
}

// A /clear moves the session to a new id, and Dispatch takes an attempt's receipt only from the
// session that accepted it. The taken receipt of a taken line that comes after a /clear posts as
// the session the Send's watch was made under, so Dispatch takes it: the line is acknowledged
// once, and the receipts connection stays open and acknowledges a handoff line after it.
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

/** Dispatch's refusals of a receipt that every later post of it gets too: 403 ACCEPT_FORBIDDEN,
 *  where the post is not the accepting session's, and 404 MESSAGE_NOT_FOUND, where its message is
 *  gone. */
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

// A taken line whose taken receipt Dispatch refused for good is then acknowledged once with
// nothing posted, stderr says why, and the receipts connection stays open and acknowledges a
// handoff line after it. So is one whose report Dispatch's own 400 refuses, as its check of a
// report's form (`takenProblem` in `message_write_receipts.go`) does for forms the plugin's schema
// takes: every later post of that report gets the same 400. Control: the rethrow that ends the
// receipts connection at each such post.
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

// A taken receipt that Dispatch's router answers 404 NO_ROUTE, as a build older than the route or
// an older replica during a rolling deploy does, waits for a Dispatch that serves the route, which
// then shows the take: the taken line stays unacknowledged on the open receipts connection, which
// acknowledges a handoff line after it, stderr says so once, and the receipt posts once the route
// answers, which the line's one ack follows. Control: the rethrow that ends the receipts
// connection at each such post.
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

// A taken receipt whose post ends short of Dispatch's answer may still be taken by a later post,
// so its line is not acknowledged: the connection reopens, the bridge sends the line again, and
// the receipt posts then, once.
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

// A restart forgets that the bridge's answer left a Send's write unknown, so a Send answered
// transcript_unread whose cannot-tell reply never posted is restored reserved with its watch, and
// no recovery pass posts a report for it until a later answer leaves its write unknown again. A
// taken line of it that comes then is acknowledged once, with its report kept for that pass,
// rather than refused until a pass that may never come.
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

// A /clear moves the session to a new id, and Dispatch takes an attempt's write receipt only from
// the session that accepted it. A held Send whose transcript_unread line comes after a /clear is
// watched under the session this process accepted it as, so the bridge's later settled line posts
// its one write receipt as that session, and the watch ends with nothing left to post again.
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

// The same holds for a Send the bridge answered taken, which the inbox watches for the settled
// line of that take: that line, after a /clear, posts its one write receipt as the session that
// accepted it.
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

// A write receipt that Dispatch refuses for good at a watched Send's settled line is answered so
// by every later post too, so none posts: stderr says why, the settled line is acknowledged once,
// and the watch ends rather than stay saved for every restart to post again.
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

// A write receipt whose post at a watched Send's settled line ends short of Dispatch's answer may
// still be taken by a later post, so its watch stays saved, and the restarted plugin posts it once.
// The watch saves the session that accepted the Send, since Dispatch takes the receipt only from
// it, so a restart that posts as another session, as after a /clear, posts it as that one too.
// Control: the restored watch posting as the restart's session.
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

// The bridge's refused line of a watched Send says whether a Stop withdrew it (`withdrawn`): a
// Stop's cancel that Claude Code dropped it at, or a restart's withdrawal of a Send a Stop
// targeted. The reply then names the bridge's withdrawal with the Stop's words. The control's line
// carries the same words with no such word, and gets the reply that Claude Code never took it.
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

// The turn state saves the watch with whether the row and the settled line have come, so a
// plugin restarted after the row, as one is at each restart of its bridge, still posts the write
// receipt at the settled line, and one restarted after the settled line, which posted the receipt,
// posts none more for the row.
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

// A Stop whose bridge answer withdrew a Send the bridge had answered transcript_unread names that
// Send's attempt. The cannot-tell reply confirmed the attempt's receipt, so the plugin holds it
// only as a watch for the bridge's later line (`UserTurnRouter.lateWatched`): the Stop records its
// withdrawal of that attempt before it names it, and the bridge's refused line that says a Stop
// withdrew the Send then posts nothing more, since the Stop's answer is its outcome, and ends the
// watch. Without the watch among a Stop's candidates the Stop names no Send, and the refused line
// posts the bridge's withdrawal in place of the Stop's.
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

// The bridge answers its Stop before it sends the refused line of the Send that Stop withdrew,
// but the two lines come on different connections, so the refused line can be read first. It
// waits for the Stop still waiting for its answer (`UserTurnRouterOptions.stopsSettled`): the
// Stop's answer then names the watched attempt, and the refused line posts nothing more. A refused
// line that does not wait posts the bridge's withdrawal and ends the watch first, and the Stop then
// names no Send.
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
    // The refused line reaches the plugin before the Stop's answer: it waits for the Stop, or,
    // where it does not, posts its reply at once.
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

// A message the bridge withdrew that a Stop's answer could not take is settled by the bridge's own
// refused line, once, also where only that line reaches a plugin restarted after the Stop. The
// watched Send's own row came before the Stop, so its Send may have run, and the Stop takes no
// attempt of it: it leaves the message out of its answer. The restarted plugin restores the watch,
// and the bridge's refused line that says a Stop withdrew the Send posts the bridge's withdrawal
// once; a later recovery pass posts nothing more. Refused for that message, the Stop would answer
// cannot_stop.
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

// A process before this one handed the Send's line to a bridge that takes receipts, which holds it
// undecided, and died; that bridge journals its lines across the restart, so it may hold the line
// of a restored plain reservation still reserved, and only its own answer that it removed the line
// untaken withdraws one. A Stop whose bridge withdrew no line names nothing of the Send, nor does a
// second Stop, and the Send stays owed. Claude Code then starts it, the bridge's settled line
// comes, and the Send gets one write receipt and one take, and no Stop's reply. Control: a receipt
// session's Stop that withdraws a restored reservation by its own record
// (`receipt-stop-withdraws-restored`).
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

// A Send whose line went to a bridge that takes receipts on a connection that ended before the
// bridge answered it: the bridge read the line and keeps it in its journal, so it may still hand it
// to Claude Code, and the Send is no Stop's to withdraw by this session's own record. A Stop whose
// bridge withdrew no line names nothing of it and leaves it unknown, so its frame that comes back
// hands the bridge no second line, and its cannot-tell reply comes from the first pass past its
// bound, and none before. Controls: a line whose connection ended that a Stop may then withdraw by
// its own record, which it names (`receipt-unanswered-withdrawable`); a Stop that leaves it as it
// is, whose frame hands the bridge the line again (`stop-covers-nothing`); a mark whose reply the
// first pass after the Stop posts (`unknown-mark-posts-at-stop`).
test("in a pane whose bridge takes receipts, a Send whose line's connection ended before the bridge answered is named by no Stop, its frame hands the bridge no second line, and its cannot-tell reply comes at its bound", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "hangup")
  // The server stamps each frame's wait start from the wall clock, so the turn state's clock starts
  // there.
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

/** Hands `session` the Send, whose line's connection the bridge ends before it answers; a Stop
 *  then leaves the Send unknown, and the recovery pass once `advance` has moved the turn state's
 *  clock past its bound posts its cannot-tell reply. The bridge answers each line taken from then
 *  on. Answers the bridge's line of the Send. */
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

// A Send the bridge may have written on a line whose connection ended before it answered, which a
// Stop left unknown, gets the cannot-tell reply at its bound. A row under the message's tag alone,
// which can be any attempt's, supersedes nothing. Claude Code's row of the Send under its line's
// own id then comes: that row is the Send's own, so it shows the Send written and supersedes the
// reply. This process syncs no row beside a bridge that takes receipts, so the write receipt waits
// for the bridge's durable take, which a line marked row_seen asks for and which hands Claude
// Code nothing. The receipt posts once, after the reply, and the row's event again and a later
// pass post nothing more. Controls: the live supersede only where records are kept
// (`supersede-records-only`); a written save that leaves the reply supersedable
// (`supersede-posts-twice`).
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

// The same after a restart: the Send's line's connection ended before the bridge answered, and its
// process then ended. The hand-over saved the Send's wait start before the line went out, so the
// restarted session still has it: a Stop then leaves the restored Send unknown, and its cannot-tell
// reply comes at that start plus `UNKNOWN_SEND_BOUND_MS`, and none before. Control: a hand-over
// beside such a bridge that saves no wait start (`receipts-hand-over-unsaved`).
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

// The same Send's own row comes with no event of it: Claude Code wrote it while no process of this
// plugin watched the transcript, so the plugin restarted after the cannot-tell reply, or it came
// in a form no event names the Send's row in, as a fold that names it only by source_uuid. A
// recovery pass reads the transcript once for it, with no wait and no fsync, finds it and
// supersedes the reply with one write receipt; a later pass, whose read finds the row again, posts
// nothing more. Controls: the pass's supersede only where records are kept
// (`supersede-records-only`); a written save that leaves the reply supersedable
// (`supersede-posts-twice`).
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

// An earlier process of this plugin handed the Send to the bridge, which held it; a Stop left it
// unknown, and a recovery pass past its bound posted its cannot-tell reply while the bridge still
// held the line, as a cannot-tell gated by the clock alone does. That process saved the reply's
// receipt confirmed and resting on the Send's own row, the bridge's take still pending, beside the
// hold, and ended. This restart restores the hold, which no watch names. The bridge's settled line
// of it then proves the Send's write: it supersedes the reply with one take and one write receipt,
// and a later pass posts nothing more. Control: a settled line that takes no write over the posted
// reply (`settled-hold-posts-nothing`).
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

// A Send the bridge answered transcript_unread is watched for the bridge's settled line, which
// alone proves its write, since the bridge said no sync covered its row. A restart before its
// cannot-tell reply posted restores the watch, and a Stop then leaves the restored Send unknown;
// its reply posts at its bound, from the wait start its hand-over saved, with the watch unsettled,
// and none before. Its own row then comes and a bridge that
// answers a line marked row_seen taken stands by, but the row is no write here: the settled line
// posts the one write receipt, after the reply, as it does for every watched Send. Control: the
// reply of a watched Send left supersedable by its own row (`watched-reply-supersedable`).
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

// The plugin acknowledges a settled line only once its turn state holds the take the line gives:
// the late watch's (`late_writes`) or the held Send's (`take_pending`). A plugin that dies while it
// saves that take, or after the save and before the ack, has acknowledged nothing, so the
// restarted plugin gets the line again on its reopened receipts connection, saves the take, which
// a save already made leaves as it is, and posts the write receipt exactly once.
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

// The plugin acknowledges a refused line of a watched Send only once its reply is recorded and the
// watch's end saved. A plugin that dies while the reply's post runs gets the line again after its
// restart and posts the reply then; one that dies after Dispatch took the reply, before its
// record, finds the attempt failed in Dispatch's thread and posts nothing more. Either way the
// right reply is posted exactly once.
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

// A Stop withdraws a held person's Send: the bridge sends its refused line, with the Stop's words,
// to the hold this process's frame keeps, or to the hold a restarted plugin restored. A plugin that
// dies while it saves the hold's end has acknowledged nothing: the restarted plugin gets the line
// again, ends the hold, and acknowledges the line once.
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

// The Stop-owed refused line of a watched Send comes after a plugin restart, to the watch that
// restart restored. A plugin that dies again while the reply's post runs gets the line once more
// after its next restart, and the reply is posted once.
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

// The plugin keeps every watch until its settled or refused line ends it: the watches are as many
// as the Sends whose owed mark the bridge holds, and none is dropped for a newer one.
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

// A row Claude Code wrote while no process of this plugin watched its transcript reaches no live
// event: the restarted plugin finds the watched Send's row in the restore's read of the
// transcript, or, where that read fails, in a recovery pass's read. The write receipt posts at the
// bridge's settled line, before the restart or after it, and that row posts none more.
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

// A bridge whose journal cannot record refuses a marked person's Send `frame_unrecorded`: it
// handed nothing over and keeps nothing, so the relay offers the frame again until the bridge can
// record it. Such a refusal counts toward no give-up, so no failure notice names the Send while it
// waits.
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
    // A marked line keeps a receipts connection open only until its answer: a refusal holds
    // nothing, so none stays open.
    await until("every receipts connection closed", () =>
      inbox.receipts.every((socket) => socket.destroyed),
    )
    expect(session.takes).toEqual([])
    expect(session.replies).toEqual([])

    inbox.answerWith("ok")
    expect(await session.deliver(6)).toBe("done")
    // A copy of the frame after its `done` was lost hands nothing over again.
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

// The bridge's Stop withdraws a Send it refused frame_unrecorded and names it, and answers a later
// offer of it `withdrawn`: between two offers the session's own record of the Stop answers every
// later frame, and an offer the bridge has when the Stop lands is answered `withdrawn`. The record
// is what answers the frame after a restart, which keeps no frame this process settled.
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

/** The state the session's turn file saves of the Send's attempt's reservation, or undefined where
 *  it saves none. */
async function savedReceipt(directory: string) {
  const saved = await readUserTurnState(userTurnStateFile(directory, SESSION))
  return saved.receipt_states?.find(([key]) => key === KEY)?.[1]
}

// A person's Send whose attempt this session holds reserved is recovery's, whatever fails its
// frame: only its own outcome settles it, as a take and its write, a refusal with its reply, the
// cannot-tell reply, a lasting drop's error reply, a Stop's withdrawal or Dispatch's gone deadline.
// So each frame of it that fails meanwhile is answered nak, counting toward no give-up, and no
// failure notice tells the session that the Send is not coming back. Here the bridge refuses each
// line of it with no code, and each frame sent again hands it over again.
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

// The same where the bridge refuses each line in the words a released bridge gives a line it wrote
// whose step ended before Claude Code echoed it: beside a bridge that takes receipts those words
// follow a proved non-take, so each frame sent again hands the Send over again, and with no line
// of it held a Stop withdraws it by its record. Control: the rule for a released bridge's not-taken
// answer applied beside this bridge, which leaves the line as one the bridge may hold
// (`not-taken-beside-guarded`).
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

// The same where the bridge's inbox socket never opens, as before the bridge binds it: no line
// reaches the bridge, and the relay never gives the frame up, though its notice could reach no one
// either. Once the socket opens, the next frame hands the Send over.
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

// The same where the bridge answers each line of the Send with the line's id alone, an answer the
// inbox reads as a refusal.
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

// A frame of which this session holds no reservation, as an agent's message or a card, is the
// relay's to give up: the third refusal of its line shows the failure notice naming it.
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

// So is a person's Send whose reservation has settled: Dispatch refused its accept for good, which
// retired the reservation and leaves each frame of the Send its card.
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

// The Legion bridge keeps a person's Send's line under the Send's Dispatch message id, never under
// its frame's event id, which is all the failure notice's header names. So the notice of a person's
// Send's frame, here its card's, names its message and attempt in the two fields right after the
// event id, before every field a sender sets, where the bridge reads them to keep the notice of a
// Send it holds from Claude Code.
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

// A restored Send whose native write the restore's failed read of Claude Code's transcript leaves
// unknown is recovery's to decide: the Legion bridge's journal owes the line it holds, and a
// recovery pass settles it once a read does. Each frame of it that comes back meanwhile hands
// nothing to the bridge and is answered nak, counting toward no give-up, so no failure notice
// tells the session that the Send is not coming back.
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

// The same restored Send, and a Stop whose bridge withdrew no line comes while the read is pending.
// That bridge journals its lines, so it may hold the Send's line: the Stop withdraws nothing of it
// by this session's own record, and leaves it unknown instead. Its frame meanwhile hands the
// bridge nothing; once a read finds no row of it, a recovery pass posts its cannot-tell reply once,
// and its frame then settles with no line. Control: a Stop that leaves alone a restored Send whose
// read is pending (`cover-skips-pending-read`).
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

// A Send a release before write receipts recorded handled and never accepted, of which this
// session holds no reservation, stays undecided while Dispatch's thread of it cannot be read: each
// redelivery reads again, and the first read that succeeds decides it. Its frames meanwhile hand
// the bridge no line and are answered nak, counting toward no give-up, so no failure notice tells
// the session that a Send still to be decided is not coming back.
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

// A Send whose accept Dispatch gives no answer to, nor the recovery each later frame of it asks
// for, stays reserved and unresolved, which recovery settles: a later frame or a recovery pass asks
// Dispatch again. Its frames meanwhile hand the bridge no line and are answered nak, counting
// toward no give-up, so no failure notice tells the session that a Send Dispatch may hold accepted
// is not coming back.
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

/** The error reply of a Send the bridge answered not taken at each offer, by the lasting drop its
 *  last answer names: the words the person reads on the Send's card. */
const GIVEN_UP_REPLIES = {
  hook: "Claude Code did not run this message: a hook in the session blocked it. Send it again to run it.",
  prompt_check:
    "Claude Code did not run this message: it refused it before the turn began. Send it again to run it.",
} as const

const LATER = "44444444-4444-4444-8444-444444444444"

// A UserPromptSubmit hook that blocks every prompt, or a prompt check Claude Code fails each time,
// leaves a person's Send unrun at each offer: the bridge answers each line not taken, naming that
// lasting drop, and the relay gives the frame up at its third failed delivery. The plugin posts the
// error reply that names the drop on the Send's attempt itself, never into the session, since the
// same hook drops the failure notice too. A reply with no reason fails the attempt at Dispatch and
// clears its hold, and it settles the attempt here: the frame is answered done though nobody was
// shown the notice, a copy of it hands the bridge nothing, and a later Send runs.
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

// A hook that drops a person's Send from Claude Code's queue while another turn runs leaves the
// Send undecided first: the bridge answers each line undecided, and once the transcript shows the
// drop it refuses the line on the receipts connection, naming the hook's drop. Each refusal fails
// the frame, and the bridge's third gives it up: the plugin posts the hook's error reply, which
// settles the attempt, so the frame is answered done though the hook drops the notice too. A
// refused line that names no drop, as an older bridge's record holds none, settles nothing: the
// attempt stays reserved, recovery's to settle, so even the bridge's third refusal gives nothing up
// and the frame is answered nak, with no error reply and no failure notice.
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

// A give-up's error reply that Dispatch does not answer past the reply route's retries is owed in
// the session's turn file, and the frame goes back to the stream, since nobody was told. The next
// recovery pass, in this process or at the next start, posts it where Dispatch answers the attempt
// accepted and unsettled, with no reason, so Dispatch fails the attempt with its words, and records
// the attempt settled, so a later pass posts nothing more. A written receipt Dispatch holds by then
// settles the attempt instead, and nothing is posted.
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

// Only the relay's give-up posts the error reply: a Send a hook blocks at two offers and lets
// through at the third runs once, and nothing says it failed.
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

/** Writes the session's turn file as one that handled the Send's attempt and holds no reservation
 *  of it: each frame of the attempt is then its card. `release` is who wrote it: the plugin
 *  (`this`), as a frame whose accept Dispatch refused for good leaves it, or a release before
 *  write receipts, which saves no `handled_before_receipts`. */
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

// A person's Send this session keeps as its card, never accepted as its turn, meets a lasting drop
// at each offer: the bridge answers each line of the card not taken, naming the drop, and the
// relay gives the frame up at its third failed delivery. Where Dispatch's thread shows the attempt
// never accepted and unsettled, the plugin posts the same error reply a turn gets, so Dispatch
// fails the attempt with its words and the person's card reads Failed, not Sent; the frame is
// answered done though the hook drops the notice too, and a later frame hands the bridge nothing.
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

// Only the relay's give-up posts a card's error reply: a card a hook blocks at two offers and lets
// through at the third runs once, and Dispatch is told nothing of it.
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

// A card's give-up error reply that Dispatch does not answer past the reply route's retries is
// owed in the session's turn file, and the frame goes back to the stream, since nobody was told.
// The next start's recovery pass reads Dispatch's thread again and posts the reply once where the
// attempt is still never accepted and unsettled, with no recover or accept call, which would take
// the card's attempt as a turn; a later pass and a later frame of it post nothing more.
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

// A card of an attempt Dispatch's thread shows accepted is of a Send a process of this session
// took as its turn, an earlier release's accept that kept no reservation among them, whose turn
// may have run: its give-up posts no error reply, which would fail that attempt, and owes none.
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

// The Legion bridge answers a card's line transcript_unread where it cannot tell whether Claude
// Code has the Send, as its first-start count does for a card whose text its restored rows
// outnumber, and never writes the card. Where Dispatch's thread shows the attempt never accepted
// and unsettled, the plugin posts the cannot-tell reply a Send's line answered transcript_unread
// gets, with that reason, so Dispatch keeps the attempt's state and records the reason, and the
// person's card reads not yet known rather than sent. The frame is answered done with no notice,
// and a later frame of it hands the bridge nothing.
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

// A card's cannot-tell reply that Dispatch does not answer past the reply route's retries is owed
// in the session's turn file, and the frame goes back to the stream. The next start's recovery
// pass reads Dispatch's thread again and posts the reply once where the attempt is still never
// accepted and unsettled, with no recover or accept call; a later pass and a later frame of it
// post nothing more.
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

// A card answered transcript_unread whose attempt Dispatch's thread shows accepted with a write
// receipt is of a Send a process with write receipts took as its turn: it gets no cannot-tell reply
// here, and owes none.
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

// A release before write receipts accepted the Send and kept no reservation of it, so Dispatch
// holds the attempt accepted with no write receipt, which reads delivered to the person while
// nothing has told whether Claude Code has the Send. This session shows the frame as its card,
// since it cannot read Claude Code's transcript for the Send's words, and the bridge answers that
// card transcript_unread, never writing it. The cannot-tell reply's reason fails nothing, so it
// posts on that accepted and unanswered attempt too, once, and the person's card reads not yet
// known; nothing records the Send written or taken, and a later frame hands the bridge nothing.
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

// A card answered transcript_unread whose attempt Dispatch's thread already shows answered with
// the cannot-tell reply's code, as a reply an earlier process posted and never recorded leaves it,
// is recorded answered with no second post, and its frame is answered done.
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

// A guarded Legion bridge holds a card's line back legacy_unknown where an earlier release's line
// of its message may be the same Send, and writes nothing: whether Claude Code has the Send cannot
// be told, as for a card answered transcript_unread, so the card gets the same cannot-tell reply,
// coded transcript_unread, under the same guard, and the person's card reads not yet known.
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

/** A front to the Dispatch stand-in on `port` that cuts its first connection once a request
 *  arrives on it, so nothing of that request reaches the stand-in, and joins each later connection
 *  to the stand-in. `cut` answers how many it cut. */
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

// The give-up's error reply goes through the session's own reply route, a keyed write that asks
// Dispatch again under its key while Dispatch gives no answer: a 503, or a connection cut before
// the request reached Dispatch, is asked again until the reply lands, once.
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

// A person's Send that a guarded bridge holds back legacy_unknown is recovery's to answer: whether
// Claude Code has it cannot be told, so no frame of it hands it over again, and while its
// reservation holds each frame is answered nak with no failure notice. Recovery posts the
// cannot-tell reply, which settles it, and the next frame is answered done. No line but the Send's
// own carries the frame's words or the body Dispatch stored.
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

// Beside a bridge that takes receipts, a restored reservation whose message's tag row the restore's
// read found, as an earlier release wrote it, rests on that row alone, which only Dispatch's thread
// can tie to this attempt. Where the thread cannot be read, recovery gives the final cannot-tell
// reply: the reservation ends, a later pass posts nothing more, and the next frame hands nothing to
// the bridge. Control: a reply that gives the reason that holds the attempt open at Dispatch, as
// the provisional cannot-tell reply does (`receipt-bridge-tag-open`).
test("on a bridge that takes receipts, a tag row with an unreadable thread gets the final cannot-tell reply", async () => {
  const directory = scratch()
  const file = userTurnStateFile(directory, SESSION)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, JSON.stringify({ handled: [KEY], receipt_states: [[KEY, "reserved"]] }))
  const inbox = await bridge(join(directory, "inbox.sock"), "ok")
  const session = await pane(directory, new Set([inboxUserUUID(MESSAGE)]), { threadFails: true })
  // A reply with no reason is final: Dispatch fails the attempt rather than holding it.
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

// The give-up of a card of a Send the bridge holds back legacy_unknown: this session's record holds
// the attempt handled with no reservation, as a turn file an earlier release wrote does, and
// Dispatch records the attempt's acceptance as no user turn, so the frame is a card of the attempt,
// which the bridge holds back as it does a card whose row no read finds. Dispatch's thread shows
// the attempt accepted, and not as a user turn with no write receipt, so no cannot-tell reply
// answers the card and the relay gives the frame up. The frame's summary is the Send's own words,
// so its notice never carries them into the session: where the transcript holds a row of the Send,
// under its message's tag as that release wrote it, the session has the Send, so no notice is
// written and the frame is settled as shown; where it holds none, the notice names the Send's
// message and attempt and not its words.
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

// The same give-up where the bridge's first-start rule matched the card's words to a restored row:
// it answers the card transcript_unread (`refuseByWords`), and Dispatch's thread shows the attempt
// accepted, so no cannot-tell reply answers the card and the relay gives the frame up. The rule
// matched those words to a row the session may already hold, so the notice names the Send without
// them, or the model would read them a second time.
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

/** Runs a first pane whose Send the bridge holds, and closes it once its turn state saved the
 *  hold; answers the line the bridge holds, which `sent` reads. The attempt's owner and its
 *  frame's claim live for one process, so a restart starts with neither. */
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

// The restarted pane finds the restored Send's own row in the restore's read of Claude Code's
// transcript (`read`), or as a row Claude Code appends after it (`live`). Each recovery pass this
// row awaits starts after the one before it ended, so it reads the row.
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

// The settled line of a hold the turn state restored proves the Send's write as the settled line
// of a frame's hold does: the restarted server records the take and posts the write receipt once
// at that line, though neither the restore's read of the transcript nor a row event gave the
// Send's row, as where the mod has no link, and a row event after it posts no second one.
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

// A Stop after a restart leaves unknown a restored Send whose line the bridge still holds. The
// bridge answers a line it holds at its own bound, so that answer bounds the Send's reply, not the
// clock: past the Send's wait start plus `UNKNOWN_SEND_BOUND_MS`, while the hold stands, a pass
// posts nothing, and the bridge's settled line then gives one write receipt and no cannot-tell
// reply. Control: a mark's reply that the clock alone bounds (`mark-clock-alone`).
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

/**
 * Starts a pane on a turn state that saves an agent's line the bridge holds unanswered since
 * `heldFor` milliseconds ago, or no line held unanswered where that is undefined, as a plugin
 * restarted behind that hold finds it, beside a Dispatch that refuses as stale each accept that
 * states no reason it is late. The relay then hands it the person's Send, stored 90 s ago, on the
 * Send's `delivered`th delivery. Answers the reason the accept stated ("none" for none), and how
 * many of the Send's own lines and of its cards the bridge got.
 */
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

// A person's Send the listener kept back behind the session's full window of frames, which lines
// the bridge held unanswered from before Envoy stored the Send filled, reaches a plugin restarted
// behind that hold on its first delivery, past Dispatch's minute. The turn state gives the hold's
// start, so the accept states that the Send waited behind the bridge's hold, Dispatch takes it, and
// the bridge gets the Send's own line and no card.
test("a person's Send kept back behind lines the bridge held since before its store reaches a restarted plugin past the minute as the person's own turn", async () => {
  expect(await sendBehindSavedHold(1, 120_000)).toEqual({
    statement: "behind_bridge_hold",
    sends: 1,
    cards: 0,
  })
})

// A copy delivered before, a turn state that saves no held line, and a hold that began after
// Envoy stored the Send each leave the late accept with no reason, which Dispatch refuses stale,
// so the Send keeps its card.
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

/** Runs a first pane whose Send's line the bridge never answers, gives it Claude Code's row of
 *  the Send, then kills the bridge and closes the pane: the Send's write is saved and its receipt
 *  waits for the bridge's take, with no hold of its line and no write receipt posted. Answers the
 *  Send's line. */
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

/** What the resumed bridge and the plugin hold of the Send's handovers marked row_seen, for a wait
 *  that gives up: the bridge's lines of the Send, the plugin's warnings, what Dispatch was asked,
 *  and whether the turn state waits for the take of a write it recorded with no hold of its line,
 *  without which the router hands no such line (`handSeenAgain`). */
function seenAgainState(inbox: Bridge, session: Pane): string {
  const state = session.state()
  const take =
    state.kind === "receipt"
      ? `take pending ${state.takePending(KEY)}, write recorded ${state.nativeWritten(KEY)}, holds ${Bun.inspect(state.inboxHolds())}`
      : "the turn state keeps records"
  return `the bridge got ${Bun.inspect(inbox.sends())}; the plugin warned ${Bun.inspect(session.warnings)}; Dispatch was asked ${Bun.inspect(session.dispatchCalls)}; ${take}`
}

// The restarted plugin hands the resumed bridge the Send's line once more, under the same ids,
// marked row_seen and with no content, and once more when the relay brings the Send's frame back
// while no take has come. A bridge that knows the mark answers it taken from its journal, and the
// write receipt posts once. A bridge that predates the mark refuses the line, which it reads as
// malformed, and the receipt stays held; its frame comes back once the plugin has read that
// refusal, since a frame that comes back while the restore's line waits for its answer shares that
// line (`handSeenAgain`). Claude Code is never handed a second copy of the Send, and Dispatch is
// asked to recover it at most TAKE_WAIT_RECOVERS times by the recovery passes, here the restore's
// and five heartbeats', and once by the frame.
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

// A Stop withdrew attempt 1 of the message, J, whose row under J's own id the turn file holds by
// identity, before J's write was recorded, and the person sent the message again: attempt 2, N.
// J's row is no row of N, so it decides nothing for N after a restart: N's line goes to the bridge
// with its words, not marked row_seen, and no write receipt of N posts before the bridge's take.
// Control: a row that names any attempt of the message (`identityRowOf` in
// `../src/user-turn-state`).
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

// A person's Send of a message came first as a card, whose row the pane's inbox names by the
// message alone, with no attempt; the person sent the message again: attempt 2. A card's row is
// always another attempt's, so it is no evidence of a retry's write, and the bridge's journal
// guards its own lines: that row decides nothing, and the retry's line goes to the bridge once,
// with no reply. Control: a row with no attempt read through Dispatch's thread, which holds the
// card's attempt beside the retry (`receipt-unkeyed-arm`).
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

/** Leaves over `directory` the turn file of a pane's process beside a bridge that takes no
 *  receipts, one record per attempt, with `setup` run on its state and `syncRow`, where given, its
 *  sync of a Send's row: what a pane upgraded to a bridge that takes receipts restores. */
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

/** The error replies a session that keeps one record per attempt posts at one recovery pass over a
 *  copy of the turn file `directory` holds, where Dispatch holds the Send accepted and unsettled:
 *  what the earlier session would have posted had it lived. */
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

// A pane whose bridge takes no receipts had a person's Send handed over when its process ended,
// and came back beside a bridge that takes receipts: the upgrade. That bridge's journal holds no
// line of the Send, and beside it no row is a write's proof but the Send's own, so nothing tells
// whether Claude Code has it: the restored session answers it cannot-tell once and hands the
// bridge nothing. In a pane whose released bridge names lines by their message (rows `message`),
// the Send's row may be in the transcript under an id of the bridge's own, which ties it to no
// attempt; in a pane whose bridge wrote under the attempt's own id (rows `attempt`), the Send was
// handed just before the restart and its row had not come. Handing either over again could run
// it twice. Control: the record saved as a plain reservation (`handed-projected-reserved`).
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

// The same upgrade, after the earlier session owed one Send its cannot-tell reply and another its
// give-up reply, each unposted when its process ended: each posts once after the restart, and
// neither Send is handed over. Control: an earlier session that saves its records alone, with no
// receipt states, unknown marks or give-ups beside them (`projection-dropped`).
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

// The same upgrade, where the earlier session saved its file while a sync of a Send's write still
// read for the row: one save always lands in that window, as the record of the Send's words row
// that started the sync. The file holds the Send's record as it was before the write, so the
// restored session holds its write unknown, as the record would: it answers the Send cannot-tell
// once and hands the bridge nothing. No control fails this row alone: the saved words row of the
// Send answers it cannot-tell beside such a bridge whatever the projection holds
// (`answerByRecord`); the state's row "a record saved %s is restored beside a bridge that takes
// receipts to the answer the record gives" holds the projection's choice
// (`projection-by-lifecycle`).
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

// The same upgrade, where the earlier session's sync found the row of a Send's words durable and
// saved the Send written, and the post of its receipt did not land before the process ended. The
// released bridge wrote that row under an id of its own, so the bridge that takes receipts holds
// no row under the attempt's own id, and a line of it handed to that bridge again would stay owed
// for good (the bridge answers it undecided). The file confirms the take beside the written record
// (`take_confirmed`), since this plugin's own sync made the row durable, so the restored session
// posts the write receipt once and hands the bridge nothing. Control: a save that confirms no take
// beside a record projected written (`written-take-unconfirmed`).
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

// The same upgrade, where the earlier session owed a Send its refusal reply: the composer refused
// the write, and the reply's post did not land before the process ended. The restored session
// keeps no refusal reply of its own, so the Send comes back as an owed give-up, whose reply says
// what the refusal's did, that the Send did not run and can be sent again, and is posted as the
// refusal's would have been, an error reply with no reason, which Dispatch settles failed. Nothing
// is handed over. Control: the save that saved an owed refusal as a plain reservation
// (`projection-by-lifecycle`).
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

// Beside a bridge that takes receipts, only a row under its line's own id is a Send's row, so a
// row of a Send's words that lands while the bridge still holds the Send's line unanswered links
// nothing to it. A restart while the bridge holds that line then restores no held row's link of
// the Send: its pass posts no cannot-tell reply, and the bridge's own answer of the line decides
// it. Control: a session beside such a bridge that holds a row of a writing Send's words
// (`receipts-holds-words`).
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

// A file an earlier release saved beside a bridge that took no receipts, with no records, can hold
// a row held while a Send of its words wrote, linked to the Send's reserved attempt. A pane
// restored beside a bridge that takes receipts has a different bridge from the one that had the
// Send's line, since beside a bridge that takes receipts no row is linked (row above), and the
// bridge is Claude Code's parent: the earlier bridge, which keeps no journal, ended with the Claude
// Code it wrote the line to. No host still holds the line, so the Send gets the cannot-tell reply
// at once and is not handed over. Control: a link that decides nothing beside such a bridge
// (`links-decide-nothing`).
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

// In a pane whose bridge takes receipts, a Stop left a reserved Send unknown: the restore's read of
// its transcript had failed, and the line the bridge withdrew may have been another attempt's
// (`stopLeftUnknown`), so the mark was saved. After a restart, recovery answers the Send with the
// cannot-tell reply, whose reason names the unread transcript as every cannot-tell reply's does
// (377), so Dispatch keeps the attempt open and the person reads it as not yet known; nothing is
// handed over. Control: 52dcefea's reason, which named the transcript only for the bridge's own
// answer and a dropped row (`receipt-unknown-mark-unreasoned`).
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

// The plugin accepts a Send beside a bridge that takes receipts asking Dispatch to keep its handoff
// record (handoff required), and the bridge's handoff line of that Send records the handoff in
// Dispatch before the line is acknowledged, so the bridge hands the Send over only after it. A
// record Dispatch does not take sends no ack, and the record is asked again on the retry timer,
// with the receipts connection kept open, and the line is acknowledged then.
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
  } finally {
    await session.close()
  }
})

// After a plugin restart the bridge asks again for the handoff record of a Send it holds, before
// it hands the Send over: the restarted server finds the Send's attempt from the hold its turn
// state saved and records the handoff in Dispatch before it acknowledges the line, a record
// Dispatch does not take included, so a gone session's Send reads as handed over. A server that
// finds only attempts by what this process accepted acknowledges the line with no record.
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

/** Dispatch's router's answer to a path no route of its build serves (`writeNoRoute` in
 *  packages/envoy/internal/dispatch/routes/router.go), as a Dispatch older than the handoff record
 *  answers that record. */
function noHandoffRoute(path: string): Response {
  return Response.json(
    { code: "NO_ROUTE", error: `no route for POST ${path}`, hint: "GET /api/v2 lists every route" },
    { status: 404 },
  )
}

/** Words of the plugin's line that Dispatch serves no route for a Send's handoff record. */
const HANDOFF_FALLBACK = "has no route for a Send's handoff record"
/** Words of the plugin's line that names a Send held for its handoff record. */
const HANDOFF_HELD = "waits for its handoff record"
/** Words of the plugin's line that names a Send whose handoff record Dispatch took after it
 *  waited, or after it went with none. */
const HANDOFF_TAKEN = "took the handoff record"
/** Words of the plugin's line that Dispatch refused a Send's handoff record for good. */
const HANDOFF_REFUSED = "refused the handoff record"

/** The plugin's acknowledgements of the bridge's handoff lines. */
function handoffAcks(inbox: Bridge): Line[] {
  return inbox.lines.filter((line) => line.kind === "ack" && line.of === "handoff")
}

/** The handoff records the plugin asked Dispatch for. */
function handoffCalls(session: Pane): unknown[][] {
  return session.dispatchCalls.filter(([call]) => call === "handoff")
}

/** Each line the bridge handed to Claude Code, in order: a Send's message, or an agent's message's
 *  event id. */
function writtenLines(inbox: Bridge): string[] {
  return inbox.written.map((line) => line.message ?? line.id)
}

// A Dispatch older than the handoff record accepts each Send with no write receipt, so no record is
// owed, and its router answers the record 404 NO_ROUTE, a code no handler answers. The plugin then
// acknowledges the bridge's handoff line with no record, so the bridge writes the Send and every
// line behind it, in order; it says so once and asks that Dispatch for no record until
// HANDOFF_ROUTE_RECHECK_MS has passed, so the handoff line of the next Send is acknowledged at once.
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

// The first Send HANDOFF_ROUTE_RECHECK_MS after Dispatch's router answered 404 NO_ROUTE asks for its
// handoff record again, so a Dispatch rolled forward to a build that serves the route records the
// handoffs again; a Send before then, which a Dispatch with no write receipts accepted, asks for
// none.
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

/** Resolves once the pane's held handoff record waits for its next try, the bridge's handoff line
 *  is acknowledged, or a second receipts connection opened, as one ended at a record not taken
 *  does. */
async function nextTryOrAnswer(session: Pane, inbox: Bridge): Promise<void> {
  await until(
    "the held record's next try, the handoff line's ack, or a reopened receipts connection",
    () =>
      session.retriesWaiting() > 0 ||
      inbox.lines.some((line) => line.kind === "ack" && line.of?.startsWith("handoff")) ||
      inbox.receipts.length > 1,
  )
}

/** Hands the pane a Send and an agent's message behind it, the bridge asking for the Send's
 *  handoff record, which Dispatch answers with `answer`: the Send and the line behind it stay held,
 *  and the record is asked again on the retry timer, the receipts connection kept open, until
 *  Dispatch takes it; then both are written, in order. */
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

// Every other refusal of the handoff record keeps the Send held, with every line behind it: a 5xx
// comes from a Dispatch that may serve the route, so the record may still be made.
test("a Send whose handoff record Dispatch answers 500 stays held with the line behind it until Dispatch takes the record", () =>
  heldUntilRecorded(() =>
    Response.json({ code: "INTERNAL", error: "internal server error" }, { status: 500 }),
  ))

// So does a page something in front of Dispatch wrote, which says nothing of whether Dispatch serves
// the route or can take the record.
test("a Send whose handoff record is refused with a proxy's 404 page stays held with the line behind it until Dispatch takes the record", () =>
  heldUntilRecorded(
    () =>
      new Response("404 page not found\n", {
        status: 404,
        headers: { "content-type": "text/plain; charset=utf-8" },
      }),
  ))

// An owed handoff record Dispatch's router answers 404 NO_ROUTE holds its Send in place, with a
// later Send queued behind it, and stderr names the held Send once. At HANDOFF_ROUTE_RECHECK_MS the
// Send is handed over and the later Send follows, in order; the held Send's record is asked again
// late, holding nothing, and Dispatch takes it once its route answers again, which stderr names.
// Control: today's code, which hands an owed Send over at the bound and never records it later.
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

// Dispatch's own refusal of a Send's handoff record for good gives the Send up: the plugin answers
// the bridge's handoff line handoff_refused, never with the handoff ack, retires the reservation
// with no reply owed, and says why; the bridge then retires the line unwritten, and the line behind
// it goes on. The Send's own frame, which the bridge then refuses, settles at that first offer as
// given up: no later offer accepts it again or asks for its record, and no failure notice or failed
// delivery shows, since the spec names no text for it. Control: the plain handoff ack, under which
// the bridge writes the Send; and the bridge's refusal thrown as a failed offer, which the relay
// offers again and, at its third, shows the session a failure notice of.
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

// The bridge keeps no record of a handoff_refused ack, so where its connection ends before it
// reads the ack, it asks for the Send's record again on the next one. That Send was given up, its
// reservation retired, so the plugin answers handoff_refused again and asks Dispatch nothing:
// asked, Dispatch's router could answer 404 NO_ROUTE from an older replica, which reads as a record
// no Send owes, and the bridge would write the Send Dispatch refused. Control: the plain
// handoff_refused answer with no memory of the refusal.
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

// Dispatch takes a Send's handoff record only from the session that accepted the Send, which a
// /clear moves to a new id. A record that a transient failure held is asked again, after such a
// /clear, as the session that accepted the Send, so Dispatch takes it and the Send is written once.
// Control: the record asked again as the session's current id, which Dispatch refuses for good.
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

// At the plugin's stop no Send held for its handoff record is asked for again: a try armed before
// the stop asks Dispatch nothing, and an ask in flight at the stop that Dispatch answers with a
// failure arms no next try. Control: a next try the stop does not reach.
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

// A transcript_unread line that carries the bridge's report of the take, which evidence other than
// the Send's row proves, gets the taken receipt with that report once, in place of the cannot-tell
// reply, and the bridge's later settled line posts the write receipt after it.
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
/** A tool name of TAKEN_TOOL_NAME_MAX_BYTES UTF-8 bytes, in half as many characters. */
const LONGEST_TOOL_NAME = "é".repeat(TAKEN_TOOL_NAME_MAX_BYTES / 2)

// Dispatch refuses a report of a take past its bounds (`DeliveryTake` in `@legion/contracts`):
// more than TAKEN_TOOL_NAMES_MAX tool names, a name of more than TAKEN_TOOL_NAME_MAX_BYTES UTF-8
// bytes, or a word it does not take. Such a report, on the bridge's answer of the Send's line or on
// its transcript_unread line, reads as none, and the session posts the cannot-tell reply; a report
// at those bounds is posted as the taken receipt. The name past the bound holds fewer characters
// than the bound counts bytes, so only a count of its bytes refuses it.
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

/** Hands the pane a person's Send whose take the bridge reports `taken` on `surface`: its answer
 *  of the Send's line, coded transcript_unread, or the transcript_unread line of the Send it held
 *  undecided, which is acknowledged once the session has answered the Send. Lets recovery answer
 *  the Send, and answers what the session posted to its attempt. */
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

// A late first accept that states the bridge's hold, and that Dispatch fails without committing
// it, leaves the Send's reservation in the turn state with that reason. A restarted plugin's retry,
// the unaccepted path's accept once Dispatch holds no acceptance, states the hold again, so
// Dispatch takes it past its minute, and the bridge gets the Send's own line and no card.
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

// A Dispatch with no receipt routes answers an accept with no write receipt, so the plugin keeps
// no reservation of the attempt it handled, and that Dispatch answers both the write receipt and a
// recovery 404 NO_ROUTE. The bridge's settled line of that Send's line is acknowledged with no
// reservation made again, so no recovery pass asks that Dispatch to recover the attempt, each
// heartbeat, and no write receipt is posted.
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

// While Dispatch's router answers the handoff record 404 NO_ROUTE, no handoff record can be made,
// so an accept asks for none: Dispatch then holds no handoff pending that a gone session's Send
// would read by. The first accept HANDOFF_ROUTE_RECHECK_MS after that answer asks for it again, as
// its handoff line asks for the record again. Each accept here is answered with no write receipt,
// as a Dispatch older than the handoff record answers it, so no record is owed.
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

// A Dispatch that answered the accept with the attempt's handoff pending serves the handoff record,
// so a 404 NO_ROUTE for that record comes from a replica of an older build, in a mixed rollout:
// the Send and the line behind it stay held, the record is asked again, no fallback starts, and
// the next Send's accept still asks for its handoff record.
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

// The turn state keeps that the accept answered the handoff pending, so after a plugin restart the
// bridge's handoff line of the Send it holds, which comes before any frame of the Send returns to
// say so again, is a mixed rollout's too: a 404 NO_ROUTE keeps the line held and starts no
// fallback, and the record is asked again until Dispatch takes it.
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

// A Dispatch that answered the accept with the attempt's handoff pending, and whose router then
// answers the record 404 NO_ROUTE for longer than a rolling deploy lasts, as one rolled back while
// the pod keeps this release does, may never take it, and the person reads no word of the held
// Send. So once Dispatch's router has answered handoff records so for HANDOFF_ROUTE_RECHECK_MS,
// with no record taken and no handoff answered pending since, the line is acknowledged with no
// record yet, the line behind it follows in order, and the plugin says so once.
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

// That clock runs from Dispatch's first 404 NO_ROUTE since it last took a record or answered a
// handoff pending, not from each Send's own: a second Send that Dispatch answered with its handoff
// pending before then goes with no record at its own record's first 404 NO_ROUTE, rather than
// holding every line behind it for another HANDOFF_ROUTE_RECHECK_MS.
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

// A Dispatch that answers an accept with its handoff pending serves the route, so that answer
// starts the clock again: a Send so answered after more than HANDOFF_ROUTE_RECHECK_MS of 404
// NO_ROUTE answers, as from a Dispatch rolling forward to a build that serves the route, stays held
// at its record's 404 NO_ROUTE from an older replica until Dispatch records it. The Send before it,
// which that Dispatch accepted with no write receipt, owes no record and went with none.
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

// A record Dispatch takes shows it serves the route, so it starts that clock again too: a Send
// Dispatch answered with its handoff pending, whose record Dispatch's router answers 404 NO_ROUTE
// after Dispatch took the record of the Send before it, as an older replica late in a rolling
// deploy does, stays held until Dispatch records it, though HANDOFF_ROUTE_RECHECK_MS has passed
// since the first 404 NO_ROUTE answer.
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

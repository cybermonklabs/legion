/**
 * Which attempt of a person's Send a row of Claude Code's transcript proves written, after a
 * restart of a Legion pane's server and live. A guarded bridge writes each inbox line as a user
 * row under the id the line carries, and a row of one attempt must prove the write of that attempt
 * alone: a retry's card must not make an earlier Send of the message written, nor make the bridge
 * answer a later handoff of that Send as taken. A released bridge writes each line under an id of
 * its own, so only its words tie such a row to a Send.
 */
import { afterEach, expect, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { once } from "node:events"
import { appendFileSync, existsSync, readFileSync } from "node:fs"
import { mkdir, open, readFile, stat, writeFile } from "node:fs/promises"
import { createServer, type Socket } from "node:net"
import { dirname, join } from "node:path"
import type { DeliveryReplyAnswer, DeliveryReplyArgs } from "@legion/envoy-client/delivery"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import {
  claudeTranscriptRowSync,
  type NativeRowSync,
  ROW_SYNC_WAIT_MS,
  type RowSyncFiles,
  readClaudeNativeUserRows,
} from "../src/claude-transcript"
import {
  type ChannelDelivery,
  type ChannelNotification,
  type ChannelNotificationOutcome,
  createChannelDelivery,
  startChannelSession,
} from "../src/envoy-channel-server"
import { inboxAttemptUUID, inboxUserUUID } from "../src/inbox-uuid"
import { createInboxNotifier, InboxLegacyConflictError, type InboxRows } from "../src/legion-inbox"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import type { TakenMessage } from "../src/taken-messages"
import {
  createUserTurnRouter,
  NATIVE_WRITE_UNKNOWN_REPLY,
  replyReasonUnacknowledged,
  type UserTurnRouter,
} from "../src/user-turn-router"
import {
  NativeRowUnsyncedError,
  type RecordTurnState,
  readUserTurnState,
  UNKNOWN_SEND_BOUND_MS,
  userTurnStateFile,
} from "../src/user-turn-state"
import {
  bridgeRow,
  liveRow,
  openDelivery,
  personSend,
  sessionOptions,
  settled,
  transcriptOf,
  waitFor,
} from "./channel-session-harness"
import { withHandoffRoutes } from "./dispatch-handoffs"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()
afterEach(resetUserTurnAcceptsForTests)
// Each row's directories come from this one maker, so one removal process runs after each row:
// the pane's, holding its turn file and transcript, and each inbox's. An inbox's unix socket
// stands in for the bridge's, which Go binds (packages/daemon/internal/claudebridge/inbox.go) and
// so holds to the 107 bytes a socket path holds on Linux (`socketPathRefusal`). So every directory
// is made under TMPDIR when that path fits there and under /tmp otherwise, which says so
// (`socketRoot`). The maker names a directory <prefix>-XXXXXX.
const prefix = "attempt-rows"
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("restored-attempt-rows.test.ts's inbox", (root) =>
    socketPathRefusal(join(root, `${prefix}-XXXXXX`, "inbox.sock")),
  ),
})
const SESSION = "ses_claude"
/** The person's message, whose first attempt is the Send and whose second is their retry. */
const Z = "77777777-7777-4777-8777-777777777777"
const Z1 = `${Z}#1`
const Z2 = `${Z}#2`
/** Another person's message, whose restored Send no row of the transcript names. */
const Y = "88888888-8888-4888-8888-888888888888"
const Y1 = `${Y}#1`
/** A third person's message, whose restored Send's row a transcript holds from the start. */
const X = "66666666-6666-4666-8666-666666666666"
const X1 = `${X}#1`

/** The ids of the user rows `transcript` holds. */
function rowIds(transcript: string): string[] {
  return existsSync(transcript) ? rowIdsIn(readFileSync(transcript, "utf8")) : []
}

/** The ids of the user rows the transcript text `text` holds. */
function rowIdsIn(text: string): string[] {
  return text
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => (JSON.parse(line) as { readonly uuid: string }).uuid)
}

interface BridgeLine {
  readonly id: string
  readonly uuid: string
  readonly legacy_uuid?: string
  readonly message?: string
}

/** What the bridge stand-in does with a line that no row and no queued line answers first. */
type StandInAnswer =
  | "write"
  | "refuse"
  | "withhold"
  | "queue"
  | "late"
  | "early"
  | "supersede"
  | "unread"
  | "legacyUnknown"

/**
 * A stand-in for the Legion bridge's inbox in front of Claude Code's `transcript`, as
 * `packages/daemon/internal/claudebridge` treats a line's id (`uuid`): opaquely. A line whose id a
 * user row of the transcript already holds is answered taken and written no second time
 * (`answeredNatively`), and one whose id a queued line carries is refused as already waiting. Any
 * other is written as a user row under its id and answered taken, unless `answer` refuses it,
 * withholds the answer as a bridge does whose plugin process died first, queues it unwritten until
 * `release` or `refuseQueued`, writes it at once and answers it taken only at `release` (`late`),
 * answers it taken at once and writes it only at `release` (`early`), as a Claude Code that takes
 * the line before its row reaches the transcript, or answers it `superseded`, `transcript_unread`
 * as a bridge does that cannot tell whether Claude Code wrote the line, since its reads of the
 * transcript failed (the stand-in writes no row then), or `legacy_unknown` as a guarded bridge
 * does whose earlier line of the message's tag no read found a row of. A `guarded` bridge
 * (`INBOX_ATTEMPT_ROWS_VARIABLE`) also answers taken, unwritten, a line whose `legacy_uuid` a row
 * of the transcript carries (`takeByLegacyRow`), and holds back, unwritten and answered
 * `legacy_unknown`, one whose `legacy_uuid` a queued line carries. A `released` bridge, as the
 * daemon builds it before this plugin's receipts and attempt rows, writes each line's row under a
 * fresh id of its own, which `written` keeps, and never under the line's id (`bridge.go`'s
 * `uuid.NewString()`).
 */
async function bridgeStandIn(transcript: string, guarded: boolean, released = false) {
  const socketPath = join(scratch(), "inbox.sock")
  const lines: BridgeLine[] = []
  /** The lines each answer leaves for `release`, oldest first. */
  type Pending = { readonly line: BridgeLine; readonly socket: Socket }
  const queued: Pending[] = []
  const late: Pending[] = []
  const early: Pending[] = []
  const open = new Set<Socket>()
  const answerLine = (socket: Socket, id: string, answer: object): void => {
    if (!socket.destroyed) socket.write(`${JSON.stringify({ id, ...answer })}\n`)
  }
  const written: string[] = []
  /** Writes the row of `line` to the transcript, under its id or a fresh one (`released`). */
  const writeRow = (line: BridgeLine): void => {
    const row = released ? randomUUID() : line.uuid
    written.push(row)
    appendFileSync(transcript, bridgeRow(row))
  }
  const bridge = {
    lines,
    written,
    answer: (_line: BridgeLine): StandInAnswer => "write",
    notifier: (inboxRows: InboxRows) =>
      createInboxNotifier(socketPath, inboxRows === "attempt" ? socketPath : undefined),
    /** Writes each queued line `which` picks, oldest first, and answers it taken where its socket
     *  is open, as it answers each line written already whose answer waits (`late`), and writes
     *  each line answered already whose row waits (`early`). */
    release(which: (line: BridgeLine) => boolean = () => true) {
      const picked = (pending: Pending[]): Pending[] => {
        const taken = pending.filter(({ line }) => which(line))
        pending.splice(0, pending.length, ...pending.filter((each) => !taken.includes(each)))
        return taken
      }
      for (const { line, socket } of picked(queued)) {
        writeRow(line)
        answerLine(socket, line.id, { ok: true })
      }
      for (const { line, socket } of picked(late)) answerLine(socket, line.id, { ok: true })
      for (const { line } of picked(early)) writeRow(line)
    },
    /** Refuses each queued line, unwritten, as the bridge refuses a line it cannot take now. */
    refuseQueued() {
      for (const { line, socket } of queued.splice(0)) {
        answerLine(socket, line.id, { ok: false, error: "not now" })
      }
    },
    /** Drops every connection, as the bridge sees a dead plugin process's socket close. */
    disconnect() {
      for (const socket of open) socket.destroy()
    },
    close() {
      bridge.disconnect()
      server.close()
    },
  }
  const server = createServer((socket) => {
    open.add(socket)
    socket.once("close", () => open.delete(socket))
    socket.setEncoding("utf8")
    let buffered = ""
    socket.on("data", (chunk: string) => {
      buffered += chunk
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = JSON.parse(buffered.slice(0, end)) as BridgeLine
        buffered = buffered.slice(end + 1)
        lines.push(line)
        const rows = rowIds(transcript)
        const waiting = (uuid: string) => queued.some((held) => held.line.uuid === uuid)
        if (rows.includes(line.uuid)) {
          answerLine(socket, line.id, { ok: true })
          continue
        }
        if (waiting(line.uuid)) {
          answerLine(socket, line.id, {
            ok: false,
            error: "this native turn is already waiting for Claude Code",
          })
          continue
        }
        const legacy = line.legacy_uuid
        if (guarded && legacy !== undefined && rows.includes(legacy)) {
          answerLine(socket, line.id, { ok: true })
          continue
        }
        if (guarded && legacy !== undefined && waiting(legacy)) {
          answerLine(socket, line.id, {
            ok: false,
            code: "legacy_unknown",
            error: "a line of this message's tag waits to be written and may be the same Send",
          })
          continue
        }
        const answer = bridge.answer(line)
        if (answer === "legacyUnknown") {
          answerLine(socket, line.id, {
            ok: false,
            code: "legacy_unknown",
            error: "the bridge wrote a line of this message's tag, and no read found its row",
          })
          continue
        }
        if (answer === "refuse") {
          answerLine(socket, line.id, { ok: false, error: "not now" })
          continue
        }
        if (answer === "supersede") {
          answerLine(socket, line.id, {
            ok: false,
            code: "superseded",
            error: "a line of this attempt's own id came first",
          })
          continue
        }
        if (answer === "unread") {
          answerLine(socket, line.id, {
            ok: false,
            code: "transcript_unread",
            error: "no read of the native transcript has succeeded since the line's step ended",
          })
          continue
        }
        if (answer === "queue") {
          queued.push({ line, socket })
          continue
        }
        if (answer === "late") {
          writeRow(line)
          late.push({ line, socket })
          continue
        }
        if (answer === "early") {
          answerLine(socket, line.id, { ok: true })
          early.push({ line, socket })
          continue
        }
        writeRow(line)
        if (answer === "write") answerLine(socket, line.id, { ok: true })
      }
    })
  })
  server.listen(socketPath)
  await once(server, "listening")
  return bridge
}

type Bridge = Awaited<ReturnType<typeof bridgeStandIn>>

/** Real files on a disk that a machine crash takes back to what fsync made durable: a file's
 *  bytes as its last fsync of them found them, and a new file not at all until its directory is
 *  fsynced after that (fsync(2)). `afterCrash` is what a crash at that moment leaves of `path`,
 *  undefined for no file. */
function crashableDisk() {
  const durable = new Map<string, Buffer>()
  /** Bytes an fsync made durable of a file whose directory entry no fsync has yet. */
  const entryless = new Map<string, Buffer>()
  const files: RowSyncFiles = {
    stat: (path) => stat(path),
    async open(path) {
      const handle = await open(path, "r")
      const directory = (await handle.stat()).isDirectory()
      return {
        stat: () => handle.stat(),
        read: (buffer, offset, length, position) => handle.read(buffer, offset, length, position),
        async sync() {
          await handle.sync()
          if (!directory) {
            const bytes = await readFile(path)
            if (durable.has(path)) durable.set(path, bytes)
            else entryless.set(path, bytes)
            return
          }
          for (const [file, bytes] of entryless) {
            if (dirname(file) !== path) continue
            durable.set(file, bytes)
            entryless.delete(file)
          }
        },
        close: () => handle.close(),
      }
    },
  }
  return { files, afterCrash: (path: string) => durable.get(path)?.toString() }
}

/** Real files whose first `failures` fsyncs fail as a disk's EIO does, of a directory alone where
 *  `directories` says so, and whose other fsyncs are made. */
function failingFsyncs(failures: number, directories = false): RowSyncFiles {
  let left = failures
  return {
    stat: (path) => stat(path),
    async open(path) {
      const handle = await open(path, "r")
      const failing = !directories || (await handle.stat()).isDirectory()
      return {
        stat: () => handle.stat(),
        read: (buffer, offset, length, position) => handle.read(buffer, offset, length, position),
        sync: async () => {
          if (!failing || left <= 0) return await handle.sync()
          left -= 1
          throw Object.assign(new Error("EIO: i/o error, fsync"), { code: "EIO" })
        },
        close: () => handle.close(),
      }
    },
  }
}

/**
 * Dispatch as the panes' recoveries and accepts see it. It accepts the first attempt of a message
 * it is asked for, or the one `accepted` names, and refuses any other attempt as another accepted
 * (`ACCEPT_ALREADY_ACCEPTED`); a recovery of an attempt it holds no acceptance of answers
 * `RECOVER_NO_ACCEPTANCE`. Each message's stored words are `body` where it is given, and
 * `stored <id>` otherwise. Its thread of a message holds the attempts `threads` names, and a
 * message `threads` leaves out cannot be read. While `gate` stands, every recovery and thread read
 * waits for it, and while `threadGate` stands, every thread read; `waits` counts those calls as
 * they come. `requests` hears each request as it is answered and `replies` each reply the router
 * posts; a reply settles its attempt, and answers `replyAnswer` of it: Dispatch's acknowledgement
 * of the reply's reason, which an older Dispatch never gives. `posting` runs as each write
 * receipt comes, before Dispatch answers it.
 */
function dispatchFake(
  input: {
    readonly accepted?: readonly (readonly [string, number])[]
    readonly threads?: readonly (readonly [string, readonly number[]])[]
    readonly body?: string
  } = {},
) {
  const fake = {
    requests: [] as string[],
    replies: [] as ({ readonly key: string } & DeliveryReplyArgs)[],
    accepted: new Map<string, number>(input.accepted),
    threads: new Map<string, readonly number[]>(input.threads),
    answered: new Set<string>(),
    recovers: true,
    gate: undefined as Promise<void> | undefined,
    waits: 0,
    threadGate: undefined as Promise<void> | undefined,
    replyAnswer: (result: DeliveryReplyArgs): DeliveryReplyAnswer =>
      result.reason === undefined ? {} : { reply_reason: result.reason },
    posting: (): void => undefined,
    /** Whether a taken status is refused, as an unreachable Dispatch refuses it. */
    takenRefused: false,
    /** The write receipts among `requests`, from its index `from` on. */
    writes(from = 0): string[] {
      return fake.requests.slice(from).filter((request) => request.startsWith("written"))
    },
    /** The taken statuses among `requests`: a write receipt that carries a take's report. */
    takenStatuses(): string[] {
      return fake.requests.filter((request) => request.startsWith("taken"))
    },
    client(): DispatchClient {
      const stored = (id: string, attempt: number) => ({
        message_id: id,
        body: input.body ?? `stored ${id}`,
        delivery: "steer",
        write_receipt: "pending",
        ...(fake.answered.has(`${id}#${attempt}`) ? { answered: true } : {}),
      })
      return {
        acceptMessageDelivery: async (id: string, attempt: number) => {
          fake.requests.push(`accept ${id}#${attempt}`)
          const taken = fake.accepted.get(id)
          if (taken !== undefined && taken !== attempt) {
            throw new DispatchServiceError(
              "ACCEPT_ALREADY_ACCEPTED",
              409,
              `attempt ${taken} of this message was already accepted`,
            )
          }
          fake.accepted.set(id, attempt)
          return stored(id, attempt)
        },
        recoverMessageDelivery: async (id: string, attempt: number) => {
          fake.waits += 1
          await fake.gate
          fake.requests.push(`recover ${id}#${attempt}`)
          if (!fake.recovers) throw new Error("Dispatch is unavailable")
          if (fake.accepted.get(id) !== attempt) {
            throw new DispatchServiceError(
              "RECOVER_NO_ACCEPTANCE",
              409,
              "this session has no acceptance of this attempt to recover",
            )
          }
          return stored(id, attempt)
        },
        confirmMessageDeliveryWritten: async (
          id: string,
          attempt: number,
          receipt?: { readonly taken?: unknown },
        ) => {
          fake.posting()
          if (receipt?.taken !== undefined) {
            if (fake.takenRefused) throw new Error("Dispatch is unreachable")
            fake.requests.push(`taken ${id}#${attempt}`)
            return { ...stored(id, attempt), write_receipt: "taken", taken: receipt.taken }
          }
          fake.requests.push(`written ${id}#${attempt}`)
          return { ...stored(id, attempt), write_receipt: "written" }
        },
        getMessageThread: async (id: string) => {
          fake.waits += 1
          await fake.gate
          await fake.threadGate
          fake.requests.push(`thread ${id}`)
          const attempts = fake.threads.get(id)
          if (attempts === undefined) throw new Error("the thread could not be read")
          return {
            message: { id, deliveries: attempts.map((attempt) => ({ message_id: id, attempt })) },
            replies: [],
          }
        },
      } as unknown as DispatchClient
    },
  }
  return fake
}

type DispatchFake = ReturnType<typeof dispatchFake>

/**
 * One process of a Legion pane over `directory`, as the server builds it: it restores the turn
 * file there, reading Claude Code's transcript there first (`nativeUserRows`), and hands every
 * line, a person's Send or a card, to `bridge` through the server's own inbox notifier made for
 * `inboxRows` (`InboxRows`), or, where none is given, records each line in `lines` and answers
 * it taken. Its router reads the bridge's answers under the same `inboxRows`, and records each
 * take in `takes`. `logs` hears the channel's stderr, and `warnings` the router's. `rowSync`,
 * where given, is the sync of a Send's transcript row the server makes before its write receipt
 * (`nativeRowSync`), for the transcript it is given, and `now` the clock the router reads its turn
 * state's time from.
 */
async function paneProcess(input: {
  readonly directory: string
  readonly fake: DispatchFake
  readonly inboxRows: InboxRows
  readonly bridge?: Bridge
  readonly rowSync?: (transcript: string) => NativeRowSync
  readonly now?: () => number
}) {
  const identity = new SessionIdentity(SESSION, input.directory)
  const { rowSync } = input
  const config = join(input.directory, "claude-config")
  const lines: ChannelNotification[] = []
  const logs: string[] = []
  const takes: TakenMessage[] = []
  const warnings: string[] = []
  const notifier = input.bridge?.notifier(input.inboxRows)
  const notification = async (line: ChannelNotification): Promise<ChannelNotificationOutcome> => {
    if (notifier !== undefined) return await notifier.notification(line)
    lines.push(line)
    return "taken"
  }
  let routing: { readonly state: RecordTurnState; readonly router: UserTurnRouter } | undefined
  const session = await startChannelSession(
    sessionOptions(identity, input.directory, {
      nativeUserRows: () => readClaudeNativeUserRows(config, SESSION),
      ...(rowSync === undefined
        ? {}
        : { nativeRowSync: () => rowSync(transcriptOf(input.directory)) }),
      router: (state) => {
        if (state.kind !== "record")
          throw new Error("a pane whose bridge takes no receipts keeps records")
        const records =
          input.now === undefined
            ? state
            : Object.assign(Object.create(state) as RecordTurnState, { now: input.now })
        const router = createUserTurnRouter({
          taken: async (take) => {
            takes.push(take)
          },
          state: records,
          reply: async (delivery, result) => {
            const key = `${delivery.id}#${delivery.attempt}`
            input.fake.replies.push({ key, ...result })
            input.fake.answered.add(key)
            return input.fake.replyAnswer(result)
          },
          sessionId: () => identity.id,
          session: modSession({
            link: {
              connected: () => false,
              request: async () => {
                throw new Error("no mod handoff")
              },
            },
            warn: () => undefined,
          }),
          inbox: { notification, rows: input.inboxRows },
          dispatch: async () => withHandoffRoutes(input.fake.client()),
          effortPicked: () => undefined,
          refreshSettings: () => undefined,
          warn: (line) => {
            warnings.push(line)
          },
        })
        routing = { state, router }
        return router
      },
    }),
  )
  const channel = createChannelDelivery({
    identity,
    routing: () => routing,
    // As the server's own channel gets it: the inbox's notifier queues each line behind the one
    // before it (`ChannelNotifier.queuesLines`), so two Sends can write at once.
    notifier: { notification, ...(notifier?.queuesLines === true ? { queuesLines: true } : {}) },
    bridgeQueue: true,
    reply: async () => {
      throw new Error("the channel posted a refusal of its own")
    },
    stderr: (line) => logs.push(line),
  })
  return {
    channel,
    lines,
    logs,
    takes,
    warnings,
    identity,
    /** The Dispatch message the session tells the live view a row is (`ChannelSession`). */
    messageOf: (row: string) => session.messageOf(row),
    routing() {
      if (routing === undefined) throw new Error("the pane's router is absent")
      return routing
    },
    async close() {
      await settled()
      await session.shutdown()
      input.bridge?.disconnect()
    },
  }
}

/** A pane restarted over the turn file `restored` and a transcript holding the user rows `rows`,
 *  which a bridge wrote before the restart, then each of `folds`: a user row under `uuid` into
 *  which a fold took the input frames `merged` (`mergedSendUuids`). Its inbox and router are made
 *  for `inboxRows`, and its server syncs a Send's row with `rowSync` where given. */
async function restoredPane(input: {
  readonly restored: Record<string, unknown>
  readonly rows: readonly string[]
  readonly folds?: readonly { readonly uuid: string; readonly merged: readonly string[] }[]
  readonly fake: DispatchFake
  readonly inboxRows: InboxRows
  readonly bridge?: (transcript: string) => Promise<Bridge>
  readonly rowSync?: (transcript: string) => NativeRowSync
}) {
  const directory = scratch()
  const file = userTurnStateFile(directory, SESSION)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, JSON.stringify(input.restored))
  const transcript = transcriptOf(directory)
  await mkdir(dirname(transcript), { recursive: true })
  const folds = (input.folds ?? []).map(
    ({ uuid, merged }) =>
      `${JSON.stringify({ type: "user", uuid, mergedSendUuids: merged, message: { role: "user" } })}\n`,
  )
  await writeFile(transcript, [...input.rows.map(bridgeRow), ...folds].join(""))
  const bridge = await input.bridge?.(transcript)
  const pane = await paneProcess({
    directory,
    fake: input.fake,
    inboxRows: input.inboxRows,
    ...(bridge === undefined ? {} : { bridge }),
    ...(input.rowSync === undefined ? {} : { rowSync: input.rowSync }),
  })
  return {
    ...pane,
    bridge,
    transcript,
    async close() {
      await pane.close()
      bridge?.close()
    },
  }
}

/**
 * The two histories of message Z, over `directory`, each leaving the same turn file: Z/1
 * accepted and reserved, Z/2 handled, its accept refused, and its reservation retired.
 * In one, the bridge wrote Z/1's Send and the process died before its answer, and the retry's card
 * came to the restarted process. In the other, the bridge refused Z/1's Send, and the retry's card
 * was written. Each process's inbox writes `inboxRows`. Answers the line of the retry's card.
 */
async function history(
  directory: string,
  fake: DispatchFake,
  bridge: Bridge,
  which: "Send written before a death" | "Send refused",
  inboxRows: InboxRows,
): Promise<BridgeLine> {
  const transcript = transcriptOf(directory)
  bridge.answer = (line) =>
    line.message === Z ? (which === "Send refused" ? "refuse" : "withhold") : "write"
  const first = await paneProcess({ directory, fake, bridge, inboxRows })
  let send: Promise<unknown> | undefined
  try {
    send = first.channel.enqueue(personSend(Z, 1), openDelivery)
    if (which === "Send refused") {
      await expect(send).rejects.toThrow()
      expect(await first.channel.enqueue(personSend(Z, 2), openDelivery)).toBe(true)
    } else {
      await waitFor(async () => rowIds(transcript).length === 1, "the bridge's row of Z/1's Send")
    }
  } finally {
    await first.close()
    await send?.catch(() => undefined)
  }
  if (which === "Send written before a death") {
    // The restarted process takes the retry, whose accept Dispatch refuses: it is a card. Its
    // recovery of Z/1 gets no answer, so the turn file it leaves is the other history's.
    fake.recovers = false
    const second = await paneProcess({ directory, fake, bridge, inboxRows })
    try {
      expect(await second.channel.enqueue(personSend(Z, 2), openDelivery)).toBe(true)
    } finally {
      await second.close()
    }
    fake.recovers = true
  }
  const card = bridge.lines.findLast((line) => line.message === undefined)
  if (card === undefined) throw new Error("the retry's card never reached the bridge")
  return card
}

// The two histories of message Z leave one turn file: Z/1 reserved, and Z/2 handled with its
// reservation retired, its accept refused since Z/1 holds the message's acceptance. Only the row
// the bridge wrote tells them apart. While the restarted process's recovery still waits on
// Dispatch, it reads that row. Where it is Z/1's own Send, Z/1 counts written: a Stop leaves it,
// and once Dispatch answers, recovery posts Z/1's write receipt exactly once. Where it is the
// retry's card, written after the bridge refused Z/1's Send, the card cannot protect Z/1: Z/1 is
// not written, the Stop withdraws Z/1, not the card's attempt, and no write receipt is posted.
test("two histories that leave one turn file are told apart by the row the bridge wrote: Z/1's own Send row counts Z/1 written, and the retry card's row does not, so a Stop withdraws Z/1", async () => {
  const saved: unknown[] = []
  for (const which of ["Send written before a death", "Send refused"] as const) {
    const directory = scratch()
    const transcript = transcriptOf(directory)
    await mkdir(dirname(transcript), { recursive: true })
    const fake = dispatchFake()
    const bridge = await bridgeStandIn(transcript, true)
    try {
      await history(directory, fake, bridge, which, "attempt")
      const file = await readUserTurnState(userTurnStateFile(directory, SESSION))
      saved.push({
        handled: file.handled,
        receipts: file.receipt_states,
        withdrawn: file.withdrawn,
      })
      const requested = fake.requests.length
      const gate = Promise.withResolvers<void>()
      fake.gate = gate.promise
      const pane = await paneProcess({ directory, fake, bridge, inboxRows: "attempt" })
      try {
        const { state, router } = pane.routing()
        if (which === "Send written before a death") {
          expect(state.nativeWritten(Z1)).toBe(true)
          expect(await pane.channel.markWaitingPersonMessages().finish([])).toEqual([])
          expect(state.withdrawal(Z1)).toBeUndefined()
          gate.resolve()
          await router.recover()
          await waitFor(async () => state.receiptConfirmed(Z1), "Z/1's recovered write receipt")
          expect(fake.writes(requested)).toEqual([`written ${Z1}`])
        } else {
          expect(state.nativeWritten(Z1)).toBe(false)
          expect(await pane.channel.markWaitingPersonMessages().finish([])).toEqual([
            { id: Z, attempt: 1 },
          ])
          expect(state.withdrawal(Z1)).toBe("")
          expect(state.withdrawal(Z2)).toBeUndefined()
          gate.resolve()
          await router.recover()
          expect(fake.writes(requested)).toEqual([])
        }
      } finally {
        gate.resolve()
        await pane.close()
      }
    } finally {
      bridge.close()
    }
  }
  expect(saved[1]).toEqual(saved[0])
})

// After the refused Send's history and a restart, Z/1's frame comes back. It is handed to the
// bridge under its own attempt's id, which the retry card's row does not hold, so the bridge
// writes it and Claude Code gets Z/1 as the person's Send; only then is its write confirmed.
test("a redelivered frame of the refused Send is handed to the bridge under its own attempt's id, which the retry card's row does not answer as taken", async () => {
  const directory = scratch()
  const transcript = transcriptOf(directory)
  await mkdir(dirname(transcript), { recursive: true })
  const fake = dispatchFake()
  const bridge = await bridgeStandIn(transcript, true)
  try {
    const card = await history(directory, fake, bridge, "Send refused", "attempt")
    bridge.answer = () => "write"
    const pane = await paneProcess({ directory, fake, bridge, inboxRows: "attempt" })
    try {
      await pane.routing().router.recover()
      const before = bridge.lines.length
      expect(await pane.channel.enqueue(personSend(Z, 1), openDelivery)).toBe(true)
      const sent = bridge.lines.slice(before)
      const sentUUID = sent[0]?.uuid
      if (sentUUID === undefined) throw new Error("the bridge has no Send row UUID")
      expect(sent.map(({ message }) => message)).toEqual([Z])
      expect(sentUUID).not.toBe(card.uuid)
      expect(rowIds(transcript)).toEqual([card.uuid, sentUUID])
      await waitFor(async () => pane.routing().state.receiptConfirmed(Z1), "Z/1's write receipt")
      expect(fake.requests).toContain(`written ${Z1}`)
    } finally {
      await pane.close()
    }
  } finally {
    bridge.close()
  }
})

// A released bridge, in a pane whose bridge takes no receipts (rows `message`), writes each line
// under a fresh uuid and keeps no journal, so nothing guards a second write of a Send handed over
// again. A Send handed over before a restart that found no row of it is never handed over again
// there: a recovery pass and its frame give the cannot-tell reply once, and nothing reaches the
// bridge. That answer is final in practice: such a bridge writes no row under the attempt's own
// id, and a row of the Send's words found after it, durable in the transcript, takes nothing, so no
// receipt posts. Controls: the frame hands such a Send over again, as a terminal session does
// (`unguarded-pane-hands-over`); a decide that lets a words row take it (`unguarded-words-take`).
test("in a pane whose bridge takes no receipts, a Send handed over before a restart is never handed over again, and a row of its words found after the cannot-tell reply leaves that answer final", async () => {
  const fake = dispatchFake({ accepted: [[Z, 1]] })
  const pane = await restoredPane({
    restored: {
      handled: [Z1],
      receipt_states: [[Z1, "reserved"]],
      attempts: [{ key: Z1, state: "handed" }],
    },
    rows: [],
    fake,
    inboxRows: "message",
    bridge: (transcript) => bridgeStandIn(transcript, false),
    rowSync: (path) => claudeTranscriptRowSync(async () => path, failingFsyncs(0)),
  })
  try {
    const { state, router } = pane.routing()
    await router.recover()
    expect(fake.replies).toEqual([
      expect.objectContaining({ key: Z1, error: NATIVE_WRITE_UNKNOWN_REPLY }),
    ])
    expect(state.record(Z1)).toMatchObject({ state: "cannot-tell", cause: "unguarded" })
    await pane.channel.enqueue(personSend(Z, 1), openDelivery).catch(() => undefined)
    appendFileSync(pane.transcript, bridgeRow("row-words"))
    await state.delivered("row-words", Z, "words", Z1)
    await router.recover()
    await router.recover()
    expect(state.record(Z1)).toMatchObject({ state: "cannot-tell", cause: "unguarded" })
    expect(fake.writes()).toEqual([])
    expect(fake.replies).toHaveLength(1)
    expect(pane.bridge?.lines).toEqual([])
  } finally {
    await pane.close()
  }
})

// The same Send, whose record the row of its words then rests on, and whose row Claude Code's live
// append reports: the live path asks whether that row supersedes a cannot-tell answer
// (`RecordTurnState.cannotTellRow`), and a row its words alone tie to the Send never does, so no
// sync runs, no receipt posts, and the answer stays final. Control: a supersession by any row the
// answer rests on, its words' too (`words-row-supersedes`).
test("in a pane whose bridge takes no receipts, a live row of the words of a Send answered cannot-tell after a restart supersedes nothing", async () => {
  const fake = dispatchFake({ accepted: [[Z, 1]] })
  const pane = await restoredPane({
    restored: {
      handled: [Z1],
      receipt_states: [[Z1, "reserved"]],
      attempts: [{ key: Z1, state: "handed" }],
    },
    rows: [],
    fake,
    inboxRows: "message",
    bridge: (transcript) => bridgeStandIn(transcript, false),
    rowSync: (path) => claudeTranscriptRowSync(async () => path, failingFsyncs(0)),
  })
  try {
    const { state, router } = pane.routing()
    await router.recover()
    expect(state.record(Z1)).toMatchObject({ state: "cannot-tell", cause: "unguarded" })
    appendFileSync(pane.transcript, bridgeRow("row-words"))
    await state.delivered("row-words", Z, "words", Z1)
    router.observe(liveRow("row-words", `stored ${Z}`))
    await router.idle()
    expect(state.cannotTellRow("row-words")).toBeUndefined()
    await router.recover()
    await router.recover()
    expect(state.record(Z1)).toMatchObject({
      state: "cannot-tell",
      cause: "unguarded",
      row: "row-words",
      named: "words",
    })
    expect(fake.writes()).toEqual([])
    expect(fake.replies).toHaveLength(1)
    expect(pane.bridge?.lines).toEqual([])
  } finally {
    await pane.close()
  }
})

/** A pane whose released bridge takes no receipts and writes each line's row under an id of its
 *  own (rows `message`), over a new `directory` whose transcript Claude Code has begun and that
 *  holds no row yet, with the sync of a Send's row its server makes and, where given, the clock
 *  `now` its router reads. `start` starts the pane again over the same directory, on the clock it
 *  is given, or else on `now`. */
async function releasedPane(fake: DispatchFake, now?: () => number) {
  const directory = scratch()
  const transcript = transcriptOf(directory)
  await mkdir(dirname(transcript), { recursive: true })
  await writeFile(transcript, "")
  const bridge = await bridgeStandIn(transcript, false, true)
  const rowSync = (path: string) => claudeTranscriptRowSync(async () => path, failingFsyncs(0))
  const start = (clock = now) =>
    paneProcess({
      directory,
      fake,
      bridge,
      inboxRows: "message",
      rowSync,
      ...(clock === undefined ? {} : { now: clock }),
    })
  return { directory, bridge, transcript, start, pane: await start() }
}

/** The clock of a pane restarted once the bound of each Send of the process before it, its wait
 *  start plus `UNKNOWN_SEND_BOUND_MS`, has passed: until then the released bridge may still start
 *  the Send's line, so its cannot-tell reply waits. */
const pastTheBound = (): number => Date.now() + UNKNOWN_SEND_BOUND_MS

/** Hands `send` to `pane`'s channel as the relay does: a frame whose handoff rejects is answered
 *  nak and comes again, once. Answers how each delivery ended, in order. */
async function relayed(
  pane: { readonly channel: ChannelDelivery },
  send: ReturnType<typeof personSend>,
  first: Promise<unknown> = pane.channel.enqueue(send, openDelivery),
): Promise<("done" | "nak")[]> {
  const outcome = await first.then(
    () => "done" as const,
    () => "nak" as const,
  )
  if (outcome === "done") return [outcome]
  return [outcome, await pane.channel.enqueue(send, openDelivery).then(() => "done" as const)]
}

// A released bridge writes a Send's row under an id of its own (rows `message`), so only the row's
// words tie it to the Send: the Send the bridge answered taken takes the row of its words that comes
// after, which is tagged as its message and recorded as a words row, and the taken answer's sync
// waits for that row within the sync's bound, then posts the write receipt once. The frame is done
// at its first delivery, with no recovery. A words row that never comes within the bound ends as
// an own row missing at the bound does: the handoff rejects, the frame comes again, and a restart
// gives the cannot-tell reply once. Control: the taken answer's sync waits for the line's own id,
// which such a bridge never writes, and no row is taken by its words (`pane-words-take-removed`).
test("in a pane whose released bridge writes each row under an id of its own, a Send's row that comes after the bridge answered it taken is tagged as its message, and its write receipt posts once", async () => {
  const fake = dispatchFake()
  const { bridge, pane } = await releasedPane(fake)
  try {
    const first = pane.channel.enqueue(personSend(Z, 1), openDelivery)
    await waitFor(async () => pane.takes.length === 1, "the take of Z/1's taken answer")
    const [row] = bridge.written
    if (row === undefined) throw new Error("the bridge wrote no row")
    pane.routing().router.observe(liveRow(row, `stored ${Z}`))
    expect(await relayed(pane, personSend(Z, 1), first)).toEqual(["done"])
    expect(pane.messageOf(row)).toBe(Z)
    expect(fake.writes()).toEqual([`written ${Z1}`])
    expect(fake.requests).not.toContain(`recover ${Z1}`)
    expect(fake.replies).toEqual([])
  } finally {
    await pane.close()
    bridge.close()
  }
})

// The same where the bridge answers the Send's line taken before it writes the row: Claude Code has
// the Send, so from that answer it shows the taken status with its row unsaved, saved with its
// record, and no Stop may withdraw it; the row of its words that then comes gets the written
// receipt, which replaces that status. Control: today's taken answer, which saves and posts nothing
// (`released-taken-no-status`).
test("in a pane whose released bridge writes each row under an id of its own, a Send answered taken before its row comes shows taken with its row unsaved until its row's written receipt replaces it", async () => {
  const fake = dispatchFake()
  const { bridge, pane } = await releasedPane(fake)
  bridge.answer = () => "early"
  try {
    const first = pane.channel.enqueue(personSend(Z, 1), openDelivery)
    void first.catch(() => undefined)
    await waitFor(async () => fake.takenStatuses().length === 1, "Z/1's taken status")
    const { state, router } = pane.routing()
    expect(state.record(Z1)).toMatchObject({ state: "prompt-taken", taken: { posted: true } })
    expect(router.canWithdraw(Z1)).toBe(false)
    expect(fake.writes()).toEqual([])
    bridge.release()
    const [row] = bridge.written
    if (row === undefined) throw new Error("the bridge wrote no row")
    router.observe(liveRow(row, `stored ${Z}`))
    expect(await relayed(pane, personSend(Z, 1), first)).toEqual(["done"])
    expect(pane.messageOf(row)).toBe(Z)
    expect(fake.takenStatuses()).toEqual([`taken ${Z1}`])
    expect(fake.writes()).toEqual([`written ${Z1}`])
    expect(fake.replies).toEqual([])
  } finally {
    bridge.release()
    await pane.close()
    bridge.close()
  }
})

// The same Send whose row comes while the bridge's answer is still to come: the row is held, linked
// in the turn file to the Send that writes, and the taken answer ends the write, so the Send takes
// it, as a terminal Send the mod answered "prompt" takes a row held for its words. Control: as
// the row above's (`pane-words-take-removed`).
test("in a pane whose released bridge writes each row under an id of its own, a Send's row that comes before the bridge's taken answer is held until that answer, then tagged as its message, and its write receipt posts once", async () => {
  const fake = dispatchFake()
  const { bridge, pane } = await releasedPane(fake)
  try {
    bridge.answer = () => "late"
    const first = pane.channel.enqueue(personSend(Z, 1), openDelivery)
    await waitFor(async () => bridge.written.length === 1, "the bridge's row of Z/1")
    const [row] = bridge.written
    if (row === undefined) throw new Error("the bridge wrote no row")
    const { state, router } = pane.routing()
    router.observe(liveRow(row, `stored ${Z}`))
    await state.idle()
    expect(state.record(Z1)).toMatchObject({ state: "handed", links: [row] })
    expect(fake.writes()).toEqual([])
    bridge.release()
    expect(await relayed(pane, personSend(Z, 1), first)).toEqual(["done"])
    expect(pane.messageOf(row)).toBe(Z)
    expect(fake.writes()).toEqual([`written ${Z1}`])
    expect(fake.requests).not.toContain(`recover ${Z1}`)
  } finally {
    bridge.release()
    await pane.close()
    bridge.close()
  }
})

// Two Sends of the same words in a pane whose released bridge writes each row under an id of its
// own. Y/1 was handed over, and the bridge answered it taken, before a restart that came before its
// row, so it shows the taken status, once, and the pane restarted past Y/1's bound gives it no
// cannot-tell. Z/1 is handed over after the restart, and while the bridge still holds Z/1's line,
// Y/1's row comes. The row is held, linked to Z/1, which still writes, and when the bridge refuses
// Z/1 unwritten, the row is no Send's: Y/1 keeps its taken status, and Z/1, which never ran, posts
// no receipt on Y/1's row. Control: the first awaited Send of a row's words takes it at once,
// whether or not it still writes (`same-words-first-match`).
test("in a pane whose released bridge writes each row under an id of its own, a row of a Send's words that comes while that Send still writes posts no receipt for it once the bridge refuses it", async () => {
  const fake = dispatchFake({ body: "ship it" })
  const { bridge, start, pane } = await releasedPane(fake)
  bridge.answer = (line) => (line.message === Y ? "early" : "queue")
  try {
    void pane.channel.enqueue(personSend(Y, 1), openDelivery).catch(() => undefined)
    await waitFor(async () => pane.takes.length === 1, "the take of Y/1's taken answer")
  } finally {
    await pane.close()
  }
  resetUserTurnAcceptsForTests()
  const again = await start(pastTheBound)
  try {
    const { state, router } = again.routing()
    await router.recover()
    const sent = again.channel.enqueue(personSend(Z, 1), openDelivery)
    await waitFor(async () => bridge.lines.length === 2, "Z/1's line")
    bridge.release((line) => line.message === Y)
    const [row] = bridge.written
    if (row === undefined) throw new Error("the bridge wrote no row of Y/1")
    router.observe(liveRow(row, "ship it"))
    await state.idle()
    bridge.refuseQueued()
    expect(await sent.catch(() => "rejected")).not.toBe(true)
    await router.recover()
    expect(fake.writes()).toEqual([])
    expect(again.messageOf(row)).toBeUndefined()
    expect(state.nativeWritten(Z1)).toBe(false)
    expect(fake.replies).toEqual([])
    expect(fake.takenStatuses()).toEqual([`taken ${Y}#1`])
  } finally {
    await again.close()
    bridge.close()
  }
})

// A restart after the released bridge answered the Send taken, before its row comes and before the
// taken status could post: the record keeps the take, so the pane restarted past the Send's bound
// posts that owed status once, gives no cannot-tell and hands nothing over. The Send's row that
// comes after the restart changes nothing: it is no awaited Send's in the new process, so no
// receipt posts and nothing else posts. Controls: a restart that hands the Send over again
// (`pane-restart-hands-over`); a restore that reads the kept take as a prompt whose row did not
// come (`restored-take-cannot-tell`).
test("in a pane whose released bridge writes each row under an id of its own, a restart before the Send's row comes shows it taken once with no cannot-tell, and the row that comes after changes nothing", async () => {
  const fake = dispatchFake()
  const { bridge, start, pane } = await releasedPane(fake)
  bridge.answer = () => "early"
  fake.takenRefused = true
  try {
    void pane.channel.enqueue(personSend(Z, 1), openDelivery).catch(() => undefined)
    await waitFor(async () => pane.takes.length === 1, "the take of Z/1's taken answer")
  } finally {
    await pane.close()
  }
  resetUserTurnAcceptsForTests()
  expect(fake.takenStatuses()).toEqual([])
  fake.takenRefused = false
  const again = await start(pastTheBound)
  try {
    const { state, router } = again.routing()
    await router.recover()
    expect(fake.replies).toEqual([])
    expect(fake.takenStatuses()).toEqual([`taken ${Z1}`])
    bridge.release()
    const [row] = bridge.written
    if (row === undefined) throw new Error("the bridge wrote no row")
    router.observe(liveRow(row, `stored ${Z}`))
    await state.idle()
    await router.recover()
    expect(again.messageOf(row)).toBeUndefined()
    expect(fake.writes()).toEqual([])
    expect(fake.replies).toEqual([])
    expect(fake.takenStatuses()).toHaveLength(1)
    expect(bridge.lines).toHaveLength(1)
  } finally {
    await again.close()
    bridge.close()
  }
})

/** Two Sends of the same words, Z/1 and then Y/1, handed to `pane`'s released bridge, which
 *  answers each taken at once and writes its row only when released (`early`). The inbox queues
 *  each line behind the one before it, so the channel hands Y/1 over once Z/1's line is out, while
 *  Z/1's sync still reads for its row. Answers both handoffs once both answers were taken. */
async function twoTaken(pane: Awaited<ReturnType<typeof releasedPane>>) {
  pane.bridge.answer = () => "early"
  const sends = [Z, Y].map((id) => pane.pane.channel.enqueue(personSend(id, 1), openDelivery))
  for (const sent of sends) void sent.catch(() => undefined)
  await waitFor(async () => pane.pane.takes.length === 2, "both taken answers")
  return sends
}

/** Writes the row of the Send of message `id` the released bridge holds, and reports it to the
 *  pane's router; answers the row's id. */
async function landRow(pane: Awaited<ReturnType<typeof releasedPane>>, id: string) {
  pane.bridge.release((line) => line.message === id)
  const row = pane.bridge.written.at(-1)
  if (row === undefined) throw new Error(`the bridge wrote no row of ${id}`)
  pane.pane.routing().router.observe(liveRow(row, "ship it"))
  await pane.pane.routing().router.idle()
  await settled()
  return row
}

// Two Sends of the same words in a pane whose released bridge writes each row under an id of its
// own, both answered taken: either row can be either Send's (369). The first row is held, linked
// to both, and no receipt posts; the second makes as many rows as there are Sends, and on its
// event the rows go oldest first to the Sends, oldest first, each Send's sync finds its row, and
// each receipt posts once. Control: the first awaited Send takes each row at once
// (`same-words-first-match`).
test("in a pane whose released bridge writes each row under an id of its own, two Sends of the same words each get their own row and receipt once both rows came, and none before", async () => {
  const fake = dispatchFake({ body: "ship it" })
  const pane = await releasedPane(fake)
  try {
    const sends = await twoTaken(pane)
    const first = await landRow(pane, Z)
    const { state } = pane.pane.routing()
    expect(fake.writes()).toEqual([])
    expect(pane.pane.messageOf(first)).toBeUndefined()
    for (const key of [Z1, `${Y}#1`]) expect(state.record(key)).toMatchObject({ links: [first] })
    const second = await landRow(pane, Y)
    expect(await sends[1]).toBe(true)
    await waitFor(async () => fake.writes().length === 2, "both receipts")
    expect(fake.writes().toSorted()).toEqual([`written ${Y}#1`, `written ${Z1}`].toSorted())
    expect([pane.pane.messageOf(first), pane.pane.messageOf(second)]).toEqual([Z, Y])
    await pane.pane.routing().router.recover()
    expect(fake.writes()).toHaveLength(2)
    expect(fake.replies).toEqual([])
  } finally {
    await pane.pane.close()
    pane.bridge.close()
  }
})

// Two Sends of the same words write at once in a pane whose released bridge writes each row under
// an id of its own: the inbox hands the bridge Y/1's line while Z/1's answer is still to come, and
// the bridge writes each row before it answers its line. Either row can be either Send's (369), so
// both rows stay held and untagged, linked to both Sends, until both writes are answered taken;
// then they go oldest first to the Sends, oldest first, and each receipt posts once. Control: the
// first awaited Send takes each row at once (`same-words-first-match`).
test("in a pane whose released bridge writes each row under an id of its own, two Sends of the same words writing at once hold both rows untagged until both are answered taken, then each gets its own row and receipt", async () => {
  const fake = dispatchFake({ body: "ship it" })
  const pane = await releasedPane(fake)
  try {
    pane.bridge.answer = () => "late"
    const sends = [Z, Y].map((id) => pane.pane.channel.enqueue(personSend(id, 1), openDelivery))
    for (const sent of sends) void sent.catch(() => undefined)
    await waitFor(async () => pane.bridge.written.length === 2, "both rows")
    const [first, second] = pane.bridge.written
    if (first === undefined || second === undefined) throw new Error("the bridge wrote no row")
    const { state, router } = pane.pane.routing()
    for (const row of [first, second]) router.observe(liveRow(row, "ship it"))
    await router.idle()
    expect([pane.pane.messageOf(first), pane.pane.messageOf(second)]).toEqual([
      undefined,
      undefined,
    ])
    for (const key of [Z1, `${Y}#1`]) {
      expect(state.record(key)).toMatchObject({ links: [first, second] })
    }
    expect(fake.writes()).toEqual([])
    pane.bridge.release()
    expect(await Promise.all(sends)).toEqual([true, true])
    await waitFor(async () => fake.writes().length === 2, "both receipts")
    expect([pane.pane.messageOf(first), pane.pane.messageOf(second)]).toEqual([Z, Y])
    expect(fake.replies).toEqual([])
  } finally {
    pane.bridge.release()
    await pane.pane.close()
    pane.bridge.close()
  }
})

// A lone Send the released bridge answered taken whose row never comes, as one Claude Code dropped
// unrun: its wait for its row ends `ROW_SYNC_WAIT_MS` after the bridge's answer (376), and its own
// bound is its wait start plus `UNKNOWN_SEND_BOUND_MS`. The take is the host's, so the Send shows
// the taken status from its answer, and passes past both leave it so, with no cannot-tell. A row of
// its words that comes after gives no receipt and hands nothing over. Control: a wait's end that
// answers a taken Send cannot-tell (`taken-wait-end-cannot-tell`).
test("in a pane whose released bridge writes each row under an id of its own, a lone Send answered taken whose row never comes keeps its taken status past its bound, and a later row gives no receipt", async () => {
  const fake = dispatchFake({ body: "ship it" })
  const clock = { at: Date.now() }
  const pane = await releasedPane(fake, () => clock.at)
  try {
    pane.bridge.answer = () => "early"
    const sent = pane.pane.channel.enqueue(personSend(Z, 1), openDelivery)
    void sent.catch(() => undefined)
    await waitFor(async () => pane.pane.takes.length === 1, "the taken answer")
    await pane.pane.routing().router.recover()
    expect(fake.replies).toEqual([])
    clock.at += ROW_SYNC_WAIT_MS
    await Promise.allSettled([sent])
    await pane.pane.routing().router.recover()
    expect(fake.replies).toEqual([])
    expect(fake.takenStatuses()).toEqual([`taken ${Z1}`])
    clock.at = pastTheBound()
    await pane.pane.routing().router.recover()
    expect(fake.replies).toEqual([])
    expect(pane.pane.routing().state.record(Z1)).toMatchObject({
      state: "prompt-taken",
      taken: { posted: true },
    })
    await landRow(pane, Z)
    await pane.pane.routing().router.recover()
    expect(fake.writes()).toEqual([])
    expect(fake.replies).toEqual([])
    expect(fake.takenStatuses()).toHaveLength(1)
    expect(pane.bridge.lines).toHaveLength(1)
  } finally {
    await pane.pane.close()
    pane.bridge.close()
  }
})

// Two Sends of the same words answered taken, of which only the newer's row comes: with two
// Sends in flight it can be either's, so it stays held. Each Send's sync gives up at its bound, and
// the first pass past both Sends' own bounds, each its wait start plus `UNKNOWN_SEND_BOUND_MS`,
// leaves each with the taken status it showed from its answer, with no cannot-tell and no receipt.
// Controls: the first awaited Send takes the row at once (`same-words-first-match`); a group's end
// that answers its taken Sends cannot-tell (`taken-wait-end-cannot-tell`).
test("in a pane whose released bridge writes each row under an id of its own, two Sends of the same words whose rows did not both come by the group's end keep their taken status with no cannot-tell and no receipt", async () => {
  const fake = dispatchFake({ body: "ship it" })
  const clock = { at: Date.now() }
  const pane = await releasedPane(fake, () => clock.at)
  try {
    const sends = await twoTaken(pane)
    await landRow(pane, Y)
    expect(fake.writes()).toEqual([])
    clock.at = pastTheBound()
    await Promise.allSettled(sends)
    await pane.pane.routing().router.recover()
    expect(fake.writes()).toEqual([])
    expect(fake.replies).toEqual([])
    for (const key of [Z1, `${Y}#1`]) {
      expect(fake.takenStatuses().filter((status) => status === `taken ${key}`)).toHaveLength(1)
      expect(pane.pane.routing().state.record(key)).toMatchObject({ taken: { posted: true } })
    }
  } finally {
    await pane.pane.close()
    pane.bridge.close()
  }
})

// Two Sends of the same words answered taken, and a Stop withdraws the older before any row came:
// a Send handed over with no row linked to it may be withdrawn. It leaves the group, so the newer
// is the one Send of its words in flight and takes its row at once: one receipt. Control: a group
// that keeps a withdrawn Send (`same-words-keeps-withdrawn`).
test("in a pane whose released bridge writes each row under an id of its own, a Send of the same words a Stop withdraws leaves the group, and the other takes its row at once", async () => {
  const fake = dispatchFake({ body: "ship it" })
  const pane = await releasedPane(fake)
  try {
    const sends = await twoTaken(pane)
    await pane.pane.routing().state.withdraw(Z1, "")
    const row = await landRow(pane, Y)
    expect(await sends[1]).toBe(true)
    expect(fake.writes()).toEqual([`written ${Y}#1`])
    expect(pane.pane.messageOf(row)).toBe(Y)
  } finally {
    await pane.pane.close()
    pane.bridge.close()
  }
})

// Two Sends of the same words: Y/1 answered taken, and Z/1, whose line the bridge still holds
// unwritten, still writing. A Stop withdraws Z/1 while it writes, as the server records a line the
// bridge's answer names: the bridge never wrote that line, so no row of it comes, and Y/1 is the
// one Send of their words in flight. The row of those words that comes then goes to Y/1 at once,
// and its receipt posts, with no wait for Z/1's line to end. Control: a count of writers that
// counts the withdrawn Send, so the row stays held until its write ends
// (`withdrawn-writer-holds`).
test("in a pane whose released bridge writes each row under an id of its own, a row of a Send's words that comes after a Stop withdrew the other Send of those words while it wrote goes to the Send at once", async () => {
  const fake = dispatchFake({ body: "ship it" })
  const { bridge, pane } = await releasedPane(fake)
  bridge.answer = (line) => (line.message === Y ? "early" : "queue")
  try {
    const taken = pane.channel.enqueue(personSend(Y, 1), openDelivery)
    await waitFor(async () => pane.takes.length === 1, "the take of Y/1's taken answer")
    void pane.channel.enqueue(personSend(Z, 1), openDelivery).catch(() => undefined)
    await waitFor(async () => bridge.lines.length === 2, "Z/1's line")
    const { state, router } = pane.routing()
    await state.withdraw(Z1, "")
    bridge.release((line) => line.message === Y)
    const [row] = bridge.written
    if (row === undefined) throw new Error("the bridge wrote no row of Y/1")
    router.observe(liveRow(row, "ship it"))
    expect(await taken).toBe(true)
    expect(fake.writes()).toEqual([`written ${Y}#1`])
    expect(pane.messageOf(row)).toBe(Y)
  } finally {
    bridge.refuseQueued()
    await pane.close()
    bridge.close()
  }
})

// Two Sends of the same words answered taken, one row of their words held, and the pane restarts:
// the turn file holds the held row linked to both, and each record keeps its take, so the restarted
// pane shows each taken, its status posted once, with no cannot-tell, hands neither over again, and
// posts no receipt. Control: the first awaited Send takes the row at once (`same-words-first-match`).
test("in a pane whose released bridge writes each row under an id of its own, a restart while a row of two Sends of its words is held shows each taken once with no cannot-tell and hands neither over", async () => {
  const fake = dispatchFake({ body: "ship it" })
  const pane = await releasedPane(fake)
  let row = ""
  try {
    await twoTaken(pane)
    row = await landRow(pane, Y)
  } finally {
    await pane.pane.close()
  }
  expect((await readUserTurnState(userTurnStateFile(pane.directory, SESSION))).held_links).toEqual([
    [Z1, row],
    [`${Y}#1`, row],
  ])
  resetUserTurnAcceptsForTests()
  const again = await pane.start(pastTheBound)
  try {
    await again.routing().router.recover()
    await again.routing().router.recover()
    expect(fake.writes()).toEqual([])
    expect(fake.replies).toEqual([])
    for (const key of [Z1, `${Y}#1`]) {
      expect(fake.takenStatuses().filter((status) => status === `taken ${key}`)).toHaveLength(1)
    }
    expect(pane.bridge.lines).toHaveLength(2)
  } finally {
    await again.close()
    pane.bridge.close()
  }
})

// A bridge that writes each line under the attempt's own id (rows `attempt`) is guarded by that
// id, so in a pane whose bridge takes no receipts a Send handed over before a restart that found no
// row of it is handed over again, as in a terminal session (R3): its frame hands the bridge its
// line, and no cannot-tell reply posts. Control: a router that reads every pane whose bridge takes
// no receipts as unguarded (`every-no-receipt-pane-unguarded`).
test("in a pane whose bridge takes no receipts and writes under the attempt's own id, a Send handed over before a restart is handed over again", async () => {
  const fake = dispatchFake({ accepted: [[Z, 1]] })
  const pane = await restoredPane({
    restored: {
      handled: [Z1],
      receipt_states: [[Z1, "reserved"]],
      attempts: [{ key: Z1, state: "handed" }],
    },
    rows: [],
    fake,
    inboxRows: "attempt",
    bridge: (transcript) => bridgeStandIn(transcript, true),
  })
  try {
    const { state, router } = pane.routing()
    await router.recover()
    expect(fake.replies).toEqual([])
    expect(state.record(Z1)?.state).toBe("handed")
    await pane.channel.enqueue(personSend(Z, 1), openDelivery).catch(() => undefined)
    expect(pane.bridge?.lines.map(({ uuid }) => uuid)).toEqual([
      inboxAttemptUUID({ messageId: Z, attempt: 1 }),
    ])
    expect(fake.replies).toEqual([])
  } finally {
    await pane.close()
  }
})

// A fold took Z/1's Send into a later prompt submission: the row it wrote has the later frame's
// uuid, and Z/1's own row id only in its `mergedSendUuids`. The bridge counts such a merged frame
// written (`addUserInputs`, native_writes.go), and the restore's read does too: Z/1 counts written,
// recovery confirms its write once, and a frame of it hands nothing over.
test("a restored Send a fold took into a later row, its own row id only in that row's mergedSendUuids, counts written: recovery confirms its write once, and nothing is handed over", async () => {
  const fake = dispatchFake({ accepted: [[Z, 1]], threads: [[Z, [1]]] })
  const pane = await restoredPane({
    restored: {
      handled: [Z1],
      receipt_states: [[Z1, "reserved"]],
      attempts: [{ key: Z1, state: "handed" }],
    },
    rows: [],
    folds: [
      {
        uuid: inboxAttemptUUID({ messageId: Y, attempt: 1 }),
        merged: [inboxAttemptUUID({ messageId: Z, attempt: 1 })],
      },
    ],
    fake,
    inboxRows: "attempt",
    bridge: (transcript) => bridgeStandIn(transcript, true),
  })
  try {
    const { state, router } = pane.routing()
    await router.recover()
    expect(state.receiptConfirmed(Z1)).toBe(true)
    expect(fake.requests.filter((request) => request === `written ${Z1}`)).toHaveLength(1)
    expect(await pane.channel.enqueue(personSend(Z, 1), openDelivery)).toBe(true)
    expect(pane.bridge?.lines).toEqual([])
    expect(fake.replies).toEqual([])
  } finally {
    await pane.close()
  }
})

/**
 * Over a fresh `directory` and a bridge that is `guarded` or not: a process whose inbox writes
 * the message's tag alone, as an earlier release's did, hands the bridge Z/1's Send, which the
 * bridge queues unwritten, and dies before its answer, its connection closed. Dispatch accepted
 * Z/1, and its thread of Z holds the attempts `threads` names. Answers the restarted pane, its
 * inbox and router made for `inboxRows`, with the bridge still holding that queued line.
 */
async function behindQueuedLine(input: {
  readonly guarded: boolean
  readonly inboxRows: InboxRows
  readonly threads: readonly number[]
}) {
  const directory = scratch()
  const transcript = transcriptOf(directory)
  await mkdir(dirname(transcript), { recursive: true })
  // Claude Code's session has its transcript before any Send: the queued line writes no row of
  // its own until the bridge releases it, so the restarted process reads an empty transcript.
  await writeFile(transcript, "")
  const fake = dispatchFake({ threads: [[Z, input.threads]] })
  const bridge = await bridgeStandIn(transcript, input.guarded)
  // The caller closes the bridge once it has the pane; a step that fails first closes it here.
  try {
    bridge.answer = (line) => (line.message === Z ? "queue" : "write")
    const earlier = await paneProcess({ directory, fake, bridge, inboxRows: "message" })
    let sent: Promise<unknown> | undefined
    try {
      sent = earlier.channel.enqueue(personSend(Z, 1), openDelivery)
      await waitFor(async () => bridge.lines.length === 1, "the earlier process's line of Z/1")
    } finally {
      await earlier.close()
      await sent?.catch(() => undefined)
    }
    bridge.answer = () => "write"
    const pane = await paneProcess({ directory, fake, bridge, inboxRows: input.inboxRows })
    return { pane, bridge, fake, transcript }
  } catch (error) {
    bridge.close()
    throw error
  }
}

// An earlier release's process handed the bridge Z/1's Send under the message's tag and died,
// and the bridge still holds that line queued, unwritten. The restarted process hands Z/1 over
// under its own row id. A guarded bridge holds that line back, since the queued line of the
// message's tag may be the same Send: the message reaches the transcript once. The hold proves
// no write, even where Dispatch's thread holds Z/1 alone, so Z/1 is not counted written and no
// write receipt is posted; its frames hand nothing over again, no Stop withdraws or names it,
// and recovery answers it with an error whose reason, transcript_unread, says its arrival cannot
// be told, after which the session's real reply is still stored as Z/1's reply.
test("on a guarded bridge a Send behind an earlier release's queued line of its message is held back unwritten: it counts no write even where the thread holds that one attempt, no Stop withdraws it, recovery answers it with an error, and the message is written once", async () => {
  const { pane, bridge, fake, transcript } = await behindQueuedLine({
    guarded: true,
    inboxRows: "attempt",
    threads: [1],
  })
  try {
    const { state, router } = pane.routing()
    const handed = bridge.lines.length
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toThrow()
    expect(bridge.lines.slice(handed).map((line) => line.legacy_uuid)).toEqual([inboxUserUUID(Z)])
    expect(state.nativeWritten(Z1)).toBe(false)
    expect(state.nativeUnknown(Z1)).toBe(true)
    expect(await pane.channel.markWaitingPersonMessages().finish([])).toEqual([])
    expect(state.withdrawal(Z1)).toBeUndefined()
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toThrow()
    expect(bridge.lines).toHaveLength(handed + 1)
    await router.recover()
    expect(fake.writes()).toEqual([])
    expect(fake.replies).toEqual([
      {
        key: Z1,
        error: NATIVE_WRITE_UNKNOWN_REPLY,
        reason: "transcript_unread",
        followUp: false,
      },
    ])
    bridge.release()
    expect(rowIds(transcript)).toEqual([inboxUserUUID(Z)])
  } finally {
    await pane.close()
    bridge.close()
  }
})

// The same earlier release's line, written once the restarted process had read the transcript,
// so its row is there when the restarted process hands Z/1 over under its own row id: Claude Code
// took the message, so a guarded bridge takes Z/1's line on that row and writes nothing. The
// message reaches the transcript once, Z's take is recorded, and recovery posts no error reply.
test("on a guarded bridge a Send behind an earlier release's line of its message written after the restore's read is taken on that line's row: the message is written once", async () => {
  const { pane, bridge, fake, transcript } = await behindQueuedLine({
    guarded: true,
    inboxRows: "attempt",
    threads: [1],
  })
  try {
    const { router } = pane.routing()
    bridge.release()
    const handed = bridge.lines.length
    expect(await pane.channel.enqueue(personSend(Z, 1), openDelivery)).toBe(true)
    expect(bridge.lines.slice(handed).map((line) => line.legacy_uuid)).toEqual([inboxUserUUID(Z)])
    await router.recover()
    expect(fake.replies).toEqual([])
    expect(pane.takes).toEqual([{ sessionId: SESSION, messageId: Z }])
    expect(rowIds(transcript)).toEqual([inboxUserUUID(Z)])
  } finally {
    await pane.close()
    bridge.close()
  }
})

// A machine crash right after a Send's written receipt, on a disk that comes back (a tmux
// session's, a kept volume's, a person's machine), leaves Claude Code's transcript holding the
// Send's row: the server fsynced the row, and the new transcript's directory, before it posted
// the receipt.
test("a machine crash right after a Send's written receipt, on a disk that comes back, leaves the Send's row in Claude Code's transcript", async () => {
  const disk = crashableDisk()
  const fake = dispatchFake()
  let transcript: string | undefined
  const crashes: (string | undefined)[] = []
  fake.posting = () => {
    crashes.push(transcript === undefined ? undefined : disk.afterCrash(transcript))
  }
  const pane = await restoredPane({
    restored: { handled: [], receipt_states: [] },
    rows: [],
    fake,
    inboxRows: "attempt",
    bridge: (path) => bridgeStandIn(path, true),
    rowSync: (path) => {
      transcript = path
      return claudeTranscriptRowSync(async () => path, disk.files)
    },
  })
  try {
    const { state } = pane.routing()
    expect(await pane.channel.enqueue(personSend(Z, 1), openDelivery)).toBe(true)
    await waitFor(async () => state.receiptConfirmed(Z1), "Z/1's write receipt")
    expect(fake.writes()).toEqual([`written ${Z1}`])
    // The crash image at the receipt's post: undefined where the crash leaves no transcript.
    expect(crashes.map((image) => (image === undefined ? undefined : rowIdsIn(image)))).toEqual([
      [inboxAttemptUUID({ messageId: Z, attempt: 1 })],
    ])
  } finally {
    await pane.close()
  }
})

// An fsync of the Send's row that fails holds its written receipt for good, since a retried fsync
// can succeed though the row's pages were dropped: the Send's write cannot be told, and recovery
// answers it with the error that says so, coded `transcript_unread`, so Dispatch keeps the
// attempt held rather than failed.
test("a Send whose row's fsync fails gets no written receipt and no second handoff, and recovery answers it once with the error that its write cannot be told, coded transcript_unread", async () => {
  const fake = dispatchFake()
  const pane = await restoredPane({
    restored: { handled: [], receipt_states: [] },
    rows: [],
    fake,
    inboxRows: "attempt",
    bridge: (path) => bridgeStandIn(path, true),
    rowSync: (path) =>
      claudeTranscriptRowSync(async () => path, failingFsyncs(Number.POSITIVE_INFINITY)),
  })
  try {
    const { state, router } = pane.routing()
    const bridge = pane.bridge
    if (bridge === undefined) throw new Error("the pane has no bridge")
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toBeInstanceOf(
      NativeRowUnsyncedError,
    )
    expect(state.nativeWritten(Z1)).toBe(false)
    expect(state.writeUnknown(Z1)).toBe(true)
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toThrow()
    expect(bridge.lines).toHaveLength(1)
    expect(await pane.channel.markWaitingPersonMessages().finish([])).toEqual([])
    await router.recover()
    const replied = [
      {
        key: Z1,
        error: NATIVE_WRITE_UNKNOWN_REPLY,
        reason: "transcript_unread" as const,
        followUp: false,
      },
    ]
    expect(fake.replies).toEqual(replied)
    await router.recover()
    expect(fake.replies).toEqual(replied)
    expect(fake.writes()).toEqual([])
  } finally {
    await pane.close()
  }
})

// The turn file saves a failed fsync's mark of a Send only while its attempt is reserved, so the
// cannot-tell reply that ends the reservation leaves no fact of the Send's write on disk. Once the
// bounded history has dropped the attempt too, a restarted server's frame of it reserves the
// attempt afresh, knowing nothing of its write; Dispatch answers that accept with the attempt as
// the reply left it, answered, so the Send is handed over no second time and nothing more posts.
test("a frame of a Send whose cannot-tell reply ended its reservation, after a restart whose turn file has dropped the attempt, hands nothing over: Dispatch answers its accept answered", async () => {
  const fake = dispatchFake()
  const directory = scratch()
  const transcript = transcriptOf(directory)
  await mkdir(dirname(transcript), { recursive: true })
  await writeFile(transcript, "")
  const bridge = await bridgeStandIn(transcript, true)
  const first = await paneProcess({
    directory,
    fake,
    inboxRows: "attempt",
    bridge,
    rowSync: (path) =>
      claudeTranscriptRowSync(async () => path, failingFsyncs(Number.POSITIVE_INFINITY)),
  })
  try {
    await expect(first.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toBeInstanceOf(
      NativeRowUnsyncedError,
    )
    await first.routing().router.recover()
    expect(first.routing().state.receiptConfirmed(Z1)).toBe(true)
  } finally {
    await first.close()
  }
  const file = userTurnStateFile(directory, SESSION)
  const saved = await readUserTurnState(file)
  expect(saved.sync_failed).toBeUndefined()
  await writeFile(
    file,
    JSON.stringify({
      ...saved,
      handled: saved.handled.filter((key) => key !== Z1),
      handled_before_receipts: saved.handled_before_receipts?.filter((key) => key !== Z1),
      receipt_states: saved.receipt_states?.filter(([key]) => key !== Z1),
      attempts: saved.attempts?.filter(({ key }) => key !== Z1),
    }),
  )
  const second = await paneProcess({
    directory,
    fake,
    inboxRows: "attempt",
    bridge,
    rowSync: (path) => claudeTranscriptRowSync(async () => path, failingFsyncs(0)),
  })
  try {
    expect(second.routing().state.handled(Z1)).toBe(false)
    expect(await second.channel.enqueue(personSend(Z, 1), openDelivery)).toBe(true)
    expect(fake.requests.filter((request) => request.startsWith("accept"))).toEqual([
      `accept ${Z1}`,
      `accept ${Z1}`,
    ])
    expect(bridge.lines).toHaveLength(1)
    expect(fake.replies).toHaveLength(1)
    expect(fake.writes()).toEqual([])
    expect(second.routing().state.receiptConfirmed(Z1)).toBe(true)
  } finally {
    await second.close()
    bridge.close()
  }
})

// One failed fsync holds only the Sends whose rows the transcript held when it failed: a later
// Send's row comes after it in the append-only file, so its own fsync is made, and its written
// receipt posts, while the Send the failure held gets recovery's error reply and never a receipt.
test("after one failed fsync, a later Send gets its written receipt, and the Send the failure held still never does", async () => {
  const fake = dispatchFake()
  const pane = await restoredPane({
    restored: { handled: [], receipt_states: [] },
    rows: [],
    fake,
    inboxRows: "attempt",
    bridge: (path) => bridgeStandIn(path, true),
    rowSync: (path) => claudeTranscriptRowSync(async () => path, failingFsyncs(1)),
  })
  try {
    const { state, router } = pane.routing()
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toBeInstanceOf(
      NativeRowUnsyncedError,
    )
    expect(await pane.channel.enqueue(personSend(Y, 1), openDelivery)).toBe(true)
    await waitFor(async () => state.receiptConfirmed(Y1), "Y/1's write receipt")
    expect(state.writeUnknown(Z1)).toBe(true)
    await router.recover()
    expect(fake.writes()).toEqual([`written ${Y1}`])
    expect(fake.replies).toEqual([
      {
        key: Z1,
        error: NATIVE_WRITE_UNKNOWN_REPLY,
        reason: "transcript_unread",
        followUp: false,
      },
    ])
    await router.recover()
    expect(fake.writes()).toEqual([`written ${Y1}`])
  } finally {
    await pane.close()
  }
})

// The hold also covers a Send no sync had asked for when the fsync failed: here a restored Send,
// whose row the transcript held from the start and whose recovery waits on Dispatch until after a
// later Send's fsync succeeded. Its row lies in the pages the failure may have dropped, so it
// gets no write receipt and recovery's cannot-tell reply coded `transcript_unread`: the later
// success is no proof of the earlier pages.
test("a restored Send whose row the transcript held at a failed fsync, confirmed by recovery only after a later Send's fsync succeeded, gets no written receipt and the coded cannot-tell reply", async () => {
  const fake = dispatchFake({ accepted: [[X, 1]] })
  const gate = Promise.withResolvers<void>()
  fake.gate = gate.promise
  const pane = await restoredPane({
    restored: {
      handled: [X1],
      receipt_states: [[X1, "reserved"]],
      attempts: [{ key: X1, state: "handed" }],
    },
    rows: [inboxAttemptUUID({ messageId: X, attempt: 1 })],
    fake,
    inboxRows: "attempt",
    bridge: (path) => bridgeStandIn(path, true),
    rowSync: (path) => claudeTranscriptRowSync(async () => path, failingFsyncs(1)),
  })
  try {
    const { state, router } = pane.routing()
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toBeInstanceOf(
      NativeRowUnsyncedError,
    )
    expect(await pane.channel.enqueue(personSend(Y, 1), openDelivery)).toBe(true)
    await waitFor(async () => state.receiptConfirmed(Y1), "Y/1's write receipt")
    gate.resolve()
    await router.recover()
    await router.recover()
    expect(fake.writes()).toEqual([`written ${Y1}`])
    expect(fake.replies.toSorted((a, b) => a.key.localeCompare(b.key))).toEqual(
      [X1, Z1].map((key) => ({
        key,
        error: NATIVE_WRITE_UNKNOWN_REPLY,
        reason: "transcript_unread",
        followUp: false,
      })),
    )
  } finally {
    await pane.close()
  }
})

// A failed fsync of the transcript's directory holds every Send of that file, a later one too,
// though the file's own fsync then succeeds and so would a retried directory fsync: each row
// needs the one directory entry, and a retried directory fsync can succeed without writing an
// entry it dropped. Each held Send gets the cannot-tell reply coded `transcript_unread`.
test("after a failed directory fsync, a later Send of the same transcript is held too: no written receipt, and its cannot-tell reply is coded transcript_unread", async () => {
  const fake = dispatchFake()
  const pane = await restoredPane({
    restored: { handled: [], receipt_states: [] },
    rows: [],
    fake,
    inboxRows: "attempt",
    bridge: (path) => bridgeStandIn(path, true),
    rowSync: (path) => claudeTranscriptRowSync(async () => path, failingFsyncs(1, true)),
  })
  try {
    const { state, router } = pane.routing()
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toBeInstanceOf(
      NativeRowUnsyncedError,
    )
    await expect(pane.channel.enqueue(personSend(Y, 1), openDelivery)).rejects.toBeInstanceOf(
      NativeRowUnsyncedError,
    )
    expect(state.writeUnknown(Y1)).toBe(true)
    await router.recover()
    expect(fake.writes()).toEqual([])
    expect(fake.replies.toSorted((a, b) => a.key.localeCompare(b.key))).toEqual(
      [Z1, Y1].map((key) => ({
        key,
        error: NATIVE_WRITE_UNKNOWN_REPLY,
        reason: "transcript_unread",
        followUp: false,
      })),
    )
  } finally {
    await pane.close()
  }
})

// A bridge answers `superseded` for a line of the message's tag that came after a line of an
// attempt's own id. A server that gets it on any bridge treats it as a guarded bridge's hold: it
// wrote nothing and proves no write, so the Send is unknown, its next frame hands nothing over,
// and recovery answers it with the cannot-tell reply, whose reason, as every cannot-tell's,
// names the unread transcript.
test("a superseded answer to a Send's line holds the Send unknown on a bridge without the guard too: no write, no second handoff, and recovery's error reply", async () => {
  const fake = dispatchFake({ threads: [[Z, [1]]] })
  const pane = await restoredPane({
    restored: { handled: [], receipt_states: [] },
    rows: [],
    fake,
    inboxRows: "message",
    bridge: (transcript) => bridgeStandIn(transcript, false),
  })
  try {
    const { state, router } = pane.routing()
    const bridge = pane.bridge
    if (bridge === undefined) throw new Error("the pane has no bridge")
    bridge.answer = () => "supersede"
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toThrow()
    expect(state.nativeUnknown(Z1)).toBe(true)
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toThrow()
    expect(bridge.lines).toHaveLength(1)
    await router.recover()
    expect(fake.replies).toEqual([
      { key: Z1, error: NATIVE_WRITE_UNKNOWN_REPLY, reason: "transcript_unread", followUp: false },
    ])
    expect(fake.writes()).toEqual([])
  } finally {
    await pane.close()
  }
})

// On a `transcript_unread` answer, the write rejects with `InboxLegacyConflictError`: the plugin
// keeps the Send unknown, hands nothing over on its next frame, and gives it no Stop entry.
// Recovery answers it with an error that carries reason `transcript_unread`, which Dispatch
// acknowledges and answers answered, and confirms no write: a redelivery and a later pass hand
// nothing over and post nothing more. See `InboxLegacyConflictError` in `src/legion-inbox.ts` for
// the bridge's contract.
test("a transcript_unread answer to a Send's line holds the Send unknown: no second handoff, no Stop entry, and recovery's one error reply with its reason", async () => {
  const fake = dispatchFake({ threads: [[Z, [1]]] })
  const pane = await restoredPane({
    restored: { handled: [], receipt_states: [] },
    rows: [],
    fake,
    inboxRows: "attempt",
    bridge: (transcript) => bridgeStandIn(transcript, true),
  })
  try {
    const { state, router } = pane.routing()
    const bridge = pane.bridge
    if (bridge === undefined) throw new Error("the pane has no bridge")
    bridge.answer = () => "unread"
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toBeInstanceOf(
      InboxLegacyConflictError,
    )
    expect(state.nativeWritten(Z1)).toBe(false)
    expect(state.nativeUnknown(Z1)).toBe(true)
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toThrow()
    expect(bridge.lines).toHaveLength(1)
    expect(await pane.channel.markWaitingPersonMessages().finish([])).toEqual([])
    expect(state.withdrawal(Z1)).toBeUndefined()
    await router.recover()
    const replied = [
      {
        key: Z1,
        error: NATIVE_WRITE_UNKNOWN_REPLY,
        reason: "transcript_unread" as const,
        followUp: false,
      },
    ]
    expect(fake.replies).toEqual(replied)
    expect(pane.warnings).toEqual([])
    await pane.channel.enqueue(personSend(Z, 1), openDelivery)
    await router.recover()
    expect(bridge.lines).toHaveLength(1)
    expect(fake.replies).toEqual(replied)
    expect(fake.writes()).toEqual([])
  } finally {
    await pane.close()
  }
})

// A guarded bridge answers `legacy_unknown` for an attempt's line where it wrote a line of the
// message's tag and no read found that line's row: which attempt was written cannot be told, so
// recovery's error reply carries reason `transcript_unread` as it does for that answer.
test("a legacy_unknown answer to a Send's line gets recovery's error reply with reason transcript_unread", async () => {
  const fake = dispatchFake({ threads: [[Z, [1]]] })
  const pane = await restoredPane({
    restored: { handled: [], receipt_states: [] },
    rows: [],
    fake,
    inboxRows: "attempt",
    bridge: async (transcript) => {
      const bridge = await bridgeStandIn(transcript, true)
      bridge.answer = (line) => (line.legacy_uuid === inboxUserUUID(Z) ? "legacyUnknown" : "write")
      return bridge
    },
  })
  try {
    const { state, router } = pane.routing()
    const error = await pane.channel.enqueue(personSend(Z, 1), openDelivery).catch((e) => e)
    expect(error).toBeInstanceOf(InboxLegacyConflictError)
    expect((error as InboxLegacyConflictError).code).toBe("legacy_unknown")
    expect(state.nativeUnknown(Z1)).toBe(true)
    await router.recover()
    expect(fake.replies).toEqual([
      {
        key: Z1,
        error: NATIVE_WRITE_UNKNOWN_REPLY,
        reason: "transcript_unread" as const,
        followUp: false,
      },
    ])
    expect(fake.writes()).toEqual([])
  } finally {
    await pane.close()
  }
})

// The upgrade's sequence across both layers: an earlier release's line of Z was taken, its row in
// the transcript under the message's tag, before the pane was relaunched, and the plugin offers
// Z/1 again. The guarded bridge takes the line on that row and writes nothing, so the transcript,
// which is what the model reads, holds Z's row once, and the Send is taken with no error reply.
test("a Send whose earlier release's row the transcript holds is taken on that row by the guarded bridge: the model reads the Send once", async () => {
  const fake = dispatchFake({ threads: [[Z, [1]]] })
  const pane = await restoredPane({
    restored: { handled: [], receipt_states: [] },
    rows: [inboxUserUUID(Z)],
    fake,
    inboxRows: "attempt",
    bridge: (transcript) => bridgeStandIn(transcript, true),
  })
  try {
    expect(await pane.channel.enqueue(personSend(Z, 1), openDelivery)).toBe(true)
    expect(pane.bridge?.lines.map((line) => line.legacy_uuid)).toEqual([inboxUserUUID(Z)])
    expect(rowIds(pane.transcript)).toEqual([inboxUserUUID(Z)])
    expect(fake.replies).toEqual([])
    expect(pane.takes).toEqual([{ sessionId: SESSION, messageId: Z }])
  } finally {
    await pane.close()
  }
})

/** Runs a Send the bridge answers `transcript_unread`, whose recovery posts the cannot-tell reply
 *  with its reason to a Dispatch that answers it `answer`; answers the pane, after that reply. */
async function cannotTellAnswered(answer: (result: DeliveryReplyArgs) => DeliveryReplyAnswer) {
  const fake = dispatchFake({ threads: [[Z, [1]]] })
  fake.replyAnswer = answer
  const pane = await restoredPane({
    restored: { handled: [], receipt_states: [] },
    rows: [],
    fake,
    inboxRows: "attempt",
    bridge: (transcript) => bridgeStandIn(transcript, true),
  })
  try {
    const { router } = pane.routing()
    const bridge = pane.bridge
    if (bridge === undefined) throw new Error("the pane has no bridge")
    bridge.answer = () => "unread"
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toThrow()
    await router.recover()
    expect(fake.replies).toEqual([
      {
        key: Z1,
        error: NATIVE_WRITE_UNKNOWN_REPLY,
        reason: "transcript_unread" as const,
        followUp: false,
      },
    ])
    return pane
  } catch (error) {
    await pane.close()
    throw error
  }
}

// A Dispatch older than reply reasons ignores the reason and settles the attempt failed with the
// reply's error: its answer, that attempt, carries no `reply_reason`, the session saves the
// reply's record as it always has, and stderr says the reason was not acknowledged.
test("an answer that does not acknowledge the reply's reason is taken as today's failed settlement and logged", async () => {
  const pane = await cannotTellAnswered((result) => ({
    state: "failed",
    error: result.error ?? null,
    reply_id: null,
  }))
  try {
    expect(pane.warnings).toEqual([replyReasonUnacknowledged(Z1, "transcript_unread")])
    expect(pane.routing().state.receiptConfirmed(Z1)).toBe(true)
  } finally {
    await pane.close()
  }
})

// A reply that reaches an attempt Dispatch already holds settled stores nothing, its reason among
// it, and Dispatch answers the attempt as it stands, or the reply message that settled it: no
// `reply_reason`, whatever Dispatch's release. That is no older Dispatch, so nothing is logged,
// and the reply's record is saved as for any other answer.
for (const [settled, answer] of [
  ["by the session's reply", {}],
  ["by a reply, as the attempt", { state: "sent", error: null, reply_id: "reply-1" }],
  [
    "by a Stop's withdrawal",
    { state: "accepted", error: null, withdrawn_at: "2026-12-15T00:00:00Z" },
  ],
  ["failed by an earlier error", { state: "failed", error: "the host could not deliver it" }],
] as const) {
  test(`an answer of an attempt Dispatch held settled before the reason-coded reply (${settled}) is not logged as an older Dispatch's`, async () => {
    const pane = await cannotTellAnswered(() => answer)
    try {
      expect(pane.warnings).toEqual([])
      expect(pane.routing().state.receiptConfirmed(Z1)).toBe(true)
    } finally {
      await pane.close()
    }
  })
}

// The bridge holds Z/1's answer while a row of Z/2's card arrives, saying exactly the words Z/1
// was handed as. Only the bridge row id, not those words, proves which attempt was written.
test("a pending guarded Send ignores another attempt's same-text native row until its own row arrives", async () => {
  const fake = dispatchFake({ threads: [[Z, [1, 2]]] })
  const pane = await restoredPane({
    restored: { handled: [], receipt_states: [] },
    rows: [],
    fake,
    inboxRows: "attempt",
    bridge: (transcript) => bridgeStandIn(transcript, true),
  })
  let sent: Promise<unknown> | undefined
  try {
    const bridge = pane.bridge
    if (bridge === undefined) throw new Error("the pane has no bridge")
    bridge.answer = (line) => (line.message === Z ? "queue" : "write")
    sent = pane.channel.enqueue(personSend(Z, 1), openDelivery)
    await waitFor(async () => bridge.lines.length === 1, "Z/1's held inbox answer")
    const own = bridge.lines[0]
    if (own === undefined) throw new Error("the bridge has no Send line")
    // The real notifier supplies Z/2's row id.
    await bridge.notifier("attempt").notification({
      content: `stored ${Z}`,
      eventId: "retry-card",
      nativeAttempt: { messageId: Z, attempt: 2 },
    })
    const other = bridge.lines[1]
    if (other === undefined) throw new Error("the bridge has no retry card")
    expect(other.uuid).not.toBe(own.uuid)
    const { state, router } = pane.routing()
    router.observe(liveRow(other.uuid, `stored ${Z}`))
    await state.idle()
    await settled()
    expect(state.nativeWritten(Z1)).toBe(false)
    expect(state.receiptConfirmed(Z1)).toBe(false)
    expect(router.holdsAttempt(Z1)).toBe(true)
    expect(fake.writes()).toEqual([])

    router.observe(liveRow(own.uuid, `stored ${Z}`))
    await waitFor(async () => state.receiptConfirmed(Z1), "Z/1's own row receipt")
    expect(pane.messageOf(own.uuid)).toBe(Z)
    expect(fake.writes()).toEqual([`written ${Z1}`])
    bridge.release()
    expect(await sent).toBe(true)
    expect(fake.writes()).toEqual([`written ${Z1}`])
  } finally {
    pane.bridge?.release()
    await sent?.catch(() => undefined)
    await pane.close()
  }
})

// The bridge holds Z/1's answer while a row of another message arrives: Y/1's own row, which the
// restarted process holds a reservation of, saying exactly the words Z/1 was handed as. Those
// words do not make it Z's: the live view shows it as Y's, Z/1 is not written and keeps waiting,
// and only Z/1's own row tags it as Z and proves its write. The ids are fixed vectors of the
// encoding (`inboxAttemptUUID`).
test("a pending guarded Send ignores another message's same-text row, which the live view shows as that message's, until its own row arrives", async () => {
  const y1 = "88888888-8888-4888-8888-888888888889"
  const fake = dispatchFake({ accepted: [[Y, 1]] })
  const pane = await restoredPane({
    restored: { handled: [Y1], receipt_states: [[Y1, "reserved"]] },
    rows: [],
    fake,
    inboxRows: "attempt",
    bridge: (transcript) => bridgeStandIn(transcript, true),
  })
  let sent: Promise<unknown> | undefined
  try {
    const bridge = pane.bridge
    if (bridge === undefined) throw new Error("the pane has no bridge")
    bridge.answer = (line) => (line.message === Z ? "queue" : "write")
    sent = pane.channel.enqueue(personSend(Z, 1), openDelivery)
    await waitFor(async () => bridge.lines.length === 1, "Z/1's held inbox answer")
    const own = bridge.lines[0]
    if (own === undefined) throw new Error("the bridge has no Send line")
    const { state, router } = pane.routing()
    router.observe(liveRow(y1, `stored ${Z}`))
    await state.idle()
    await settled()
    expect(pane.messageOf(y1)).toBe(Y)
    expect(state.nativeWritten(Z1)).toBe(false)
    expect(state.receiptConfirmed(Z1)).toBe(false)
    expect(router.holdsAttempt(Z1)).toBe(true)
    expect(fake.requests).not.toContain(`written ${Z1}`)

    router.observe(liveRow(own.uuid, `stored ${Z}`))
    await waitFor(async () => state.receiptConfirmed(Z1), "Z/1's own row receipt")
    expect(pane.messageOf(own.uuid)).toBe(Z)
    expect(pane.messageOf(y1)).toBe(Y)
    expect(router.holdsAttempt(Z1)).toBe(false)
    expect(fake.requests.filter((request) => request === `written ${Z1}`)).toHaveLength(1)
    bridge.release()
    expect(await sent).toBe(true)
  } finally {
    pane.bridge?.release()
    await sent?.catch(() => undefined)
    await pane.close()
  }
})

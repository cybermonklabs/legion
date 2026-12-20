/**
 * Which attempt of a person's Send a row of Claude Code's transcript proves written, after a
 * restart of a Legion pane's server. The bridge writes each inbox line as a user row under the id
 * the line carries, and a row of one attempt must prove the write of that attempt alone: a retry's
 * card must not make an earlier Send of the message written, nor make the bridge answer a later
 * handoff of that Send as taken. A row an earlier release wrote carries the message's id alone, so
 * it proves the write of no attempt unless Dispatch's thread of the message holds one attempt.
 */
import { afterEach, expect, test } from "bun:test"
import { once } from "node:events"
import { appendFileSync, existsSync, readFileSync } from "node:fs"
import { mkdir, open, readFile, stat, writeFile } from "node:fs/promises"
import { createServer, type Socket } from "node:net"
import { dirname, join } from "node:path"
import type { DeliveryReplyAnswer, DeliveryReplyArgs } from "@legion/envoy-client/delivery"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { actOnAttempt, resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import {
  claudeTranscriptRowSync,
  type NativeRowSync,
  type RowSyncFiles,
  readClaudeNativeUserRows,
} from "../src/claude-transcript"
import {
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
  readUserTurnState,
  type UserTurnState,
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
 * `release`, or answers it `superseded`, `transcript_unread` as a bridge does that cannot tell
 * whether Claude Code wrote the line, since its reads of the transcript failed (the stand-in
 * writes no row then), or `legacy_unknown` as a guarded bridge does whose earlier line of the
 * message's tag no read found a row of. A `guarded` bridge (`INBOX_ATTEMPT_ROWS_VARIABLE`) also
 * answers taken, unwritten, a line whose `legacy_uuid` a row of the transcript carries
 * (`takeByLegacyRow`), and holds back, unwritten and answered `legacy_unknown`, one whose
 * `legacy_uuid` a queued line carries.
 */
async function bridgeStandIn(transcript: string, guarded: boolean) {
  const socketPath = join(scratch(), "inbox.sock")
  const lines: BridgeLine[] = []
  const queued: { readonly line: BridgeLine; readonly socket: Socket }[] = []
  const open = new Set<Socket>()
  const answerLine = (socket: Socket, id: string, answer: object): void => {
    if (!socket.destroyed) socket.write(`${JSON.stringify({ id, ...answer })}\n`)
  }
  const bridge = {
    lines,
    answer: (_line: BridgeLine): StandInAnswer => "write",
    notifier: (inboxRows: InboxRows) =>
      createInboxNotifier(socketPath, inboxRows === "attempt" ? socketPath : undefined),
    /** Writes each queued line, oldest first, and answers it taken where its socket is open. */
    release() {
      for (const { line, socket } of queued.splice(0)) {
        appendFileSync(transcript, bridgeRow(line.uuid))
        answerLine(socket, line.id, { ok: true })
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
        appendFileSync(transcript, bridgeRow(line.uuid))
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
 * `RECOVER_NO_ACCEPTANCE`. Its thread of a message holds the attempts `threads` names, and a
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
    /** The write receipts among `requests`, from its index `from` on. */
    writes(from = 0): string[] {
      return fake.requests.slice(from).filter((request) => request.startsWith("written"))
    },
    client(): DispatchClient {
      const stored = (id: string, attempt: number) => ({
        message_id: id,
        body: `stored ${id}`,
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
        confirmMessageDeliveryWritten: async (id: string, attempt: number) => {
          fake.posting()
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
 * (`nativeRowSync`), for the transcript it is given.
 */
async function paneProcess(input: {
  readonly directory: string
  readonly fake: DispatchFake
  readonly inboxRows: InboxRows
  readonly bridge?: Bridge
  readonly rowSync?: (transcript: string) => NativeRowSync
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
  let routing: { readonly state: UserTurnState; readonly router: UserTurnRouter } | undefined
  const session = await startChannelSession(
    sessionOptions(identity, input.directory, {
      nativeUserRows: () => readClaudeNativeUserRows(config, SESSION),
      ...(rowSync === undefined
        ? {}
        : { nativeRowSync: () => rowSync(transcriptOf(input.directory)) }),
      router: (state) => {
        const router = createUserTurnRouter({
          taken: async (take) => {
            takes.push(take)
          },
          state,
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
          dispatch: async () => input.fake.client(),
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
    notifier: { notification },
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

// One history of message Z, as an earlier release left it: Z/1 reserved, Z/2 handled and retired
// as a card, whose row carries the message's id alone. Dispatch's thread holds both attempts, so
// that row can be the card's: Z/1 is not counted written, and a frame of it hands nothing to
// Claude Code and shows no card. Once Dispatch answers Z/1 accepted and unsettled, it gets one
// error reply, with the words that say its write cannot be told, and no write receipt.
test("an earlier release's row beside a lone reserved Send and a retired retry card does not count the Send written: no handoff, no write receipt, and an error reply that its write cannot be told", async () => {
  const fake = dispatchFake({ accepted: [[Z, 1]], threads: [[Z, [1, 2]]] })
  const gate = Promise.withResolvers<void>()
  fake.gate = gate.promise
  const pane = await restoredPane({
    restored: { handled: [Z1, Z2], receipt_states: [[Z1, "reserved"]] },
    rows: [inboxUserUUID(Z)],
    fake,
    inboxRows: "attempt",
  })
  try {
    const { state, router } = pane.routing()
    expect(state.nativeWritten(Z1)).toBe(false)
    const sent = pane.channel.enqueue(personSend(Z, 1), openDelivery)
    await settled()
    gate.resolve()
    await expect(sent).rejects.toThrow()
    await router.recover()
    expect(pane.lines).toEqual([])
    expect(fake.writes()).toEqual([])
    expect(fake.replies).toEqual([{ key: Z1, error: NATIVE_WRITE_UNKNOWN_REPLY, followUp: false }])
    expect(state.receiptConfirmed(Z1)).toBe(true)
  } finally {
    gate.resolve()
    await pane.close()
  }
})

// The two histories of message Z, on a bridge without the guard, whose lines carry the message's
// id alone, as an earlier release's did. In history A the bridge wrote Z/1's Send, the process
// died before its answer, and the retry's card was deduplicated against that row; in history B
// the bridge refused Z/1's Send and wrote the card. Both leave the same turn file and the same
// transcript, so the restarted process cannot tell whether Z/1 ran. Z/1 does not count written,
// and no Stop withdraws it: a withdrawal would show a Send that ran in history A as not run, and
// Dispatch would then store nothing of its real reply. Recovery answers Z/1 with an error, hands
// nothing over and confirms no write; an error sets no reply, so in history A Dispatch still
// stores Z/1's real reply as its reply after it, moving Z/1 from failed to sent
// (packages/envoy/internal/dispatch/api/message_delivery.go). Z/2, the card, is withdrawn in
// neither.
test("rows under the message's id alone leave one turn file and transcript in history A, where Z/1 was written and its retry card deduplicated, and history B, where the inbox refused Z/1 and the card was written: a Stop withdraws neither attempt, and Z/1 gets recovery's error reply with no handoff", async () => {
  const saved: unknown[] = []
  for (const which of ["Send written before a death", "Send refused"] as const) {
    const directory = scratch()
    const transcript = transcriptOf(directory)
    await mkdir(dirname(transcript), { recursive: true })
    const fake = dispatchFake({ threads: [[Z, [1, 2]]] })
    const bridge = await bridgeStandIn(transcript, false)
    try {
      await history(directory, fake, bridge, which, "message")
      const file = await readUserTurnState(userTurnStateFile(directory, SESSION))
      saved.push({
        handled: file.handled,
        receipts: file.receipt_states,
        withdrawn: file.withdrawn,
        rows: rowIds(transcript),
      })
      bridge.answer = () => "write"
      const replied = fake.replies.length
      const requested = fake.requests.length
      const handed = bridge.lines.length
      const gate = Promise.withResolvers<void>()
      fake.gate = gate.promise
      const pane = await paneProcess({ directory, fake, bridge, inboxRows: "message" })
      try {
        const { state, router } = pane.routing()
        expect(state.nativeWritten(Z1)).toBe(false)
        expect(await pane.channel.markWaitingPersonMessages().finish([])).toEqual([])
        expect(state.withdrawal(Z1)).toBeUndefined()
        expect(state.withdrawal(Z2)).toBeUndefined()
        gate.resolve()
        await router.recover()
        expect(fake.replies.slice(replied)).toEqual([
          { key: Z1, error: NATIVE_WRITE_UNKNOWN_REPLY, followUp: false },
        ])
        expect(fake.writes(requested)).toEqual([])
        expect(await pane.channel.enqueue(personSend(Z, 1), openDelivery)).toBe(true)
        expect(bridge.lines.slice(handed)).toEqual([])
        expect(state.withdrawal(Z1)).toBeUndefined()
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

// Z/1's accept never committed and its reservation survived a death; the person's retry, Z/2, was
// accepted and written under the message's id alone, by an earlier release. That row is Z/2's:
// it does not make Z/1 written before any authorization, a frame of Z/1 neither reaches Claude
// Code nor shows a card, and Dispatch's refusal of Z/1, since Z/2 holds the acceptance, retires
// its reservation with no reply and no write receipt.
test("an earlier release's row of an accepted retry does not protect the earlier attempt whose accept never committed", async () => {
  const fake = dispatchFake({ accepted: [[Z, 2]], threads: [[Z, [1, 2]]] })
  const gate = Promise.withResolvers<void>()
  fake.gate = gate.promise
  const pane = await restoredPane({
    restored: {
      handled: [Z1, Z2],
      receipt_states: [
        [Z1, "reserved"],
        [Z2, "confirmed"],
      ],
    },
    rows: [inboxUserUUID(Z)],
    fake,
    inboxRows: "attempt",
  })
  try {
    const { state, router } = pane.routing()
    expect(state.nativeWritten(Z1)).toBe(false)
    const sent = pane.channel.enqueue(personSend(Z, 1), openDelivery)
    await settled()
    gate.resolve()
    await expect(sent).rejects.toThrow()
    await router.recover()
    expect(pane.lines).toEqual([])
    expect(state.receiptAttempts()).not.toContain(Z1)
    expect(fake.replies).toEqual([])
    expect(fake.writes()).toEqual([])
  } finally {
    gate.resolve()
    await pane.close()
  }
})

// Dispatch's thread of the message cannot be read, so an earlier release's row cannot be tied to
// the one reserved attempt: that attempt stays unknown, nothing hands it to Claude Code, and once
// Dispatch answers it accepted and unsettled, it gets an error reply that its write cannot be told.
test("an unavailable thread read leaves a lone attempt under an earlier release's row unknown: no write receipt, no handoff, and an error reply that its write cannot be told", async () => {
  const fake = dispatchFake({ accepted: [[Z, 1]] })
  const gate = Promise.withResolvers<void>()
  fake.gate = gate.promise
  const pane = await restoredPane({
    restored: { handled: [Z1], receipt_states: [[Z1, "reserved"]] },
    rows: [inboxUserUUID(Z)],
    fake,
    inboxRows: "attempt",
  })
  try {
    const { state, router } = pane.routing()
    expect(state.nativeWritten(Z1)).toBe(false)
    const sent = pane.channel.enqueue(personSend(Z, 1), openDelivery)
    await settled()
    gate.resolve()
    await expect(sent).rejects.toThrow()
    await router.recover()
    expect(fake.requests).toContain(`thread ${Z}`)
    expect(pane.lines).toEqual([])
    expect(fake.writes()).toEqual([])
    expect(fake.replies).toEqual([{ key: Z1, error: NATIVE_WRITE_UNKNOWN_REPLY, followUp: false }])
  } finally {
    gate.resolve()
    await pane.close()
  }
})

// The transcript holds no row under Z/1's own id, but an earlier release's row of the message
// whose thread holds two attempts. That miss is no word that Claude Code lacks Z/1: nothing is
// handed to the bridge, which would write Z/1 again under its new id, and no write is confirmed.
test("a miss on the attempt's own row id beside an ambiguous earlier release's row hands nothing to the bridge", async () => {
  const fake = dispatchFake({ accepted: [[Z, 1]], threads: [[Z, [1, 2]]] })
  const gate = Promise.withResolvers<void>()
  fake.gate = gate.promise
  const pane = await restoredPane({
    restored: { handled: [Z1], receipt_states: [[Z1, "reserved"]] },
    rows: [inboxUserUUID(Z)],
    fake,
    inboxRows: "attempt",
    bridge: (transcript) => bridgeStandIn(transcript, true),
  })
  try {
    const { state, router } = pane.routing()
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toThrow()
    gate.resolve()
    await router.recover()
    expect(state.nativeWritten(Z1)).toBe(false)
    expect(pane.bridge?.lines).toEqual([])
    expect(fake.writes()).toEqual([])
  } finally {
    gate.resolve()
    await pane.close()
  }
})

// Dispatch's thread holds Z/1 alone, so an earlier release's row of the message can be no other
// attempt's: it is Z/1's write, and Z's take is recorded once. Nothing is handed to the bridge
// under Z/1's new id, a frame of Z/1 hands nothing over, and recovery confirms the write once
// Dispatch authorizes Z/1.
test("an earlier release's row of a message whose thread holds one attempt is that attempt's write: no handoff under the new id, and its receipt is confirmed", async () => {
  const fake = dispatchFake({ accepted: [[Z, 1]], threads: [[Z, [1]]] })
  const pane = await restoredPane({
    restored: { handled: [Z1], receipt_states: [[Z1, "reserved"]] },
    rows: [inboxUserUUID(Z)],
    fake,
    inboxRows: "attempt",
    bridge: (transcript) => bridgeStandIn(transcript, true),
  })
  try {
    const { state, router } = pane.routing()
    await router.recover()
    expect(state.receiptConfirmed(Z1)).toBe(true)
    expect(fake.requests).toContain(`written ${Z1}`)
    expect(pane.takes).toEqual([{ sessionId: SESSION, messageId: Z }])
    expect(await pane.channel.enqueue(personSend(Z, 1), openDelivery)).toBe(true)
    expect(pane.bridge?.lines).toEqual([])
    expect(fake.replies).toEqual([])
    expect(pane.takes).toEqual([{ sessionId: SESSION, messageId: Z }])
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
    restored: { handled: [Z1], receipt_states: [[Z1, "reserved"]] },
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

// Dispatch's thread holds one attempt of the message, but not the restored one: that the message
// has a single attempt proves nothing of Z/2, so an earlier release's row of the message is not
// Z/2's write. Z/2 stays unknown, nothing is handed to the bridge, no write is confirmed, and Z/2
// gets recovery's error reply.
test("an earlier release's row of a message whose thread holds only another attempt proves no write of the restored attempt: no handoff, no write receipt, and an error reply", async () => {
  const fake = dispatchFake({ accepted: [[Z, 2]], threads: [[Z, [1]]] })
  const gate = Promise.withResolvers<void>()
  fake.gate = gate.promise
  const pane = await restoredPane({
    restored: { handled: [Z2], receipt_states: [[Z2, "reserved"]] },
    rows: [inboxUserUUID(Z)],
    fake,
    inboxRows: "attempt",
    bridge: (transcript) => bridgeStandIn(transcript, true),
  })
  try {
    const { state, router } = pane.routing()
    await expect(pane.channel.enqueue(personSend(Z, 2), openDelivery)).rejects.toThrow()
    gate.resolve()
    await router.recover()
    expect(state.nativeWritten(Z2)).toBe(false)
    expect(pane.bridge?.lines).toEqual([])
    expect(fake.writes()).toEqual([])
    expect(fake.replies).toEqual([{ key: Z2, error: NATIVE_WRITE_UNKNOWN_REPLY, followUp: false }])
    expect(pane.takes).toEqual([])
  } finally {
    gate.resolve()
    await pane.close()
  }
})

// Z/1 is reserved, Z/2 handled, and the transcript holds an earlier release's row of the message,
// whose thread holds both attempts. That row can be either attempt's, so Z/1 does not count
// written, and since Z/1 may have run, no Stop withdraws it or names it, with its attempt or with
// none, also where the bridge's answer names the message for a line it withdrew. The Stop still
// withdraws and names the restored Send of another message that no row names.
test("an earlier release's row of a message whose thread holds two attempts marks no attempt written, and a Stop neither withdraws nor names the reserved attempt, also where the bridge names the message", async () => {
  const fake = dispatchFake({ accepted: [[Z, 1]], threads: [[Z, [1, 2]]] })
  const gate = Promise.withResolvers<void>()
  fake.gate = gate.promise
  const pane = await restoredPane({
    restored: {
      handled: [Z1, Z2, Y1],
      receipt_states: [
        [Z1, "reserved"],
        [Y1, "reserved"],
      ],
    },
    rows: [inboxUserUUID(Z)],
    fake,
    inboxRows: "attempt",
  })
  try {
    const { state } = pane.routing()
    expect(state.nativeWritten(Z1)).toBe(false)
    expect(await pane.channel.markWaitingPersonMessages().finish([Z])).toEqual([
      { id: Y, attempt: 1 },
    ])
    expect(state.withdrawal(Z1)).toBeUndefined()
    expect(state.withdrawal(Z2)).toBeUndefined()
    expect(state.withdrawal(Y1)).toBe("")
    expect(pane.logs.filter((line) => line.includes(Z))).toHaveLength(1)
  } finally {
    gate.resolve()
    await pane.close()
  }
})

// A line an earlier release handed the bridge can still be written after the restart read the
// transcript. Its row arrives live, under the message's id alone, while Dispatch's thread holds two
// attempts: the reserved Send it may be stays unknown at once, so its frame hands nothing over,
// and no write receipt is posted for it.
test("an earlier release's row appended after the restore's read holds the restored Send before any handoff", async () => {
  const fake = dispatchFake({ accepted: [[Z, 1]], threads: [[Z, [1, 2]]] })
  const pane = await restoredPane({
    restored: { handled: [Z1], receipt_states: [[Z1, "reserved"]] },
    rows: [],
    fake,
    inboxRows: "attempt",
  })
  try {
    const { state, router } = pane.routing()
    await router.recover()
    expect(state.nativeUnknown(Z1)).toBe(false)
    router.observe(liveRow(inboxUserUUID(Z)))
    expect(state.nativeWritten(Z1)).toBe(false)
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toThrow()
    await router.recover()
    expect(pane.lines).toEqual([])
    expect(fake.writes()).toEqual([])
    expect(fake.replies).toEqual([{ key: Z1, error: NATIVE_WRITE_UNKNOWN_REPLY, followUp: false }])
  } finally {
    await pane.close()
  }
})

// The same late row arrives while a frame of the restored Send is already on its way to its
// handoff, its recovery waiting on Dispatch. The handoff reads the row's word under the attempt's
// owner before it writes: the Send is not handed to Claude Code, and the frame returns.
test("an earlier release's row appended while a frame of the restored Send waits on Dispatch stops its handoff", async () => {
  const fake = dispatchFake({ accepted: [[Z, 1]], threads: [[Z, [1, 2]]] })
  const pane = await restoredPane({
    restored: { handled: [Z1], receipt_states: [[Z1, "reserved"]] },
    rows: [],
    fake,
    inboxRows: "attempt",
  })
  const gate = Promise.withResolvers<void>()
  try {
    const { state, router } = pane.routing()
    await router.recover()
    fake.gate = gate.promise
    const waits = fake.waits
    const sent = pane.channel.enqueue(personSend(Z, 1), openDelivery)
    await waitFor(async () => fake.waits > waits, "the frame's wait on Dispatch")
    router.observe(liveRow(inboxUserUUID(Z)))
    expect(state.nativeWritten(Z1)).toBe(false)
    gate.resolve()
    await expect(sent).rejects.toThrow()
    expect(pane.lines).toEqual([])
  } finally {
    gate.resolve()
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

// The same hold, and then the earlier release's queued line is written and Claude Code appends its
// row, which the router hears. That row, unlike the hold, is message-scoped evidence of a write:
// with Dispatch's thread holding Z/1 alone it is Z/1's write, so Z's take is recorded once,
// recovery confirms the write once, and no error reply is posted.
test("on a guarded bridge a held-back Send whose earlier release's line is then written counts written once its row appears and Dispatch's thread holds that one attempt", async () => {
  const { pane, bridge, fake, transcript } = await behindQueuedLine({
    guarded: true,
    inboxRows: "attempt",
    threads: [1],
  })
  try {
    const { state, router } = pane.routing()
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toThrow()
    bridge.release()
    router.observe(liveRow(inboxUserUUID(Z)))
    expect(state.nativeWritten(Z1)).toBe(false)
    expect(pane.takes).toEqual([])
    await router.recover()
    await waitFor(async () => state.receiptConfirmed(Z1), "Z/1's write receipt")
    expect(fake.writes()).toEqual([`written ${Z1}`])
    expect(fake.replies).toEqual([])
    expect(pane.takes).toEqual([{ sessionId: SESSION, messageId: Z }])
    expect(rowIds(transcript)).toEqual([inboxUserUUID(Z)])
  } finally {
    await pane.close()
    bridge.close()
  }
})

// The same hold of a Send of this process that no record restored: an earlier release's line of
// its message, which no record of this pane names, still waits at a guarded bridge, so the bridge
// holds Z/1's line back and gives no answer that Claude Code took it. Once that earlier line is
// written and Claude Code appends its row under the message's tag, Dispatch's thread holding Z/1
// alone makes the row Z/1's write: Z's take is recorded once, under the session that accepted
// Z/1, and recovery confirms the write once.
test("on a guarded bridge a held-back Send of this process records its take once its message's row appears and Dispatch's thread holds that one attempt", async () => {
  const fake = dispatchFake({ threads: [[Z, [1]]] })
  const pane = await restoredPane({
    restored: { handled: [], receipt_states: [] },
    rows: [],
    fake,
    inboxRows: "attempt",
    bridge: (transcript) => bridgeStandIn(transcript, true),
  })
  let earlier: Promise<unknown> | undefined
  try {
    const { bridge } = pane
    if (bridge === undefined) throw new Error("the pane has no bridge")
    bridge.answer = () => "queue"
    earlier = bridge
      .notifier("message")
      .notification({ content: `an earlier line of ${Z}`, eventId: Z })
    await waitFor(async () => bridge.lines.length === 1, "the earlier release's line of Z")
    bridge.answer = () => "write"
    const { state, router } = pane.routing()
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toThrow()
    expect(state.writeUnknown(Z1)).toBe(true)
    expect(pane.takes).toEqual([])
    bridge.release()
    router.observe(liveRow(inboxUserUUID(Z)))
    expect(state.nativeWritten(Z1)).toBe(false)
    expect(pane.takes).toEqual([])
    await router.recover()
    await waitFor(async () => state.receiptConfirmed(Z1), "Z/1's write receipt")
    expect(fake.writes()).toEqual([`written ${Z1}`])
    expect(fake.replies).toEqual([])
    expect(pane.takes).toEqual([{ sessionId: SESSION, messageId: Z }])
  } finally {
    await pane.close()
    await earlier?.catch(() => undefined)
  }
})

// On a bridge without the guard the restarted process writes the message's tag alone too, which
// that bridge matches against the earlier release's queued line: the line waiting is refused, and
// once the queued line is written the next frame's line is answered taken against its row. The
// message reaches the transcript once, and with Dispatch's thread holding Z/1 alone that answer is
// Z/1's write, which is confirmed once.
test("on a bridge without the guard a Send behind an earlier release's queued line of its message is written once, and counts its write once Dispatch's thread holds that one attempt", async () => {
  const { pane, bridge, fake, transcript } = await behindQueuedLine({
    guarded: false,
    inboxRows: "message",
    threads: [1],
  })
  try {
    const { state } = pane.routing()
    await expect(pane.channel.enqueue(personSend(Z, 1), openDelivery)).rejects.toThrow()
    bridge.release()
    expect(await pane.channel.enqueue(personSend(Z, 1), openDelivery)).toBe(true)
    await waitFor(async () => state.receiptConfirmed(Z1), "Z/1's write receipt")
    expect(fake.writes()).toEqual([`written ${Z1}`])
    expect(rowIds(transcript)).toEqual([inboxUserUUID(Z)])
    expect(bridge.lines.map((line) => line.legacy_uuid)).toEqual([undefined, undefined, undefined])
  } finally {
    await pane.close()
    bridge.close()
  }
})

// On a bridge without the guard, a fresh Send's line carries its message's tag, and the bridge
// answers it taken against a row of that tag already in the transcript: here Z/1's, while the
// Send is Z/2. Dispatch's thread holds both attempts, so the answer is no write of Z/2: no write
// receipt is posted, no Stop withdraws or names Z/2, and recovery answers it with an error.
test("on a bridge without the guard a Send's taken answer, which another attempt's row of its message earns, counts no write of it: no write receipt, no Stop entry, and recovery's error reply", async () => {
  const fake = dispatchFake({ accepted: [[Z, 2]], threads: [[Z, [1, 2]]] })
  const pane = await restoredPane({
    restored: { handled: [Z1], receipt_states: [] },
    rows: [inboxUserUUID(Z)],
    fake,
    inboxRows: "message",
    bridge: (transcript) => bridgeStandIn(transcript, false),
  })
  try {
    const { state, router } = pane.routing()
    expect(await pane.channel.enqueue(personSend(Z, 2), openDelivery)).toBe(true)
    expect(fake.writes()).toEqual([])
    expect(pane.bridge?.lines.map(({ uuid }) => uuid)).toEqual([inboxUserUUID(Z)])
    expect(state.nativeWritten(Z2)).toBe(false)
    expect(state.nativeUnknown(Z2)).toBe(true)
    expect(await pane.channel.markWaitingPersonMessages().finish([])).toEqual([])
    expect(state.withdrawal(Z2)).toBeUndefined()
    await router.recover()
    expect(fake.replies).toEqual([{ key: Z2, error: NATIVE_WRITE_UNKNOWN_REPLY, followUp: false }])
    expect(fake.writes()).toEqual([])
  } finally {
    await pane.close()
  }
})

// On a bridge without the guard, a fresh Send that Dispatch's thread holds as the message's one
// attempt is the only Send its taken answer can be: that answer is its write, confirmed once. The
// answer recorded Z's take, so the thread's proof records no second one.
test("on a bridge without the guard a Send's taken answer counts its write once Dispatch's thread holds that one attempt", async () => {
  const fake = dispatchFake({ threads: [[Z, [1]]] })
  const pane = await restoredPane({
    restored: { handled: [], receipt_states: [] },
    rows: [],
    fake,
    inboxRows: "message",
    bridge: (transcript) => bridgeStandIn(transcript, false),
  })
  try {
    const { state } = pane.routing()
    expect(await pane.channel.enqueue(personSend(Z, 1), openDelivery)).toBe(true)
    await waitFor(async () => state.receiptConfirmed(Z1), "Z/1's write receipt")
    expect(fake.writes()).toEqual([`written ${Z1}`])
    expect(pane.takes).toEqual([{ sessionId: SESSION, messageId: Z }])
    expect(fake.replies).toEqual([])
  } finally {
    await pane.close()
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
    restored: { handled: [X1], receipt_states: [[X1, "reserved"]] },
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
// and recovery answers it with an error.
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
    expect(fake.replies).toEqual([{ key: Z1, error: NATIVE_WRITE_UNKNOWN_REPLY, followUp: false }])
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

// Fixed UUID vectors of the XOR encoding: these rows came from another process, with
// no awaited handoff here. The publisher-facing lookup must derive their message from restored
// exact candidates. Neither another attempt's row nor a message-only tag proves the reserved
// attempt written, and a tag names only the message. Each exact row records its message's take
// once, the restored one at the restore and the late one when it is appended.
test("the live view maps a restored exact row and a late exact append with no awaited handoff to their messages, without taking another attempt's row as proof", async () => {
  const z1 = "77777777-7777-4777-8777-777777777776"
  const z2 = "77777777-7777-4777-8777-777777777775"
  const y1 = "88888888-8888-4888-8888-888888888889"
  const unrelated = "99999999-9999-4999-8999-999999999998"
  const fake = dispatchFake({
    accepted: [
      [Z, 1],
      [Y, 1],
    ],
  })
  const gate = Promise.withResolvers<void>()
  fake.gate = gate.promise
  const pane = await restoredPane({
    restored: {
      handled: [Z1, Y1],
      receipt_states: [
        [Z1, "reserved"],
        [Y1, "reserved"],
      ],
    },
    rows: [y1],
    fake,
    inboxRows: "attempt",
  })
  try {
    const { state, router } = pane.routing()
    expect(router.holdsAttempt(Z1)).toBe(false)
    expect(router.holdsAttempt(Y1)).toBe(false)
    expect(pane.messageOf(y1)).toBe(Y)
    expect(state.nativeWritten(Y1)).toBe(true)
    expect(pane.takes).toEqual([{ sessionId: SESSION, messageId: Y }])
    expect(pane.messageOf(unrelated)).toBeUndefined()
    router.observe(liveRow(z2))
    expect(pane.messageOf(z2)).toBeUndefined()
    expect(state.nativeWritten(Z1)).toBe(false)
    router.observe(liveRow(inboxUserUUID(Z)))
    expect(pane.messageOf(inboxUserUUID(Z))).toBe(Z)
    expect(state.nativeWritten(Z1)).toBe(false)
    expect(pane.takes).toEqual([{ sessionId: SESSION, messageId: Y }])
    router.observe(liveRow(z1))
    expect(pane.messageOf(z1)).toBe(Z)
    expect(state.nativeWritten(Z1)).toBe(true)
    expect(pane.takes).toEqual([
      { sessionId: SESSION, messageId: Y },
      { sessionId: SESSION, messageId: Z },
    ])
    expect(pane.messageOf(unrelated)).toBeUndefined()
  } finally {
    gate.resolve()
    await pane.close()
  }
})

// The thread read waits outside the attempt's owner. Once it answers, an owned settlement or a
// session move that happened meanwhile must win over that old answer, both for the live ACK and
// for recovery of a row read from the transcript. A thread alone never revives a settled attempt.
for (const path of ["a legacy ACK", "recovery"] as const) {
  for (const race of ["settles under its owner", "moves to another session"] as const) {
    test(`a thread proof for ${path} cannot confirm a write after the attempt ${race} while its read waits`, async () => {
      const fake = dispatchFake({ accepted: [[Z, 1]], threads: [[Z, [1]]] })
      const gate = Promise.withResolvers<void>()
      fake.threadGate = gate.promise
      const pane = await restoredPane({
        restored:
          path === "recovery"
            ? { handled: [Z1], receipt_states: [[Z1, "reserved"]] }
            : { handled: [], receipt_states: [] },
        rows: path === "recovery" ? [inboxUserUUID(Z)] : [],
        fake,
        inboxRows: "message",
        bridge: (transcript) => bridgeStandIn(transcript, false),
      })
      const ownerRelease = Promise.withResolvers<void>()
      let action: Promise<unknown> | undefined
      let settlement: Promise<void> | undefined
      try {
        const { state, router } = pane.routing()
        action =
          path === "recovery"
            ? router.recover()
            : pane.channel.enqueue(personSend(Z, 1), openDelivery)
        let finished = false
        void action.then(
          () => {
            finished = true
          },
          () => {
            finished = true
          },
        )
        await waitFor(async () => fake.waits > 0 || finished, "the held thread proof")
        expect(finished).toBe(false)
        expect(state.legacyUnknown(Z1)).toBe(true)
        if (race === "settles under its owner") {
          const ownerStarted = Promise.withResolvers<void>()
          settlement = actOnAttempt(Z1, async () => {
            ownerStarted.resolve()
            await ownerRelease.promise
            await state.confirmReceipt(Z1)
          })
          await ownerStarted.promise
          gate.resolve()
          await waitFor(async () => fake.requests.includes(`thread ${Z}`), "the thread answer")
          await settled()
          // Classification must wait for the owner, not mutate native evidence beside it.
          expect(state.legacyUnknown(Z1)).toBe(true)
          expect(state.nativeWritten(Z1)).toBe(false)
          expect(fake.writes()).toEqual([])
          ownerRelease.resolve()
          await settlement
        } else {
          pane.identity.set("ses_after_clear")
          gate.resolve()
        }
        // A frame whose session moved meanwhile is no longer this session's: the channel refuses
        // it (`checkSession`), while recovery simply ends for the old id.
        if (path === "a legacy ACK" && race === "moves to another session") {
          await expect(action).rejects.toThrow()
        } else await action
        await waitFor(async () => fake.requests.includes(`thread ${Z}`), "the thread answer")
        await settled()
        expect(state.nativeWritten(Z1)).toBe(false)
        expect(state.legacyUnknown(Z1)).toBe(race === "moves to another session")
        expect(fake.writes()).toEqual([])
        expect(fake.replies).toEqual([])
        expect(pane.bridge?.lines).toHaveLength(path === "recovery" ? 0 : 1)
        // A thread proof that came too late records no take of the restored row's message.
        if (path === "recovery") expect(pane.takes).toEqual([])
      } finally {
        gate.resolve()
        ownerRelease.resolve()
        await settlement?.catch(() => undefined)
        await action?.catch(() => undefined)
        await pane.close()
      }
    })
  }
}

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
const prefix = "attempt-rows"
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("restored-attempt-rows.test.ts's inbox", (root) =>
    socketPathRefusal(join(root, `${prefix}-XXXXXX`, "inbox.sock")),
  ),
})
const SESSION = "ses_claude"
const Z = "77777777-7777-4777-8777-777777777777"
const Z1 = `${Z}#1`
const Z2 = `${Z}#2`
const Y = "88888888-8888-4888-8888-888888888888"
const Y1 = `${Y}#1`
const X = "66666666-6666-4666-8666-666666666666"
const X1 = `${X}#1`

function rowIds(transcript: string): string[] {
  return existsSync(transcript) ? rowIdsIn(readFileSync(transcript, "utf8")) : []
}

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

async function bridgeStandIn(transcript: string, guarded: boolean, released = false) {
  const socketPath = join(scratch(), "inbox.sock")
  const lines: BridgeLine[] = []
  type Pending = { readonly line: BridgeLine; readonly socket: Socket }
  const queued: Pending[] = []
  const late: Pending[] = []
  const early: Pending[] = []
  const open = new Set<Socket>()
  const answerLine = (socket: Socket, id: string, answer: object): void => {
    if (!socket.destroyed) socket.write(`${JSON.stringify({ id, ...answer })}\n`)
  }
  const written: string[] = []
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
    refuseQueued() {
      for (const { line, socket } of queued.splice(0)) {
        answerLine(socket, line.id, { ok: false, error: "not now" })
      }
    },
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

function crashableDisk() {
  const durable = new Map<string, Buffer>()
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
    takenRefused: false,
    writes(from = 0): string[] {
      return fake.requests.slice(from).filter((request) => request.startsWith("written"))
    },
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

const pastTheBound = (): number => Date.now() + UNKNOWN_SEND_BOUND_MS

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

async function twoTaken(pane: Awaited<ReturnType<typeof releasedPane>>) {
  pane.bridge.answer = () => "early"
  const sends = [Z, Y].map((id) => pane.pane.channel.enqueue(personSend(id, 1), openDelivery))
  for (const sent of sends) void sent.catch(() => undefined)
  await waitFor(async () => pane.pane.takes.length === 2, "both taken answers")
  return sends
}

async function landRow(pane: Awaited<ReturnType<typeof releasedPane>>, id: string) {
  pane.bridge.release((line) => line.message === id)
  const row = pane.bridge.written.at(-1)
  if (row === undefined) throw new Error(`the bridge wrote no row of ${id}`)
  pane.pane.routing().router.observe(liveRow(row, "ship it"))
  await pane.pane.routing().router.idle()
  await settled()
  return row
}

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

async function behindQueuedLine(input: {
  readonly guarded: boolean
  readonly inboxRows: InboxRows
  readonly threads: readonly number[]
}) {
  const directory = scratch()
  const transcript = transcriptOf(directory)
  await mkdir(dirname(transcript), { recursive: true })
  await writeFile(transcript, "")
  const fake = dispatchFake({ threads: [[Z, input.threads]] })
  const bridge = await bridgeStandIn(transcript, input.guarded)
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
    expect(crashes.map((image) => (image === undefined ? undefined : rowIdsIn(image)))).toEqual([
      [inboxAttemptUUID({ messageId: Z, attempt: 1 })],
    ])
  } finally {
    await pane.close()
  }
})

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

import { afterEach, expect, test } from "bun:test"
import { once } from "node:events"
import { createServer, type Server, type Socket } from "node:net"
import { join } from "node:path"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { actOnAttempt, resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { type ChannelNotificationOutcome, startChannelSession } from "../src/envoy-channel-server"
import {
  createInboxNotifier,
  INBOX_CAPABILITIES,
  type InboxReceiptsHost,
} from "../src/legion-inbox"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import {
  createUserTurnRouter,
  NATIVE_WRITE_UNKNOWN_REPLY,
  type UserTurnRouter,
} from "../src/user-turn-router"
import { readUserTurnState, type UserTurnState, userTurnStateFile } from "../src/user-turn-state"
import {
  FakeNats,
  liveRow,
  noInterest,
  personSend,
  recordingClient,
  sessionOptions,
} from "./channel-session-harness"
import { withHandoffRoutes } from "./dispatch-handoffs"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

// Claude Code drops a stdin line at a Stop's cancel and skips a line whose uuid it has already
// read, so the Legion bridge hands such a line over again under a row id of its own and names it
// (`row_uuid`) on the line that carries the take: the taken answer, or the `settled` receipts
// line. These rows hold the plugin's side: the mark on the line, the row recorded as the Send's
// whichever comes first, its write receipt posted once, and the row found again after a restart.
//
// The inbox's unix socket stands in for `legion claude-bridge`'s, which Go binds and so holds to
// the 107 bytes a socket path holds on Linux (`socketPathRefusal`). The maker names a directory
// <prefix>-XXXXXX, which also holds the session's state.
const prefix = "inbox-rehand-uuid"
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("inbox-rehand-uuid.test.ts's inbox", (root) =>
    socketPathRefusal(join(root, `${prefix}-XXXXXX`, "inbox.sock")),
  ),
})
const servers: Server[] = []
const sockets = new Set<Socket>()
const lifetimes: AbortController[] = []
afterEach(() => {
  for (const lifetime of lifetimes.splice(0)) lifetime.abort()
  for (const socket of sockets) socket.destroy()
  sockets.clear()
  for (const server of servers.splice(0)) server.close()
})
afterEach(resetUserTurnAcceptsForTests)

const SESSION = "ses_claude"
const MESSAGE = "33333333-3333-4333-8333-333333333333"
const KEY = `${MESSAGE}#1`
/** The row id the bridge handed the Send's line over again under. */
const ROW = "44444444-4444-4444-8444-444444444444"

interface Line {
  readonly id: string
  readonly uuid: string
  readonly kind?: string
  readonly message?: string
  readonly take_receipts?: boolean
  readonly rehand_uuid?: boolean
  readonly row_seen?: boolean
}

/** `legion claude-bridge`'s inbox. It answers a line of a person's Send with `code` (`ok` for a
 *  take) once `answered` settles where it is given, and every other line taken; a taken answer
 *  names `row` as its `row_uuid` where it is given. It keeps each receipts connection, and writes
 *  each receipts line again on each later one until it is acknowledged. */
async function bridge(
  path: string,
  code: string,
  { row, answered }: { readonly row?: string; readonly answered?: Promise<void> } = {},
) {
  const lines: Line[] = []
  const receipts: Socket[] = []
  const owed: Record<string, unknown>[] = []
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
          for (const receipt of owed) socket.write(`${JSON.stringify(receipt)}\n`)
        }
        if (line.kind === "ack") {
          const acked = owed.findIndex(
            (receipt) => receipt["id"] === line.id && receipt["uuid"] === line.uuid,
          )
          if (acked >= 0) owed.splice(acked, 1)
        }
        if (line.kind !== undefined) continue
        const take = line.message === undefined || code === "ok"
        const answer = take
          ? { ok: true, ...(row === undefined ? {} : { row_uuid: row }) }
          : { ok: false, code, error: `the bridge answered ${code}` }
        const text = `${JSON.stringify({ id: line.id, ...answer })}\n`
        if (line.message === undefined || answered === undefined) socket.write(text)
        else void answered.then(() => socket.write(text))
      }
    })
  })
  servers.push(server)
  server.listen(path)
  await once(server, "listening")
  /** Writes a receipts line about the Send's line on the latest receipts connection. */
  const receipt = async (fields: Record<string, unknown>) => {
    const socket = await until("the receipts connection", () => receipts.at(-1))
    const about = lines.find((line) => line.message === MESSAGE && line.kind === undefined)
    if (about === undefined) throw new Error("the bridge has no line of the Send")
    const line = { ...fields, id: about.id, uuid: about.uuid }
    owed.push(line)
    socket.write(`${JSON.stringify(line)}\n`)
  }
  return {
    lines,
    receipts,
    send: () => lines.find((line) => line.message === MESSAGE && line.kind === undefined),
    acks: () => lines.filter((line) => line.kind === "ack"),
    /** A settled line of the Send's line, naming `rowUuid` where it is given. */
    settle: (rowUuid?: string) =>
      receipt({ kind: "settled", ...(rowUuid === undefined ? {} : { row_uuid: rowUuid }) }),
  }
}

/** A receipts host that records, in `events`, each row a take names (`row <id>`) and each take it
 *  saves (`take`), the first resolving once `rowSaved` does where that is given. */
function recordingHost(events: string[], rowSaved?: Promise<void>): InboxReceiptsHost {
  return {
    saved: [],
    save: async () => undefined,
    saveTake: async () => {
      events.push("take")
    },
    saveRow: async (_hold, row) => {
      events.push(`row ${row}`)
      await rowSaved
    },
    settled: async () => undefined,
    refused: async () => undefined,
    unread: async () => undefined,
    taken: async () => undefined,
    handedOver: async () => undefined,
  }
}

/** A notifier of the bridge at `path` that takes attempt rows, and receipts where `receipts` names
 *  `path`, with its lifetime. */
function notifier(path: string, receipts: string | undefined) {
  const lifetime = new AbortController()
  lifetimes.push(lifetime)
  return createInboxNotifier(path, path, receipts, { signal: lifetime.signal })
}

const SEND = {
  content: "stored words",
  eventId: MESSAGE,
  messageId: MESSAGE,
  nativeAttempt: { messageId: MESSAGE, attempt: 1 },
}

test("a line that hands a person's Send to a bridge that takes receipts is marked rehand_uuid beside take_receipts, and an agent's line, or a line to a bridge that takes none, is not", async () => {
  const path = join(scratch(), "inbox.sock")
  const inbox = await bridge(path, "ok")
  for (const receipts of [path, undefined]) {
    const lines = notifier(path, receipts)
    expect(await lines.notification(SEND)).toBe("taken")
    expect(await lines.notification({ content: "agent", eventId: "evt-agent" })).toBe("taken")
  }
  expect(
    inbox.lines
      .filter((line) => line.kind === undefined)
      .map(({ id, take_receipts, rehand_uuid }) => ({ id, take_receipts, rehand_uuid })),
  ).toEqual([
    { id: MESSAGE, take_receipts: true, rehand_uuid: true },
    { id: "evt-agent", take_receipts: true, rehand_uuid: undefined },
    { id: MESSAGE, take_receipts: undefined, rehand_uuid: undefined },
    { id: "evt-agent", take_receipts: undefined, rehand_uuid: undefined },
  ])
})

test("a person's Send answered taken under another row id is taken only once the host saved that row, and an agent's line answered so saves none", async () => {
  const path = join(scratch(), "inbox.sock")
  const inbox = await bridge(path, "ok", { row: ROW })
  const lines = notifier(path, path)
  const events: string[] = []
  const rowSaved = Promise.withResolvers<void>()
  lines.receipts?.bind(recordingHost(events, rowSaved.promise))
  let taken: ChannelNotificationOutcome | undefined
  const sending = lines.notification(SEND).then((outcome) => {
    taken = outcome
    return outcome
  })
  await until("the row's save", () => events.length > 0)
  const sent = inbox.send()
  expect(events).toEqual([`row ${ROW}`])
  expect(sent?.uuid).not.toBe(ROW)
  expect(taken).toBeUndefined()
  rowSaved.resolve()
  expect(await settled("the Send's take", sending)).toBe("taken")
  expect(await lines.notification({ content: "agent", eventId: "evt-agent" })).toBe("taken")
  expect(events).toEqual([`row ${ROW}`])
})

test("a settled line that names another row id has the host save that row before the take, and is acknowledged after both", async () => {
  const path = join(scratch(), "inbox.sock")
  const inbox = await bridge(path, "undecided")
  const lines = notifier(path, path)
  const events: string[] = []
  lines.receipts?.bind(recordingHost(events))
  const outcome = await lines.notification(SEND)
  if (typeof outcome !== "object" || outcome.outcome !== "held") {
    throw new Error(`the inbox answered ${JSON.stringify(outcome)}, not a hold`)
  }
  await inbox.settle(ROW)
  expect(await settled("the settled hold", outcome.decided)).toBe("taken")
  await until("the acknowledgement", () => inbox.acks()[0])
  expect(events).toEqual([`row ${ROW}`, "take"])
})

/** A pane session behind the bridge's inbox at `directory`, with a Dispatch that records each
 *  write of the Send's attempt. `nativeRows` are the user row ids the restore's read of Claude
 *  Code's transcript finds; `clock`, where given, sets the router's clock `offset` ms ahead. */
async function pane(
  directory: string,
  nativeRows?: ReadonlySet<string>,
  clock?: { offset: number },
) {
  const lifetime = new AbortController()
  const path = join(directory, "inbox.sock")
  const inbox = createInboxNotifier(path, path, path, { signal: lifetime.signal })
  const nats = new FakeNats()
  const dispatchCalls: unknown[][] = []
  const accepted = (id: string) => ({
    message_id: id,
    body: "stored words",
    delivery: "steer",
    write_receipt: "required",
  })
  const dispatch = {
    acceptMessageDelivery: async (id: string, attempt: number) => {
      dispatchCalls.push(["accept", id, attempt])
      return accepted(id)
    },
    recoverMessageDelivery: async (id: string, attempt: number) => {
      dispatchCalls.push(["recover", id, attempt])
      return accepted(id)
    },
    confirmMessageDeliveryWritten: async (id: string, attempt: number) => {
      dispatchCalls.push(["written", id, attempt])
      return { ...accepted(id), write_receipt: "written" }
    },
    getMessageThread: async (id: string) => ({
      message: { id, deliveries: [{ attempt: 1, state: "accepted" }] },
    }),
  } as unknown as DispatchClient
  const replies: unknown[] = []
  let router: UserTurnRouter | undefined
  let turns: UserTurnState | undefined
  const client = recordingClient([], {
    subscribe: async () => ({
      ...noInterest(),
      delivery: consumerDelivery(SESSION, { streamID: "stream-1" }),
    }),
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, directory), directory, {
      connection: nats,
      notifier: inbox,
      capabilities: () => INBOX_CAPABILITIES,
      client,
      ...(nativeRows === undefined ? {} : { nativeUserRows: async () => nativeRows }),
      router: (state, _reply, taken) => {
        turns = state
        router = createUserTurnRouter({
          state:
            clock === undefined
              ? state
              : Object.assign(Object.create(state) as UserTurnState, {
                  now: () => Date.now() + clock.offset,
                }),
          reply: async (target, result) => {
            replies.push({ target, result })
            return undefined
          },
          taken,
          sessionId: () => SESSION,
          dispatch: async () => withHandoffRoutes(dispatch),
          session: modSession({
            link: {
              connected: () => false,
              request: async () => {
                throw new Error("the bridge must deliver the Send")
              },
            },
            warn: () => undefined,
          }),
          inbox,
          refreshSettings: () => undefined,
          effortPicked: () => undefined,
          warn: () => undefined,
        })
        return router
      },
    }),
  )
  return {
    nats,
    dispatchCalls,
    replies,
    written: () => dispatchCalls.filter(([call]) => call === "written"),
    router: () => {
      if (router === undefined) throw new Error("the session built no router")
      return router
    },
    state: () => {
      if (turns === undefined) throw new Error("the session restored no turn state")
      return turns
    },
    /** The turn file, once every write the state queued has ended. */
    saved: async () => {
      await turns?.idle()
      return await readUserTurnState(userTurnStateFile(directory, SESSION))
    },
    /** Hands the relay's frame of the Send over, as its `delivered`th delivery. */
    emit: (delivered = 1) =>
      nats.emitRelay(SESSION, {
        ...personSend(MESSAGE, 1),
        seq: 1,
        reply: `_INBOX.send-${delivered}`,
        delivered,
      }),
    /** How the session settled the Send's `delivered`th frame, once it did. */
    frame: (delivered = 1) => nats.settled(`_INBOX.send-${delivered}`),
    close: async () => {
      await session.shutdown()
      lifetime.abort()
    },
  }
}

type Pane = Awaited<ReturnType<typeof pane>>

/** Every action queued on the Send's attempt, a write receipt's among them, has ended. */
const attemptQuiet = () => actOnAttempt(KEY, () => undefined)

/** The row is tagged as the Send's message (`UserTurnState.messageOf`, the live view's and
 *  history's `dispatchMessageId`), and the turn file holds the row id for a restart. */
async function rowIsTheSends(session: Pane): Promise<void> {
  expect(session.state().messageOf(ROW)).toBe(MESSAGE)
  expect((await session.saved()).row_uuids).toEqual([[KEY, ROW]])
}

test("a person's Send the bridge answers taken under another row id takes Claude Code's row under that id, which comes after the answer, as its own: the row is tagged as the message, and the write receipt posts once", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok", { row: ROW })
  const session = await pane(directory)
  try {
    session.emit()
    expect(await session.frame()).toBe("done")
    expect(inbox.send()).toMatchObject({ take_receipts: true, rehand_uuid: true })
    expect((await session.saved()).row_uuids).toEqual([[KEY, ROW]])
    expect(session.written()).toEqual([])

    session.router().observe(liveRow(ROW))
    await attemptQuiet()
    expect(session.written()).toEqual([["written", MESSAGE, 1]])
    await rowIsTheSends(session)
    expect((await session.saved()).rows).toContainEqual({ row: ROW, message_id: MESSAGE })
    await session.router().recover()
    expect(session.written()).toEqual([["written", MESSAGE, 1]])
  } finally {
    await session.close()
  }
})

test("a held person's Send whose settled line names another row id gets its write receipt at that line, and takes Claude Code's row under that id, which comes after the line, as its own: the row is tagged as the message, and no second write receipt posts", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const session = await pane(directory)
  try {
    session.emit()
    await until("the receipts connection", () => inbox.receipts[0])
    await inbox.settle(ROW)
    expect(await session.frame()).toBe("done")
    expect((await session.saved()).row_uuids).toEqual([[KEY, ROW]])
    await attemptQuiet()
    expect(session.written()).toEqual([["written", MESSAGE, 1]])

    session.router().observe(liveRow(ROW))
    await attemptQuiet()
    expect(session.written()).toEqual([["written", MESSAGE, 1]])
    await rowIsTheSends(session)
  } finally {
    await session.close()
  }
})

// Claude Code reports its row of the Send as it writes it, and a bridge that takes receipts
// answers the take only once it has synced that row, so the row usually comes first, while no
// line has named its id yet: the plugin keeps it among the rows that matched no message, and the
// take line takes it from there.
for (const take of ["the taken answer", "the settled line"] as const) {
  test(`Claude Code's row under the row id the bridge handed a Send over again under, which comes before ${take} that names it, is taken as the Send's own: the row is tagged as the message, and the write receipt posts once`, async () => {
    const directory = scratch()
    const answer = Promise.withResolvers<void>()
    const inbox = await bridge(
      join(directory, "inbox.sock"),
      take === "the taken answer" ? "ok" : "undecided",
      { row: ROW, answered: answer.promise },
    )
    const session = await pane(directory)
    try {
      session.emit()
      await until("the bridge's line of the Send", () => inbox.send())
      session.router().observe(liveRow("55555555-5555-4555-8555-555555555555", "other words"))
      session.router().observe(liveRow(ROW))
      await attemptQuiet()
      expect(session.written()).toEqual([])
      expect(session.state().messageOf(ROW)).toBeUndefined()

      answer.resolve()
      if (take === "the settled line") {
        await until("the receipts connection", () => inbox.receipts[0])
        await inbox.settle(ROW)
      }
      expect(await session.frame()).toBe("done")
      await attemptQuiet()
      expect(session.written()).toEqual([["written", MESSAGE, 1]])
      await rowIsTheSends(session)
      expect(session.state().messageOf("55555555-5555-4555-8555-555555555555")).toBeUndefined()
      await session.router().recover()
      expect(session.written()).toEqual([["written", MESSAGE, 1]])
    } finally {
      await session.close()
    }
  })
}

// The plugin keeps a row that matched no message for an hour at most (`UNMATCHED_ROW_MS`). Past
// that, the take line still saves the row id, so the next restart's read of the transcript finds
// the row by it. The bridge's settled line of the take, which reached no process before the first
// closed, comes on the receipts connection the restarted server reopens for its watch of the Send.
test("Claude Code's row under the row id a later taken answer names, a day after the row came, is not taken then, and the next restart finds it by the saved row id and posts the write receipt once", async () => {
  const directory = scratch()
  const answer = Promise.withResolvers<void>()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok", {
    row: ROW,
    answered: answer.promise,
  })
  const clock = { offset: 0 }
  const first = await pane(directory, undefined, clock)
  try {
    first.emit()
    await until("the bridge's line of the Send", () => inbox.send())
    first.router().observe(liveRow(ROW))
    clock.offset = 24 * 60 * 60_000
    answer.resolve()
    expect(await first.frame()).toBe("done")
    await attemptQuiet()
    expect(first.written()).toEqual([])
    expect((await first.saved()).row_uuids).toEqual([[KEY, ROW]])
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
  const opened = inbox.receipts.length
  const second = await pane(directory, new Set([ROW]))
  try {
    await second.router().recover()
    await until("the reopened receipts connection", () => inbox.receipts.length > opened)
    await inbox.settle(ROW)
    await until("the write receipt", () => second.written().length > 0)
    await attemptQuiet()
    await second.router().recover()
    expect(second.written()).toEqual([["written", MESSAGE, 1]])
    expect(second.state().messageOf(ROW)).toBe(MESSAGE)
  } finally {
    await second.close()
  }
})

/** Runs a first pane whose Send the bridge answers taken under `ROW` before Claude Code's row of
 *  it comes, and closes it: the turn file holds the row id, and no write receipt has posted. The
 *  attempt's owner and its frame's claim live for one process, so a restart starts with
 *  neither. */
async function takenThenClosed(directory: string): Promise<void> {
  const first = await pane(directory)
  try {
    first.emit()
    expect(await first.frame()).toBe("done")
    const saved = await first.saved()
    expect(saved.row_uuids).toEqual([[KEY, ROW]])
    expect(saved.receipt_states).toEqual([[KEY, "reserved"]])
    expect(first.written()).toEqual([])
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
}

// The restarted pane finds the Send's row by the row id its turn file saved, in the restore's
// read of Claude Code's transcript (`read`) or as a row Claude Code appends after it (`live`). The
// bridge's settled line of the take, which reached no process before the first closed, comes on
// the receipts connection the restarted pane reopens for its watch of the Send, and posts the write
// receipt: once, whatever later passes run, and with no line of the Send handed over again.
for (const row of ["read", "live"] as const) {
  test(`a restarted server finds the Send's row by the row id the bridge handed its line over again under, which its turn file saved, and posts the write receipt once (${row})`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "ok", { row: ROW })
    await takenThenClosed(directory)
    const opened = inbox.receipts.length
    const second = await pane(directory, new Set(row === "read" ? [ROW] : []))
    try {
      await second.router().recover()
      if (row === "live") {
        second.router().observe(liveRow(ROW))
        await second.router().recover()
      }
      await until("the reopened receipts connection", () => inbox.receipts.length > opened)
      await inbox.settle(ROW)
      await until("the write receipt", () => second.written().length > 0)
      await attemptQuiet()
      for (let pass = 0; pass < 3; pass++) await second.router().recover()
      expect(second.written()).toEqual([["written", MESSAGE, 1]])
      expect(inbox.lines.filter((line) => line.row_seen === true)).toEqual([])
      await rowIsTheSends(second)
    } finally {
      await second.close()
    }
  })
}

// The bridge answers a marked Send `transcript_unread` where no sync covered its row within its
// bound, and the plugin posts the cannot-tell reply and watches the line for its later settled
// line, which posts the write receipt. A settled line that names another row id has that row
// stand for the line's own, tagged as the message whether it comes before the line or after.
for (const order of ["the settled line, then the row", "the row, then the settled line"] as const) {
  test(`a Send the bridge answered transcript_unread whose row came under the row id its later settled line names gets one write receipt at that line, and the row tagged as the message (${order})`, async () => {
    const directory = scratch()
    const inbox = await bridge(join(directory, "inbox.sock"), "transcript_unread")
    const session = await pane(directory)
    try {
      session.emit()
      expect(await session.frame()).toBe("nak")
      await until("the receipts connection of the watch", () => inbox.receipts[0])
      await session.router().recover()
      expect(session.replies).toEqual([
        {
          target: expect.objectContaining({ id: MESSAGE, attempt: 1 }),
          result: {
            error: NATIVE_WRITE_UNKNOWN_REPLY,
            reason: "transcript_unread",
            followUp: false,
          },
        },
      ])
      if (order === "the row, then the settled line") session.router().observe(liveRow(ROW))
      await inbox.settle(ROW)
      await until("the acknowledgement", () => inbox.acks()[0])
      await attemptQuiet()
      expect(session.written()).toEqual([["written", MESSAGE, 1]])
      if (order === "the settled line, then the row") {
        session.router().observe(liveRow(ROW))
        await attemptQuiet()
      }
      expect(session.written()).toEqual([["written", MESSAGE, 1]])
      expect(session.state().messageOf(ROW)).toBe(MESSAGE)
    } finally {
      await session.close()
    }
  })
}

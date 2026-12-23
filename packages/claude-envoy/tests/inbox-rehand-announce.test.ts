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
import { startChannelSession } from "../src/envoy-channel-server"
import {
  createInboxNotifier,
  INBOX_CAPABILITIES,
  type InboxReceiptsHost,
} from "../src/legion-inbox"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import { createUserTurnRouter, type UserTurnRouter } from "../src/user-turn-router"
import { readUserTurnState, type UserTurnState, userTurnStateFile } from "../src/user-turn-state"
import {
  conversationFrames,
  type Running,
  running,
  SESSION as STREAM,
  settle,
  watchRequest,
} from "./agent-stream-harness"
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

// Before the Legion bridge writes a person's Send again under a row id of its own (Claude Code
// drops a line at a Stop's cancel and skips one whose uuid it has read), it announces that id on a
// `rehand` receipts line and waits for the plugin's ack. These rows hold the plugin's side: the id
// saved before the ack, a receipts connection open while a marked line waits for its answer, the
// row tagged with its message at the live view's first frame, also after a restart, and a
// malformed announcement read as any malformed receipts line is.
//
// The inbox's unix socket stands in for `legion claude-bridge`'s, which Go binds and so holds to
// the 107 bytes a socket path holds on Linux (`socketPathRefusal`). The maker names a directory
// <prefix>-XXXXXX, which also holds the session's state.
const prefix = "inbox-rehand-announce"
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("inbox-rehand-announce.test.ts's inbox", (root) =>
    socketPathRefusal(join(root, `${prefix}-XXXXXX`, "inbox.sock")),
  ),
})
const servers: Server[] = []
const sockets = new Set<Socket>()
const lifetimes: AbortController[] = []
const streams: Running[] = []
afterEach(() => {
  for (const live of streams.splice(0)) {
    live.runner.stop()
    live.mod.close()
  }
  for (const lifetime of lifetimes.splice(0)) lifetime.abort()
  for (const socket of sockets) socket.destroy()
  sockets.clear()
  for (const server of servers.splice(0)) server.close()
})
afterEach(resetUserTurnAcceptsForTests)

const SESSION = "ses_claude"
const MESSAGE = "33333333-3333-4333-8333-333333333333"
const KEY = `${MESSAGE}#1`
/** The row id the bridge hands the Send's line over again under. */
const ROW = "44444444-4444-4444-8444-444444444444"

interface Line {
  readonly id: string
  readonly uuid: string
  readonly kind?: string
  readonly message?: string
  readonly of?: string
}

/** `legion claude-bridge`'s inbox. It answers a line of a person's Send with `code` (`ok` for a
 *  take) once `answered` settles where it is given, and every other line taken; a taken answer
 *  names `row` as its `row_uuid` where it is given. It keeps each receipts connection, and writes
 *  each receipts line it owes again on each later one until it is acknowledged. */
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
            (receipt) =>
              receipt["id"] === line.id &&
              receipt["uuid"] === line.uuid &&
              receipt["kind"] === line.of,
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
  const send = () => lines.find((line) => line.message === MESSAGE && line.kind === undefined)
  /** Writes `fields` about the Send's line on the latest receipts connection, owed until it is
   *  acknowledged where `owe` says so. */
  const receipt = async (fields: Record<string, unknown>, owe = true) => {
    const socket = await until("the receipts connection", () => receipts.at(-1))
    const about = send()
    if (about === undefined) throw new Error("the bridge has no line of the Send")
    const line = { ...fields, id: about.id, uuid: about.uuid }
    if (owe) owed.push(line)
    socket.write(`${JSON.stringify(line)}\n`)
  }
  return {
    lines,
    receipts,
    send,
    acks: (of: string) => lines.filter((line) => line.kind === "ack" && line.of === of),
    /** Announces that the Send's line is handed over again under `rowUuid`. */
    announce: (rowUuid: string) => receipt({ kind: "rehand", row_uuid: rowUuid }),
    /** Writes `fields` once, owing nothing. */
    writeOnce: (fields: Record<string, unknown>) => receipt(fields, false),
    /** A settled line of the Send's line, naming `rowUuid` where it is given. */
    settle: (rowUuid?: string) =>
      receipt({ kind: "settled", ...(rowUuid === undefined ? {} : { row_uuid: rowUuid }) }),
  }
}

type Bridge = Awaited<ReturnType<typeof bridge>>

/** Every receipts connection the bridge took has closed. */
const receiptsClosed = (inbox: Bridge) =>
  until("every receipts connection closed", () =>
    inbox.receipts.every((socket) => socket.destroyed),
  )

const SEND = {
  content: "stored words",
  eventId: MESSAGE,
  messageId: MESSAGE,
  nativeAttempt: { messageId: MESSAGE, attempt: 1 },
}

test("a rehand line of a person's Send whose line waits for its answer is acknowledged only once the host saved the row id it announces", async () => {
  const path = join(scratch(), "inbox.sock")
  const answer = Promise.withResolvers<void>()
  const inbox = await bridge(path, "ok", { answered: answer.promise })
  const lifetime = new AbortController()
  lifetimes.push(lifetime)
  const notifier = createInboxNotifier(path, path, path, { signal: lifetime.signal })
  const rows: string[] = []
  const rowSaved = Promise.withResolvers<void>()
  const host: InboxReceiptsHost = {
    saved: [],
    save: async () => undefined,
    saveTake: async () => undefined,
    saveRow: async (_hold, row) => {
      rows.push(row)
      await rowSaved.promise
    },
    settled: async () => undefined,
    refused: async () => undefined,
    unread: async () => undefined,
    taken: async () => undefined,
    handedOver: async () => undefined,
  }
  notifier.receipts?.bind(host)
  const sending = notifier.notification(SEND)
  // Observed at once: a row that fails before its last line leaves no rejection to a later one.
  void sending.catch(() => undefined)
  await until("the receipts connection of the waiting line", () => inbox.receipts[0])
  await inbox.announce(ROW)
  await until("the row id's save", () => rows.length > 0)
  expect(rows).toEqual([ROW])
  expect(inbox.acks("rehand")).toEqual([])

  rowSaved.resolve()
  await until("the acknowledgement", () => inbox.acks("rehand")[0])
  const sent = inbox.send()
  if (sent === undefined) throw new Error("the bridge has no line of the Send")
  expect(inbox.acks("rehand")).toEqual([
    { kind: "ack", id: MESSAGE, uuid: sent.uuid, of: "rehand" },
  ])
  answer.resolve()
  expect(await settled("the Send's take", sending)).toBe("taken")
})

// The plugin writes each line once the one before it is written, so the lines of several person's
// Sends wait for their answers at the bridge at once. The bridge announces that it hands the middle
// one over again under a row id of its own: the plugin saves that row id for that line alone, before
// it acknowledges the announcement, and each line is then taken.
test("a rehand line of one of several person's Sends whose lines wait at the bridge is acknowledged once the host saved its row id for that line alone, and each line is taken", async () => {
  const path = join(scratch(), "inbox.sock")
  const answer = Promise.withResolvers<void>()
  const inbox = await bridge(path, "ok", { answered: answer.promise })
  const lifetime = new AbortController()
  lifetimes.push(lifetime)
  const notifier = createInboxNotifier(path, path, path, { signal: lifetime.signal })
  const rows: (readonly [readonly [string, string], string])[] = []
  const host: InboxReceiptsHost = {
    saved: [],
    save: async () => undefined,
    saveTake: async () => undefined,
    saveRow: async (hold, row) => {
      rows.push([hold, row])
    },
    settled: async () => undefined,
    refused: async () => undefined,
    unread: async () => undefined,
    taken: async () => undefined,
    handedOver: async () => undefined,
  }
  notifier.receipts?.bind(host)
  const sendOf = (message: string) => ({
    content: "stored words",
    eventId: message,
    messageId: message,
    nativeAttempt: { messageId: message, attempt: 1 },
  })
  const sending = [
    sendOf("33333333-3333-4333-8333-333333333331"),
    SEND,
    sendOf("33333333-3333-4333-8333-333333333335"),
  ].map((send) => notifier.notification(send))
  for (const each of sending) void each.catch(() => undefined)
  await until("the three lines at the bridge, none answered", () =>
    inbox.lines.filter((line) => line.kind === undefined).length === 3 ? true : undefined,
  )
  await until("the receipts connection of the waiting lines", () => inbox.receipts[0])
  await inbox.announce(ROW)
  await until("the acknowledgement", () => inbox.acks("rehand")[0])
  const sent = inbox.send()
  if (sent === undefined) throw new Error("the bridge has no line of the Send")
  expect(rows).toEqual([[[MESSAGE, sent.uuid], ROW]])
  expect(inbox.acks("rehand")).toEqual([
    { kind: "ack", id: MESSAGE, uuid: sent.uuid, of: "rehand" },
  ])
  answer.resolve()
  expect(await settled("the three takes", Promise.all(sending))).toEqual([
    "taken",
    "taken",
    "taken",
  ])
})

/** A pane session behind the bridge's inbox at `directory`, with a Dispatch that records each
 *  write of the Send's attempt. `nativeRows` are the user row ids the restore's read of Claude
 *  Code's transcript finds. */
async function pane(directory: string, nativeRows?: ReadonlySet<string>) {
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
          state,
          reply: async () => undefined,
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
    written: () => dispatchCalls.filter(([call]) => call === "written"),
    router: () => {
      if (router === undefined) throw new Error("the session built no router")
      return router
    },
    /** The turn file, once every write the state queued has ended. */
    saved: async () => {
      await turns?.idle()
      return await readUserTurnState(userTurnStateFile(directory, SESSION))
    },
    /** Hands the relay's frame of the Send over. */
    emit: () =>
      nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" }),
    /** How the session settled the Send's frame, once it did. */
    frame: () => nats.settled("_INBOX.send"),
    /** The live view of the session's events, armed, wired as the channel wires it
     *  (`./envoy-channel-server`): each event reaches the router before the stream records it,
     *  and a user row is tagged by the turn state's record of it (`messageOf`). */
    stream: async () => {
      const live = running(undefined, STREAM, {
        isPane: true,
        observe: (event) => router?.observe(event),
        tagFor: (row) => turns?.messageOf(row),
      })
      streams.push(live)
      await live.control(STREAM, watchRequest)
      return live
    },
    close: async () => {
      await session.shutdown()
      lifetime.abort()
    },
  }
}

/** Every frame the live view published of a user row: here, Claude Code's row of the Send. */
const userFrames = (live: Running) =>
  conversationFrames(live.frames(STREAM)).filter((frame) => frame.message.role === "user")

/** Claude Code writes its row of the Send under `ROW`, and the live view records it: each frame it
 *  published of the row, from the first, carries the Send's message. */
async function rowDrawnTagged(live: Running): Promise<void> {
  live.mod.push(liveRow(ROW))
  await settle()
  const frames = userFrames(live)
  expect(frames.length).toBeGreaterThan(0)
  expect(frames.map((frame) => frame.message.dispatchMessageId)).toEqual(frames.map(() => MESSAGE))
}

test("a marked Send's line keeps a receipts connection open until its answer and the settled line of its take, and the row Claude Code writes after the bridge's announcement is tagged with the Send's message at the live view's first frame, and confirms the write once", async () => {
  const directory = scratch()
  const answer = Promise.withResolvers<void>()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok", {
    row: ROW,
    answered: answer.promise,
  })
  const session = await pane(directory)
  try {
    const live = await session.stream()
    session.emit()
    await until("the receipts connection of the waiting line", () => inbox.receipts[0])
    await inbox.announce(ROW)
    await until("the acknowledgement", () => inbox.acks("rehand")[0])
    expect((await session.saved()).row_uuids).toEqual([[KEY, ROW]])

    await rowDrawnTagged(live)
    await actOnAttempt(KEY, () => undefined)
    expect(session.written()).toEqual([])

    answer.resolve()
    expect(await session.frame()).toBe("done")
    await actOnAttempt(KEY, () => undefined)
    expect(session.written()).toEqual([["written", MESSAGE, 1]])
    await inbox.settle(ROW)
    await until("the settled line's acknowledgement", () => inbox.acks("settled")[0])
    await actOnAttempt(KEY, () => undefined)
    expect(session.written()).toEqual([["written", MESSAGE, 1]])
    await receiptsClosed(inbox)
  } finally {
    await session.close()
  }
})

test("a plugin restarted between the bridge's announcement and the take still maps the row id the announcement saved: the row is tagged at the live view's first frame, and a settled line that names no row id posts the write receipt once", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const first = await pane(directory)
  try {
    first.emit()
    await until("the saved hold", async () => (await first.saved()).inbox_holds !== undefined)
    await inbox.announce(ROW)
    await until("the acknowledgement", () => inbox.acks("rehand")[0])
    expect((await first.saved()).row_uuids).toEqual([[KEY, ROW]])
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
  const opened = inbox.receipts.length
  const second = await pane(directory, new Set())
  try {
    const live = await second.stream()
    await until("the reopened receipts connection", () => inbox.receipts.length > opened)
    await second.router().recover()
    await rowDrawnTagged(live)
    await second.router().recover()
    expect(second.written()).toEqual([])

    await inbox.settle()
    await until("the write receipt", () => second.written().length > 0)
    await second.router().recover()
    expect(second.written()).toEqual([["written", MESSAGE, 1]])
  } finally {
    await second.close()
  }
})

test("a malformed rehand line closes the receipts connection, which reopens, as any malformed receipts line does, and a well-formed one on the new connection is saved and acknowledged", async () => {
  const directory = scratch()
  const answer = Promise.withResolvers<void>()
  const inbox = await bridge(join(directory, "inbox.sock"), "ok", {
    row: ROW,
    answered: answer.promise,
  })
  const session = await pane(directory)
  try {
    session.emit()
    await until("the receipts connection of the waiting line", () => inbox.receipts[0])
    await inbox.writeOnce({ kind: "rehand" })
    await until("the reopened receipts connection", () => inbox.receipts.length > 1)
    expect(inbox.acks("rehand")).toEqual([])
    expect((await session.saved()).row_uuids).toBeUndefined()

    await inbox.announce(ROW)
    await until("the acknowledgement", () => inbox.acks("rehand")[0])
    expect((await session.saved()).row_uuids).toEqual([[KEY, ROW]])
    answer.resolve()
    expect(await session.frame()).toBe("done")
  } finally {
    await session.close()
  }
})

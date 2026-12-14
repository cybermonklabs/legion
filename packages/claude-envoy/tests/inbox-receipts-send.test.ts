import { afterEach, expect, test } from "bun:test"
import { once } from "node:events"
import { createServer, type Server, type Socket } from "node:net"
import { join } from "node:path"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { actOnAttempt, resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { startChannelSession } from "../src/envoy-channel-server"
import { createInboxNotifier, INBOX_CAPABILITIES } from "../src/legion-inbox"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import type { TakenMessage } from "../src/taken-messages"
import { createUserTurnRouter, type UserTurnRouter } from "../src/user-turn-router"
import { readUserTurnState, userTurnStateFile } from "../src/user-turn-state"
import {
  FakeNats,
  liveRow,
  noInterest,
  personSend,
  recordingClient,
  sessionOptions,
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

interface Line {
  readonly id: string
  readonly uuid: string
  readonly kind?: string
  readonly message?: string
}

/** `legion claude-bridge`'s inbox, answering every line of a person's Send with `code` (`ok` for a
 *  take), once `answered` settles where it is given, and keeping each receipts connection. */
async function bridge(path: string, code: string, answered?: Promise<void>) {
  const lines: Line[] = []
  const receipts: Socket[] = []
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
        if (line.kind === "receipts") receipts.push(socket)
        if (line.kind !== undefined) continue
        const answer =
          line.message === undefined || code === "ok" ? { ok: true } : { ok: false, code }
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
    const sent = lines.find((line) => line.message === MESSAGE)
    const id = sent?.id ?? "evt-saved"
    const uuid = sent?.uuid ?? "uuid-saved"
    socket.write(`${JSON.stringify({ ...fields, id, uuid })}\n`)
  }
  return {
    lines,
    receipts,
    send: () => lines.find((line) => line.message === MESSAGE),
    settle: () => receipt({ kind: "settled" }),
    refuse: (count: number) =>
      receipt({ kind: "refused", count, error: "the bridge proved the Send not taken" }),
  }
}

/** A pane session behind the bridge's inbox at `directory`, with a Dispatch that records each
 *  write of the Send's attempt. `nativeRows` are the user row ids the restore's read of Claude
 *  Code's transcript finds. */
async function pane(directory: string, nativeRows?: ReadonlySet<string>) {
  const lifetime = new AbortController()
  const path = join(directory, "inbox.sock")
  const notifier = createInboxNotifier(path, path, path, { signal: lifetime.signal })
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
  } as unknown as DispatchClient
  const replies: unknown[] = []
  const takes: TakenMessage[] = []
  let router: UserTurnRouter | undefined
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
      ...(nativeRows === undefined ? {} : { nativeUserRows: async () => nativeRows }),
      router: (state, _reply, taken) => {
        router = createUserTurnRouter({
          state,
          reply: async (target, result) => {
            replies.push({ target, result })
          },
          taken: (take) => {
            takes.push(take)
            taken(take)
          },
          sessionId: () => SESSION,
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
    takes,
    router: () => {
      if (router === undefined) throw new Error("the session built no router")
      return router
    },
    savedHolds: async () =>
      (await readUserTurnState(userTurnStateFile(directory, SESSION))).inbox_holds,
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

test("a person's Send the bridge answers undecided stays not yet known: no refusal, no answer on Dispatch and no write receipt, then one take at the settled line, and only its own row confirms the write", async () => {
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
    expect(session.dispatchCalls).toEqual([["accept", MESSAGE, 1]])

    const uuid = inbox.send()?.uuid
    if (uuid === undefined) throw new Error("the bridge has no line of the Send")
    session.router().observe(liveRow(uuid))
    await until("the write receipt", () =>
      session.dispatchCalls.some(([write]) => write === "written"),
    )
    expect(session.dispatchCalls.filter(([write]) => write === "written")).toEqual([
      ["written", MESSAGE, 1],
    ])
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

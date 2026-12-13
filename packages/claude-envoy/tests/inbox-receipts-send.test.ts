import { afterEach, expect, test } from "bun:test"
import { once } from "node:events"
import { createServer, type Server, type Socket } from "node:net"
import { join } from "node:path"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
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

const SESSION = "ses_claude"
const MESSAGE = "33333333-3333-4333-8333-333333333333"

interface Line {
  readonly id: string
  readonly uuid: string
  readonly kind?: string
  readonly message?: string
}

/** `legion claude-bridge`'s inbox, answering every line of a person's Send with `code` (`ok` for a
 *  take), and keeping each receipts connection. */
async function bridge(path: string, code: string) {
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
        socket.write(`${JSON.stringify({ id: line.id, ...answer })}\n`)
      }
    })
  })
  servers.push(server)
  server.listen(path)
  await once(server, "listening")
  return {
    lines,
    receipts,
    send: () => lines.find((line) => line.message === MESSAGE),
    settle: async () => {
      const socket = await until("the receipts connection", () => receipts.at(-1))
      const sent = lines.find((line) => line.message === MESSAGE)
      const id = sent?.id ?? "evt-saved"
      const uuid = sent?.uuid ?? "uuid-saved"
      socket.write(`${JSON.stringify({ kind: "settled", id, uuid })}\n`)
    },
  }
}

/** A pane session behind the bridge's inbox at `directory`, with a Dispatch that records each
 *  write of the Send's attempt. */
async function pane(directory: string) {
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

test("a restarted server reopens the receipts connection by itself for the hold its turn state saved, acknowledges the settled line, and saves the hold's end", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"), "undecided")
  const first = await pane(directory)
  try {
    first.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the saved hold", async () => (await first.savedHolds()) !== undefined)
    const sent = inbox.send()
    if (sent === undefined) throw new Error("the bridge has no line of the Send")
    expect(await first.savedHolds()).toEqual([[sent.id, sent.uuid]])
  } finally {
    await first.close()
  }
  const opened = inbox.receipts.length
  const second = await pane(directory)
  try {
    await until("the reopened receipts connection", () => inbox.receipts.length > opened)
    await inbox.settle()
    await until("the acknowledgement", () => inbox.lines.some((line) => line.kind === "ack"))
    await until("the hold's end saved", async () => (await second.savedHolds()) === undefined)
    expect(second.dispatchCalls.filter(([write]) => write === "accept")).toEqual([])
  } finally {
    await second.close()
  }
})

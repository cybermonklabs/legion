import { afterEach, expect, test } from "bun:test"
import { once } from "node:events"
import { createServer, type Server, type Socket } from "node:net"
import { join } from "node:path"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { startChannelSession } from "../src/envoy-channel-server"
import { createInboxNotifier, INBOX_CAPABILITIES } from "../src/legion-inbox"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import { createUserTurnRouter } from "../src/user-turn-router"
import {
  FakeNats,
  noInterest,
  personSend,
  recordingClient,
  sessionOptions,
} from "./channel-session-harness"
import { withHandoffRoutes } from "./dispatch-handoffs"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

// The inbox's unix socket stands in for `legion claude-bridge`'s, which Go binds and so holds to
// the 107 bytes a socket path holds on Linux (`socketPathRefusal`).
const prefix = "inbox-pipeline"
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("inbox-pipeline.test.ts's inbox", (root) =>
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
const F = "33333333-3333-4333-8333-333333333331"
const G = "33333333-3333-4333-8333-333333333332"
const H = "33333333-3333-4333-8333-333333333333"

interface Line {
  readonly id: string
  readonly kind?: string
  readonly message?: string
  readonly content?: string
}

/** `legion claude-bridge`'s inbox as the pane's plugin writes to it. It answers no line of a
 *  person's Send until the test takes it (`take`), as a bridge does while Claude Code holds a frame
 *  it reports nothing of, and a line queued behind such a frame; it takes at once each line that
 *  names no message, the relay's notice of a frame it gave up among them. `cut` ends each
 *  connection that carried a delivery line, as the bridge's end does, before it answered. Each
 *  answer goes on the line's own connection, in the order that connection wrote its lines. */
async function bridge(path: string) {
  const lines: { readonly line: Line; readonly socket: Socket }[] = []
  const takes = new Map<string, number>()
  const deliveries = new Set<Socket>()
  const server = createServer((socket) => {
    sockets.add(socket)
    let buffered = ""
    socket.setEncoding("utf8")
    socket.on("data", (chunk: string) => {
      buffered += chunk
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = JSON.parse(buffered.slice(0, end)) as Line
        buffered = buffered.slice(end + 1)
        lines.push({ line, socket })
        if (line.kind !== undefined) continue
        deliveries.add(socket)
        if (line.message === undefined)
          socket.write(`${JSON.stringify({ id: line.id, ok: true })}\n`)
      }
    })
  })
  servers.push(server)
  server.listen(path)
  await once(server, "listening")
  const delivered = () => lines.filter(({ line }) => line.kind === undefined)
  return {
    /** The messages of the person's Send lines the bridge read, in the order it read them. */
    sends: () =>
      delivered().flatMap(({ line }) => (line.message === undefined ? [] : [line.message])),
    /** The relay's notices of frames it gave up, which name no message. */
    notices: () =>
      delivered().filter(({ line }) => line.content?.includes("message not shown") === true),
    /** How many lines of `message` the bridge took. */
    takes: (message: string) => takes.get(message) ?? 0,
    /** Takes the newest line of `message`, on the connection that wrote it. */
    take: (message: string) => {
      const newest = delivered().findLast(({ line }) => line.message === message)
      if (newest === undefined) throw new Error(`the bridge read no line of ${message}`)
      takes.set(message, (takes.get(message) ?? 0) + 1)
      newest.socket.write(`${JSON.stringify({ id: newest.line.id, ok: true })}\n`)
    },
    /** Whether every line of a person's Send since the last cut came on one connection. */
    oneConnection: () => {
      const since = delivered().filter(({ socket }) => deliveries.has(socket))
      return new Set(since.map(({ socket }) => socket)).size <= 1
    },
    cut: () => {
      for (const socket of deliveries) socket.destroy()
      deliveries.clear()
    },
  }
}

/** A pane session behind the bridge's inbox at `directory`, with a Dispatch that accepts each Send
 *  with a required write receipt and records each reply the router posts. */
async function pane(directory: string) {
  const lifetime = new AbortController()
  const path = join(directory, "inbox.sock")
  const notifier = createInboxNotifier(path, path, path, { signal: lifetime.signal })
  const nats = new FakeNats()
  const replies: unknown[] = []
  const accepted = (id: string) => ({
    message_id: id,
    body: "stored words",
    delivery: "steer",
    write_receipt: "required",
  })
  const dispatch = {
    acceptMessageDelivery: async (id: string) => accepted(id),
    recoverMessageDelivery: async (id: string) => accepted(id),
    confirmMessageDeliveryWritten: async (id: string) => ({
      ...accepted(id),
      write_receipt: "written",
    }),
    recordMessageDeliveryHandoff: async (id: string) => ({ ...accepted(id), handoff: "recorded" }),
    getMessageThread: async (id: string) => ({
      message: {
        id,
        deliveries: [
          {
            attempt: 1,
            state: "sent",
            error: null,
            reply_id: null,
            accepted_at: "2026-12-15T00:00:00Z",
            accepted_as: "user_turn",
            write_receipt: "pending",
          },
        ],
      },
    }),
  } as unknown as DispatchClient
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
      router: (state, _reply, taken) =>
        createUserTurnRouter({
          state,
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
          inbox: notifier,
          refreshSettings: () => undefined,
          effortPicked: () => undefined,
          warn: () => undefined,
        }),
    }),
  )
  const reply = (message: string, delivered: number) => `_INBOX.${message}-${delivered}`
  return {
    nats,
    replies,
    reply,
    /** The relay hands the frame of the Send `message` over for the `delivered`th time. */
    offer: (message: string, seq: number, delivered: number) =>
      nats.emitRelay(SESSION, {
        ...personSend(message, 1),
        seq,
        reply: reply(message, delivered),
        delivered,
      }),
    close: async () => {
      await session.shutdown()
      lifetime.abort()
    },
  }
}

// The bridge holds the line of F, a frame Claude Code has not taken, and keeps the lines behind it
// in its own queue, so the pane's plugin hands it each later Send once the line before it is
// written, on the same connection and in order, not once that line is answered: the bridge then
// holds G and H and reports them held. Each frame settles once the bridge takes its line.
test("the pane hands the bridge each queued Send while the line before it waits for its answer, in order", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"))
  const session = await pane(directory)
  try {
    for (const [index, message] of [F, G, H].entries()) session.offer(message, index + 1, 1)
    await until("G's and H's lines at the bridge while F's waits for its answer", () =>
      inbox.sends().includes(H),
    )
    expect(inbox.sends()).toEqual([F, G, H])
    expect(inbox.oneConnection()).toBe(true)
    expect(session.nats.repliesOn(session.reply(F, 1))).not.toContain("done")
    for (const message of [F, G, H]) inbox.take(message)
    for (const message of [F, G, H]) {
      expect(await session.nats.settled(session.reply(message, 1))).toBe("done")
    }
  } finally {
    await session.close()
  }
})

// The bridge answers each line by its own id. With F's and G's lines both waiting on one
// connection, an answer to G that comes first is G's: G's frame settles at it while F's still waits,
// and F's settles at its own answer after it. Pairing answers with lines by their order would take
// G's answer for F's, and fail both.
test("an answer to a later line that comes before the answer to the line ahead of it settles the later line's frame alone, by its id", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"))
  const session = await pane(directory)
  try {
    for (const [index, message] of [F, G].entries()) session.offer(message, index + 1, 1)
    await until("F's and G's lines at the bridge", () => inbox.sends().includes(G))
    expect(inbox.oneConnection()).toBe(true)
    inbox.take(G)
    expect(await session.nats.settled(session.reply(G, 1))).toBe("done")
    expect(session.nats.repliesOn(session.reply(F, 1))).not.toContain("done")
    expect(session.nats.repliesOn(session.reply(F, 1))).not.toContain("nak")
    inbox.take(F)
    expect(await session.nats.settled(session.reply(F, 1))).toBe("done")
    expect(inbox.sends()).toEqual([F, G])
  } finally {
    await session.close()
  }
})

// While G waits at the bridge behind F, a frame Claude Code reports nothing of, the bridge's
// connection ends three times before it answers either line, as the bridge's end does. The bridge
// read both lines and may still hand them to Claude Code, so each frame is offered again with no
// failure counted toward the relay's give-up: no failure notice names either, no error reply is
// posted, and each offer hands the bridge F's line and then G's. Once F settles, the bridge takes G
// once, after F, and both frames settle.
test("three ends of the bridge's connection before it answers G, queued behind a frozen F, count nothing toward G's give-up: G is never given up and is taken once, after F", async () => {
  const directory = scratch()
  const inbox = await bridge(join(directory, "inbox.sock"))
  const session = await pane(directory)
  try {
    for (let delivered = 1; delivered <= 4; delivered += 1) {
      session.offer(F, 1, delivered)
      session.offer(G, 2, delivered)
      await until(`F's and G's lines of offer ${delivered} at the bridge`, () =>
        inbox.sends().filter((message) => message === G).length === delivered ? true : undefined,
      )
      expect(inbox.sends().slice(-2)).toEqual([F, G])
      if (delivered === 4) break
      inbox.cut()
      for (const message of [F, G]) {
        expect(await session.nats.settled(session.reply(message, delivered))).toBe("nak")
        expect(session.nats.repliesOn(session.reply(message, delivered))).not.toContain(
          "refused:busy",
        )
      }
    }
    expect(inbox.notices()).toEqual([])
    inbox.take(F)
    inbox.take(G)
    for (const message of [F, G]) {
      expect(await session.nats.settled(session.reply(message, 4))).toBe("done")
    }
    expect(inbox.takes(G)).toBe(1)
    expect(inbox.notices()).toEqual([])
    expect(session.replies).toEqual([])
  } finally {
    await session.close()
  }
})

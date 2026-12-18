import { afterEach, expect, jest, test } from "bun:test"
import { once } from "node:events"
import { createServer, type Server, type Socket } from "node:net"
import { join } from "node:path"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import {
  createInboxNotifier,
  paneCardText,
  stopTurn,
  trackPaneCards,
  watchTurns,
} from "../src/legion-inbox"
import { beforeTheRowsDeadline } from "./before-the-rows-deadline"
import { waitFor } from "./channel-session-harness"

// Each inbox's unix socket stands in for the bridge's, which Go binds
// (packages/daemon/internal/claudebridge/inbox.go) and so holds to the 107 bytes a socket path holds
// on Linux (`socketPathRefusal`); Bun's own server binds past that. So it goes in a directory of its
// own, made under TMPDIR when its path fits there and under /tmp otherwise, which says so
// (`socketRoot`). The maker names a directory <prefix>-XXXXXX.
const prefix = "claude-inbox"
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("legion-inbox.test.ts's inbox", (root) =>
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

interface InboxLine {
  readonly id: string
  readonly content?: string
  readonly blocks?: readonly { readonly type: string; readonly text?: string }[]
  readonly message?: string
  readonly kind?: "stop" | "turns"
  readonly turn?: string
}

/** A stand-in for the bridge's inbox (`claudebridge/inbox.go`): it records each line and answers
 * it with `answer`. */
async function inbox(answer: (line: InboxLine, socket: Socket) => object | undefined) {
  const dir = scratch()
  const socketPath = join(dir, "inbox.sock")
  const lines: InboxLine[] = []
  const server = createServer((socket) => {
    sockets.add(socket)
    let buffered = ""
    socket.setEncoding("utf8")
    socket.on("data", (chunk: string) => {
      buffered += chunk
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const delivery = JSON.parse(buffered.slice(0, end)) as InboxLine
        buffered = buffered.slice(end + 1)
        lines.push(delivery)
        const response = answer(delivery, socket)
        if (response !== undefined) send(socket, response)
      }
    })
  })
  servers.push(server)
  server.listen(socketPath)
  await once(server, "listening")
  return { socketPath, lines }
}

function send(socket: Socket, line: object): void {
  socket.write(`${JSON.stringify(line)}\n`)
}

function notification(content: string, eventID?: string) {
  return { content, ...(eventID === undefined ? {} : { eventId: eventID }) }
}

test("writes each delivery as one line keyed by its event id and resolves on the bridge's ok", async () => {
  const { socketPath, lines } = await inbox(({ id }) => ({ id, ok: true }))
  const notifier = createInboxNotifier(socketPath)
  await notifier.notification(notification("envoy:\n  id: evt-1", "evt-1"))
  await notifier.notification(notification("envoy:\n  id: evt-2", "evt-2"))
  expect(lines).toEqual([
    { id: "evt-1", content: "envoy:\n  id: evt-1" },
    { id: "evt-2", content: "envoy:\n  id: evt-2" },
  ])
})

test("a delivery without an event id still gets an id of its own", async () => {
  const { socketPath, lines } = await inbox(({ id }) => ({ id, ok: true }))
  await createInboxNotifier(socketPath).notification(notification("plain"))
  expect(lines).toHaveLength(1)
  expect(lines[0]?.id).not.toBe("")
})

test("rejects a delivery the bridge refuses, naming its error", async () => {
  const { socketPath } = await inbox(({ id }) => ({ id, error: "the bridge is stopping" }))
  await expect(
    createInboxNotifier(socketPath).notification(notification("x", "evt-3")),
  ).rejects.toThrow("the Legion inbox refused delivery evt-3: the bridge is stopping")
})

test("rejects when no bridge listens at the socket", async () => {
  const dir = scratch()
  await expect(
    createInboxNotifier(join(dir, "absent.sock")).notification(notification("x", "evt-4")),
  ).rejects.toThrow("the Legion inbox")
})

test("a person's message names its Dispatch message on its line", async () => {
  const { socketPath, lines } = await inbox(({ id }) => ({ id, ok: true }))
  await createInboxNotifier(socketPath).notification({
    content: "person's own words",
    eventId: "evt-person",
    messageId: "dispatch-person",
  })
  expect(lines).toEqual([
    { id: "evt-person", content: "person's own words", message: "dispatch-person" },
  ])
})

// A card that delivers a person's Send names its Dispatch message for the live view alone
// (`trackPaneCards`): the bridge reads a line's `message` as a person's own turn, one a Stop may
// withdraw, and the card is no such turn. Its line is the card's text and blocks, as before.
test("a card naming the Dispatch message it delivers reaches the bridge as a card, with no message id", async () => {
  const { socketPath, lines } = await inbox(({ id }) => ({ id, ok: true }))
  const cards = trackPaneCards(createInboxNotifier(socketPath), "ses_pane")
  const content = "envoy:\n  from: dispatch\n  dispatch:\n    type: message.created"
  expect(
    await cards.card({ content, dispatchMessageId: "dispatch-send", eventId: "evt-card" }),
  ).toBe("taken")
  expect(lines).toEqual([
    {
      blocks: [
        { text: "envoy:\n  from: dispatch\n  dispatch:", type: "text" },
        { text: "    type: message.created", type: "text" },
      ],
      content,
      id: "evt-card",
    },
  ])
})

test("a stop goes on a connection of its own and resolves with the bridge's outcome", async () => {
  const delivery = Promise.withResolvers<Socket>()
  const stopped = Promise.withResolvers<Socket>()
  const { socketPath, lines } = await inbox((line, socket) => {
    if (line.kind === "stop") {
      stopped.resolve(socket)
      return { id: line.id, ok: true, outcome: "stopped", withdrawn: ["dispatch-person"] }
    }
    delivery.resolve(socket)
    return undefined
  })
  const pending = createInboxNotifier(socketPath).notification(notification("waiting", "evt-held"))
  const deliverySocket = await settled("the held delivery's socket at the bridge", delivery.promise)
  const result = stopTurn(socketPath, "bridge-turn")
  const stopSocket = await settled("the Stop on its own connection at the bridge", stopped.promise)
  const closed = once(stopSocket, "close")
  expect(stopSocket).not.toBe(deliverySocket)
  expect(lines[1]).toMatchObject({ kind: "stop", turn: "bridge-turn" })
  expect(await result).toEqual({ outcome: "stopped", withdrawn: ["dispatch-person"] })
  await settled("the close of the Stop's connection after its result", closed)
  send(deliverySocket, { id: "evt-held", ok: true })
  expect(await pending).toBe("taken")
})

test("a delivery the bridge withdrew resolves as withdrawn with the bridge's reason, not as a refusal", async () => {
  const { socketPath } = await inbox(({ id }) => ({
    id,
    ok: false,
    code: "withdrawn",
    error: "withdrawn by a stop of turn bridge-turn",
  }))
  expect(await createInboxNotifier(socketPath).notification(notification("held"))).toEqual({
    outcome: "withdrawn",
    reason: "withdrawn by a stop of turn bridge-turn",
  })
})

test("the turns watch reports each turn the bridge names", async () => {
  const connected = Promise.withResolvers<Socket>()
  const { socketPath, lines } = await inbox((line, socket) => {
    connected.resolve(socket)
    return { id: line.id, running: false }
  })
  const updates: unknown[] = []
  const unwatch = watchTurns(socketPath, (update) => {
    updates.push(update)
  })
  try {
    const socket = await settled("the turns watch's request at the bridge", connected.promise)
    const id = lines[0]?.id
    expect(lines).toEqual([{ id: expect.any(String), kind: "turns" }])
    send(socket, { id, running: true, turn: "first" })
    send(socket, { id, running: false })
    send(socket, { id, running: true, turn: "second" })
    await waitFor(async () => updates.length === 4, "the bridge turn states")
    expect(updates).toEqual([
      { running: false },
      { running: true, turn: "first" },
      { running: false },
      { running: true, turn: "second" },
    ])
    const closed = once(socket, "close")
    unwatch()
    await settled("unwatch() destroying the watch's socket", closed)
  } finally {
    unwatch()
  }
})

test("an answer for another id still rejects", async () => {
  const { socketPath } = await inbox((line) => ({
    id: "someone-else",
    ...(line.kind === "stop"
      ? { ok: true, outcome: "stopped", withdrawn: [] }
      : { ok: false, code: "withdrawn" }),
  }))
  const notifier = createInboxNotifier(socketPath)
  await expect(notifier.notification(notification("held", "evt-me"))).rejects.toThrow("evt-me")
  await expect(stopTurn(socketPath, "bridge-turn")).rejects.toThrow("id")
})

test("a turns watch drops a wrong id, reconnects with a new id, and clears a lost turn", async () => {
  const { socketPath, lines } = await inbox((line, socket) => {
    switch (lines.length) {
      case 1:
        return { id: "wrong-id", running: true, turn: "wrong-turn" }
      case 2:
        socket.end(`${JSON.stringify({ id: line.id, running: true, turn: "lost" })}\n`)
        return undefined
      default:
        return { id: line.id, running: false }
    }
  })
  const updates: unknown[] = []
  const unwatch = watchTurns(socketPath, (update) => {
    updates.push(update)
  })
  try {
    await waitFor(async () => updates.length === 3, "the watch reconnect")
    expect(updates).toEqual([{ running: true, turn: "lost" }, undefined, { running: false }])
    expect(new Set(lines.map((line) => line.id)).size).toBe(3)
  } finally {
    unwatch()
  }
})

test("a silent watch is closed at its first-answer deadline and disposal cancels its retry", async () => {
  const connected = Promise.withResolvers<Socket>()
  const { socketPath, lines } = await inbox((_line, socket) => {
    connected.resolve(socket)
    return undefined
  })
  jest.useFakeTimers()
  const updates: unknown[] = []
  const unwatch = watchTurns(socketPath, (update) => updates.push(update))
  try {
    const socket = await beforeTheRowsDeadline(
      "the silent watch's request at the bridge",
      connected.promise,
    )
    let closed = false
    const ended = once(socket, "close").then(() => {
      closed = true
    })
    jest.advanceTimersByTime(3_499)
    expect(closed).toBe(false)
    jest.advanceTimersByTime(1)
    await beforeTheRowsDeadline("the silent watch's close at its first-answer deadline", ended)
    unwatch()
    jest.advanceTimersByTime(1_000)
    expect(lines).toHaveLength(1)
    expect(updates).toEqual([])
  } finally {
    unwatch()
    jest.useRealTimers()
  }
})

// A pane card reaches Claude Code as the two text blocks the card writer split it into
// (`trackPaneCards`), and both the inbox's claim and the transcript reader join them again. The
// join reads each prompt row of that shape, live and at each history read, so its time grows with
// the row's length and no faster.
test("a pane card's two blocks join at the writer's split within 1,000 ms for 1,000,000 characters, and no other shape is a card", () => {
  const text = (value: string) => ({ text: value, type: "text" })
  const head = "envoy:\n  from: Alice"
  const tail = `  message: ${"x".repeat(1_000_000)}`
  const started = performance.now()
  const joined = paneCardText([text(head), text(tail)])
  const took = performance.now() - started

  expect(joined).toBe(`${head}\n${tail}`)
  expect(took).toBeLessThan(1_000)
  // A person's one block of the same words, a last block of two lines, a first block that opens
  // no card, an empty last block and a picture are each no card.
  expect(paneCardText([text(`${head}\n${tail}`)])).toBeUndefined()
  expect(paneCardText([text(head), text(`${tail}\n  note: more`)])).toBeUndefined()
  expect(paneCardText([text("from: Alice"), text(tail)])).toBeUndefined()
  expect(paneCardText([text(head), text("")])).toBeUndefined()
  expect(paneCardText([text(head), { type: "image" }])).toBeUndefined()
})

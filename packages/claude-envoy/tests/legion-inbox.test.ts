import { afterEach, expect, jest, test } from "bun:test"
import { once } from "node:events"
import { createServer, type Server, type Socket } from "node:net"
import { join } from "node:path"
import { settledInRealTime } from "@legion/test-fixtures/fake-clock"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import { inboxUserUUID } from "../src/inbox-uuid"
import {
  createInboxNotifier,
  InboxLegacyConflictError,
  paneCardText,
  stopTurn,
  trackPaneCards,
  watchTurns,
} from "../src/legion-inbox"
import { waitFor } from "./channel-session-harness"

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
}, 150_000)

interface InboxLine {
  readonly id: string
  readonly content?: string
  readonly uuid?: string
  readonly legacy_uuid?: string
  readonly blocks?: readonly { readonly type: string; readonly text?: string }[]
  readonly message?: string
  readonly kind?: "stop" | "turns"
  readonly turn?: string
}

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
  const notifier = createInboxNotifier(socketPath, undefined)
  await notifier.notification(notification("envoy:\n  id: evt-1", "evt-1"))
  await notifier.notification(notification("envoy:\n  id: evt-2", "evt-2"))
  expect(lines).toEqual([
    { id: "evt-1", uuid: inboxUserUUID("evt-1"), content: "envoy:\n  id: evt-1" },
    { id: "evt-2", uuid: inboxUserUUID("evt-2"), content: "envoy:\n  id: evt-2" },
  ])
})

test("a delivery without an event id still gets an id of its own", async () => {
  const { socketPath, lines } = await inbox(({ id }) => ({ id, ok: true }))
  await createInboxNotifier(socketPath, undefined).notification(notification("plain"))
  expect(lines).toHaveLength(1)
  expect(lines[0]?.id).not.toBe("")
})

test("rejects a delivery the bridge refuses, naming its error", async () => {
  const { socketPath } = await inbox(({ id }) => ({ id, error: "the bridge is stopping" }))
  await expect(
    createInboxNotifier(socketPath, undefined).notification(notification("x", "evt-3")),
  ).rejects.toThrow("the Legion inbox refused delivery evt-3: the bridge is stopping")
})

test("rejects when no bridge listens at the socket", async () => {
  const dir = scratch()
  await expect(
    createInboxNotifier(join(dir, "absent.sock"), undefined).notification(
      notification("x", "evt-4"),
    ),
  ).rejects.toThrow("the Legion inbox")
})

test("on a guarded bridge a native Send and a card of its own attempt carry one UUID despite different envelope ids and text, another attempt's card carries its own, and each names its message's tag", async () => {
  const { socketPath, lines } = await inbox(({ id }) => ({ id, ok: true }))
  const notifier = createInboxNotifier(socketPath, socketPath)
  const message = "33333333-3333-4333-8333-333333333333"
  const first = { messageId: message, attempt: 1 }
  await notifier.notification({
    content: "the person's words",
    eventId: message,
    nativeAttempt: first,
  })
  await notifier.notification({
    content: "envoy: a replay card",
    eventId: "another-envelope",
    nativeAttempt: first,
  })
  await notifier.notification({
    content: "envoy: a retry's card",
    eventId: "a-retry-envelope",
    nativeAttempt: { messageId: message, attempt: 2 },
  })
  expect(lines[1]?.uuid).toBe(lines[0]?.uuid)
  expect(lines[2]?.uuid).not.toBe(lines[0]?.uuid)
  expect(lines.map(({ uuid }) => uuid)).not.toContain(message)
  expect(lines.map((line) => line.legacy_uuid)).toEqual([message, message, message])
})

test("a line carries its attempt's own row id beside its message's tag only where the guard variable names this inbox, and the message's tag alone otherwise", async () => {
  const { socketPath, lines } = await inbox(({ id }) => ({ id, ok: true }))
  const message = "77777777-7777-4777-8777-777777777777"
  const send = {
    content: "the person's words",
    eventId: message,
    nativeAttempt: { messageId: message, attempt: 1 },
  }
  const advertised = [socketPath, undefined, "/tmp/legion-claude-0/inbox.sock", ""]
  const notifiers = advertised.map((value) => createInboxNotifier(socketPath, value))
  for (const notifier of notifiers) {
    await notifier.notification(send)
    await notifier.notification({
      content: "a retry's card",
      eventId: "retry-envelope",
      nativeAttempt: { messageId: message, attempt: 2 },
    })
  }
  expect(lines.map(({ uuid, legacy_uuid }) => ({ uuid, legacy_uuid }))).toEqual([
    { uuid: "77777777-7777-4777-8777-777777777776", legacy_uuid: message },
    { uuid: "77777777-7777-4777-8777-777777777775", legacy_uuid: message },
    { uuid: message, legacy_uuid: undefined },
    { uuid: message, legacy_uuid: undefined },
    { uuid: message, legacy_uuid: undefined },
    { uuid: message, legacy_uuid: undefined },
    { uuid: message, legacy_uuid: undefined },
    { uuid: message, legacy_uuid: undefined },
  ])
  expect(notifiers.map(({ rows }) => rows)).toEqual(["attempt", "message", "message", "message"])
})

test("a guarded line's row id is its message's tag with the low 31 bits XORed with the attempt, for attempts 1 to 2,147,483,647, and no other attempt is written", async () => {
  const { socketPath, lines } = await inbox(({ id }) => ({ id, ok: true }))
  const notifier = createInboxNotifier(socketPath, socketPath)
  const seven = "77777777-7777-4777-8777-777777777777"
  const three = "33333333-3333-4333-8333-3333f3333333"
  const vectors = [
    [seven, 1, "77777777-7777-4777-8777-777777777776"],
    [seven, 2, "77777777-7777-4777-8777-777777777775"],
    [seven, 2_147_483_647, "77777777-7777-4777-8777-777708888888"],
    [three, 1, "33333333-3333-4333-8333-3333f3333332"],
    [three, 2_147_483_647, "33333333-3333-4333-8333-33338ccccccc"],
  ] as const
  for (const [messageId, attempt] of vectors) {
    await notifier.notification({
      content: "the person's words",
      eventId: `${messageId}-${attempt}`,
      nativeAttempt: { messageId, attempt },
    })
  }
  expect(lines.map(({ uuid }) => uuid)).toEqual(vectors.map(([, , uuid]) => uuid))
  const family = (uuid: string): string =>
    `${uuid.slice(0, 28)}${Number.parseInt(uuid.slice(28), 16) >>> 31}`
  for (const [messageId, , uuid] of vectors) {
    expect(uuid).not.toBe(messageId)
    expect([uuid[14], uuid[19]]).toEqual([messageId[14], messageId[19]])
    expect(family(uuid)).toBe(family(messageId))
  }
  expect(family(seven)).not.toBe(family(three))
  for (const attempt of [0, 2_147_483_648]) {
    await expect(
      notifier.notification({
        content: "the person's words",
        eventId: `${seven}-${attempt}`,
        nativeAttempt: { messageId: seven, attempt },
      }),
    ).rejects.toThrow("outside 1..2147483647")
  }
  expect(lines).toHaveLength(vectors.length)
})

for (const code of ["legacy_unknown", "superseded"] as const) {
  test(`a guarded bridge's ${code} answer rejects with its code, apart from a refusal`, async () => {
    const { socketPath } = await inbox(({ id }) => ({
      id,
      ok: false,
      code,
      error: "an earlier release's line of this message may be the same Send",
    }))
    const sent = createInboxNotifier(socketPath, socketPath).notification({
      content: "the person's words",
      eventId: "evt-held-back",
      nativeAttempt: { messageId: "33333333-3333-4333-8333-333333333333", attempt: 1 },
    })
    await expect(sent).rejects.toHaveProperty("code", code)
    await expect(sent).rejects.toBeInstanceOf(InboxLegacyConflictError)
  })
}

test("a person's message names its Dispatch message on its line", async () => {
  const { socketPath, lines } = await inbox(({ id }) => ({ id, ok: true }))
  await createInboxNotifier(socketPath, undefined).notification({
    content: "person's own words",
    eventId: "evt-person",
    messageId: "dispatch-person",
  })
  expect(lines).toEqual([
    {
      id: "evt-person",
      uuid: inboxUserUUID("evt-person"),
      content: "person's own words",
      message: "dispatch-person",
    },
  ])
})

test("a card naming the Dispatch message it delivers reaches the bridge as a card, with no message id", async () => {
  const { socketPath, lines } = await inbox(({ id }) => ({ id, ok: true }))
  const cards = trackPaneCards(createInboxNotifier(socketPath, undefined), "ses_pane")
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
      uuid: inboxUserUUID("evt-card"),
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
  const pending = createInboxNotifier(socketPath, undefined).notification(
    notification("waiting", "evt-held"),
  )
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
  expect(
    await createInboxNotifier(socketPath, undefined).notification(notification("held")),
  ).toEqual({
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
  const notifier = createInboxNotifier(socketPath, undefined)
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
    const socket = await settledInRealTime(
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
    await settledInRealTime("the silent watch's close at its first-answer deadline", ended)
    unwatch()
    jest.advanceTimersByTime(1_000)
    expect(lines).toHaveLength(1)
    expect(updates).toEqual([])
  } finally {
    unwatch()
    jest.useRealTimers()
  }
})

// If this test fails because it is brittle, delete it.
test("a pane card's two blocks join at the writer's split within 1,000 ms for 1,000,000 characters, and no other shape is a card", () => {
  const text = (value: string) => ({ text: value, type: "text" })
  const head = "envoy:\n  from: Alice"
  const tail = `  message: ${"x".repeat(1_000_000)}`
  const started = performance.now()
  const joined = paneCardText([text(head), text(tail)])
  const took = performance.now() - started

  expect(joined).toBe(`${head}\n${tail}`)
  expect(took).toBeLessThan(1_000)
  expect(paneCardText([text(`${head}\n${tail}`)])).toBeUndefined()
  expect(paneCardText([text(head), text(`${tail}\n  note: more`)])).toBeUndefined()
  expect(paneCardText([text("from: Alice"), text(tail)])).toBeUndefined()
  expect(paneCardText([text(head), text("")])).toBeUndefined()
  expect(paneCardText([text(head), { type: "image" }])).toBeUndefined()
})

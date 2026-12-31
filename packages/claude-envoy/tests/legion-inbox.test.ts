import { afterEach, expect, jest, test } from "bun:test"
import { once } from "node:events"
import { createServer, type Server, type Socket } from "node:net"
import { join } from "node:path"
import { settledInRealTime } from "@legion/test-fixtures/fake-clock"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import {
  createInboxNotifier,
  InboxCapabilityMissingError,
  MessageUnsaidError,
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
  readonly blocks?: readonly { readonly type: string; readonly text?: string }[]
  readonly message?: string
  readonly inputUuid?: string
  readonly notSaid?: true
  readonly kind?: "stop" | "turns" | "capabilities"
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

const inputUuid = "0547e889-7355-4a40-ac5b-51e618223ee9"

function offer(id: string) {
  return { id, ok: true, capabilities: { inputUuid: true, correlatedAnswers: true } }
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

test("a person's message the bridge cannot account for resolves as not known, not as withdrawn or refused", async () => {
  const { socketPath } = await inbox(({ id }) => ({
    id,
    ok: false,
    code: "not_known",
    error: "Claude Code did not say whether it ran",
  }))
  expect(await createInboxNotifier(socketPath).notification(notification("sent"))).toEqual({
    outcome: "not-known",
    reason: "Claude Code did not say whether it ran",
  })
})

test.each([
  { where: "the bridge says that Claude Code did not say", offers: true, says: true },
  { where: "the link breaks after the line went out", offers: true, says: false },
  { where: "the link breaks before the line went out", offers: false, says: false },
])(
  "a delivery whose sender reads \"not said\" may have run where $where",
  async ({ offers, says }) => {
    const { socketPath, lines } = await inbox((line, socket) => {
      if (line.kind === "capabilities" && offers) return offer(line.id)
      if (says) return { id: line.id, ok: false, code: "not_said", error: "no word" }
      socket.destroy()
      return undefined
    })
    const sent = createInboxNotifier(socketPath).notification({
      ...notification("words", "evt-person"),
      inputUuid,
      readsNotSaid: true,
    })
    const error: unknown = await sent.catch((reason: unknown) => reason)
    expect(error).toBeInstanceOf(Error)
    expect(error instanceof MessageUnsaidError).toBe(offers)
    expect(lines.slice(1)).toEqual(
      offers ? [{ id: "evt-person", content: "words", inputUuid, notSaid: true }] : [],
    )
  },
)

test("a card whose sender reads \"not said\" waits for the bridge's capabilities", async () => {
  const { socketPath, lines } = await inbox(({ id, kind }) =>
    kind === "capabilities" ? offer(id) : { id, ok: true },
  )
  const card = { ...notification("card", "evt-card"), readsNotSaid: true } as const
  expect(await createInboxNotifier(socketPath).notification(card)).toBe("taken")
  expect(lines).toEqual([
    { id: expect.any(String), kind: "capabilities" },
    { id: "evt-card", content: "card", notSaid: true },
  ])
})

test("a negotiated inbox matches answers to deliveries by id, in any order", async () => {
  const delivered = Promise.withResolvers<Socket>()
  const { socketPath, lines } = await inbox((line, socket) => {
    if (line.kind === "capabilities") return offer(line.id)
    if (lines.length === 3) delivered.resolve(socket)
    return undefined
  })
  const notifier = createInboxNotifier(socketPath)
  expect(await notifier.capabilities()).toEqual({ inputUuid: true, correlatedAnswers: true })
  const repeat = notifier.notification({ ...notification("words", "evt-repeat"), inputUuid })
  const next = notifier.notification(notification("next", "evt-next"))
  const socket = await delivered.promise
  expect(lines.slice(1)).toEqual([
    { id: "evt-repeat", content: "words", inputUuid },
    { id: "evt-next", content: "next" },
  ])
  send(socket, { id: "evt-next", ok: true })
  expect(await next).toBe("taken")
  send(socket, { id: "evt-repeat", ok: false, code: "repeat_pending", error: "already sent" })
  expect(await repeat).toEqual({ outcome: "repeat-pending", reason: "already sent", inputUuid })
})

test("two waiting deliveries of one event each get their own answer", async () => {
  const delivered = Promise.withResolvers<Socket>()
  const { socketPath, lines } = await inbox((line, socket) => {
    if (line.kind === "capabilities") return offer(line.id)
    if (lines.length === 3) delivered.resolve(socket)
    return undefined
  })
  const notifier = createInboxNotifier(socketPath)
  await notifier.capabilities()
  const first = notifier.notification(notification("first", "evt-same"))
  const second = notifier.notification(notification("second", "evt-same"))
  const socket = await delivered.promise
  send(socket, { id: lines[2]?.id, ok: false, code: "withdrawn", error: "stopped" })
  expect(await second).toEqual({ outcome: "withdrawn", reason: "stopped" })
  send(socket, { id: lines[1]?.id, ok: true })
  expect(await first).toBe("taken")
})

test("a bridge without the capability never gets an input UUID, and still takes ordinary mail", async () => {
  const { socketPath, lines } = await inbox(({ id, kind }) =>
    kind === undefined
      ? { id, ok: true }
      : { id, ok: false, error: `the bridge reads no inbox line of kind ${kind}` },
  )
  const notifier = createInboxNotifier(socketPath)
  expect(await notifier.capabilities()).toEqual({ inputUuid: false, correlatedAnswers: false })
  await expect(
    notifier.notification({ ...notification("words", "evt-person"), inputUuid }),
  ).rejects.toBeInstanceOf(InboxCapabilityMissingError)
  expect(await notifier.notification(notification("card", "evt-card"))).toBe("taken")
  expect(lines.slice(1)).toEqual([{ id: "evt-card", content: "card" }])
})

test("a message that carries an input UUID waits for the bridge's capabilities, and later mail stays behind it", async () => {
  const asked = Promise.withResolvers<{ readonly id: string; readonly socket: Socket }>()
  const { socketPath, lines } = await inbox((line, socket) => {
    if (line.kind !== "capabilities") return { id: line.id, ok: true }
    asked.resolve({ id: line.id, socket })
    return undefined
  })
  const notifier = createInboxNotifier(socketPath)
  const person = notifier.notification({ ...notification("words", "evt-person"), inputUuid })
  const card = notifier.notification(notification("card", "evt-card"))
  const { id, socket } = await asked.promise
  expect(lines).toHaveLength(1)
  send(socket, offer(id))
  expect(await Promise.all([person, card])).toEqual(["taken", "taken"])
  expect(lines.slice(1).map((line) => line.id)).toEqual(["evt-person", "evt-card"])
})

test("an inbox that offered nothing still refuses an answer out of order", async () => {
  const { socketPath } = await inbox(({ id }) =>
    id === "evt-second" ? { id, ok: true } : undefined,
  )
  const notifier = createInboxNotifier(socketPath)
  const results = await Promise.allSettled([
    notifier.notification(notification("first", "evt-first")),
    notifier.notification(notification("second", "evt-second")),
  ])
  expect(results.map((result) => result.status)).toEqual(["rejected", "rejected"])
})

test("a lost inbox rejects each delivery it owed, and the next connection asks for capabilities first", async () => {
  const { socketPath, lines } = await inbox((line, socket) => {
    if (line.kind !== "capabilities") return { id: line.id, ok: true }
    if (lines.length > 1) return offer(line.id)
    socket.destroy()
    return undefined
  })
  const notifier = createInboxNotifier(socketPath)
  const lost = await Promise.allSettled([
    notifier.notification({ ...notification("words", "evt-person"), inputUuid }),
    notifier.notification(notification("card", "evt-card")),
  ])
  expect(lost.map((result) => result.status)).toEqual(["rejected", "rejected"])
  expect(await notifier.notification(notification("after", "evt-after"))).toBe("taken")
  expect(lines.map((line) => line.kind ?? line.id)).toEqual([
    "capabilities",
    "capabilities",
    "evt-after",
  ])
})

function personsMessage(name: string) {
  return { ...notification(`words of ${name}`, `evt-${name}`), messageId: name, inputUuid }
}

test.each([
  { outcome: "stopped", ends: "withdrawn", reached: ["evt-card"] },
  { outcome: "nothing", ends: "taken", reached: ["evt-person", "evt-card"] },
  { outcome: "not_taken", ends: "taken", reached: ["evt-person", "evt-card"] },
] as const)(
  "a person's message that waits for the bridge's capabilities is $ends by a Stop that the bridge answers with $outcome, and the card behind it goes on",
  async ({ outcome, ends, reached }) => {
    const asked = Promise.withResolvers<{ readonly id: string; readonly socket: Socket }>()
    const stopping = Promise.withResolvers<{ readonly id: string; readonly socket: Socket }>()
    const { socketPath, lines } = await inbox((line, socket) => {
      if (line.kind === "capabilities") asked.resolve({ id: line.id, socket })
      else if (line.kind === "stop") stopping.resolve({ id: line.id, socket })
      else return { id: line.id, ok: true }
      return undefined
    })
    const notifier = createInboxNotifier(socketPath)
    const person = notifier.notification(personsMessage("person"))
    const card = notifier.notification(notification("card", "evt-card"))
    const capabilities = await asked.promise
    const stopped = notifier.stopTurn("bridge-turn")
    const stop = await stopping.promise
    send(capabilities.socket, offer(capabilities.id))
    await notifier.capabilities()
    const withdrawn = outcome === "stopped" ? { withdrawn: [] } : {}
    send(stop.socket, { id: stop.id, ok: true, outcome, ...withdrawn })
    expect(await stopped).toEqual(
      outcome === "stopped" ? { outcome, withdrawn: ["person"] } : { outcome },
    )
    expect(await person).toEqual(
      ends === "taken" ? "taken" : { outcome: "withdrawn", reason: expect.any(String) },
    )
    expect(await card).toBe("taken")
    expect(lines.filter((line) => line.kind === undefined).map((line) => line.id)).toEqual([
      ...reached,
    ])
  },
)

test.each([
  {
    says: "that this input is withdrawn",
    ends: "withdrawn",
    answer: { withdrawn: ["person"], withdrawnInputs: [inputUuid] },
  },
  { says: "nothing of the message", ends: "not-known", answer: { withdrawn: [] } },
  {
    says: "that another attempt of the message is withdrawn",
    ends: "not-known",
    answer: { withdrawn: ["person"], withdrawnInputs: ["another input"] },
  },
])(
  "a person's card that repeats an input and waits for the bridge's capabilities is $ends by a Stop whose answer says $says",
  async ({ answer, ends }) => {
    const asked = Promise.withResolvers<{ readonly id: string; readonly socket: Socket }>()
    const { socketPath, lines } = await inbox((line, socket) => {
      if (line.kind === "stop") return { id: line.id, ok: true, outcome: "stopped", ...answer }
      if (line.kind !== "capabilities") return { id: line.id, ok: true }
      asked.resolve({ id: line.id, socket })
      return undefined
    })
    const notifier = createInboxNotifier(socketPath)
    const capabilities = notifier.capabilities()
    const card = notifier.notification({
      ...notification("card", "evt-card"),
      messageId: "person",
      repeats: inputUuid,
    })
    const { id, socket } = await asked.promise
    expect(await notifier.stopTurn("bridge-turn")).toEqual({ outcome: "stopped", ...answer })
    expect(await card).toEqual({ outcome: ends, reason: expect.any(String) })
    send(socket, offer(id))
    await capabilities
    expect(await notifier.notification(notification("next", "evt-next"))).toBe("taken")
    expect(lines.filter((line) => line.kind === undefined).map((line) => line.id)).toEqual([
      "evt-next",
    ])
  },
)

test("a Stop reaches the bridge after the link of the deliveries broke", async () => {
  const { socketPath } = await inbox((line, socket) => {
    if (line.kind === "stop") return { id: line.id, ok: true, outcome: "nothing" }
    socket.destroy()
    return undefined
  })
  const notifier = createInboxNotifier(socketPath)
  await expect(notifier.notification(notification("card", "evt-card"))).rejects.toThrow("closed")
  expect(await notifier.stopTurn("bridge-turn")).toEqual({ outcome: "nothing" })
})

test("a Stop that the bridge refuses leaves the deliveries before it their answers", async () => {
  const waiting = Promise.withResolvers<{ readonly id: string; readonly socket: Socket }>()
  const { socketPath } = await inbox((line, socket) => {
    if (line.kind === "capabilities") return offer(line.id)
    if (line.kind === "stop") return { id: line.id, ok: false, error: "Claude Code has exited" }
    waiting.resolve({ id: line.id, socket })
    return undefined
  })
  const notifier = createInboxNotifier(socketPath)
  await notifier.capabilities()
  const card = notifier.notification(notification("card", "evt-card"))
  await expect(notifier.stopTurn("bridge-turn")).rejects.toThrow("Claude Code has exited")
  const { id, socket } = await waiting.promise
  send(socket, { id, ok: true })
  expect(await card).toBe("taken")
})

const BRIDGE_OWES_MAX = 64

async function readingBridge() {
  const unread = new Map<Socket, InboxLine[]>()
  const queued: { readonly line: InboxLine; readonly socket: Socket }[] = []
  const lagging = new Set<Socket>()
  const take = (line: InboxLine, socket: Socket): void => {
    if (line.kind === "capabilities") send(socket, offer(line.id))
    else if (line.kind === undefined) queued.push({ line, socket })
    else {
      const withdrawn = queued.splice(0).map((held) => {
        send(held.socket, { id: held.line.id, ok: false, code: "withdrawn", error: "stopped" })
        return held.line.message
      })
      send(socket, { id: line.id, ok: true, outcome: "stopped", withdrawn })
    }
  }
  const read = (socket: Socket): void => {
    const lines = unread.get(socket) ?? []
    while (!lagging.has(socket)) {
      if (queued.filter((held) => held.socket === socket).length === BRIDGE_OWES_MAX) return
      const line = lines.shift()
      if (line === undefined) return
      take(line, socket)
    }
  }
  const { socketPath, lines } = await inbox((line, socket) => {
    unread.set(socket, [...(unread.get(socket) ?? []), line])
    read(socket)
    return undefined
  })
  return {
    socketPath,
    lines,
    queued,
    lag() {
      for (const socket of unread.keys()) lagging.add(socket)
    },
    catchUp() {
      lagging.clear()
      for (const socket of unread.keys()) read(socket)
    },
  }
}

test("a Stop reaches more of the person's messages than the bridge reads at one time", async () => {
  const { socketPath, queued } = await readingBridge()
  const notifier = createInboxNotifier(socketPath)
  await notifier.capabilities()
  const names = Array.from({ length: BRIDGE_OWES_MAX + 6 }, (_, index) => `person-${index}`)
  const sent = names.map((name) => notifier.notification(personsMessage(name)))
  await waitFor(async () => queued.length >= BRIDGE_OWES_MAX - 1, "the bridge's full queue")
  expect(await notifier.stopTurn("bridge-turn")).toEqual({ outcome: "stopped", withdrawn: names })
  for (const outcome of await Promise.all(sent)) {
    expect(outcome).toMatchObject({ outcome: "withdrawn" })
  }
})

test("a Stop goes behind a person's message that the bridge has not read yet", async () => {
  const { socketPath, queued, lines, lag, catchUp } = await readingBridge()
  const notifier = createInboxNotifier(socketPath)
  await notifier.capabilities()
  const first = notifier.notification(personsMessage("first"))
  await waitFor(async () => queued.length === 1, "the first message in the bridge's queue")
  lag()
  const second = notifier.notification(personsMessage("second"))
  const stopped = notifier.stopTurn("bridge-turn")
  await waitFor(async () => lines.some((line) => line.kind === "stop"), "the stop line")
  catchUp()
  expect(await stopped).toEqual({ outcome: "stopped", withdrawn: ["first", "second"] })
  for (const sent of [first, second]) expect(await sent).toMatchObject({ outcome: "withdrawn" })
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

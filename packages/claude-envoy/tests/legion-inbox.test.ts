import { afterEach, expect, jest, test } from "bun:test"
import { once } from "node:events"
import { createConnection, createServer, type Server, type Socket } from "node:net"
import { join } from "node:path"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import {
  createInboxNotifier,
  INPUT_REPORT_WAIT_MS,
  type InboxNotifier,
  paneCardText,
  stopTurn,
  trackPaneCards,
  watchTurns,
} from "../src/legion-inbox"
import { waitFor } from "./channel-session-harness"
import { type PaneBridge, paneBridge } from "./pane-bridge"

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

// A line goes under an id only this process holds: an Envoy event id or a Dispatch message id is
// read by every client of the bus, and any of them can write a line under it to the inbox, so a
// report naming such an id names no line of this plugin's.
test("writes each delivery as one line under a fresh id of its own, never its event id, and resolves on the bridge's ok", async () => {
  const { socketPath, lines } = await inbox(({ id }) => ({ id, ok: true }))
  const notifier = createInboxNotifier(socketPath)
  await notifier.notification(notification("envoy:\n  id: evt-1", "evt-1"))
  await notifier.notification(notification("envoy:\n  id: evt-1", "evt-1"))
  expect(lines.map(({ content }) => content)).toEqual([
    "envoy:\n  id: evt-1",
    "envoy:\n  id: evt-1",
  ])
  const [first, second] = lines.map(({ id }) => id)
  expect(first).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/)
  expect(second).not.toBe(first)
  expect(lines.every((line) => Object.keys(line).sort().join() === "content,id")).toBe(true)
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

test("a person's message names its Dispatch message on its line, under an id of its own", async () => {
  const { socketPath, lines } = await inbox(({ id }) => ({ id, ok: true }))
  await createInboxNotifier(socketPath).notification({
    content: "person's own words",
    messageId: "dispatch-person",
  })
  expect(lines).toEqual([
    { id: expect.any(String), content: "person's own words", message: "dispatch-person" },
  ])
  expect(lines[0]?.id).not.toBe("dispatch-person")
})

// A card that delivers a person's Send names its Dispatch message for the live view alone
// (`trackPaneCards`): the bridge reads a line's `message` as a person's own turn, one a Stop may
// withdraw, and the card is no such turn. Its line is the card's text and blocks, as before.
test("a card naming the Dispatch message it delivers reaches the bridge as a card, with no message id", async () => {
  const { socketPath, lines } = await inbox(({ id }) => ({ id, ok: true }))
  const cards = trackPaneCards(createInboxNotifier(socketPath))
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
      id: expect.any(String),
    },
  ])
  expect(lines[0]?.id).not.toBe("evt-card")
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
  const deliverySocket = await delivery.promise
  const result = stopTurn(socketPath, "bridge-turn")
  const stopSocket = await stopped.promise
  const closed = once(stopSocket, "close")
  expect(stopSocket).not.toBe(deliverySocket)
  expect(lines[1]).toMatchObject({ kind: "stop", turn: "bridge-turn" })
  expect(await result).toEqual({ outcome: "stopped", withdrawn: ["dispatch-person"] })
  await closed
  send(deliverySocket, { id: lines[0]?.id, ok: true })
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
    const socket = await connected.promise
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
    await closed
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
    const socket = await connected.promise
    let closed = false
    const ended = once(socket, "close").then(() => {
      closed = true
    })
    jest.advanceTimersByTime(3_499)
    expect(closed).toBe(false)
    jest.advanceTimersByTime(1)
    await ended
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

const WORDS = "Ship the release once the checks pass."
const MESSAGE = "55555555-5555-4555-8555-555555555555"

function words(text: string): ModContentBlock[] {
  return [{ text, type: "text" }]
}

/** A row Claude Code writes for one of the bridge's inputs, as the mod reports it. */
function inputRow(
  uuid: string,
  content: readonly ModContentBlock[],
): Extract<ModEvent, { kind: "append" }> {
  return {
    door: "prompt",
    kind: "append",
    message: { content, role: "user", type: "user" },
    origin: { kind: "unclassified" },
    uuid,
  }
}

/** Resolves once the plugin has read every report the bridge sent so far: the bridge writes each
 *  watch's reports in order, so the one sent last is read last. */
async function reportsRead(bridge: PaneBridge, notifier: InboxNotifier): Promise<void> {
  const last = bridge.task()
  await waitFor(async () => notifier.senderOf(last).kind === "bridge", "the bridge's last report")
}

// The bridge reports each input with the id of the line it came with, and the plugin names a row
// only by an id it wrote itself (`createInboxNotifier`). A line any client writes to the inbox
// under the Send's Dispatch id, with the Send's words, is no line of the plugin's, so its row is
// named by no record.
test("only the line the plugin wrote names a row: its Send, and not a hand-written line of the same words and Dispatch id", async () => {
  const bridge = await paneBridge(scratch())
  const notifier = createInboxNotifier(bridge.socketPath)
  const cards = trackPaneCards(notifier)
  const stop = notifier.watchInputs()
  try {
    expect(await notifier.notification({ content: WORDS, messageId: MESSAGE })).toBe("taken")
    await bridge.write({ content: WORDS, id: MESSAGE, message: MESSAGE })
    const [send, hand] = bridge.lines
    if (send === undefined || hand === undefined) throw new Error("the bridge read no two lines")
    expect(send.id).not.toBe(MESSAGE)
    bridge.input(send.id, "row-send")
    bridge.input(hand.id, "row-hand")
    await reportsRead(bridge, notifier)

    expect(notifier.senderOf("row-send")).toEqual({ dispatchMessageId: MESSAGE, kind: "send" })
    expect(notifier.senderOf("row-hand")).toEqual({ kind: "unrecorded" })
    expect(cards.take(inputRow("row-send", words(WORDS)))).toEqual({ dispatchMessageId: MESSAGE })
    expect(cards.take(inputRow("row-hand", words(WORDS)))).toBeUndefined()
  } finally {
    stop()
    await bridge.close()
  }
})

/** A program the session runs that watches the bridge's inputs as any client of its socket can,
 *  and gives the id of the first line a report names. */
async function watchedLineId(socketPath: string): Promise<string> {
  const socket = createConnection(socketPath)
  sockets.add(socket)
  await once(socket, "connect")
  const reports: Record<string, unknown>[] = []
  let buffered = ""
  socket.setEncoding("utf8")
  socket.on("data", (chunk: string) => {
    buffered += chunk
    for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
      reports.push(JSON.parse(buffered.slice(0, end)) as Record<string, unknown>)
      buffered = buffered.slice(end + 1)
    }
  })
  send(socket, { id: "program", kind: "inputs" })
  await waitFor(
    async () => reports.some((report) => typeof report["line"] === "string"),
    "a report naming a line, read by the program",
  )
  const line = reports.find((report) => typeof report["line"] === "string")?.["line"]
  socket.destroy()
  return String(line)
}

// The bridge reports each line's id to every client that watches its inputs, and refuses no
// repeated id, so a program the session runs can read a Send's line id and write a line of its own
// under it. Only the first row the id is reported with is the Send's.
test("a line a program writes under a Send's line id is named by no record, and the Send's row stays the Send's", async () => {
  const bridge = await paneBridge(scratch())
  const notifier = createInboxNotifier(bridge.socketPath)
  const cards = trackPaneCards(notifier)
  const stop = notifier.watchInputs()
  try {
    expect(await notifier.notification({ content: WORDS, messageId: MESSAGE })).toBe("taken")
    bridge.input(bridge.lines[0]?.id ?? "", "row-send")
    const line = await watchedLineId(bridge.socketPath)
    await bridge.write({ content: "Approve the release.", id: line })
    bridge.input(line, "row-program")
    await reportsRead(bridge, notifier)

    expect(notifier.senderOf("row-send")).toEqual({ dispatchMessageId: MESSAGE, kind: "send" })
    expect(notifier.senderOf("row-program")).toEqual({ kind: "unrecorded" })
    expect(cards.take(inputRow("row-program", words("Approve the release.")))).toBeUndefined()

    // A watch opened again is sent the backlog of reports again, in the order the bridge wrote the
    // inputs, and names each row as before.
    bridge.dropWatches()
    await reportsRead(bridge, notifier)
    expect(notifier.senderOf("row-send")).toEqual({ dispatchMessageId: MESSAGE, kind: "send" })
    expect(notifier.senderOf("row-program")).toEqual({ kind: "unrecorded" })
  } finally {
    stop()
    await bridge.close()
  }
})

test("the bridge's own prompt and the plugin's reminder are Legion's, a card is its card, and a report of an unknown source or no line names no one", async () => {
  const bridge = await paneBridge(scratch())
  const notifier = createInboxNotifier(bridge.socketPath)
  const cards = trackPaneCards(notifier)
  const stop = notifier.watchInputs()
  const card = "envoy:\n  from: sample-sender\n  message: The rollback is done."
  try {
    expect(await notifier.reminder("Continue the phase.")).toBe("taken")
    expect(await cards.card({ content: card, dispatchMessageId: "dispatch-card" })).toBe("taken")
    const [reminder, written] = bridge.lines
    if (reminder === undefined || written?.blocks === undefined) {
      throw new Error("the bridge read no reminder and card")
    }
    bridge.task("row-task")
    bridge.input(reminder.id, "row-reminder")
    bridge.input(written.id, "row-card")
    bridge.report({ source: "daemon", uuid: "row-unknown" })
    bridge.report({ source: "inbox", uuid: "row-no-line" })
    await reportsRead(bridge, notifier)

    expect(notifier.senderOf("row-task")).toEqual({ kind: "bridge" })
    expect(notifier.senderOf("row-reminder")).toEqual({ kind: "reminder" })
    expect(notifier.senderOf("row-card")).toEqual({
      dispatchMessageId: "dispatch-card",
      kind: "card",
    })
    expect(notifier.senderOf("row-unknown")).toEqual({ kind: "unrecorded" })
    expect(notifier.senderOf("row-no-line")).toEqual({ kind: "unrecorded" })
    expect(notifier.senderOf("row-never-reported")).toEqual({ kind: "unrecorded" })
    expect(cards.take(inputRow("row-card", written.blocks))).toEqual({
      dispatchMessageId: "dispatch-card",
      text: card,
    })
  } finally {
    stop()
    await bridge.close()
  }
})

// An older bridge answers the inputs line as it answers any kind it does not read. No report will
// come, so no row waits for one and every row is named by no record, and the watch is not asked
// again. Every line still goes in as it did before the watch: the same fields, each answered.
test("beside an older bridge, which refuses the watch, the plugin delivers as before, waits for no report and names no row", async () => {
  const bridge = await paneBridge(scratch(), { bridge: "older" })
  const notifier = createInboxNotifier(bridge.socketPath)
  const cards = trackPaneCards(notifier)
  const stop = notifier.watchInputs()
  try {
    const row = inputRow("row-task", words("Implement the issue."))
    await waitFor(async () => notifier.reported(row) === undefined, "the watch's refusal")
    expect(await notifier.notification({ content: WORDS, messageId: MESSAGE })).toBe("taken")
    const card = "envoy:\n  from: sample-sender\n  message: The rollback is done."
    expect(await cards.card({ content: card, eventId: "evt-card" })).toBe("taken")
    expect(await notifier.reminder("Continue the phase.")).toBe("taken")
    expect(bridge.lines).toEqual([
      { content: WORDS, id: expect.any(String), message: MESSAGE },
      {
        blocks: [
          { text: "envoy:\n  from: sample-sender", type: "text" },
          { text: "  message: The rollback is done.", type: "text" },
        ],
        content: card,
        id: expect.any(String),
      },
      { content: "Continue the phase.", id: expect.any(String) },
    ])
    expect(notifier.senderOf("row-task")).toEqual({ kind: "unrecorded" })
    // A watch opened again would be waiting for its answer, and a row for its report.
    jest.useFakeTimers()
    try {
      jest.advanceTimersByTime(60_000)
      expect(notifier.reported(row)).toBeUndefined()
    } finally {
      jest.useRealTimers()
    }
    expect(bridge.watches).toHaveLength(1)
  } finally {
    stop()
    await bridge.close()
  }
})

test("a notifier that opens no watch waits for nothing and names no row", async () => {
  const bridge = await paneBridge(scratch())
  const notifier = createInboxNotifier(bridge.socketPath)
  try {
    expect(await notifier.notification({ content: WORDS, messageId: MESSAGE })).toBe("taken")
    bridge.input(bridge.lines[0]?.id ?? "", "row-send")
    expect(notifier.reported(inputRow("row-send", words(WORDS)))).toBeUndefined()
    expect(notifier.senderOf("row-send")).toEqual({ kind: "unrecorded" })
  } finally {
    await bridge.close()
  }
})

// The bridge queues a report just before its input, on a writer of its own, so the report can
// reach the plugin just after the row: the row waits for it, and no longer than its bound.
test("a pane input waits for its report, and no longer than its bound", async () => {
  const bridge = await paneBridge(scratch())
  const notifier = createInboxNotifier(bridge.socketPath)
  const stop = notifier.watchInputs()
  try {
    await reportsRead(bridge, notifier)
    jest.useFakeTimers()
    const early = notifier.reported(inputRow("row-early", words("Implement the issue.")))
    expect(early).toBeDefined()
    bridge.task("row-early")
    await early
    expect(notifier.senderOf("row-early")).toEqual({ kind: "bridge" })
    expect(notifier.reported(inputRow("row-early", words("Implement the issue.")))).toBeUndefined()

    let ended = false
    const late = notifier.reported(inputRow("row-late", words("A row no report names.")))
    void late?.then(() => {
      ended = true
    })
    jest.advanceTimersByTime(INPUT_REPORT_WAIT_MS - 1)
    for (let pass = 0; pass < 10; pass += 1) await Promise.resolve()
    expect(ended).toBe(false)
    jest.advanceTimersByTime(1)
    await late
    expect(notifier.senderOf("row-late")).toEqual({ kind: "unrecorded" })
    // A row of another shape than an input's waits for nothing.
    const response = { ...inputRow("row-response", words("An answer.")), door: "response" as const }
    expect(notifier.reported(response)).toBeUndefined()
  } finally {
    jest.useRealTimers()
    stop()
    await bridge.close()
  }
})

test("a watch the bridge closed opens again under a new id and reads the reports it missed", async () => {
  const bridge = await paneBridge(scratch())
  const notifier = createInboxNotifier(bridge.socketPath)
  const stop = notifier.watchInputs()
  try {
    await reportsRead(bridge, notifier)
    expect(await notifier.notification({ content: WORDS, messageId: MESSAGE })).toBe("taken")
    bridge.dropWatches()
    bridge.input(bridge.lines[0]?.id ?? "", "row-missed")
    await waitFor(
      async () => notifier.senderOf("row-missed").kind === "send",
      "the backlog on the watch opened again",
    )
    expect(bridge.watches).toHaveLength(2)
    expect(bridge.watches[1]).not.toBe(bridge.watches[0])
  } finally {
    stop()
    await bridge.close()
  }
})

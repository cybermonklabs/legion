import { afterEach, expect, test } from "bun:test"
import { once } from "node:events"
import { readFileSync, writeFileSync } from "node:fs"
import { createServer, type Server, type Socket } from "node:net"
import { join, resolve } from "node:path"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { ChannelNotification, ChannelNotificationOutcome } from "../src/envoy-channel-server"
import {
  type BridgeStopOutcome,
  type BridgeTurn,
  createInboxNotifier,
  handoffRefusedAck,
  INBOX_ATTEMPT_ROWS_VARIABLE,
  INBOX_RECEIPTS_VARIABLE,
  INBOX_STOP_VARIABLE,
  INBOX_VARIABLE,
  INBOX_WAITING_VARIABLE,
  InboxDropError,
  InboxLegacyConflictError,
  ReceiptLineSchema,
  receiptAck,
  stopTurn,
  watchTurns,
} from "../src/legion-inbox"
import { waitFor } from "./channel-session-harness"

// The daemon's Claude Code bridge copies the inbox protocol into Go
// (packages/daemon/internal/claudebridge: inbox.go, receipts.go, evidence.go, stop.go), and its
// TestInboxProtocolReadsTheContractsFixture serves and writes every line of the same fixture:
// a change of a word or member on either side that the other does not follow is red on the side
// that did not move. `UPDATE_FIXTURES=1` writes the fixture's variables, lines and acks again from
// what this plugin writes now.

type Line = Record<string, unknown> & { readonly id: string }

interface Protocol {
  readonly variables: Record<string, string>
  readonly lines: Record<string, Line>
  readonly answers: Record<string, Line>
  readonly stop_answers: Record<string, Line>
  readonly turn_states: Record<string, Line>
  readonly receipt_lines: Record<string, Line>
  readonly acks: Record<string, Line>
}

const FIXTURE = resolve(import.meta.dir, "../../contracts/fixtures/legion-inbox-protocol.json")
const fixture = JSON.parse(readFileSync(FIXTURE, "utf8")) as Protocol

const prefix = "claude-protocol"
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("legion-inbox-protocol.test.ts's inbox", (root) =>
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

/** A stand-in for the bridge's inbox that records every line and answers it with `answer`. */
async function inbox(answer: (line: Line) => object | undefined) {
  const socketPath = join(scratch(), "inbox.sock")
  const lines: Line[] = []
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
        const response = answer(line)
        if (response !== undefined) socket.write(`${JSON.stringify(response)}\n`)
      }
    })
  })
  servers.push(server)
  server.listen(socketPath)
  await once(server, "listening")
  return { socketPath, lines }
}

/** A notifier of a bridge that advertises every line this protocol holds. */
function notifierAt(socketPath: string) {
  const lifetime = new AbortController()
  lifetimes.push(lifetime)
  return createInboxNotifier(socketPath, socketPath, socketPath, {
    signal: lifetime.signal,
    waiting: socketPath,
    reopenAfter: () => () => undefined,
  })
}

const delivery = fixture.lines["delivery"] as Line & {
  readonly content: string
  readonly blocks: NonNullable<ChannelNotification["blocks"]>
  readonly message: string
  readonly published_at: string
  readonly wait_start: string
  readonly stored_at: string
}
const attempt = { messageId: delivery.message, attempt: 2 }

/** The person's Send every delivery line and answer of the fixture is of. */
const send: ChannelNotification = {
  content: delivery.content,
  blocks: delivery.blocks,
  eventId: delivery.id,
  messageId: delivery.message,
  nativeAttempt: attempt,
  publishedAt: delivery.published_at,
  waitStart: delivery.wait_start,
  storedAt: delivery.stored_at,
}

test("the variables, the lines and the acks are what this plugin writes", async () => {
  const { socketPath, lines } = await inbox((line) => {
    if (line["kind"] === undefined) return { id: line.id, ok: true }
    if (line["kind"] === "stop") return { id: line.id, ok: true, outcome: "nothing" }
    if (line["kind"] === "turns") return { id: line.id, running: false }
    return undefined
  })
  const notifier = notifierAt(socketPath)
  await notifier.notification(send)
  await notifier.receipts?.rowSeen(attempt)
  const unannounce = notifier.announce?.({
    id: delivery.id,
    nativeAttempt: attempt,
    waitStart: delivery.wait_start,
    reason: "undecided_input",
  })
  await stopTurn(socketPath, "turn-1")
  const watched = Promise.withResolvers<void>()
  const unwatch = watchTurns(socketPath, () => watched.resolve())
  await watched.promise
  unwatch()
  const kinds = ["waiting", "turns", "stop", "receipts"]
  await waitFor(
    async () => kinds.every((kind) => lines.some((line) => line["kind"] === kind)),
    "a line of each kind",
  )
  unannounce?.()
  const one = (kind: string): Line => {
    const found = lines.filter((line) => line["kind"] === kind)
    expect(found).toHaveLength(1)
    return found[0] as Line
  }
  const handoff = ReceiptLineSchema.parse(fixture.receipt_lines["handoff"])
  if (handoff.kind !== "handoff") throw new Error("the fixture's handoff line is of another kind")
  const written = {
    variables: {
      inbox: INBOX_VARIABLE,
      stop: INBOX_STOP_VARIABLE,
      attempt_rows: INBOX_ATTEMPT_ROWS_VARIABLE,
      receipts: INBOX_RECEIPTS_VARIABLE,
      waiting: INBOX_WAITING_VARIABLE,
    },
    lines: {
      delivery: lines.find((line) => line["kind"] === undefined && line["row_seen"] === undefined),
      row_seen: lines.find((line) => line["row_seen"] === true),
      waiting: one("waiting"),
      // Each of these lines names an id of its own the plugin draws at random.
      turns: { ...one("turns"), id: fixture.lines["turns"]?.id },
      stop: { ...one("stop"), id: fixture.lines["stop"]?.id },
      receipts: { ...one("receipts"), id: fixture.lines["receipts"]?.id },
    },
    acks: {
      ...Object.fromEntries(
        Object.entries(fixture.receipt_lines).map(([kind, line]) => [
          kind,
          receiptAck(ReceiptLineSchema.parse(line)),
        ]),
      ),
      handoff_refused: handoffRefusedAck(handoff),
    },
  }
  if (process.env["UPDATE_FIXTURES"] === "1") {
    writeFileSync(FIXTURE, `${JSON.stringify({ ...fixture, ...written }, null, 2)}\n`)
  }
  expect<unknown>(written).toEqual({
    variables: fixture.variables,
    lines: fixture.lines,
    acks: fixture.acks,
  })
})

test("the fixture holds a line of every kind the plugin reads on its receipts connection", () => {
  const kinds = ReceiptLineSchema.options.map((option) => option.shape.kind.value)
  expect(Object.keys(fixture.receipt_lines).sort()).toEqual(kinds.sort())
})

for (const [kind, line] of Object.entries(fixture.receipt_lines)) {
  test(`the plugin reads every member of the ${kind} receipts line`, () => {
    expect(ReceiptLineSchema.parse(line)).toEqual(line as never)
  })
}

/** What the plugin makes of each answer of the fixture, on the line of the fixture's Send, or for
 *  frame_unrecorded, which the bridge holds of an agent's message alone, of that message. */
const readings: Record<
  string,
  (outcome: Promise<ChannelNotificationOutcome>, answer: Line) => Promise<void>
> = {
  taken: async (outcome) => expect(await outcome).toBe("taken"),
  undecided: async (outcome) =>
    expect(await outcome).toMatchObject({ outcome: "held", code: "undecided" }),
  take_unrecorded: async (outcome) =>
    expect(await outcome).toMatchObject({ outcome: "held", code: "take_unrecorded" }),
  frame_unrecorded: async (outcome) =>
    expect(await outcome).toMatchObject({ outcome: "held", code: "frame_unrecorded" }),
  legacy_unknown: async (outcome) => conflict(outcome, "legacy_unknown", undefined),
  superseded: async (outcome) => conflict(outcome, "superseded", undefined),
  transcript_unread: async (outcome, answer) =>
    conflict(outcome, "transcript_unread", answer["taken"]),
  withdrawn: async (outcome, answer) =>
    expect(await outcome).toEqual({ outcome: "withdrawn", reason: answer["error"] as string }),
  dropped_by_hook: async (outcome) => dropped(outcome, "hook"),
  dropped_at_prompt_check: async (outcome) => dropped(outcome, "prompt_check"),
}

async function conflict(
  outcome: Promise<ChannelNotificationOutcome>,
  code: string,
  taken: unknown,
): Promise<void> {
  const error = await outcome.then(
    () => undefined,
    (thrown: unknown) => thrown,
  )
  expect(error).toBeInstanceOf(InboxLegacyConflictError)
  expect((error as InboxLegacyConflictError).code).toBe(code)
  expect((error as InboxLegacyConflictError).taken).toEqual(taken as never)
}

async function dropped(outcome: Promise<ChannelNotificationOutcome>, drop: string): Promise<void> {
  const error = await outcome.then(
    () => undefined,
    (thrown: unknown) => thrown,
  )
  expect(error).toBeInstanceOf(InboxDropError)
  expect((error as InboxDropError).drop).toBe(drop as never)
}

test("the fixture holds each answer the plugin reads, and no other", () => {
  expect(Object.keys(fixture.answers).sort()).toEqual(Object.keys(readings).sort())
})

for (const [name, answer] of Object.entries(fixture.answers)) {
  test(`the plugin reads the ${name} answer`, async () => {
    const { socketPath } = await inbox((line) => (line["kind"] === undefined ? answer : undefined))
    const notification =
      name === "frame_unrecorded" ? { content: send.content, eventId: delivery.id } : send
    await readings[name]?.(notifierAt(socketPath).notification(notification), answer)
  })
}

for (const [name, answer] of Object.entries(fixture.stop_answers)) {
  test(`the plugin reads the ${name} answer to a stop`, async () => {
    const { socketPath } = await inbox((line) => ({ ...answer, id: line.id }))
    const { outcome, withdrawn } = answer as unknown as {
      outcome: BridgeStopOutcome["outcome"]
      withdrawn?: string[]
    }
    const expected = (
      withdrawn === undefined ? { outcome } : { outcome, withdrawn }
    ) as BridgeStopOutcome
    expect(await stopTurn(socketPath, "turn-1")).toEqual(expected)
  })
}

for (const [name, state] of Object.entries(fixture.turn_states)) {
  test(`the plugin reads the ${name} turn state`, async () => {
    const { socketPath } = await inbox((line) => ({ ...state, id: line.id }))
    const reported = Promise.withResolvers<BridgeTurn | undefined>()
    const unwatch = watchTurns(socketPath, (turn) => reported.resolve(turn))
    const expected: BridgeTurn =
      state["running"] === true
        ? { running: true, turn: state["turn"] as string }
        : { running: false }
    expect(await reported.promise).toEqual(expected)
    unwatch()
  })
}

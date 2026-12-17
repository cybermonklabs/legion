/**
 * What the plugin decides from Dispatch's answers about a held Send (c-held-status-view's M1, the
 * plugin's arm, and Unknown-reason). The plugin reads the accept, `/recover` and written answers,
 * and a `message.delivery` event, through `@legion/envoy-client`'s `DispatchClient` and its
 * readers, which the contracts package's types build, so the stand-in Dispatch here is that client
 * over a fetch whose every answer is a value of the contracts type the route answers
 * (`AcceptedMessageDelivery`, `MessageDeliveryEventPayload`), never hand-written JSON. One Send runs
 * the same way in each arm: accepted in a first pane, whose bridge holds it undecided, then
 * recovered in a restarted pane, whose bridge's settled line ends the hold and posts the written
 * receipt, and recovered once more. Every decision the plugin makes, each call to Dispatch with its
 * body, each line to the bridge, each answer to the relay and the turn file, must be the same
 * whatever the held fields of Dispatch's answers say.
 */
import { afterEach, expect, test } from "bun:test"
import { once } from "node:events"
import { readFile } from "node:fs/promises"
import { createServer, type Server, type Socket } from "node:net"
import { join } from "node:path"
import {
  type AcceptedMessageDelivery,
  type MessageDeliveryEventPayload,
  UNKNOWN_REASON,
} from "@legion/contracts"
import { bearerCredential } from "@legion/envoy-client/bearer"
import { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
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
  directSubject,
  FakeNats,
  noInterest,
  personSend,
  recordingClient,
  sessionOptions,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const prefix = "held-answers"
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("held-answers.test.ts's inbox", (root) =>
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
const MESSAGE = "55555555-5555-4555-8555-555555555555"
const KEY = `${MESSAGE}#1`
const DELIVERED = "66666666-6666-4666-8666-666666666666"
/** A reason a later Dispatch may give that this release does not know. */
const NEWER_REASON = "a_reason_a_later_dispatch_gives"

interface Line {
  readonly id: string
  readonly uuid?: string
  readonly kind?: string
  readonly message?: string
  readonly content?: string
  readonly of?: string
}

/** `legion claude-bridge`'s inbox: it answers a line of the Send undecided, takes every other
 *  delivery line, keeps each receipts connection, and writes the Send's settled line on the latest
 *  one when `settle` is called, again on each later one until the line is acknowledged. */
async function inboxBridge(path: string) {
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
          const acked = owed.findIndex((r) => r["id"] === line.id && r["kind"] === line.of)
          if (acked >= 0) owed.splice(acked, 1)
        }
        if (line.kind !== undefined) continue
        const answer = line.message === MESSAGE ? { ok: false, code: "undecided" } : { ok: true }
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
    settle: async () => {
      const socket = await until("the receipts connection", () => receipts.at(-1))
      const send = lines.find((line) => line.message === MESSAGE && line.kind === undefined)
      const receipt = { kind: "settled", id: send?.id ?? "", uuid: send?.uuid ?? "" }
      owed.push(receipt)
      if (socket.writable) socket.write(`${JSON.stringify(receipt)}\n`)
    },
  }
}

/** The held fields one arm's answers carry, and the reply reason its answers and its delivery
 *  event carry where it gives one. */
interface Arm {
  readonly held: Pick<AcceptedMessageDelivery, "held_reason" | "held_at">
  readonly replyReason?: string
}

const NO_REPORT: Arm = { held: { held_reason: null, held_at: null } }

/** Attempt 1 of the Send as the accept, recover and written routes answer it, in `arm`. */
function attemptAnswer(arm: Arm, written: boolean): AcceptedMessageDelivery {
  return {
    message_id: MESSAGE,
    attempt: 1,
    delivery: "steer",
    session_id: SESSION,
    envelope_id: "envelope-1",
    duplicate: false,
    state: "sent",
    error: null,
    reply_id: null,
    created_at: "2026-12-17T00:00:00Z",
    requested_by: { kind: "user", id: "alice" },
    accepted_at: "2026-12-17T00:00:01Z",
    accepted_as: "user_turn",
    body: "stored words",
    write_receipt: written ? "written" : "pending",
    ...(written ? { written_at: "2026-12-17T00:00:02Z" } : {}),
    ...arm.held,
    // A reply reason a later Dispatch gives is no member of this release's type.
    ...(arm.replyReason === undefined
      ? {}
      : { reply_reason: arm.replyReason as NonNullable<AcceptedMessageDelivery["reply_reason"]> }),
  }
}

/** `body` without the accept's timing (`envoy_stored_at`, `plugin_receipt_to_accept_ms`), which
 *  Dispatch only logs, and which differs from run to run. */
function withoutTiming(body: string): string {
  if (body === "") return body
  const {
    envoy_stored_at: _storedAt,
    plugin_receipt_to_accept_ms: _elapsed,
    ...sent
  } = JSON.parse(body) as Record<string, unknown>
  return JSON.stringify(sent)
}

/** Dispatch for one arm: a real `DispatchClient` over a fetch that records each request, its body
 *  without the accept's timing, and answers each delivery route with `attemptAnswer`, a `/recover`
 *  only once `holdRecovery`'s release, where one was asked for, is called. */
function dispatchStandIn(arm: Arm) {
  const requests: string[] = []
  let written = false
  let recoveryHeld = Promise.resolve()
  // The client takes a write's 2xx as its answer only where Dispatch names the write's
  // Idempotency-Key back, which keyedLayer does as Dispatch's keyed-write layer does.
  const fetch = keyedLayer(async (input: string | URL | Request, init?: RequestInit) => {
    const request =
      input instanceof Request
        ? input
        : new Request(input instanceof URL ? input.href : input, init)
    const target = new URL(request.url)
    const body = request.method === "GET" ? "" : withoutTiming(await request.text())
    requests.push(`${request.method} ${target.pathname}${target.search} ${body}`)
    if (target.pathname.endsWith("/recover")) await recoveryHeld
    if (target.pathname.endsWith("/write-receipts")) written = true
    if (request.method === "POST" && target.pathname.includes("/deliveries/1/")) {
      return Response.json(attemptAnswer(arm, written))
    }
    return Response.json(
      { code: "NO_ROUTE", error: "the stand-in serves no such route" },
      { status: 404 },
    )
  }) as typeof globalThis.fetch
  return {
    requests,
    client: new DispatchClient("https://dispatch.example", bearerCredential("token"), fetch),
    holdRecovery: () => {
      const held = Promise.withResolvers<void>()
      recoveryHeld = held.promise
      return held.resolve
    },
  }
}

/** A `message.delivery` event of another message this session sent, as Dispatch's outbox publishes
 *  it on the session's subject, carrying `arm`'s held fields and reply reason. */
function deliveryEventFrame(arm: Arm): string {
  const payload: MessageDeliveryEventPayload = {
    message_id: DELIVERED,
    attempt: 1,
    delivery: "steer",
    session_id: "ses_peer",
    title: "A message this session sent",
    state: "sent",
    ...(arm.held.held_reason === null
      ? {}
      : { held_reason: arm.held.held_reason as MessageDeliveryEventPayload["held_reason"] }),
    ...(arm.replyReason === undefined
      ? {}
      : { reply_reason: arm.replyReason as MessageDeliveryEventPayload["reply_reason"] }),
  }
  return JSON.stringify({
    event_id: `evt-${DELIVERED}`,
    source: "dispatch",
    source_event_id: `src-${DELIVERED}`,
    topic: directSubject,
    dedupe_key: `agent.${SESSION}.${DELIVERED}:delivery`,
    issued_at: 1_760_000_000_000,
    payload_summary: "A message this session sent",
    payload: JSON.stringify({
      actor: { id: "dispatch", kind: "system" },
      issue_key: null,
      payload,
      type: "message.delivery",
    }),
    trace_id: "trace-delivery",
  })
}

/** A pane session over `directory` behind the inbox there, whose router reads Dispatch through
 *  `client`. */
async function pane(directory: string, client: DispatchClient, takes: TakenMessage[]) {
  const lifetime = new AbortController()
  const path = join(directory, "inbox.sock")
  const warnings: string[] = []
  const notifier = createInboxNotifier(path, path, path, {
    signal: lifetime.signal,
    log: (line) => warnings.push(line),
  })
  const nats = new FakeNats()
  let router: UserTurnRouter | undefined
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, directory), directory, {
      connection: nats,
      notifier,
      capabilities: () => INBOX_CAPABILITIES,
      client: recordingClient([], {
        subscribe: async () => ({
          ...noInterest(),
          delivery: consumerDelivery(SESSION, { streamID: "stream-1" }),
        }),
      }),
      router: (state, channelReply, taken) => {
        router = createUserTurnRouter({
          state,
          reply: channelReply,
          taken: async (take) => {
            takes.push(take)
            await taken(take)
          },
          sessionId: () => SESSION,
          dispatch: async () => client,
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
          warn: (line) => warnings.push(line),
        })
        return router
      },
    }),
  )
  return {
    nats,
    warnings,
    router: () => {
      if (router === undefined) throw new Error("the session built no router")
      return router
    },
    close: async () => {
      await session.shutdown()
      lifetime.abort()
    },
  }
}

/** The turn file as a decision states it: each instant, as text or as epoch milliseconds, read as
 *  "<time>". */
async function turnFile(directory: string): Promise<string> {
  const raw = await readFile(userTurnStateFile(directory, SESSION), "utf8")
  return JSON.stringify(JSON.parse(raw), (_key, value: unknown) => {
    if (
      typeof value === "string" &&
      !Number.isNaN(Date.parse(value)) &&
      /^\d{4}-\d{2}-\d{2}T/.test(value)
    ) {
      return "<time>"
    }
    if (typeof value === "number" && value > 1_000_000_000_000) return "<time>"
    return value
  })
}

/** Every decision the plugin made in one arm (`decisions`). */
interface Decisions {
  readonly requests: readonly string[]
  readonly lines: readonly Line[]
  readonly relay: readonly (readonly string[])[]
  readonly takes: readonly TakenMessage[]
  readonly turnFiles: readonly string[]
}

/** Runs the Send, and the delivery event, through two panes in `arm`, and answers every decision
 *  the plugin made. */
async function decisions(arm: Arm): Promise<Decisions> {
  const directory = scratch()
  const bridge = await inboxBridge(join(directory, "inbox.sock"))
  const dispatch = dispatchStandIn(arm)
  const takes: TakenMessage[] = []
  const first = await pane(directory, dispatch.client, takes)
  let accepted: string
  try {
    first.nats.emitRelay(SESSION, { ...personSend(MESSAGE, 1), seq: 1, reply: "_INBOX.send" })
    await until("the saved hold", async () =>
      (await readUserTurnState(userTurnStateFile(directory, SESSION))).inbox_holds !== undefined
        ? true
        : undefined,
    )
    await actOnAttempt(KEY, () => undefined)
    accepted = await turnFile(directory)
  } finally {
    await first.close()
    resetUserTurnAcceptsForTests()
  }
  const opened = bridge.receipts.length
  const releaseRecovery = dispatch.holdRecovery()
  const second = await pane(directory, dispatch.client, takes)
  try {
    await until("the reopened receipts connection", () => bridge.receipts.length > opened)
    // The restarted pane recovers on its own start. A recovery asked for while that pass runs
    // joins it, and one asked for after it is a pass of its own, so the pass is held at its
    // `/recover` until this one has joined it: the pane asks Dispatch once, whatever the timing.
    await until("the restarted pane's own recovery", () =>
      dispatch.requests.some((request) => request.includes("/recover")),
    )
    const recovered = second.router().recover()
    releaseRecovery()
    await recovered
    await bridge.settle()
    await until("the write receipt", () =>
      dispatch.requests.some((request) => request.includes("/write-receipts")),
    )
    await until("the hold's end saved", async () =>
      (await readUserTurnState(userTurnStateFile(directory, SESSION))).inbox_holds === undefined
        ? true
        : undefined,
    )
    await actOnAttempt(KEY, () => undefined)
    await second.router().recover()
    second.nats.emitRelay(SESSION, {
      subject: directSubject,
      raw: deliveryEventFrame(arm),
      seq: 2,
      reply: "_INBOX.event",
    })
    // The relay answers `received` before the session works on the frame, and `done` once the
    // bridge has answered the card's line.
    await until("the bridge's line of the delivery event", () =>
      bridge.lines.some((line) => line.content?.includes(DELIVERED) === true),
    )
    await until("the delivery event's frame settled", () =>
      second.nats.repliesOn("_INBOX.event").some((body) => body === "done" || body === "nak"),
    )
    return {
      requests: dispatch.requests,
      // The line's wait start is the time its queue took the frame, which differs from arm to arm.
      lines: bridge.lines
        .filter((line) => line.kind === undefined || line.kind === "ack")
        .map(
          ({ id, uuid, kind, message, content, of }) =>
            Object.fromEntries(
              Object.entries({ id, uuid, kind, message, content, of }).filter(
                ([, value]) => value !== undefined,
              ),
            ) as unknown as Line,
        ),
      relay: [
        first.nats.repliesOn("_INBOX.send"),
        second.nats.repliesOn("_INBOX.send"),
        second.nats.repliesOn("_INBOX.event"),
      ],
      takes,
      turnFiles: [accepted, await turnFile(directory)],
    }
  } finally {
    await second.close()
  }
}

/** `got` with the contents of the delivery event's line read as one text, so two arms whose card
 *  prints the event's held or reply reason differently still compare every other decision. */
function withoutEventText(got: Decisions): Decisions {
  return {
    ...got,
    lines: got.lines.map((line) =>
      line.content?.includes(DELIVERED) === true
        ? { ...line, content: "<the event's card>" }
        : line,
    ),
  }
}

/** That the bridge was handed the delivery event's card, and that the card read the frame as that
 *  event. */
function expectEventRead(got: Decisions): void {
  const card = got.lines.find((line) => line.content?.includes(DELIVERED) === true)?.content
  expect(card).toContain("message.delivery")
  expect(card).not.toContain("unrecognised")
}

// M1, the plugin's arm: the accept, recover and written answers carry the held fields a session's
// report set, as Dispatch answers them for a held Send, or carry none: the plugin's recovery,
// resume and retry decisions, each call it makes to Dispatch with its body, each line it hands the
// bridge, each answer to the relay and its turn file, are the same. The delivery event's card
// prints the event's own held reason, so its text alone is left out of the comparison.
test("the held fields of Dispatch's accept, recover and written answers change none of the plugin's decisions", async () => {
  const plain = await decisions(NO_REPORT)
  expectEventRead(plain)
  for (const held_reason of [
    "record_unsaved",
    "behind_undecided",
    "undecided_input",
    "awaiting_take",
  ] as const) {
    for (const held_at of ["2026-12-16T00:00:00Z", "2026-12-18T00:00:00Z"]) {
      const got = await decisions({ held: { held_reason, held_at } })
      expectEventRead(got)
      expect(withoutEventText(got)).toEqual(withoutEventText(plain))
    }
  }
  expect(plain.requests.map((request) => request.split(" ")[1]?.split("?")[0])).toEqual([
    `/api/v1/messages/${MESSAGE}/deliveries/1/accept`,
    `/api/v2/messages/${MESSAGE}/deliveries/1/recover`,
    `/api/v2/messages/${MESSAGE}/deliveries/1/write-receipts`,
  ])
})

// Unknown-reason: an accept, `/recover` or written answer whose attempt carries a held reason this
// release does not know, and a delivery event whose held and reply reasons it does not know, are
// read with each reason as UNKNOWN_REASON, and acted on as with no reason: every decision but the
// event's own card text is the arm's with no reason, and no line the plugin writes carries the
// unknown word.
test("a reason this release does not know is read as unknown and acted on as with no reason", async () => {
  const newer: Arm = {
    held: {
      held_reason: NEWER_REASON as AcceptedMessageDelivery["held_reason"],
      held_at: "2026-12-17T00:00:03Z",
    },
    replyReason: NEWER_REASON,
  }
  const read = dispatchStandIn(newer).client
  const actor = { actor: { kind: "session", id: SESSION } } as const
  const answers = [
    await read.acceptMessageDelivery(MESSAGE, 1, actor, { writeReceipt: "required" }),
    await read.recoverMessageDelivery(MESSAGE, 1, actor),
    await read.confirmMessageDeliveryWritten(MESSAGE, 1, actor),
  ]
  expect(answers.map((answer) => answer.held_reason)).toEqual([
    UNKNOWN_REASON,
    UNKNOWN_REASON,
    UNKNOWN_REASON,
  ])
  const got = await decisions(newer)
  expectEventRead(got)
  expect(withoutEventText(got)).toEqual(withoutEventText(await decisions(NO_REPORT)))
  expect(got.lines.filter((line) => line.content?.includes(NEWER_REASON) === true)).toEqual([])
})

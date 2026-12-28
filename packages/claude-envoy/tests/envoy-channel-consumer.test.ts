import { expect, setSystemTime, spyOn, test } from "bun:test"
import { once } from "node:events"
import { createServer, type Socket } from "node:net"
import { join } from "node:path"
import { BUS_UNANSWERED_PREFIX, legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import {
  INBOUND_FIRST_OPEN_BOUND_MS,
  type InboundUnavailable,
} from "@legion/envoy-client/inbound-outage"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import {
  type DeliveryRequest,
  EnvoyApiError,
  type SubscribeInput,
  type SubscribeResult,
} from "@legion/envoy-client/transport"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { ModCallArguments, ModCallName, ModCallResults } from "../hooks/mod-protocol"
import { claudeTurnStopParts, DELIVERY_FAILED_LINE, startChannelSession } from "../src/envoy-channel-server"
import { createInboxNotifier, INBOX_CAPABILITIES } from "../src/legion-inbox"
import { type ModLink, ModRequestFailedError, ModRequestNotSentError } from "../src/mod-link"
import { modSession } from "../src/mod-session"
import { readReplayState, replayStateFile } from "../src/replay-state"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { createUserTurnRouter, takeWithdrawn } from "../src/user-turn-router"
import { inboundUnavailableWithTopics } from "../src/withheld-topics-outage"
import {
  FakeNats,
  FakeNotifier,
  heldNotifier,
  noInterest,
  personSend,
  recordingClient,
  sessionOptions,
  settled,
  waitFor,
} from "./channel-session-harness"
import { withHandoffRoutes } from "./dispatch-handoffs"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const prefix = "claude-envoy-state"
const scratchState = temporaryDirectories(prefix, {
  root: socketRoot("envoy-channel-consumer.test.ts's inbox", (root) =>
    socketPathRefusal(join(root, `${prefix}-XXXXXX`, "inbox.sock")),
  ),
})

const SESSION = "ses_claude"
const DIRECT = legacyAgentSubject(SESSION)
const STREAM = "stream-1"

const CONSUMER = consumerDelivery(SESSION, { streamID: STREAM })

const RECEIVED_NOTHING = /receive[sd]? nothing/

function peerMessage(
  label: string,
  topic: string = DIRECT,
): { readonly raw: string; readonly id: string } {
  const id = `evt-${label}`
  return {
    id,
    raw: JSON.stringify({
      event_id: id,
      source: "agent",
      source_session: "ses_peer",
      topic,
      dedupe_key: `delivery-${label}`,
      issued_at: 1_760_000_000_000,
      payload_summary: `peer message ${label}`,
    }),
  }
}

function listener(answer: (input: SubscribeInput) => SubscribeResult) {
  const registrations: SubscribeInput[] = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      registrations.push(input)
      return answer(input)
    },
  })
  return { client, registrations }
}

const delivery = (input: SubscribeInput | undefined): DeliveryRequest | undefined => input?.delivery

test("a terminal session answers a relay frame received at once and done only once the write into the conversation resolves", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const held = heldNotifier()
  const { client, registrations } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    expect(delivery(registrations[0])).toMatchObject({ consumer: true })
    const message = peerMessage("one")
    nats.emitRelay(SESSION, { subject: DIRECT, seq: 7, raw: message.raw, reply: "_INBOX.one" })
    await waitFor(async () => held.written.length === 1, "the notification write")
    expect(nats.repliesOn("_INBOX.one")).toEqual(["received"])
    expect(held.written[0]?.eventId).toBe(message.id)
    await settled()
    expect(nats.repliesOn("_INBOX.one")).toEqual(["received"])

    held.pending[0]?.resolve()
    await waitFor(async () => nats.repliesOn("_INBOX.one").length === 2, "done")
    expect(nats.repliesOn("_INBOX.one")).toEqual(["received", "done"])
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

test("a relay frame that reaches the session after it moved to another id is refused as switch", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const held = heldNotifier()
  const identity = new SessionIdentity(SESSION, "/tmp")
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    sessionOptions(identity, directory, { connection: nats, notifier: held.notifier, client }),
  )
  try {
    identity.set("ses_claude_cleared")
    const moved = peerMessage("moved")
    nats.emitRelay(SESSION, { subject: DIRECT, seq: 1, raw: moved.raw, reply: "_INBOX.moved" })
    await waitFor(async () => nats.repliesOn("_INBOX.moved").includes("nak"), "the moved nak")
    identity.set(SESSION)
    const taken = peerMessage("taken-back")
    nats.emitRelay(SESSION, { subject: DIRECT, seq: 2, raw: taken.raw, reply: "_INBOX.taken" })
    await waitFor(async () => held.written.length === 1, "the taken frame's write")
    held.pending[0]?.resolve()
    await waitFor(async () => nats.repliesOn("_INBOX.taken").includes("done"), "the taken done")

    expect(nats.repliesOn("_INBOX.moved")).toEqual(["received", "refused:switch", "nak"])
    expect(nats.repliesOn("_INBOX.taken")).toEqual([
      "received",
      expect.stringMatching(/^refusal:taken:\d+:\d+:1:switch$/),
      "done",
    ])
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

test("a relay frame that reaches the session once its stop began is refused as shutdown", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const held = heldNotifier()
  const stop = new AbortController()
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
      startSignal: stop.signal,
    }),
  )
  try {
    const writing = peerMessage("writing")
    nats.emitRelay(SESSION, { subject: DIRECT, seq: 1, raw: writing.raw, reply: "_INBOX.writing" })
    await waitFor(async () => held.written.length === 1, "the first frame's write")
    stop.abort()
    const late = peerMessage("late")
    nats.emitRelay(SESSION, { subject: DIRECT, seq: 2, raw: late.raw, reply: "_INBOX.late" })
    await waitFor(async () => nats.repliesOn("_INBOX.late").includes("nak"), "the late nak")
    held.pending[0]?.resolve()
    await waitFor(async () => nats.repliesOn("_INBOX.writing").includes("done"), "the first done")

    expect(nats.repliesOn("_INBOX.late")).toEqual(["received", "refused:shutdown", "nak"])
    expect(nats.repliesOn("_INBOX.writing")).toEqual([
      "received",
      expect.stringMatching(/^refusal:taken:\d+:\d+:1:shutdown$/),
      "done",
    ])
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

test("a shutdown that closes the relay under a frame the session still writes sends refused:shutdown, then nak", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const held = heldNotifier()
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  const writing = peerMessage("writing-at-stop")
  nats.emitRelay(SESSION, { subject: DIRECT, seq: 1, raw: writing.raw, reply: "_INBOX.writing" })
  await waitFor(async () => held.written.length === 1, "the frame's write")
  const stopping = session.shutdown()
  try {
    await waitFor(async () => nats.repliesOn("_INBOX.writing").includes("nak"), "the nak")
    held.pending[0]?.resolve()
    await stopping

    expect(nats.repliesOn("_INBOX.writing")).toEqual(["received", "refused:shutdown", "nak"])
  } finally {
    for (const write of held.pending) write.resolve()
    await stopping
  }
})

async function heldInbox() {
  const lines: {
    readonly id: string
    readonly kind?: string
    readonly turn?: string
    readonly message?: string
    readonly content: string
    answer(outcome: boolean | "withdrawn"): void
    stopped(withdrawn: readonly string[]): void
  }[] = []
  const sockets = new Set<Socket>()
  const path = join(scratchState(), "inbox.sock")
  const server = createServer((socket: Socket) => {
    sockets.add(socket)
    let buffered = ""
    socket.setEncoding("utf8")
    socket.on("data", (chunk: string) => {
      buffered += chunk
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = JSON.parse(buffered.slice(0, end)) as {
          id: string
          kind?: string
          turn?: string
          message?: string
          content: string
        }
        buffered = buffered.slice(end + 1)
        lines.push({
          ...line,
          answer: (outcome) =>
            socket.write(
              `${JSON.stringify({
                id: line.id,
                ...(outcome === true
                  ? { ok: true }
                  : outcome === "withdrawn"
                    ? { ok: false, code: "withdrawn", error: "withdrawn by a stop of turn test" }
                    : { ok: false, error: "Claude Code has exited" }),
              })}\n`,
            ),
          stopped: (withdrawn) =>
            socket.write(
              `${JSON.stringify({ id: line.id, ok: true, outcome: "stopped", withdrawn })}\n`,
            ),
        })
      }
    })
  })
  server.listen(path)
  await once(server, "listening")
  return {
    lines,
    path,
    notifier: createInboxNotifier(path, path),
    close() {
      for (const socket of sockets) socket.destroy()
      server.close()
    },
  }
}

test("bridge mode answers done once the inbox says Claude Code took the message, and nak on an inbox error", async () => {
  const directory = scratchState()
  const inbox = await heldInbox()
  const nats = new FakeNats()
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: inbox.notifier,
      capabilities: () => INBOX_CAPABILITIES,
      client,
    }),
  )
  try {
    const taken = peerMessage("taken")
    nats.emitRelay(SESSION, { subject: DIRECT, seq: 1, raw: taken.raw, reply: "_INBOX.taken" })
    await waitFor(async () => inbox.lines.length === 1, "the inbox line")
    await settled()
    expect(nats.repliesOn("_INBOX.taken")).toEqual(["received"])
    inbox.lines[0]?.answer(true)
    await waitFor(async () => nats.repliesOn("_INBOX.taken").length === 2, "done")
    expect(nats.repliesOn("_INBOX.taken")).toEqual(["received", "done"])

    const refused = peerMessage("refused")
    nats.emitRelay(SESSION, { subject: DIRECT, seq: 2, raw: refused.raw, reply: "_INBOX.refused" })
    await waitFor(async () => inbox.lines.length === 2, "the second inbox line")
    inbox.lines[1]?.answer(false)
    await waitFor(async () => nats.repliesOn("_INBOX.refused").includes("nak"), "nak")
    expect(nats.repliesOn("_INBOX.refused")).toEqual(["received", "refused:busy", "nak"])

    nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 2,
      raw: refused.raw,
      reply: "_INBOX.again",
      delivered: 2,
    })
    await waitFor(async () => inbox.lines.length === 3, "the redelivered inbox line")
    expect(inbox.lines[2]?.id).toBe(refused.id)
    inbox.lines[2]?.answer(true)
    await waitFor(async () => nats.repliesOn("_INBOX.again").includes("done"), "done again")
    expect(nats.repliesOn("_INBOX.again")).toEqual([
      "received",
      expect.stringMatching(/^refusal:taken:\d+:\d+:1:busy$/),
      "done",
    ])
  } finally {
    await session.shutdown()
    inbox.close()
  }
})

test("bridge mode answers done for a delivery this server's Stop withdrew, and records no delivery", async () => {
  const directory = scratchState()
  const inbox = await heldInbox()
  const nats = new FakeNats()
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const messageId = "33333333-3333-4333-8333-333333333333"
  const envelopeId = "evt-withdrawn"
  const actor = { id: "alice", kind: "user" }
  const raw = JSON.stringify({
    event_id: envelopeId,
    source: "dispatch",
    source_event_id: "source-withdrawn",
    topic: DIRECT,
    issued_at: 1_760_000_000_000,
    payload_summary: "the untrusted envelope text",
    payload: JSON.stringify({
      event: {
        actor,
        issue_key: null,
        type: "message.created",
        payload: {
          id: messageId,
          author: actor,
          body: "the untrusted envelope text",
          created_at: "2026-09-30T00:00:00Z",
          deliveries: [],
          in_reply_to: null,
          issue_key: null,
          target: `session:${SESSION}`,
        },
      },
      delivery: { attempt: 1, mode: "steer" },
    }),
  })
  const accepted: string[] = []
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, process.cwd()), directory, {
      connection: nats,
      notifier: inbox.notifier,
      capabilities: () => INBOX_CAPABILITIES,
      claudeStop: { inboxSocket: inbox.path, stopSocket: inbox.path },
      client,
      router: (state, reply, taken) =>
        createUserTurnRouter({
          state,
          reply,
          taken,
          sessionId: () => SESSION,
          dispatch: async () =>
            withHandoffRoutes({
              acceptMessageDelivery: async (id: string) => {
                accepted.push(id)
                return { message_id: id, body: "Dispatch's stored body", delivery: "steer" }
              },
            } as unknown as DispatchClient),
          session: modSession({
            link: {
              connected: () => false,
              request: async () => {
                throw new Error("the bridge must deliver the Send")
              },
            },
            warn: () => undefined,
          }),
          inbox: inbox.notifier,
          refreshSettings: () => undefined,
          effortPicked: () => undefined,
          warn: () => undefined,
        }),
    }),
    claudeTurnStopParts,
  )
  try {
    const { turnStop } = session
    if (turnStop === undefined) throw new Error("a session behind the bridge has a turn stop")
    nats.emitRelay(SESSION, { subject: DIRECT, seq: 1, raw, reply: "_INBOX.withdrawn" })
    await waitFor(async () => inbox.lines.length === 1, "the inbox line")
    expect(inbox.lines[0]).toMatchObject({ message: messageId, content: "Dispatch's stored body" })
    const stopped = turnStop.stopTurn("bridge-turn")
    await waitFor(async () => inbox.lines.length === 2, "the stop line")
    expect(inbox.lines[1]).toMatchObject({ kind: "stop", turn: "bridge-turn" })
    inbox.lines[0]?.answer("withdrawn")
    inbox.lines[1]?.stopped([messageId])
    expect(await stopped).toEqual({
      outcome: "stopped",
      withdrawn: [messageId],
      withdrawn_attempts: [1],
    })
    expect(await nats.settled("_INBOX.withdrawn")).toBe("done")
    expect(nats.repliesOn("_INBOX.withdrawn")).toEqual(["received", "done"])

    nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 1,
      raw,
      reply: "_INBOX.withdrawn-again",
      delivered: 2,
    })
    expect(await nats.settled("_INBOX.withdrawn-again")).toBe("done")
    expect(inbox.lines).toHaveLength(2)
    expect(accepted).toEqual([messageId])
    expect(session.delivery.inbox()).toEqual([])
  } finally {
    inbox.close()
    await session.shutdown()
  }
  const saved = await readReplayState(replayStateFile(directory, SESSION))
  expect(saved.ledger).toEqual([])
  expect(saved.consumer?.resume).toEqual({ stream_id: STREAM, seq: 1 })
})

// If this test fails because it is brittle, delete it.
test("a Send whose take Dispatch refuses because a Stop of this session withdrew it is answered done, neither a turn nor a card, and is not taken again", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const messageId = "44444444-4444-4444-8444-444444444444"
  const actor = { id: "alice", kind: "user" }
  const raw = JSON.stringify({
    event_id: "evt-take-withdrawn",
    source: "dispatch",
    source_event_id: "source-take-withdrawn",
    topic: DIRECT,
    issued_at: 1_760_000_000_000,
    payload_summary: "the untrusted envelope text",
    payload: JSON.stringify({
      event: {
        actor,
        issue_key: null,
        type: "message.created",
        payload: {
          id: messageId,
          author: actor,
          body: "the untrusted envelope text",
          created_at: "2026-09-30T00:00:00Z",
          deliveries: [],
          in_reply_to: null,
          issue_key: null,
          target: `session:${SESSION}`,
        },
      },
      delivery: { attempt: 1, mode: "steer" },
    }),
  })
  const takes: string[] = []
  const modCalls: string[] = []
  const warnings: string[] = []
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, process.cwd()), directory, {
      connection: nats,
      notifier,
      client,
      router: (state, reply, taken) =>
        createUserTurnRouter({
          state,
          reply,
          taken,
          sessionId: () => SESSION,
          dispatch: async () =>
            ({
              acceptMessageDelivery: async (id: string) => {
                takes.push(id)
                throw new DispatchServiceError(
                  "ACCEPT_WITHDRAWN",
                  409,
                  "a Stop of this session withdrew attempt 1",
                )
              },
            }) as unknown as DispatchClient,
          session: modSession({
            link: {
              connected: () => true,
              request: async (call) => {
                modCalls.push(call)
                throw new Error("nothing of a withdrawn post reaches Claude Code")
              },
            },
            warn: () => undefined,
          }),
          refreshSettings: () => undefined,
          effortPicked: () => undefined,
          warn: (text) => warnings.push(text),
        }),
    }),
  )
  try {
    nats.emitRelay(SESSION, { subject: DIRECT, seq: 1, raw, reply: "_INBOX.take-withdrawn" })
    expect(await nats.settled("_INBOX.take-withdrawn")).toBe("done")
    nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 1,
      raw,
      reply: "_INBOX.take-withdrawn-again",
      delivered: 2,
    })
    expect(await nats.settled("_INBOX.take-withdrawn-again")).toBe("done")

    expect(nats.repliesOn("_INBOX.take-withdrawn")).toEqual(["received", "done"])
    expect(takes).toEqual([messageId])
    expect(notifier.notifications).toEqual([])
    expect(modCalls).toEqual([])
    expect(warnings).toEqual([takeWithdrawn(messageId)])
  } finally {
    await session.shutdown()
  }
})

test("a Send that waits for the running turn holds back no later frame, is answered done once it entered, and enters again as the person's own where the session closed before", async () => {
  const directory = scratchState()
  const accepts: string[] = []
  const messageId = "55555555-5555-4555-8555-555555555555"
  const actor = { id: "alice", kind: "user" }
  const send = (id: string) =>
    JSON.stringify({
      event_id: `evt-${id}`,
      source: "dispatch",
      source_event_id: `source-${id}`,
      topic: DIRECT,
      issued_at: 1_760_000_000_000,
      payload_summary: "Not that file.",
      payload: JSON.stringify({
        event: {
          actor,
          issue_key: null,
          type: "message.created",
          payload: {
            id,
            author: actor,
            body: "Not that file.",
            created_at: "2026-09-30T00:00:00Z",
            deliveries: [],
            in_reply_to: null,
            issue_key: null,
            target: `session:${SESSION}`,
          },
        },
        delivery: { attempt: 1, mode: "steer" },
      }),
    })
  const open = async () => {
    const nats = new FakeNats()
    const notifier = new FakeNotifier()
    const written: unknown[] = []
    const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
    const session = await startChannelSession(
      sessionOptions(new SessionIdentity(SESSION, process.cwd()), directory, {
        connection: nats,
        notifier,
        client,
        router: (state, reply, taken) =>
          createUserTurnRouter({
            state,
            reply,
            taken,
            sessionId: () => SESSION,
            dispatch: async () =>
              ({
                acceptMessageDelivery: async (id: string) => {
                  accepts.push(id)
                  return { message_id: id, body: "Not that file.", delivery: "steer" }
                },
              }) as unknown as DispatchClient,
            session: modSession({
              link: {
                connected: () => true,
                request: async (_, args) => {
                  written.push(args)
                  return { as: "prompt", waits: true } as never
                },
              },
              warn: () => undefined,
            }),
            refreshSettings: () => undefined,
            effortPicked: () => undefined,
            warn: () => undefined,
          }),
      }),
    )
    const enter = (id: string) =>
      session.observe({
        kind: "append",
        uuid: `row-of-${id}`,
        door: "delivery",
        origin: { kind: "plugin", name: "claude-envoy", asUser: true },
        message: {
          type: "user",
          role: "user",
          content: [{ type: "text", text: "Not that file." }],
        },
        wrote: "message",
        dispatchMessageId: id,
      })
    return { enter, nats, notifier, session, written }
  }
  const other = "66666666-6666-4666-8666-666666666666"

  const first = await open()
  try {
    first.nats.emitRelay(SESSION, { subject: DIRECT, seq: 1, raw: send(other), reply: "_INBOX.a" })
    first.nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 2,
      raw: send(messageId),
      reply: "_INBOX.b",
    })
    first.nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 3,
      raw: peerMessage("later").raw,
      reply: "_INBOX.c",
    })
    expect(await first.nats.settled("_INBOX.c")).toBe("done")
    expect(first.nats.repliesOn("_INBOX.a")).toEqual(["received"])

    first.enter(other)
    expect(await first.nats.settled("_INBOX.a")).toBe("done")
    expect(first.nats.repliesOn("_INBOX.b")).toEqual(["received"])
  } finally {
    await first.session.shutdown()
  }
  expect(first.nats.repliesOn("_INBOX.b").at(-1)).toBe("nak")

  const again = { subject: DIRECT, seq: 2, raw: send(messageId), delivered: 2 }
  const second = await open()
  try {
    second.nats.emitRelay(SESSION, { ...again, reply: "_INBOX.b2" })
    await waitFor(async () => second.written.length === 1, "the second write of the Send")
    expect(second.written).toMatchObject([
      { message: { kind: "person", messageId, text: "Not that file." } },
    ])
    expect(second.nats.repliesOn("_INBOX.b2")).toEqual(["received"])
    second.enter(messageId)
    expect(await second.nats.settled("_INBOX.b2")).toBe("done")
    second.nats.emitRelay(SESSION, { ...again, reply: "_INBOX.b3" })
    expect(await second.nats.settled("_INBOX.b3")).toBe("done")
    expect(second.written).toHaveLength(1)
    expect(second.notifier.notifications).toEqual([])
    expect(accepts).toEqual([other, messageId])
  } finally {
    await second.session.shutdown()
  }
})

test("a frame written before a restart is answered done unshown after it, and the resume point is registered", async () => {
  const directory = scratchState()
  const message = peerMessage("once")
  const first = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const firstNats = new FakeNats()
  const firstNotifier = heldNotifier()
  const before = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: firstNats,
      notifier: firstNotifier.notifier,
      client: first.client,
    }),
  )
  try {
    firstNats.emitRelay(SESSION, { subject: DIRECT, seq: 5, raw: message.raw, reply: "_INBOX.a" })
    await waitFor(async () => firstNotifier.written.length === 1, "the first write")
    firstNotifier.pending[0]?.resolve()
    await waitFor(async () => firstNats.repliesOn("_INBOX.a").includes("done"), "done")
  } finally {
    await before.shutdown()
  }

  const second = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const secondNats = new FakeNats()
  const secondNotifier = heldNotifier()
  const after = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: secondNats,
      notifier: secondNotifier.notifier,
      client: second.client,
    }),
  )
  try {
    expect(delivery(second.registrations[0])?.resume).toEqual({ stream_id: STREAM, seq: 5 })
    secondNats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 5,
      raw: message.raw,
      reply: "_INBOX.b",
      delivered: 2,
    })
    await waitFor(async () => secondNats.repliesOn("_INBOX.b").includes("done"), "done")
    expect(secondNats.repliesOn("_INBOX.b")).toEqual(["received", "done"])
    expect(secondNotifier.written).toEqual([])
  } finally {
    for (const write of secondNotifier.pending) write.resolve()
    await after.shutdown()
  }
})

for (const refusal of [
  { status: 503, reason: "no_grant" },
  { status: 409, reason: "not_requested" },
  { status: 413, reason: "too_large" },
] as const) {
  // If this test fails because it is brittle, delete it.
  test(`a registration refused ${refusal.status} ${refusal.reason} leaves the session running with one notice naming it, the next heartbeat asks again, and the accepted registration is told once`, async () => {
    const directory = scratchState()
    const nats = new FakeNats()
    const notifier = heldNotifier()
    let refusing = true
    const { client, registrations } = listener(() => {
      if (!refusing) return { ...noInterest(), delivery: CONSUMER }
      throw new EnvoyApiError({
        method: "POST",
        url: "http://127.0.0.1:4000/v1/interests/subscribe",
        status: refusal.status,
        responseBody: JSON.stringify({
          error: "the listener could not give this session a consumer",
          reason: refusal.reason,
        }),
      })
    })
    const session = await startChannelSession(
      sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        notifier: notifier.notifier,
        client,
        heartbeatMs: 10,
      }),
    )
    const notices = () => notifier.written.filter((written) => written.eventId === undefined)
    try {
      expect([...nats.subscriptions.keys()]).toEqual([CONSUMER.subject])
      await waitFor(async () => notices().length === 1, "the notice")
      expect(notices()[0]?.content).toContain(refusal.reason)
      expect(notices()[0]?.content).toContain("Envoy inbound unavailable")

      const asked = registrations.length
      await waitFor(async () => registrations.length >= asked + 2, "two more registrations")
      expect(notices()).toHaveLength(1)

      refusing = false
      const accepted = registrations.length
      await waitFor(async () => registrations.length > accepted, "the accepted registration")
      await waitFor(async () => {
        for (const write of notifier.pending) write.resolve()
        return notices().length === 2
      }, "the notice that the session receives again")
      expect(notices()[1]?.content).toContain("Envoy inbound restored")
      const message = peerMessage("after-refusal")
      nats.emitRelay(SESSION, {
        subject: DIRECT,
        seq: 12,
        raw: message.raw,
        reply: "_INBOX.after-refusal",
      })
      await waitFor(async () => {
        for (const write of notifier.pending) write.resolve()
        return notifier.written.some((written) => written.eventId === message.id)
      }, "the frame after the refusal")
      const after = registrations.length
      await waitFor(async () => registrations.length >= after + 2, "two more registrations")
      expect(notices()).toHaveLength(2)

      const restored = () =>
        notices().filter((written) => written.content.includes("Envoy inbound restored"))
      await waitFor(async () => {
        for (const write of notifier.pending) write.resolve()
        return restored().length === 1
      }, "the restored notice")
      const told = () =>
        notices().filter((written) => written.content.includes("Envoy inbound unavailable"))
      expect(told()).toHaveLength(1)

      refusing = true
      await waitFor(async () => {
        for (const write of notifier.pending) write.resolve()
        return told().length === 2
      }, "the second outage's notice")
      refusing = false
      await waitFor(async () => {
        for (const write of notifier.pending) write.resolve()
        return restored().length === 2
      }, "the second restored notice")
    } finally {
      for (const write of notifier.pending) write.resolve()
      await session.shutdown()
    }
  })
}

// If this test fails because it is brittle, delete it.
test("(e) past the bound a bus-outage 503 is written to stderr as a registration not recorded for certain, and the accepted registration after it as one the listener recorded", async () => {
  const unrecorded = `${BUS_UNANSWERED_PREFIX}: write the known-session record of ${SESSION}: context deadline exceeded`
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  let refusing = true
  const { client, registrations } = listener(() => {
    if (!refusing) return { ...noInterest(), delivery: CONSUMER }
    throw new EnvoyApiError({
      method: "POST",
      url: "http://127.0.0.1:4000/v1/interests/subscribe",
      status: 503,
      responseBody: JSON.stringify({ error: unrecorded }),
    })
  })
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
      heartbeatMs: 10,
    }),
  )
  const notices = () => notifier.written.filter((write) => write.eventId === undefined)
  try {
    const asked = registrations.length
    await waitFor(async () => registrations.length >= asked + 2, "two more registrations")
    expect(notices()).toEqual([])

    setSystemTime(new Date(Date.now() + INBOUND_FIRST_OPEN_BOUND_MS + 1_000))
    await waitFor(async () => notices().length === 1, "the notice")
    expect(notices()[0]?.content).toMatch(/not record/i)
    expect(notices()[0]?.status).toBe(true)
    expect(written).toContain(
      `envoy-channel: this session's registration is not recorded for certain (${unrecorded}), and the session registers again at every heartbeat\n`,
    )

    refusing = false
    await waitFor(async () => {
      for (const write of notifier.pending) write.resolve()
      return notices().length === 2
    }, "the notice that the listener recorded a registration")
    expect(notices()[1]?.content).toContain("Envoy inbound restored")
    expect(notices()[1]?.content).toContain("The listener recorded a registration of this session")
    expect(notices()[1]?.status).toBe(true)
    expect(notices()[1]?.content).not.toMatch(RECEIVED_NOTHING)
    expect(written).toContain(
      "envoy-channel: the listener recorded a registration of this session\n",
    )
    expect(written.filter((line) => /receives (nothing|again)/.test(line))).toEqual([])
  } finally {
    setSystemTime()
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
    stderr.mockRestore()
  }
})

// If this test fails because it is brittle, delete it.
test("a 503 repositories_unknown is told and written to stderr as GitHub topics withheld, each with what the session receives where the listener held its registration and where it held none, and the accepted registration after it as GitHub topics followed again", async () => {
  const error =
    "the repositories of PRIV's issues could not be read, so no GitHub topic is followed now; register again shortly"
  const why = `${error} (reason: repositories_unknown)`
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  let refusing = true
  const { client } = listener(() => {
    if (!refusing) return { ...noInterest(), delivery: CONSUMER }
    throw new EnvoyApiError({
      method: "POST",
      url: "http://127.0.0.1:4000/v1/interests/subscribe",
      status: 503,
      responseBody: JSON.stringify({ error, reason: "repositories_unknown" }),
    })
  })
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
      heartbeatMs: 10,
    }),
  )
  const notices = () => notifier.written.filter((write) => write.eventId === undefined)
  try {
    await waitFor(async () => notices().length === 1, "the notice")
    expect(notices()[0]?.content).toContain("Envoy GitHub topics withheld")
    expect(notices()[0]?.content).toContain(why)
    expect(notices()[0]?.status).toBeUndefined()
    expect(notices()[0]?.content).toContain(
      "If the listener already held a registration of this session, it kept that registration and the session's consumer, so the session receives the messages of every other topic the listener follows for it",
    )
    expect(notices()[0]?.content).toContain(
      "If the listener held no registration of this session, the session receives nothing until a registration is accepted.",
    )
    expect(notices()[0]?.content).not.toContain("Envoy inbound unavailable")
    expect(written).toContain(
      `envoy-channel: the listener follows none of this session's GitHub topics now (${why}); the session's other messages still reach it if the listener already held its registration, and none reach it until a registration is accepted if it held none; registering again every heartbeat\n`,
    )

    refusing = false
    await waitFor(async () => {
      for (const write of notifier.pending) write.resolve()
      return notices().length === 2
    }, "the notice that the listener follows the GitHub topics again")
    expect(notices()[1]?.content).toContain("Envoy GitHub topics followed again")
    expect(notices()[1]?.status).toBeUndefined()
    expect(notices()[1]?.content).not.toContain("Envoy inbound restored")
    expect(written).toContain(
      "envoy-channel: the listener follows this session's GitHub topics again: a registration was accepted\n",
    )
    expect(written.filter((line) => /receives (nothing|again)/.test(line))).toEqual([])
  } finally {
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
    stderr.mockRestore()
  }
})

// If this test fails because it is brittle, delete it.
test("a first relay open that fails at the start is told only past the bound, and the registration that opens the relay tells the session it receives again", async () => {
  const directory = scratchState()
  const first = new FakeNats()
  const second = new FakeNats()
  const notifier = new FakeNotifier()
  await first.closeForGood(
    Object.assign(new Error("'Authorization Violation'"), {
      name: "NatsError",
      code: "AUTHORIZATION_VIOLATION",
    }),
  )
  const reopened = Promise.withResolvers<void>()
  const { client, registrations } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  let tried = 0
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: first,
      notifier,
      client,
      heartbeatMs: 10,
      title: () => {
        tried += 1
        return ""
      },
      reopen: async () => {
        await reopened.promise
        return { connection: second, followSession: async () => undefined }
      },
    }),
  )
  const notices = (heading: string) =>
    notifier.notifications
      .filter((written) => written.eventId === undefined && written.content.includes(heading))
      .map((written) => written.content)
  try {
    await waitFor(async () => tried >= 5, "five registrations with no relay subject")
    expect(written).toContainEqual(
      expect.stringContaining(
        "envoy-channel: registry heartbeat failed (this session holds no relay subject",
      ),
    )
    expect(registrations).toEqual([])
    expect(notifier.notifications.filter((written) => written.eventId === undefined)).toEqual([])

    setSystemTime(new Date(Date.now() + INBOUND_FIRST_OPEN_BOUND_MS + 1_000))
    await waitFor(
      async () => notices("Envoy inbound unavailable").length === 1,
      "the outage notice past the bound",
    )
    expect(notices("Envoy inbound unavailable")[0]).toContain(
      "because its relay subject could not be opened: Authorization Violation",
    )
    expect(
      written.filter((line) => line.startsWith("envoy-channel: this session receives nothing (")),
    ).toHaveLength(1)

    reopened.resolve()
    await waitFor(
      async () => notices("Envoy inbound restored").length === 1,
      "the notice that the session receives again",
    )
    expect(notices("Envoy inbound restored")[0]).toContain(
      "so the session receives Envoy messages again",
    )
    expect(notices("Envoy inbound restored")[0]).toMatch(RECEIVED_NOTHING)
    expect(second.liveSubscriptions(deliverSubject(SESSION))).toBe(1)
    expect(delivery(registrations.at(-1))).toMatchObject({ consumer: true })
    expect(written).toContain(
      "envoy-channel: this session receives again: a registration was accepted\n",
    )
    expect(notices("Envoy inbound unavailable")).toHaveLength(1)
  } finally {
    setSystemTime()
    reopened.resolve()
    await session.shutdown()
    stderr.mockRestore()
  }
})

function btwFrame(label: string): { readonly raw: string; readonly id: string } {
  const id = `dispatch-btw-${label}`
  return {
    id,
    raw: JSON.stringify({
      event_id: id,
      dedupe_key: id,
      source: "dispatch",
      source_event_id: "1",
      topic: DIRECT,
      issued_at: 1,
      payload_summary: `BTW ${label}`,
      payload: JSON.stringify({
        event: {
          actor: { id: "alice", kind: "user" },
          issue_key: "CORE-1",
          payload: {
            author: { id: "alice", kind: "user" },
            body: `BTW ${label}`,
            created_at: "2026-09-12T00:00:00Z",
            deliveries: [],
            id: "11111111-1111-4111-8111-111111111111",
            in_reply_to: null,
            issue_key: "CORE-1",
            target: `session:${SESSION}`,
          },
          type: "message.created",
        },
        delivery: { attempt: 1, mode: "btw" },
      }),
    }),
  }
}

test("a late BTW is passed over and answered done, and the frame after it is shown", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
    }),
  )
  try {
    const btw = btwFrame("late")
    nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 3,
      raw: btw.raw,
      reply: "_INBOX.btw",
      delivered: 2,
    })
    const after = peerMessage("after-btw")
    nats.emitRelay(SESSION, { subject: DIRECT, seq: 4, raw: after.raw, reply: "_INBOX.after" })
    await waitFor(async () => notifier.written.length === 1, "the frame after the BTW")
    expect(notifier.written[0]?.eventId).toBe(after.id)
    expect(nats.repliesOn("_INBOX.btw")).toEqual(["received", "done"])
  } finally {
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
  }
})

test("a BTW the session failed to take is passed over when an ack-floor restart counts it 1 again", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
    }),
  )
  try {
    const btw = btwFrame("refused")
    const storedAt = new Date().toISOString()
    nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 3,
      raw: btw.raw,
      reply: "_INBOX.btw",
      storedAt,
    })
    await waitFor(async () => notifier.written.length === 1, "the BTW's write")
    notifier.pending[0]?.reject(new Error("the session could not take the BTW"))
    expect(await nats.settled("_INBOX.btw")).toBe("nak")

    nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 3,
      raw: btw.raw,
      reply: "_INBOX.btw-restarted",
      delivered: 1,
      storedAt,
    })
    const after = peerMessage("after-restarted-btw")
    nats.emitRelay(SESSION, { subject: DIRECT, seq: 4, raw: after.raw, reply: "_INBOX.after" })
    await waitFor(async () => notifier.written.length === 2, "the frame after the BTW")
    expect(notifier.written.map((written) => written.eventId)).toEqual([btw.id, after.id])
    expect(nats.repliesOn("_INBOX.btw-restarted")).toEqual([
      "received",
      expect.stringMatching(/^refusal:taken:\d+:\d+:1:busy$/),
      "done",
    ])
  } finally {
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
  }
})

test("a passed-over BTW that a later ack-floor restart counts 1 again is not run", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
    }),
  )
  try {
    const btw = btwFrame("refused-twice")
    const storedAt = new Date().toISOString()
    const copy = (reply: string) => ({ subject: DIRECT, seq: 3, raw: btw.raw, reply, storedAt })
    nats.emitRelay(SESSION, copy("_INBOX.btw"))
    await waitFor(async () => notifier.written.length === 1, "the BTW's write")
    notifier.pending[0]?.reject(new Error("the session could not take the BTW"))
    expect(await nats.settled("_INBOX.btw")).toBe("nak")
    nats.emitRelay(SESSION, copy("_INBOX.r1"))
    expect(await nats.settled("_INBOX.r1")).toBe("done")

    nats.emitRelay(SESSION, copy("_INBOX.r2"))
    const after = peerMessage("after-second-restart")
    nats.emitRelay(SESSION, { subject: DIRECT, seq: 4, raw: after.raw, reply: "_INBOX.after" })
    await waitFor(async () => notifier.written.length >= 2, "a second write")
    expect(notifier.written.map((written) => written.eventId)).toEqual([btw.id, after.id])
    expect(nats.repliesOn("_INBOX.r2")).toEqual(["received", "done"])
  } finally {
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
  }
})

test("a BTW passed over as delivered twice is not run when a restart counts it 1", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
    }),
  )
  try {
    const btw = btwFrame("late-then-restarted")
    const storedAt = new Date().toISOString()
    nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 3,
      raw: btw.raw,
      reply: "_INBOX.btw",
      delivered: 2,
      storedAt,
    })
    expect(await nats.settled("_INBOX.btw")).toBe("done")

    nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 3,
      raw: btw.raw,
      reply: "_INBOX.restarted",
      storedAt,
    })
    const after = peerMessage("after-restart")
    nats.emitRelay(SESSION, { subject: DIRECT, seq: 4, raw: after.raw, reply: "_INBOX.after" })
    await waitFor(async () => notifier.written.length >= 1, "a first write")
    expect(notifier.written.map((written) => written.eventId)).toEqual([after.id])
    expect(nats.repliesOn("_INBOX.restarted")).toEqual(["received", "done"])
  } finally {
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
  }
})

test("holds exactly its relay subject after registration, and no other subscription", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const { client, registrations } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
      heartbeatMs: 10,
    }),
  )
  try {
    await session.follow(["notifications.team.deploy", "notifications.dispatch.issue.DSP-7.>"])
    const ticks = registrations.length
    await waitFor(async () => registrations.length >= ticks + 2, "two more heartbeats")
    await settled()

    expect(registrations.at(-1)?.topics).toEqual(
      expect.arrayContaining(["notifications.team.deploy", "notifications.dispatch.issue.DSP-7.>"]),
    )
    expect([...nats.subscriptions.keys()]).toEqual([CONSUMER.subject])
    expect(nats.unsubscribed).toEqual([])
    expect(nats.published).toEqual([])
    expect(notifier.written).toEqual([])
  } finally {
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
  }
})

test("a connection probe on the relay subject is answered, follows a session-id change, and meets no subscriber once the session closes its connection", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const identity = new SessionIdentity(SESSION, "/tmp")
  const next = "ses_claude_next"
  const handoff = sessionHandoffFile(directory, 778)
  await writeSessionHandoff(handoff, SESSION)
  const { client, registrations } = listener((input) => noInterest(input.sessionID))
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
      heartbeatMs: 25,
      handoffPid: 778,
    }),
  )
  try {
    expect(nats.emitProbe(SESSION, "_INBOX.probe.1")).toBe(true)
    await waitFor(async () => nats.repliesOn("_INBOX.probe.1").length > 0, "the probe's answer")
    expect(nats.repliesOn("_INBOX.probe.1")).toEqual(["done"])
    const before = registrations.length
    await waitFor(async () => registrations.length > before, "a heartbeat after the probe")
    expect(delivery(registrations.at(-1))?.resume).toBeUndefined()

    await writeSessionHandoff(handoff, next)
    await waitFor(
      async () => identity.id === next && registrations.some((input) => input.sessionID === next),
      "the registration under the new id",
    )
    expect(nats.emitProbe(SESSION, "_INBOX.probe.2")).toBe(false)
    expect(nats.emitProbe(next, "_INBOX.probe.3")).toBe(true)
    await waitFor(async () => nats.repliesOn("_INBOX.probe.3").length > 0, "the new id's answer")
    expect(nats.repliesOn("_INBOX.probe.3")).toEqual(["done"])

    await session.shutdown()
    expect(nats.emitProbe(next, "_INBOX.probe.4")).toBe(false)
    expect(notifier.written).toEqual([])
  } finally {
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
  }
})

test("a reconnect begins a new epoch and registers it at once", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const { client, registrations } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      client,
    }),
  )
  try {
    const firstEpoch = delivery(registrations[0])?.epoch
    expect(firstEpoch).toBeString()
    const before = registrations.length
    nats.emitStatus("reconnect")
    await waitFor(async () => registrations.length > before, "a registration after the reconnect")
    const renewed = delivery(registrations.at(-1))?.epoch
    expect(renewed).toBeString()
    expect(renewed).not.toBe(firstEpoch)
  } finally {
    await session.shutdown()
  }
})

test("a gap the registration reports is told once, through the notice path", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  let gap = true
  const { client } = listener(() => {
    const answer = { ...noInterest(), delivery: { ...CONSUMER, gap } }
    gap = false
    return answer
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
    }),
  )
  try {
    const message = peerMessage("after-gap")
    nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 40,
      raw: message.raw,
      reply: "_INBOX.gap",
      gap: true,
    })
    await waitFor(async () => {
      for (const write of notifier.pending) write.resolve()
      return nats.repliesOn("_INBOX.gap").includes("done")
    }, "done")
    expect(notifier.written.map((written) => written.eventId)).toEqual([undefined, message.id])
    const notices = notifier.written.filter((written) => written.eventId === undefined)
    expect(notices).toHaveLength(1)
    expect(notices[0]?.content).toContain("72 hours")
  } finally {
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
  }
})

const ADMISSION_UNANSWERED = "waits for Claude Code's mod, which did not answer the admission read"

function terminalModLink(
  silent: () => boolean,
  writes: ModCallArguments["session.message"][],
  answer: (index: number) => ModCallResults["session.message"] = () => ({ as: "prompt" }),
): Pick<ModLink, "request" | "connected"> {
  return {
    connected: () => true,
    request: async <N extends ModCallName>(
      call: N,
      args: ModCallArguments[N],
    ): Promise<ModCallResults[N]> => {
      if (silent()) {
        throw new ModRequestNotSentError(
          `the mod request ${call} was not sent before its 1000 ms timeout`,
        )
      }
      if (call === "session.state") {
        return { interactive: true, idle: true, unread: [] } as unknown as ModCallResults[N]
      }
      if (call === "session.message") {
        writes.push(args as ModCallArguments["session.message"])
        return answer(writes.length - 1) as unknown as ModCallResults[N]
      }
      throw new Error(`the stand-in mod takes no ${call}`)
    },
  }
}

async function tmuxSession(
  link: Pick<ModLink, "request" | "connected">,
  accept: (id: string) => unknown,
) {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const accepts: unknown[] = []
  const recoveries: string[] = []
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const mod = modSession({ link, warn: () => undefined })
  const stored = (id: string) => ({
    message_id: id,
    body: "Dispatch's stored body",
    delivery: "steer",
    write_receipt: "pending",
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier,
      client,
      claudeStop: {
        inboxSocket: undefined,
        stopSocket: undefined,
        tmux: { pane: { verify: async () => undefined, key: async () => false }, mod },
      },
      router: (state, reply, taken) =>
        createUserTurnRouter({
          state,
          reply,
          taken,
          sessionId: () => SESSION,
          dispatch: async () =>
            withHandoffRoutes({
              acceptMessageDelivery: async (
                id: string,
                _attempt: number,
                _actor: unknown,
                options: unknown,
              ) => {
                accepts.push(options)
                return accept(id)
              },
              recoverMessageDelivery: async (id: string) => {
                recoveries.push(id)
                return stored(id)
              },
            } as unknown as DispatchClient),
          session: mod,
          refreshSettings: () => undefined,
          effortPicked: () => undefined,
          warn: () => undefined,
        }),
    }),
  )
  const offer = async (messageId: string, delivered: number): Promise<string> => {
    const reply = `_INBOX.${messageId}-${delivered}`
    nats.emitRelay(SESSION, { ...personSend(messageId, 1), seq: 1, reply, delivered })
    return await nats.settled(reply)
  }
  return { session, notifier, accepts, recoveries, offer }
}

async function stderrDuring(act: () => Promise<void>): Promise<string[]> {
  const stderr = spyOn(process.stderr, "write")
  try {
    await act()
    return stderr.mock.calls.map(([chunk]) => String(chunk))
  } finally {
    stderr.mockRestore()
  }
}

test("in a tmux terminal session, a Send whose admission read the silent mod never answers is offered again past the third offer, then accepted once and handed over once when the mod answers", async () => {
  const messageId = "55555555-5555-4555-8555-555555555555"
  let silent = true
  const writes: ModCallArguments["session.message"][] = []
  const terminal = await tmuxSession(
    terminalModLink(() => silent, writes),
    (id) => ({
      message_id: id,
      body: "Dispatch's stored body",
      delivery: "steer",
      write_receipt: "pending",
    }),
  )
  try {
    const lines = await stderrDuring(async () => {
      for (const delivered of [1, 2, 3, 4, 5]) {
        expect(await terminal.offer(messageId, delivered)).toBe("nak")
      }
      silent = false
      expect(await terminal.offer(messageId, 6)).toBe("done")
    })
    expect(terminal.accepts).toHaveLength(1)
    expect(writes.map((write) => write.message.kind)).toEqual(["person"])
    expect(lines.filter((line) => line.includes(ADMISSION_UNANSWERED))).toEqual(
      [1, 2, 3, 4, 5].map(
        () =>
          `envoy-channel: frame 1 ${ADMISSION_UNANSWERED}; it comes again — the mod request session.state was not sent before its 1000 ms timeout\n`,
      ),
    )
    expect(lines.filter((line) => line.includes("consumer delivery: frame 1 failed"))).toEqual([])
    expect(lines.filter((line) => line.startsWith(DELIVERY_FAILED_LINE))).toEqual([])
    expect(
      terminal.notifier.notifications.filter((shown) =>
        shown.content.includes("message not shown"),
      ),
    ).toEqual([])
  } finally {
    await terminal.session.shutdown()
  }
})

test("in a tmux terminal session, a Send whose silent mod answers its admission read only past Dispatch's minute is shown once as a card, and nothing is written as the person's turn", async () => {
  const messageId = "66666666-6666-4666-8666-666666666666"
  let silent = true
  const writes: ModCallArguments["session.message"][] = []
  const terminal = await tmuxSession(
    terminalModLink(() => silent, writes),
    () => {
      throw new DispatchServiceError(
        "ACCEPT_STALE",
        409,
        "attempt 1 was requested more than a minute ago",
      )
    },
  )
  try {
    for (const delivered of [1, 2, 3, 4, 5]) {
      expect(await terminal.offer(messageId, delivered)).toBe("nak")
    }
    silent = false
    expect(await terminal.offer(messageId, 6)).toBe("done")
    expect(terminal.accepts).toHaveLength(1)
    expect(terminal.accepts[0]).not.toHaveProperty("handled")
    expect(
      terminal.notifier.notifications.filter((shown) => shown.dispatchMessageId === messageId),
    ).toHaveLength(1)
    expect(writes).toEqual([])
    expect(
      terminal.notifier.notifications.filter((shown) =>
        shown.content.includes("message not shown"),
      ),
    ).toEqual([])
  } finally {
    await terminal.session.shutdown()
  }
})

test("in a tmux terminal session, a Send accepted before its mod went silent has its frames nak'd as its own, with no admission line, and is written once when the mod answers", async () => {
  const messageId = "77777777-7777-4777-8777-777777777777"
  let silent = false
  const writes: ModCallArguments["session.message"][] = []
  const terminal = await tmuxSession(
    terminalModLink(
      () => silent,
      writes,
      (index) => {
        if (index === 0) {
          throw new ModRequestFailedError("the composer refused the message", "nothing")
        }
        return { as: "prompt" }
      },
    ),
    (id) => ({
      message_id: id,
      body: "Dispatch's stored body",
      delivery: "steer",
      write_receipt: "pending",
    }),
  )
  try {
    expect(await terminal.offer(messageId, 1)).toBe("nak")
    silent = true
    const lines = await stderrDuring(async () => {
      for (const delivered of [2, 3, 4, 5]) {
        expect(await terminal.offer(messageId, delivered)).toBe("nak")
      }
    })
    expect(lines.filter((line) => line.includes(ADMISSION_UNANSWERED))).toEqual([])
    silent = false
    expect(await terminal.offer(messageId, 6)).toBe("done")
    expect(terminal.accepts).toHaveLength(1)
    expect(terminal.recoveries).toEqual([messageId])
    expect(writes.map((write) => write.message.kind)).toEqual(["person", "person"])
    expect(
      terminal.notifier.notifications.filter((shown) =>
        shown.content.includes("message not shown"),
      ),
    ).toEqual([])
  } finally {
    await terminal.session.shutdown()
  }
})

test("GitHub topics withheld before or after a deeper outage are told as followed again once beside its end, in each such outage, and an outage without them tells only its own end", () => {
  const refusal = (reason: string) =>
    new EnvoyApiError({
      method: "POST",
      url: "http://127.0.0.1:4000/v1/interests/subscribe",
      status: 503,
      responseBody: JSON.stringify({ error: "refused", reason }),
    })
  const withhold = (outage: InboundUnavailable) => outage.refused(refusal("repositories_unknown"))
  const refuse = (outage: InboundUnavailable) => outage.refused(refusal("no_grant"))
  for (const [failures, unavailable, restored] of [
    [
      [withhold, refuse],
      ["github_withheld", "refused"],
      ["refused", "github_withheld"],
    ],
    [[refuse, withhold], ["refused"], ["refused", "github_withheld"]],
    [[withhold], ["github_withheld"], ["github_withheld"]],
    [[refuse], ["refused"], ["refused"]],
  ] as const) {
    const told: string[] = []
    const outage = inboundUnavailableWithTopics(({ kind }) => told.push(kind), {
      restored: ({ kind }) => told.push(`${kind} ended`),
    })
    const whole = [...unavailable, ...restored.map((kind) => `${kind} ended`)]
    for (const failure of failures) failure(outage)
    outage.accepted()
    expect(told.splice(0)).toEqual(whole)
    outage.accepted()
    expect(told.splice(0)).toEqual([])

    for (const failure of failures) failure(outage)
    outage.accepted()
    expect(told.splice(0)).toEqual(whole)

    refuse(outage)
    outage.accepted()
    expect(told.splice(0)).toEqual(["refused", "refused ended"])
  }
})

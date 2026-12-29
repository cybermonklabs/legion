import { expect, onTestFinished, setSystemTime, spyOn, test } from "bun:test"
import { once } from "node:events"
import { appendFile, mkdir } from "node:fs/promises"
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
import { errors } from "@nats-io/nats-core"
import type { ModCallArguments, ModEvent } from "../hooks/mod-protocol"
import {
  claudeSessionNotifier,
  claudeTurnStopParts,
  type FindDurableEvent,
  startChannelSession,
  terminalNotifier,
} from "../src/envoy-channel-server"
import { createInboxNotifier, INBOX_CAPABILITIES } from "../src/legion-inbox"
import { modSession } from "../src/mod-session"
import { readReplayState, replayStateFile, writeReplayState } from "../src/replay-state"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { createUserTurnRouter, takeWithdrawn } from "../src/user-turn-router"
import { inboundUnavailableWithTopics } from "../src/withheld-topics-outage"
import {
  FakeNats,
  FakeNotifier,
  heldNotifier,
  noInterest,
  recordingClient,
  sessionOptions,
  settled,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { NO_TRANSCRIPT } from "./no-transcript"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const scratchState = useScratchState()
const inboxPrefix = "claude-envoy-inbox"
const inboxDirectory = temporaryDirectories(inboxPrefix, {
  root: socketRoot("envoy-channel-consumer.test.ts's inbox", (root) =>
    socketPathRefusal(join(root, `${inboxPrefix}-XXXXXX`, "inbox.sock")),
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
  const path = join(inboxDirectory(), "inbox.sock")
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
    notifier: createInboxNotifier(path),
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
          ...NO_TRANSCRIPT,
          state,
          reply,
          taken,
          sessionId: () => SESSION,
          dispatch: async () =>
            ({
              acceptMessageDelivery: async (id: string) => {
                accepted.push(id)
                return { message_id: id, body: "Dispatch's stored body", delivery: "steer" }
              },
            }) as unknown as DispatchClient,
          session: modSession({
            link: {
              connected: () => false,
              request: async () => {
                throw new Error("the bridge must deliver the Send")
              },
            },
            warn: () => undefined,
          }),
          inbox: inbox.notifier.notification,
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
    expect(await stopped).toEqual({ outcome: "stopped", withdrawn: [messageId] })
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
          ...NO_TRANSCRIPT,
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

const SENDER = { id: "alice", kind: "user" }

const waitingSend = (id: string) =>
  JSON.stringify({
    event_id: `evt-${id}`,
    source: "dispatch",
    source_event_id: `source-${id}`,
    topic: DIRECT,
    issued_at: 1_760_000_000_000,
    payload_summary: "Not that file.",
    payload: JSON.stringify({
      event: {
        actor: SENDER,
        issue_key: null,
        type: "message.created",
        payload: {
          id,
          author: SENDER,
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

async function openWaiting(input: {
  readonly directory: string
  readonly accepts: string[]
  readonly identity?: SessionIdentity
  readonly handoffPid?: number
  readonly find?: FindDurableEvent
  readonly firstAnswer?: Promise<void>
}) {
  const { accepts, directory, identity = new SessionIdentity(SESSION, process.cwd()) } = input
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const written: unknown[] = []
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const claude = modSession({
    link: {
      connected: () => true,
      request: async (_, args) => {
        const { message } = args as ModCallArguments["session.message"]
        const uuid = `row-${written.push(args)}`
        if (written.length === 1) await input.firstAnswer
        return (
          message.kind === "person"
            ? { as: "prompt", waits: true }
            : { as: "row", uuid, waits: true }
        ) as never
      },
    },
    warn: () => undefined,
  })
  const reading = new AbortController()
  onTestFinished(() => reading.abort())
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      connection: nats,
      notifier:
        input.handoffPid === undefined
          ? notifier
          : input.find === undefined
            ? claudeSessionNotifier({
                claude,
                configDir: directory,
                environment: {},
                sessionId: () => identity.id,
                signal: reading.signal,
              })
            : terminalNotifier(claude, undefined, input.find),
      client,
      ...(input.handoffPid === undefined ? {} : { handoffPid: input.handoffPid }),
      router: (state, reply, taken) =>
        createUserTurnRouter({
          ...NO_TRANSCRIPT,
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
          session: claude,
          refreshSettings: () => undefined,
          effortPicked: () => undefined,
          warn: () => undefined,
        }),
    }),
  )
  const observe = (event: ModEvent) => {
    claude.observe(event)
    session.observe(event)
  }
  const enter = (id: string) => {
    observe({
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
    observe({ kind: "rows-read", uuids: [`row-of-${id}`] })
  }
  const store = async (sessionId: string, uuid: string) => {
    const { content } = written.at(-1) as ModCallArguments["session.message"]
    const line = { type: "attachment", sessionId, uuid, parentUuid: null, attachment: { content } }
    await mkdir(join(directory, "projects", "work"), { recursive: true })
    await appendFile(
      join(directory, "projects", "work", `${sessionId}.jsonl`),
      `${JSON.stringify({ ...line, timestamp: new Date().toISOString() })}\n`,
    )
  }
  return { enter, observe, nats, notifier, session, store, written }
}

test("a Send that waits for the running turn holds back no later frame, is answered done once it entered, and enters again as the person's own where the session closed before", async () => {
  const directory = scratchState()
  const accepts: string[] = []
  const messageId = "55555555-5555-4555-8555-555555555555"
  const open = () => openWaiting({ directory, accepts })
  const other = "66666666-6666-4666-8666-666666666666"

  const first = await open()
  try {
    first.nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 1,
      raw: waitingSend(other),
      reply: "_INBOX.a",
    })
    first.nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 2,
      raw: waitingSend(messageId),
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

  const again = { subject: DIRECT, seq: 2, raw: waitingSend(messageId), delivered: 2 }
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

async function moveSession(to: {
  readonly directory: string
  readonly handoffPid: number
  readonly id: string
  readonly identity: SessionIdentity
  readonly nats: FakeNats
}): Promise<void> {
  const { directory, handoffPid, id, identity, nats } = to
  await writeSessionHandoff(sessionHandoffFile(directory, handoffPid), id)
  await waitFor(
    async () => identity.id === id && nats.subscriptions.has(deliverSubject(id)),
    `the session to listen as ${id}`,
  )
}

test.each(["the person's message", "another agent's message"] as const)(
  "%s that Claude Code has not answered when the session changes is handed over again once the session is back",
  async (kind) => {
    const directory = scratchState()
    const identity = new SessionIdentity(SESSION, process.cwd())
    const handoffPid = kind === "the person's message" ? 786 : 787
    const answer = Promise.withResolvers<void>()
    const { nats, observe, session, written } = await openWaiting({
      accepts: [],
      directory,
      firstAnswer: answer.promise,
      handoffPid,
      identity,
    })
    const move = (id: string) => moveSession({ directory, handoffPid, id, identity, nats })
    const raw =
      kind === "the person's message"
        ? waitingSend("88888888-8888-4888-8888-888888888888")
        : peerMessage("unanswered").raw
    try {
      nats.emitRelay(SESSION, { subject: DIRECT, seq: 1, raw, reply: "_INBOX.a" })
      await waitFor(async () => written.length === 1, "the first write")
      observe({ kind: "session-end", reason: "clear" })
      await move("ses_cleared")
      expect(await nats.settled("_INBOX.a")).toBe("nak")

      await move(SESSION)
      nats.emitRelay(SESSION, { subject: DIRECT, seq: 1, raw, delivered: 2, reply: "_INBOX.b" })
      await waitFor(async () => nats.repliesOn("_INBOX.b").length > 0, "an answer to the repeat")
      expect(nats.repliesOn("_INBOX.b")).toEqual(["received"])
      answer.resolve()
      await waitFor(async () => written.length === 2, "the write after the return")
    } finally {
      answer.resolve()
      await session.shutdown()
    }
  },
)

test("a card whose session changes while its transcript is read is not written in the next one, and is once the session is back", async () => {
  const directory = scratchState()
  const identity = new SessionIdentity(SESSION, process.cwd())
  const handoffPid = 785
  const read = Promise.withResolvers<{ readonly definitive: true }>()
  let reads = 0
  const { nats, session, written } = await openWaiting({
    accepts: [],
    directory,
    find: async () => {
      reads += 1
      return await read.promise
    },
    handoffPid,
    identity,
  })
  const move = (id: string) => moveSession({ directory, handoffPid, id, identity, nats })
  const { raw } = peerMessage("late")
  try {
    nats.emitRelay(SESSION, { subject: DIRECT, seq: 1, raw, reply: "_INBOX.a" })
    await waitFor(async () => reads === 1, "the look into the transcript")
    await move("ses_cleared")
    read.resolve({ definitive: true })
    expect(await nats.settled("_INBOX.a")).toBe("nak")
    expect(written).toEqual([])

    await move(SESSION)
    nats.emitRelay(SESSION, { subject: DIRECT, seq: 1, raw, delivered: 2, reply: "_INBOX.b" })
    await waitFor(async () => written.length === 1, "the write after the return")
  } finally {
    await session.shutdown()
  }
})

test.each(["the person's message", "another agent's message"] as const)(
  "%s that waits when the session moves to another id goes back to Envoy, and is handed over again once the session is back",
  async (kind) => {
    const directory = scratchState()
    const identity = new SessionIdentity(SESSION, process.cwd())
    const handoffPid = kind === "the person's message" ? 783 : 784
    const move = (id: string) => moveSession({ directory, handoffPid, id, identity, nats })
    const messageId = "77777777-7777-4777-8777-777777777777"
    const raw = kind === "the person's message" ? waitingSend(messageId) : peerMessage("waits").raw
    const { enter, nats, observe, session, store, written } = await openWaiting({
      accepts: [],
      directory,
      handoffPid,
      identity,
    })
    try {
      nats.emitRelay(SESSION, { subject: DIRECT, seq: 1, raw, reply: "_INBOX.a" })
      await waitFor(async () => written.length === 1, "the first write")
      expect(nats.repliesOn("_INBOX.a")).toEqual(["received"])
      observe({ kind: "session-end", reason: "clear" })
      await move("ses_cleared")
      expect(await nats.settled("_INBOX.a")).toBe("nak")

      await move(SESSION)
      nats.emitRelay(SESSION, { subject: DIRECT, seq: 1, raw, delivered: 2, reply: "_INBOX.b" })
      await waitFor(async () => written.length === 2, "the write after the return")
      expect(nats.repliesOn("_INBOX.b").at(-1)).not.toBe("done")
      if (kind === "the person's message") enter(messageId)
      else {
        observe({ kind: "rows-read", uuids: ["row-2"] })
        await store(SESSION, "row-2")
      }
      expect(await nats.settled("_INBOX.b")).toBe("done")
    } finally {
      await session.shutdown()
    }
  },
)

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
  await first.closeForGood(new errors.AuthorizationError("Authorization Violation"))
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

test("a gap the registration reports is told once, through the status path", async () => {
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
    await waitFor(async () => notifier.written.length >= 1, "gap notice at tell time")
    session.observe({ kind: "turn-start", turnId: "initial-turn" })
    for (const write of notifier.pending) write.resolve()
    await settled()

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
    const gapEventId = `retention-gap:${STREAM}`
    expect(notifier.written.map((written) => written.eventId)).toEqual([gapEventId, message.id])
    const notices = notifier.written.filter((written) => written.status === true)
    expect(notices).toHaveLength(1)
    expect(notices[0]?.content).toContain("72 hours")
  } finally {
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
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

test("retention_gap status at tell time; gapDisplayed at turn-start; restart after turn-start does not retell", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })
  const nats = new FakeNats()
  const held = heldNotifier()

  const { client } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: 151 },
  }))

  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap status written at tell time")
    expect(held.written[0]?.content).toContain("72 hours")
    expect(held.written[0]?.status).toBe(true)

    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === true
    }, "gap_pending persisted after tell")
    const afterTell = await readReplayState(replayStateFile(directory, SESSION))
    expect(afterTell.consumer?.gap_pending).toBe(true)

    held.pending[0]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 150
    }, "gap_floor set after notification ack")

    const afterAck = await readReplayState(replayStateFile(directory, SESSION))
    expect(afterAck.consumer?.gap_floor).toBe(150)
    expect(afterAck.consumer?.gap_pending).toBe(true)

    session.observe({ kind: "turn-start", turnId: "turn-1" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === undefined
    }, "gap_pending cleared at turn-start")

    session.observe({ kind: "turn-start", turnId: "turn-2" })
    await settled()
    expect(held.written).toHaveLength(1)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }

  const nats2 = new FakeNats()
  const held2 = heldNotifier()
  const { client: client2 } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: 151 },
  }))
  const session2 = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats2,
      notifier: held2.notifier,
      client: client2,
    }),
  )
  try {
    await settled()
    expect(held2.written).toHaveLength(0)
    session2.observe({ kind: "turn-start", turnId: "turn-after-restart" })
    await settled()
    expect(held2.written).toHaveLength(0)
  } finally {
    for (const write of held2.pending) write.resolve()
    await session2.shutdown()
  }
})

test("higher floor before turn-start: later epoch status acked and confirmed at turn-start", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })

  let gapFloor = 151
  const nats = new FakeNats()
  const held = heldNotifier()

  const { client } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: gapFloor },
  }))

  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "first gap status written")
    expect(held.written[0]?.status).toBe(true)

    held.pending[0]?.resolve()
    await settled()

    gapFloor = 201
    session.capabilitiesChanged()
    await waitFor(async () => held.written.length >= 2, "second gap status written")

    held.pending[1]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 200
    }, "gap_floor updated to 200")

    const beforeTurn = await readReplayState(replayStateFile(directory, SESSION))
    expect(beforeTurn.consumer?.gap_floor).toBe(200)
    expect(beforeTurn.consumer?.gap_pending).toBe(true)

    session.observe({ kind: "turn-start", turnId: "turn-1" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === undefined
    }, "gap_pending cleared at turn-start")

    const afterTurn = await readReplayState(replayStateFile(directory, SESSION))
    expect(afterTurn.consumer?.gap_floor).toBe(200)
    expect(afterTurn.consumer?.gap_pending).toBeUndefined()
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

test("acknowledged status keeps gap_pending until turn-start; crash before turn-start retells on restart", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })
  const nats = new FakeNats()
  const held = heldNotifier()

  const { client } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: 151 },
  }))

  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap status written at tell time")

    held.pending[0]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 150
    }, "gap_floor set after ack")

    const afterAck = await readReplayState(replayStateFile(directory, SESSION))
    expect(afterAck.consumer?.gap_pending).toBe(true)
    expect(afterAck.consumer?.gap_floor).toBe(150)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }

  const nats2 = new FakeNats()
  const held2 = heldNotifier()
  const { client: client2 } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: 151 },
  }))
  const session2 = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats2,
      notifier: held2.notifier,
      client: client2,
    }),
  )
  try {
    await waitFor(async () => held2.written.length >= 1, "retold gap status after restart")
    expect(held2.written[0]?.content).toContain("72 hours")
    expect(held2.written[0]?.status).toBe(true)

    expect(held2.written).toHaveLength(1)

    held2.pending[0]?.resolve()
    await settled()

    session2.observe({ kind: "turn-start", turnId: "turn-after-restart" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === undefined
    }, "gap_pending cleared after turn-start on restart")
  } finally {
    for (const write of held2.pending) write.resolve()
    await session2.shutdown()
  }
})

test("failed status preserves gap_pending; restart retells and clears at turn-start", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })
  const nats = new FakeNats()
  const held = heldNotifier()

  const { client } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: 151 },
  }))

  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap status written at tell time")

    held.pending[0]?.reject(new Error("host failed"))
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === true
    }, "gap_pending persisted after reject")
    const afterReject = await readReplayState(replayStateFile(directory, SESSION))
    expect(afterReject.consumer?.gap_pending).toBe(true)
    expect(afterReject.consumer?.gap_floor).toBeUndefined()
  } finally {
    for (const write of held.pending) {
      try {
        write.resolve()
      } catch {}
    }
    await session.shutdown()
  }

  const nats2 = new FakeNats()
  const held2 = heldNotifier()
  const { client: client2 } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: 151 },
  }))
  const session2 = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats2,
      notifier: held2.notifier,
      client: client2,
    }),
  )
  try {
    await waitFor(async () => held2.written.length >= 1, "retold gap status after restart")
    expect(held2.written[0]?.content).toContain("72 hours")
    expect(held2.written[0]?.status).toBe(true)

    expect(held2.written).toHaveLength(1)

    held2.pending[0]?.resolve()
    await settled()

    session2.observe({ kind: "turn-start", turnId: "turn-after-restart" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === undefined
    }, "gap_pending cleared after turn-start on restart")
  } finally {
    for (const write of held2.pending) write.resolve()
    await session2.shutdown()
  }
})

test("stale relay ack does not clear new relay's gap_pending", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })

  const nats = new FakeNats()
  const held = heldNotifier()
  const identity = new SessionIdentity(SESSION, "/tmp")
  const next = "ses_next"
  const handoff = sessionHandoffFile(directory, 999)
  await writeSessionHandoff(handoff, SESSION)

  const { client, registrations } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: 151 },
  }))

  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      connection: nats,
      notifier: held.notifier,
      client,
      handoffPid: 999,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap status written for relay A")
    expect(held.written[0]?.status).toBe(true)

    await writeSessionHandoff(handoff, next)
    await waitFor(
      async () => identity.id === next && registrations.some((input) => input.sessionID === next),
      "session identity changed to new relay",
    )

    held.pending[0]?.resolve()
    await waitFor(async () => held.written.length >= 2, "gap status written for relay B")

    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, next))
      return s.consumer?.gap_pending === true
    }, "gap_pending set for relay B")

    const afterStaleAck = await readReplayState(replayStateFile(directory, next))
    expect(afterStaleAck.consumer?.gap_pending).toBe(true)

    held.pending[1]?.resolve()
    await settled()

    session.observe({ kind: "turn-start", turnId: "turn-relay-b" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, next))
      return s.consumer?.gap_pending === undefined
    }, "gap_pending cleared for relay B at turn-start")
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

test("rejected showStatus leaves gap_pending for retell on restart", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })
  const nats = new FakeNats()
  const held = heldNotifier()

  const { client } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: 151 },
  }))

  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap status written")
    expect(held.written[0]?.status).toBe(true)

    held.pending[0]?.reject(new Error("host failed"))
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === true
    }, "gap_pending persisted after reject")
    const afterReject = await readReplayState(replayStateFile(directory, SESSION))
    expect(afterReject.consumer?.gap_pending).toBe(true)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }

  const nats2 = new FakeNats()
  const held2 = heldNotifier()
  const { client: client2 } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: 151 },
  }))
  const session2 = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats2,
      notifier: held2.notifier,
      client: client2,
    }),
  )
  try {
    await waitFor(async () => held2.written.length >= 1, "retold gap status after restart")
    expect(held2.written[0]?.content).toContain("72 hours")

    held2.pending[0]?.resolve()
    await settled()

    session2.observe({ kind: "turn-start", turnId: "turn-retry" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === undefined
    }, "gap_pending cleared after retry ack")
  } finally {
    for (const write of held2.pending) write.resolve()
    await session2.shutdown()
  }
})

test("pending status bound to relay A is not confirmed on relay B after handoff without new gap", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })

  const nats = new FakeNats()
  const held = heldNotifier()
  const identity = new SessionIdentity(SESSION, "/tmp")
  const next = "ses_next_no_gap"
  const handoff = sessionHandoffFile(directory, 888)
  await writeSessionHandoff(handoff, SESSION)

  let reportGap = true
  const { client, registrations } = listener(() => {
    const answer = {
      ...noInterest(),
      delivery: reportGap ? { ...CONSUMER, gap: true, consumer_start: 151 } : CONSUMER,
    }
    return answer
  })

  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      connection: nats,
      notifier: held.notifier,
      client,
      handoffPid: 888,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap status written for relay A")

    reportGap = false
    await writeSessionHandoff(handoff, next)
    await waitFor(
      async () => identity.id === next && registrations.some((input) => input.sessionID === next),
      "session identity changed to relay B",
    )

    held.pending[0]?.resolve()
    await settled()

    session.observe({ kind: "turn-start", turnId: "turn-relay-b" })
    await settled()

    const gapWrites = held.written.filter(
      (w) => w.status === true && w.content?.includes("72 hours"),
    )
    expect(gapWrites).toHaveLength(1) // only relay A's
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

test("retention gap: rising floor writes two status calls with floor-scoped eventId", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })

  let gapFloor = 151
  const nats = new FakeNats()
  const held = heldNotifier()

  const { client } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: gapFloor },
  }))

  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    // Gap told — notification written at tell time with floor-scoped eventId.
    await waitFor(async () => held.written.length >= 1, "first gap status written")
    expect(held.written[0]?.content).toContain("72 hours")
    expect(held.written[0]?.status).toBe(true)
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === true
    }, "gap_pending persisted after tell")
    const afterTell = await readReplayState(replayStateFile(directory, SESSION))
    expect(afterTell.consumer?.gap_pending).toBe(true)

    // Resolve the first gap notification so gap_floor is committed.
    held.pending[0]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 150
    }, "gap_floor set after first ack")

    // Higher floor arrives — DIFFERENT eventId because floor changed.
    // The host writes a fresh row (different writeOnce key).
    gapFloor = 201
    session.capabilitiesChanged()
    await waitFor(async () => held.written.length >= 2, "second gap status written")
    expect(held.written[1]?.eventId).toBe("retention-gap:stream-1:200")

    held.pending[1]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 200
    }, "gap_floor updated to 200")

    // turn-start calls displayPendingGap; gapAckPending fires gapDisplayed.
    session.observe({ kind: "turn-start", turnId: "turn-1" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === undefined
    }, "gap_pending cleared at turn-start")

    const final = await readReplayState(replayStateFile(directory, SESSION))
    expect(final.consumer?.gap_floor).toBe(200)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

test("retention gap: gap told at tell time, turn-start acks, restart retells with same eventId", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })
  const nats = new FakeNats()
  const held = heldNotifier()

  const { client } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: 151 },
  }))

  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    // Notification written at tell time with stable eventId.
    await waitFor(async () => held.written.length >= 1, "gap status written")
    expect(held.written[0]?.content).toContain("72 hours")
    expect(held.written[0]?.status).toBe(true)
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    held.pending[0]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 150
    }, "gap_floor set after notification ack")

    // turn-start: gapAckPending fires gapDisplayed.
    session.observe({ kind: "turn-start", turnId: "active-turn" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === undefined
    }, "gap_pending cleared at turn-start")

    // turn-complete does not re-set gap_pending.
    session.observe({ kind: "turn-complete", turnId: "active-turn", stopReason: "answer" })
    await settled()
    const afterComplete = await readReplayState(replayStateFile(directory, SESSION))
    expect(afterComplete.consumer?.gap_pending).toBeUndefined()
    expect(afterComplete.consumer?.gap_floor).toBe(150)

    expect(held.written).toHaveLength(1)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }

  // Restart: gap_pending cleared. No retell, no notification.
  const nats2 = new FakeNats()
  const held2 = heldNotifier()
  const { client: client2 } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: false, consumer_start: 151 },
  }))
  const session2 = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats2,
      notifier: held2.notifier,
      client: client2,
    }),
  )
  try {
    await settled()
    expect(held2.written).toHaveLength(0)

    session2.observe({ kind: "turn-start", turnId: "turn-after-restart" })
    await settled()
    expect(held2.written).toHaveLength(0)
  } finally {
    for (const write of held2.pending) write.resolve()
    await session2.shutdown()
  }
})

test("retention gap: idle restart retells with floor-scoped eventId, host verifies row presence", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })
  const nats = new FakeNats()
  const held = heldNotifier()

  const { client } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: 151 },
  }))

  // Session 1: gap told, notification written, no turns, idle shutdown.
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap status written")
    expect(held.written[0]?.content).toContain("72 hours")
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    held.pending[0]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 150
    }, "gap_floor set")

    const afterTell = await readReplayState(replayStateFile(directory, SESSION))
    expect(afterTell.consumer?.gap_pending).toBe(true)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }

  // Session 2: restore with gap_pending=true. Retell fires (gap:false).
  // The retell writes with the same floor-scoped eventId; the real host
  // calls writeOnce which checks rowStands before returning a stored record.
  // If the row vanished (idle kill before flush), rowStands returns false,
  // writeOnce deletes the stale store record, and writes a fresh row.
  const nats2 = new FakeNats()
  const held2 = heldNotifier()
  const { client: client2 } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: false, consumer_start: 151 },
  }))
  const session2 = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats2,
      notifier: held2.notifier,
      client: client2,
    }),
  )
  try {
    // Retell writes with same floor-scoped eventId.
    await waitFor(async () => held2.written.length >= 1, "retold notification")
    expect(held2.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    held2.pending[0]?.resolve()
    await settled()
    // turn-start: gapAckPending fires gapDisplayed.
    session2.observe({ kind: "turn-start", turnId: "first-real-turn" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === undefined
    }, "gap_pending cleared after retold ack")

    expect(held2.written).toHaveLength(1)
  } finally {
    for (const write of held2.pending) write.resolve()
    await session2.shutdown()
  }

  // Session 3: gap_pending cleared. No retell, no notification.
  const nats3 = new FakeNats()
  const held3 = heldNotifier()
  const { client: client3 } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: false, consumer_start: 151 },
  }))
  const session3 = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats3,
      notifier: held3.notifier,
      client: client3,
    }),
  )
  try {
    await settled()
    expect(held3.written).toHaveLength(0)

    session3.observe({ kind: "turn-start", turnId: "turn-after-second-restart" })
    await settled()
    expect(held3.written).toHaveLength(0)
  } finally {
    for (const write of held3.pending) write.resolve()
    await session3.shutdown()
  }
})

test("retention gap: typed prompt path — tell-time write visible before turn, turn-start acks", async () => {
  // Regression: an ordinary typed Claude prompt (no Envoy delivery) must see
  // the gap notification. The tell-time write puts the row in the in-memory
  // transcript before any turn. When the user types, the model request reads
  // the in-memory transcript and includes the gap status row.
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })
  const nats = new FakeNats()
  const held = heldNotifier()

  const { client } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: 151 },
  }))

  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    // Tell-time write: gap notification written before any user input.
    await waitFor(async () => held.written.length >= 1, "gap status written at tell time")
    expect(held.written[0]?.content).toContain("72 hours")
    expect(held.written[0]?.status).toBe(true)
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    held.pending[0]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 150
    }, "gap_floor set")

    // Verify gap_pending is set (waiting for ack).
    const afterTell = await readReplayState(replayStateFile(directory, SESSION))
    expect(afterTell.consumer?.gap_pending).toBe(true)

    // Simulate a typed prompt: no Envoy delivery, just a turn-start event.
    // The model request includes the tell-time row; turn-start acks it.
    session.observe({ kind: "turn-start", turnId: "typed-prompt-turn" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === undefined
    }, "gap_pending cleared by typed prompt turn-start")

    // No second write: the tell-time write is the only one.
    expect(held.written).toHaveLength(1)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

test("retention gap: rejected tell-time write defers to enqueue, deferredGapStatus preserved through rejection", async () => {
  // Regression: when showStatus fails at tell time, delivery.status catches
  // and sets deferredGapStatus. The enqueue handler writes it after
  // personTurnStep and checkRecipient on the next accepted delivery.
  // If the notification is rejected, deferredGapStatus is preserved and
  // gap_pending stays true for a future retry.
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })
  const nats = new FakeNats()
  const held = heldNotifier()

  const { client } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: 151 },
  }))

  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    // Tell-time write fires.
    await waitFor(async () => held.written.length >= 1, "gap notification written")
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    // Reject the notification — simulates host failure.
    held.pending[0]?.reject(new Error("host refused the write"))
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === true
    }, "gap_pending persisted after reject")
    // gap_pending stays true: the gap was not acked.
    const afterReject = await readReplayState(replayStateFile(directory, SESSION))
    expect(afterReject.consumer?.gap_pending).toBe(true)

    // The gap status is deferred for the enqueue fallback path.
    // No turn-start ack fires because gapAckPending was not set (write failed).
    session.observe({ kind: "turn-start", turnId: "turn-after-reject" })
    await settled()
    const stillPending = await readReplayState(replayStateFile(directory, SESSION))
    expect(stillPending.consumer?.gap_pending).toBe(true)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

test("retention gap: same floor retell uses same eventId across heartbeats", async () => {
  // After acceptance, a heartbeat re-registration at the same floor does NOT
  // produce a second write — the gap is already queued. Exactly one write
  // reaches the host through the next turn.
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })
  const nats = new FakeNats()
  const held = heldNotifier()

  const { client, registrations } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: 151 },
  }))

  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "first gap status written")
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    // Resolve the first write so gap_floor is set.
    held.pending[0]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 150
    }, "gap_floor set")

    // Heartbeat re-registration with same gap — prove it completes.
    const before = registrations.length
    session.capabilitiesChanged()
    await waitFor(async () => registrations.length > before, "heartbeat registration completed")

    // No second write: the gap is already in the queue.
    expect(held.written).toHaveLength(1)

    // Turn-start clears gap_pending with the single accepted write.
    await settled()
    session.observe({ kind: "turn-start", turnId: "turn-after-heartbeat" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === undefined
    }, "gap_pending cleared")
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

test("retention gap: restart before durable — hypothesis observation", async () => {
  // HYPOTHESIS: after an idle session writes the gap notification at tell time
  // via appendRow (engine.append), the row is in the in-memory transcript but
  // NOT on disk until a turn completes or the session ends gracefully. If the
  // session is killed before that, the row vanishes but writeOnce's store
  // record survives. After restart, writeOnce finds the stale record and must
  // verify the row still exists via rowStands.
  //
  // FOCUSED OBSERVATION for the host trial:
  //   After idle startup with gap_pending=true and no turns:
  //   1. The tell-time write fires (a notification call appears).
  //   2. Kill the process before any turn or graceful shutdown.
  //   3. Restart: the retell fires (a second notification call appears).
  //   4. If the host's writeOnce returns the stored result without a fresh
  //      row (rowStands returned true for a vanished uuid), the model never
  //      sees the notification. This confirms the hypothesis.
  //   5. If the host's writeOnce detects the vanished row (rowStands returns
  //      false), it deletes the stale record and writes a fresh row. The
  //      model sees the notification on the next turn.
  //
  // This test verifies the channel-level behavior: gap_pending stays true
  // through idle shutdown, and the retell fires on restart.
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })
  const nats = new FakeNats()
  const held = heldNotifier()

  const { client } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: true, consumer_start: 151 },
  }))

  // Session 1: gap told, no turns, killed.
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap status written")
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")
    // Resolve — the row is "appended" but NOT flushed (no turn).
    held.pending[0]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 150
    }, "gap_floor set")
    // gap_pending stays true: no turn-start acked it.
    const afterTell = await readReplayState(replayStateFile(directory, SESSION))
    expect(afterTell.consumer?.gap_pending).toBe(true)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }

  // Session 2: restart. Retell fires because gap_pending is true.
  const nats2 = new FakeNats()
  const held2 = heldNotifier()
  const { client: client2 } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: false, consumer_start: 151 },
  }))
  const session2 = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats2,
      notifier: held2.notifier,
      client: client2,
    }),
  )
  try {
    // The retell fires with the same floor-scoped eventId.
    // In the real host, writeOnce should check rowStands. If the previous
    // row vanished (hypothesis), writeOnce writes a fresh row.
    await waitFor(async () => held2.written.length >= 1, "retold notification after restart")
    expect(held2.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    held2.pending[0]?.resolve()
    await settled()
    // turn-start: ack the retold notification.
    session2.observe({ kind: "turn-start", turnId: "first-turn-after-restart" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === undefined
    }, "gap_pending cleared after retell ack")
  } finally {
    for (const write of held2.pending) write.resolve()
    await session2.shutdown()
  }
})

test("retention gap: stream recreation at same floor produces different eventId", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })

  // Start on stream-1 with gap at floor 150, then switch to stream-2.
  // The switch reply carries gap:false (stream_recreated only).
  // A later registration on stream-2 reports the genuinely new known gap.
  let currentStream = STREAM
  let gapAnswer: { gap: boolean; consumer_start?: number } = { gap: true, consumer_start: 151 }
  const nats = new FakeNats()
  const held = heldNotifier()

  const { client, registrations } = listener(() => ({
    ...noInterest(),
    delivery: {
      ...consumerDelivery(SESSION, { streamID: currentStream }),
      ...gapAnswer,
    },
  }))

  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    // Gap told on stream-1 at floor 150.
    await waitFor(async () => held.written.length >= 1, "first gap status written")
    expect(held.written[0]?.content).toContain("72 hours")
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    held.pending[0]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 150
    }, "gap_floor settled to 150")

    // Stream switch with gap:false — only stream_recreated, no retention_gap.
    currentStream = "stream-2"
    gapAnswer = { gap: false }
    session.capabilitiesChanged()

    await waitFor(async () => held.written.length >= 2, "stream_recreated notice written")
    // stream_recreated goes through showNotice (no eventId).
    held.pending[1]?.resolve()

    // Genuinely new known gap on the new stream, on a later registration.
    gapAnswer = { gap: true, consumer_start: 151 }
    const before = registrations.length
    session.capabilitiesChanged()
    await waitFor(async () => registrations.length > before, "new stream registration completed")

    await waitFor(async () => held.written.length >= 3, "new stream gap status written")
    // After switchStream, resumePoint() is undefined (written=undefined for the new stream).
    // sameStream=false, canSetFloor=false, so the eventId carries no floor component.
    // It still differs from stream-1's eventId.
    expect(held.written[2]?.eventId).toBe("retention-gap:stream-2")
    expect(held.written[2]?.eventId).not.toBe(held.written[0]?.eventId)

    held.pending[2]?.resolve()
    await settled()
    session.observe({ kind: "turn-start", turnId: "turn-after-recreation" })
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

test("retention gap: gap:true on recreation produces only stream_recreated", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })

  let currentStream = STREAM
  let gapAnswer: { gap: boolean; consumer_start?: number } = { gap: true, consumer_start: 151 }
  const nats = new FakeNats()
  const held = heldNotifier()

  const { client, registrations } = listener(() => ({
    ...noInterest(),
    delivery: {
      ...consumerDelivery(SESSION, { streamID: currentStream }),
      ...gapAnswer,
    },
  }))

  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "first gap status written")
    held.pending[0]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 150
    }, "gap_floor settled")

    currentStream = "stream-2"
    gapAnswer = { gap: true, consumer_start: 151 }
    session.capabilitiesChanged()

    await waitFor(async () => held.written.length >= 2, "stream_recreated written")
    held.pending[1]?.resolve()

    gapAnswer = { gap: false }
    const before = registrations.length
    session.capabilitiesChanged()
    await waitFor(async () => registrations.length > before, "gap:false registration completed")

    expect(held.written).toHaveLength(2)

    await settled()
    session.observe({ kind: "turn-start", turnId: "turn-after-recreation" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === undefined
    }, "gap_pending cleared")
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

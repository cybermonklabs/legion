import { expect, it, onTestFinished, setSystemTime, spyOn } from "bun:test"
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
import type { ClaudeRecordRuntime } from "../src/claude-record-delivery"
import {
  type ChannelNotifier,
  claudeNotifier,
  claudeSessionNotifier,
  claudeTurnStopParts,
  type FindDurableEvent,
  startChannelSession,
  terminalNotifier,
} from "../src/envoy-channel-server"
import { createInboxNotifier, INBOX_CAPABILITIES } from "../src/legion-inbox"
import { type ModSession, modSession } from "../src/mod-session"
import { takeWithdrawn } from "../src/recorded-user-turns"
import { readReplayState, replayStateFile, writeReplayState } from "../src/replay-state"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { claimSessionNotice, removeSessionNotice, sessionNoticeFile } from "../src/session-state"
import {
  createUserTurnRouter,
  type TellSession,
  type UserTurnRouterOptions,
} from "../src/user-turn-router"
import type { UserTurnState } from "../src/user-turn-state"
import { inboundUnavailableWithTopics } from "../src/withheld-topics-outage"
import {
  FakeNats,
  FakeNotifier,
  heldNotifier,
  noInterest,
  optionsWithoutRecords,
  optionsWithRecords,
  recordingClient,
  sessionOptions,
  settled,
  testOnBothPaths as test,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { storedRow } from "./claude-stored-rows"
import { NO_TRANSCRIPT } from "./no-transcript"
import { isolatePaneEnvironment } from "./pane-environment"
import { readSessionNoticeSync } from "./read-session-notice"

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
const ACCEPTED = "2026-09-30T00:00:01Z"

const CONSUMER = consumerDelivery(SESSION, { streamID: STREAM })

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

test("a terminal session answers a relay frame received at once and done only once the write into the conversation resolves", async (optionsOn) => {
  const directory = scratchState()
  const nats = new FakeNats()
  const held = heldNotifier()
  const { client, registrations } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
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

test("a relay frame that reaches the session after it moved to another id is refused as switch", async (optionsOn) => {
  const directory = scratchState()
  const nats = new FakeNats()
  const held = heldNotifier()
  const identity = new SessionIdentity(SESSION, "/tmp")
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    optionsOn(identity, directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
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

test("a relay frame that reaches the session once its stop began is refused as shutdown", async (optionsOn) => {
  const directory = scratchState()
  const nats = new FakeNats()
  const held = heldNotifier()
  const stop = new AbortController()
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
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
    await nats.settled("_INBOX.writing")

    expect(nats.repliesOn("_INBOX.late")).toEqual(["received", "refused:shutdown", "nak"])
    expect(nats.repliesOn("_INBOX.writing")).toEqual(
      optionsOn === optionsWithRecords
        ? ["received", "refused:shutdown", "nak"]
        : ["received", expect.stringMatching(/^refusal:taken:\d+:\d+:1:shutdown$/), "done"],
    )
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

test("a shutdown that closes the relay under a frame the session still writes sends refused:shutdown, then nak", async (optionsOn) => {
  const directory = scratchState()
  const nats = new FakeNats()
  const held = heldNotifier()
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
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

test("bridge mode answers done once the inbox says Claude Code took the message, and nak on an inbox error", async (optionsOn) => {
  const directory = scratchState()
  const inbox = await heldInbox()
  const nats = new FakeNats()
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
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

it("bridge mode answers done for a delivery this server's Stop withdrew, and records no delivery", async () => {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, process.cwd()), directory, {
      connection: nats,
      notifier: inbox.notifier,
      capabilities: () => INBOX_CAPABILITIES,
      claudeStop: { inboxSocket: inbox.path, stopSocket: inbox.path },
      client,
      router: (state, reply, taken) =>
        createUserTurnRouter({
          ...NO_TRANSCRIPT,
          tell: () => undefined,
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
test("a Send whose take Dispatch refuses because a Stop of this session withdrew it is answered done, neither a turn nor a card, and is not taken again", async (optionsOn) => {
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
    optionsOn(new SessionIdentity(SESSION, process.cwd()), directory, {
      connection: nats,
      notifier,
      client,
      router: (
        state: UserTurnState,
        reply: UserTurnRouterOptions["reply"],
        taken: UserTurnRouterOptions["taken"],
        _tell: TellSession,
        records?: ClaudeRecordRuntime,
      ) =>
        createUserTurnRouter({
          ...NO_TRANSCRIPT,
          tell: () => undefined,
          ...(records === undefined ? {} : { records }),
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
      request: async (_, args, requestOptions) => {
        requestOptions?.taken?.(0)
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
    optionsWithoutRecords(identity, directory, {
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
          tell: () => undefined,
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

it("a Send that waits for the running turn holds back no later frame, is answered done once it entered, and enters again as the person's own where the session closed before", async () => {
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

it.each(["the person's message", "another agent's message"] as const)(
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

it("a card whose session changes while its transcript is read is not written in the next one, and is once the session is back", async () => {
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

it.each(["the person's message", "another agent's message"] as const)(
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

it("with records, a Send that waits for the running turn holds back no later frame, is answered done once it entered, and enters again as the person's own where the session closed before", async () => {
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
    const written: ModCallArguments["session.message"][] = []
    const claude = modSession({
      link: {
        connected: () => true,
        request: async (call, args) => {
          if (call !== "session.message") return {} as never
          written.push(args as ModCallArguments["session.message"])
          return { as: "prompt", waits: true } as never
        },
      },
      warn: () => undefined,
    })
    const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
    const session = await startChannelSession(
      sessionOptions(new SessionIdentity(SESSION, process.cwd()), directory, {
        connection: nats,
        notifier,
        client,
        router: (
          state: UserTurnState,
          reply: UserTurnRouterOptions["reply"],
          taken: UserTurnRouterOptions["taken"],
          _tell: TellSession,
          records?: ClaudeRecordRuntime,
        ) =>
          createUserTurnRouter({
            ...NO_TRANSCRIPT,
            ...(records === undefined ? {} : { records }),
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
                getMessageThread: async (id: string) => ({
                  message: {
                    id,
                    body: "Not that file.",
                    deliveries: accepts.includes(id)
                      ? [{ attempt: 1, session_id: SESSION, state: "sent", accepted_at: ACCEPTED }]
                      : [],
                  },
                }),
              }) as unknown as DispatchClient,
            session: claude,
            refreshSettings: () => undefined,
            effortPicked: () => undefined,
            warn: () => undefined,
          }),
      }),
    )
    const enter = async (id: string): Promise<void> => {
      const uuid = crypto.randomUUID()
      const token = written.find(
        ({ message }) => message.kind === "person" && message.messageId === id,
      )?.attributionToken
      if (token !== undefined) {
        await claude.attributeRow({
          token,
          uuid,
          door: "delivery",
          submitted: true,
          phase: "before-next",
        })
        const project = join(directory, "projects", "workspace")
        const row = storedRow("2.1.358", "post", {
          sessionId: SESSION,
          uuid,
          text: "Not that file.",
        })
        await mkdir(project, { recursive: true })
        await appendFile(join(project, `${SESSION}.jsonl`), `${JSON.stringify(row)}\n`)
      }
      const entered: ModEvent = {
        kind: "append",
        at: Date.now(),
        uuid,
        door: "delivery",
        origin: { kind: "plugin", name: "claude-envoy", asUser: true },
        message: {
          type: "attachment",
          role: "user",
          content: [{ type: "text", text: "Not that file." }],
        },
        wrote: "message",
        dispatchMessageId: id,
      }
      claude.observe(entered)
      session.observe(entered)
      claude.observe({ kind: "rows-read", uuids: [uuid] })
    }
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

    await first.enter(other)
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
    await second.enter(messageId)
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

test("a frame written before a restart is answered done unshown after it, and the resume point is registered", async (optionsOn) => {
  const directory = scratchState()
  const message = peerMessage("once")
  const first = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const firstNats = new FakeNats()
  const firstNotifier = heldNotifier()
  const before = await startChannelSession(
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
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
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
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
  test(`a registration refused ${refusal.status} ${refusal.reason} leaves the session running, the outage is logged to stderr, the next heartbeat retries, the accepted registration restores delivery, and a second outage within the hour is logged on stderr alone`, async (optionsOn) => {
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
    const written: string[] = []
    const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
      written.push(String(chunk))
      return true
    })
    const onStderr = (prefix: string) => written.filter((line) => line.startsWith(prefix)).length
    const session = await startChannelSession(
      optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        notifier: notifier.notifier,
        client,
        heartbeatMs: 10,
      }),
    )
    const notices = () => notifier.written.filter((w) => w.eventId === undefined)
    try {
      expect([...nats.subscriptions.keys()]).toEqual([CONSUMER.subject])
      await waitFor(
        async () => onStderr("envoy-channel: this session receives nothing (") === 1,
        "the outage on stderr",
      )
      expect(written.some((line) => line.includes(refusal.reason))).toBe(true)
      expect(notices()).toHaveLength(0)

      const asked = registrations.length
      await waitFor(async () => registrations.length >= asked + 2, "two more registrations")
      expect(notices()).toHaveLength(0)

      refusing = false
      const accepted = registrations.length
      await waitFor(async () => registrations.length > accepted, "the accepted registration")
      await waitFor(
        async () => onStderr("envoy-channel: this session receives again") === 1,
        "the restore on stderr",
      )
      expect(notices()).toHaveLength(0)

      const message = peerMessage("after-refusal")
      nats.emitRelay(SESSION, {
        subject: DIRECT,
        seq: 12,
        raw: message.raw,
        reply: "_INBOX.after-refusal",
      })
      await waitFor(async () => {
        for (const write of notifier.pending) write.resolve()
        return notifier.written.some((w) => w.eventId === message.id)
      }, "the frame after the refusal")

      const after = registrations.length
      await waitFor(async () => registrations.length >= after + 2, "two more registrations")

      refusing = true
      await waitFor(
        async () => onStderr("envoy-channel: this session receives nothing (") === 2,
        "the second outage on stderr",
      )
      refusing = false
      await waitFor(
        async () => onStderr("envoy-channel: this session receives again") === 2,
        "the second restore on stderr",
      )
      for (const write of notifier.pending) write.resolve()
      expect(notices()).toHaveLength(0)
    } finally {
      for (const write of notifier.pending) write.resolve()
      await session.shutdown()
      stderr.mockRestore()
    }
  })
}

async function refusingSession(handoffPid?: number) {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const identity = new SessionIdentity(SESSION, "/tmp")
  const handoff = handoffPid === undefined ? undefined : sessionHandoffFile(directory, handoffPid)
  if (handoff !== undefined) await writeSessionHandoff(handoff, SESSION)
  let refusing = false
  const { client, registrations } = listener((input) => {
    if (!refusing) return { ...noInterest(input.sessionID), delivery: CONSUMER }
    throw new EnvoyApiError({
      method: "POST",
      url: "http://127.0.0.1:4000/v1/interests/subscribe",
      status: 503,
      responseBody: JSON.stringify({
        error: "the listener could not give this session a consumer",
        reason: "consumer_error",
      }),
    })
  })
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
      heartbeatMs: 10,
      ...(handoffPid === undefined ? {} : { handoffPid }),
    }),
  )
  const notices = () => {
    for (const write of notifier.pending) write.resolve()
    return notifier.written.filter((written) => written.eventId === undefined)
  }
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  const onStderr = (line: string) => written.filter((chunk) => chunk.startsWith(line)).length
  const flap = async () => {
    const told = onStderr("envoy-channel: this session receives nothing (")
    refusing = true
    await waitFor(
      async () => onStderr("envoy-channel: this session receives nothing (") > told,
      "the outage on stderr",
    )
    const restored = onStderr("envoy-channel: this session receives again")
    refusing = false
    await waitFor(
      async () => onStderr("envoy-channel: this session receives again") > restored,
      "the restore on stderr",
    )
    notices()
  }
  const stop = async () => {
    stderr.mockRestore()
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
  }
  return { identity, handoff, registrations, notices, written, onStderr, flap, stop }
}

test("three outage and recovery cycles across an hour advance each log the real cause on stderr, produce no hourly summary, and send no automatic transcript message", async () => {
  const OUTAGE = "envoy-channel: this session receives nothing ("
  const RESTORE = "envoy-channel: this session receives again"
  const CAUSE = "the listener could not give this session a consumer (reason: consumer_error)"
  const run = await refusingSession()
  const start = Date.now()
  try {
    await run.flap()
    await run.flap()
    expect(run.notices()).toHaveLength(0)
    expect(run.onStderr(OUTAGE)).toBe(2)
    expect(run.onStderr(RESTORE)).toBe(2)
    const outageLines = run.written.filter((l) => l.startsWith(OUTAGE))
    expect(outageLines).toHaveLength(2)
    for (const line of outageLines) expect(line).toContain(CAUSE)

    setSystemTime(new Date(start + 61 * 60_000))
    await run.flap()
    expect(run.onStderr(OUTAGE)).toBe(3)
    expect(run.onStderr(RESTORE)).toBe(3)
    const allOutages = run.written.filter((l) => l.startsWith(OUTAGE))
    expect(allOutages).toHaveLength(3)
    for (const line of allOutages) expect(line).toContain(CAUSE)

    const pairs = run.written.filter((l) => l.startsWith(OUTAGE) || l.startsWith(RESTORE))
    expect(pairs).toHaveLength(6)
    for (let i = 0; i < pairs.length; i++) {
      expect(pairs[i]).toMatch(
        i % 2 === 0 ? new RegExp(`^${OUTAGE.replace(/[()]/g, "\\$&")}`) : new RegExp(`^${RESTORE}`),
      )
    }

    expect(run.written.some((l) => /times since/.test(l))).toBe(false)
    expect(run.notices()).toHaveLength(0)
  } finally {
    setSystemTime()
    await run.stop()
  }
})

test("a session the handoff file moves to inside the hour of the session before's outage has its own first outage logged on stderr", async () => {
  const run = await refusingSession(783)
  const next = "ses_claude_after_clear"
  try {
    await run.flap()
    expect(run.notices()).toHaveLength(0)

    if (run.handoff === undefined) throw new Error("the row needs a handoff file")
    await writeSessionHandoff(run.handoff, next)
    await waitFor(
      async () =>
        run.identity.id === next && run.registrations.some((input) => input.sessionID === next),
      "the registration under the new id",
    )
    await run.flap()
    expect(run.onStderr("envoy-channel: this session receives nothing (")).toBeGreaterThanOrEqual(2)
    expect(run.notices()).toHaveLength(0)
  } finally {
    await run.stop()
  }
})

// If this test fails because it is brittle, delete it.
test("(e) past the bound a bus-outage 503 is written to stderr as a registration not recorded for certain, and the accepted registration after it as one the listener recorded", async (optionsOn) => {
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
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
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
    await waitFor(
      async () =>
        written.some((line) =>
          line.includes("this session's registration is not recorded for certain"),
        ),
      "the unrecorded outage on stderr past the bound",
    )
    expect(written).toContain(
      `envoy-channel: this session's registration is not recorded for certain (${unrecorded}), and the session registers again at every heartbeat\n`,
    )
    expect(notices()).toHaveLength(0)

    refusing = false
    await waitFor(
      async () =>
        written.some((line) =>
          line.includes("the listener recorded a registration of this session"),
        ),
      "the recorded registration on stderr",
    )
    expect(written).toContain(
      "envoy-channel: the listener recorded a registration of this session\n",
    )
    expect(written.filter((line) => /receives (nothing|again)/.test(line))).toEqual([])
    expect(notices()).toHaveLength(0)
  } finally {
    setSystemTime()
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
    stderr.mockRestore()
  }
})

// If this test fails because it is brittle, delete it.
test("a 503 repositories_unknown writes a notice file and stderr as GitHub topics withheld, each with what the session receives where the listener held its registration and where it held none, and recovery is logged to stderr without a new notice file", async (optionsOn) => {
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
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
      heartbeatMs: 10,
    }),
  )
  const noticeFile = sessionNoticeFile(directory, SESSION)
  try {
    await waitFor(async () => readSessionNoticeSync(noticeFile) !== undefined, "the notice file")
    const content = readSessionNoticeSync(noticeFile)
    expect(content).toBeDefined()
    expect(content).toContain("Envoy GitHub topics withheld")
    expect(content).toContain(why)
    expect(content).toContain(
      "If the listener already held a registration of this session, it kept that registration and the session's consumer, so the session receives the messages of every other topic the listener follows for it",
    )
    expect(content).toContain(
      "If the listener held no registration of this session, the session receives nothing until a registration is accepted.",
    )
    expect(content).not.toContain("Envoy inbound unavailable")
    expect(written).toContain(
      `envoy-channel: the listener follows none of this session's GitHub topics now (${why}); the session's other messages still reach it if the listener already held its registration, and none reach it until a registration is accepted if it held none; registering again every heartbeat\n`,
    )

    refusing = false
    await waitFor(async () => {
      for (const write of notifier.pending) write.resolve()
      return written.some((line) =>
        line.includes("the listener follows this session's GitHub topics again"),
      )
    }, "the stderr recovery log")
    expect(written).toContain(
      "envoy-channel: the listener follows this session's GitHub topics again: a registration was accepted\n",
    )
    const notices = notifier.written.filter((write) => write.eventId === undefined)
    expect(notices).toHaveLength(0)
  } finally {
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
    stderr.mockRestore()
  }
})

test("a refusal before GitHub loss still writes one notice per interruption to the affected session", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  let refusalCount = 0
  let refusing = true
  const { client } = listener(() => {
    if (!refusing) return { ...noInterest(), delivery: CONSUMER }
    refusalCount += 1
    throw new EnvoyApiError({
      method: "POST",
      url: "http://127.0.0.1:4000/v1/interests/subscribe",
      status: 503,
      responseBody: JSON.stringify({
        error: "the repositories of PRIV's issues could not be read",
        reason: refusalCount === 1 ? "no_grant" : "repositories_unknown",
      }),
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
  const noticeFile = sessionNoticeFile(directory, SESSION)
  try {
    await waitFor(
      async () => readSessionNoticeSync(noticeFile) !== undefined,
      "the withheld notice file",
    )
    const content = readSessionNoticeSync(noticeFile)
    expect(content).toContain("Envoy GitHub topics withheld")
    expect(content).toContain("Check GitHub")
    expect(refusalCount).toBeGreaterThanOrEqual(2)

    refusing = false
    await waitFor(async () => {
      for (const write of notifier.pending) write.resolve()
      return written.some((line) =>
        line.includes("the listener follows this session's GitHub topics again"),
      )
    }, "the stderr recovery log")

    const claim = claimSessionNotice(noticeFile)
    if (claim !== undefined) await removeSessionNotice(claim.claimed)

    refusing = true
    refusalCount = 0
    await waitFor(
      async () => readSessionNoticeSync(noticeFile) !== undefined,
      "one new notice file after re-refusal",
    )
    const secondContent = readSessionNoticeSync(noticeFile)
    expect(secondContent).toContain("Envoy GitHub topics withheld")
    expect(refusalCount).toBeGreaterThanOrEqual(2)
  } finally {
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
    stderr.mockRestore()
  }
})

test("sendGithubWithheldOnce re-arms when the file write fails, so the next refusal episode writes again", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const { client } = listener(() => {
    throw new EnvoyApiError({
      method: "POST",
      url: "http://127.0.0.1:4000/v1/interests/subscribe",
      status: 503,
      responseBody: JSON.stringify({
        error: "the repositories of PRIV's issues could not be read",
        reason: "repositories_unknown",
      }),
    })
  })
  const stderrLines: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    stderrLines.push(String(chunk))
    return true
  })
  const { writeFileSync, unlinkSync } = await import("node:fs")
  const noticesPath = join(directory, "notices")
  writeFileSync(noticesPath, "blocker")
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: notifier.notifier,
      client,
      heartbeatMs: 10,
    }),
  )
  try {
    await waitFor(
      async () =>
        stderrLines.some((line) =>
          line.includes("the session could not be told that GitHub topics were withheld"),
        ),
      "the stderr write failure log after re-arm",
    )
    unlinkSync(noticesPath)

    const noticeFile = sessionNoticeFile(directory, SESSION)
    await waitFor(
      async () => readSessionNoticeSync(noticeFile) !== undefined,
      "the re-armed notice file after failure",
    )
    const content = readSessionNoticeSync(noticeFile)
    expect(content).toContain("Envoy GitHub topics withheld")
  } finally {
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
    stderr.mockRestore()
  }
})

test("githubWithheldViaNotifier delivers through the notifier and writes no notice file", async () => {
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
      responseBody: JSON.stringify({
        error: "the repositories of PRIV's issues could not be read",
        reason: "repositories_unknown",
      }),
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
      githubWithheldViaNotifier: true,
    }),
  )
  try {
    await waitFor(async () => {
      for (const write of notifier.pending) write.resolve()
      return notifier.written.some(
        (n) => n.content?.includes("Envoy GitHub topics withheld") === true,
      )
    }, "the withheld notice through the notifier")
    const notices = notifier.written.filter((n) => n.eventId === undefined)
    expect(notices).toHaveLength(1)
    expect(notices[0]?.content).toContain("Envoy GitHub topics withheld")
    expect(notices[0]?.status).toBe(true)
    expect(notices[0]?.githubWithheld).toBe(true)
    expect(notices[0]?.session).toBe(SESSION)
    const noticeFile = sessionNoticeFile(directory, SESSION)
    expect(readSessionNoticeSync(noticeFile)).toBeUndefined()

    refusing = false
    await waitFor(async () => {
      for (const write of notifier.pending) write.resolve()
      return written.some((line) =>
        line.includes("the listener follows this session's GitHub topics again"),
      )
    }, "the stderr recovery log")
    expect(notifier.written.filter((n) => n.eventId === undefined)).toHaveLength(1)
  } finally {
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
    stderr.mockRestore()
  }
})

test("githubWithheldViaNotifier re-arms when the notifier rejects, and the next heartbeat delivers one notice", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  let rejectNotice = true
  const delivered: string[] = []
  const notifier: ChannelNotifier = {
    async notification(notification) {
      if (rejectNotice && notification.eventId === undefined) {
        throw new Error("transient display failure")
      }
      if (notification.eventId === undefined && notification.content !== undefined) {
        delivered.push(notification.content)
      }
    },
  }
  const { client } = listener(() => {
    throw new EnvoyApiError({
      method: "POST",
      url: "http://127.0.0.1:4000/v1/interests/subscribe",
      status: 503,
      responseBody: JSON.stringify({
        error: "the repositories of PRIV's issues could not be read",
        reason: "repositories_unknown",
      }),
    })
  })
  const stderrLines: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    stderrLines.push(String(chunk))
    return true
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier,
      client,
      heartbeatMs: 10,
      githubWithheldViaNotifier: true,
    }),
  )
  try {
    await waitFor(
      async () =>
        stderrLines.some((line) =>
          line.includes("the session could not be told that GitHub topics were withheld"),
        ),
      "the stderr failure log from the rejected notifier",
    )
    rejectNotice = false
    await waitFor(
      async () => delivered.length === 1,
      "one notice delivered after the notifier stops rejecting",
    )
    expect(delivered[0]).toContain("Envoy GitHub topics withheld")
    const noticeFile = sessionNoticeFile(directory, SESSION)
    expect(readSessionNoticeSync(noticeFile)).toBeUndefined()
  } finally {
    await session.shutdown()
    stderr.mockRestore()
  }
})

test("a late notifier failure after recovery does not re-arm the new episode", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const lateFailures: PromiseWithResolvers<void>[] = []
  const delivered: string[] = []
  const notifier: ChannelNotifier = {
    notification(notification) {
      if (notification.eventId === undefined && notification.content !== undefined) {
        delivered.push(notification.content)
      }
      if (lateFailures.length === 0) {
        const held = Promise.withResolvers<void>()
        lateFailures.push(held)
        return held.promise
      }
      return Promise.resolve()
    },
  }
  let heartbeats = 0
  let refusing = true
  const { client } = listener(() => {
    heartbeats += 1
    if (!refusing) return { ...noInterest(), delivery: CONSUMER }
    throw new EnvoyApiError({
      method: "POST",
      url: "http://127.0.0.1:4000/v1/interests/subscribe",
      status: 503,
      responseBody: JSON.stringify({
        error: "the repositories of PRIV's issues could not be read",
        reason: "repositories_unknown",
      }),
    })
  })
  const stderrLines: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    stderrLines.push(String(chunk))
    return true
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier,
      client,
      heartbeatMs: 10,
      githubWithheldViaNotifier: true,
    }),
  )
  try {
    await waitFor(
      async () => lateFailures.length === 1,
      "the first notice to be held in the notifier",
    )
    refusing = false
    await waitFor(async () => {
      return stderrLines.some((line) =>
        line.includes("the listener follows this session's GitHub topics again"),
      )
    }, "the stderr recovery log")
    refusing = true
    for (const held of lateFailures) held.reject(new Error("late failure"))
    await settled()
    await settled()
    await waitFor(async () => delivered.length >= 2, "the new-episode notice through the notifier")
    const baseline = heartbeats
    await waitFor(async () => heartbeats >= baseline + 5, "five heartbeats after the second notice")
    expect(delivered.filter((d) => d.includes("Envoy GitHub topics withheld"))).toHaveLength(2)
    expect(
      stderrLines.some((line) =>
        line.includes("the session could not be told that GitHub topics were withheld"),
      ),
    ).toBe(true)
  } finally {
    for (const held of lateFailures) held.resolve?.()
    await session.shutdown()
    stderr.mockRestore()
  }
})

test("the real Claude plugin path (claudeNotifier with no pane) sends a GitHub withheld notice through show, not showStatus", async () => {
  const shown: { text: string; content: readonly { type: string; text: string }[] }[] = []
  const statusRows: string[] = []
  const claude: Pick<ModSession, "connected" | "show" | "showStatus"> = {
    connected: () => true,
    async show(card) {
      shown.push({ text: card.text, content: card.content as { type: string; text: string }[] })
      return { as: "row" as const, uuid: "test-uuid" }
    },
    async showStatus(text) {
      statusRows.push(text)
    },
  }
  const notifier = claudeNotifier(claude, undefined, undefined, undefined)
  const result = await notifier.notification({ content: "Envoy GitHub topics withheld: test" })
  expect(shown).toHaveLength(1)
  expect(shown[0]?.text).toBe("Envoy GitHub topics withheld: test")
  expect(statusRows).toHaveLength(0)
  expect(result).toBe("taken")
})

test("red control: a status notification through the same notifier calls showStatus, not show", async () => {
  const shown: string[] = []
  const statusRows: string[] = []
  const claude: Pick<ModSession, "connected" | "show" | "showStatus"> = {
    connected: () => true,
    async show(card) {
      shown.push(card.text)
      return { as: "row" as const, uuid: "test-uuid" }
    },
    async showStatus(text) {
      statusRows.push(text)
    },
  }
  const notifier = claudeNotifier(claude, undefined, undefined, undefined)
  const result = await notifier.notification({
    content: "a status row",
    status: true,
  })
  expect(statusRows).toHaveLength(1)
  expect(statusRows[0]).toBe("a status row")
  expect(shown).toHaveLength(0)
  expect(result).toBe("taken")
})

// If this test fails because it is brittle, delete it.
test("a first relay open that fails at the start is logged to stderr past the bound, and the registration that opens the relay restores delivery", async (optionsOn) => {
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
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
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
  try {
    await waitFor(async () => tried >= 5, "five registrations with no relay subject")
    expect(written).toContainEqual(
      expect.stringContaining(
        "envoy-channel: registry heartbeat failed (this session holds no relay subject",
      ),
    )
    expect(registrations).toEqual([])
    expect(notifier.notifications.filter((w) => w.eventId === undefined)).toEqual([])

    setSystemTime(new Date(Date.now() + INBOUND_FIRST_OPEN_BOUND_MS + 1_000))
    await waitFor(
      async () =>
        written.some((line) => line.startsWith("envoy-channel: this session receives nothing (")),
      "the outage on stderr past the bound",
    )
    expect(
      written.filter((line) => line.startsWith("envoy-channel: this session receives nothing (")),
    ).toHaveLength(1)
    expect(written.some((line) => line.includes("Authorization Violation"))).toBe(true)
    expect(notifier.notifications.filter((w) => w.eventId === undefined)).toEqual([])

    reopened.resolve()
    await waitFor(
      async () =>
        written.some((line) => line.startsWith("envoy-channel: this session receives again")),
      "the restore on stderr",
    )
    expect(written).toContain(
      "envoy-channel: this session receives again: a registration was accepted\n",
    )
    expect(second.liveSubscriptions(deliverSubject(SESSION))).toBe(1)
    expect(delivery(registrations.at(-1))).toMatchObject({ consumer: true })
    expect(notifier.notifications.filter((w) => w.eventId === undefined)).toEqual([])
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

it("without records, a late BTW is passed over and answered done, and the frame after it is shown", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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

it("without records, a BTW the session failed to take is passed over when an ack-floor restart counts it 1 again", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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

it("without records, a passed-over BTW that a later ack-floor restart counts 1 again is not run", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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

it("without records, a BTW passed over as delivered twice is not run when a restart counts it 1", async () => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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

it.each([
  ["a late BTW", 2, "taken"],
  ["a BTW that the session failed to take", 1, "refused"],
] as const)(
  "with records, %s shows as one card, also when a restart counts it 1 again",
  async (_, delivered, first) => {
    const directory = scratchState()
    const nats = new FakeNats()
    const notifier = heldNotifier()
    const { client } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
    const session = await startChannelSession(
      optionsWithRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        notifier: notifier.notifier,
        client,
      }),
    )
    try {
      const btw = btwFrame("shown")
      const storedAt = new Date().toISOString()
      const frame = { subject: DIRECT, seq: 3, raw: btw.raw, storedAt }
      nats.emitRelay(SESSION, { ...frame, reply: "_INBOX.btw", delivered })
      await waitFor(async () => notifier.written.length === 1, "the BTW's card")
      if (first === "taken") notifier.pending[0]?.resolve()
      else notifier.pending[0]?.reject(new Error("the session could not take the BTW"))
      expect(await nats.settled("_INBOX.btw")).toBe(first === "taken" ? "done" : "nak")

      nats.emitRelay(SESSION, { ...frame, reply: "_INBOX.restarted", delivered: 1 })
      if (first === "refused") {
        await waitFor(async () => notifier.written.length === 2, "the BTW's card again")
        notifier.pending[1]?.resolve()
      }
      expect(await nats.settled("_INBOX.restarted")).toBe("done")
      const shown = notifier.written.length

      nats.emitRelay(SESSION, { ...frame, reply: "_INBOX.again", delivered: 1 })
      const after = peerMessage("after-the-card")
      nats.emitRelay(SESSION, { subject: DIRECT, seq: 4, raw: after.raw, reply: "_INBOX.after" })
      await waitFor(async () => notifier.written.length > shown, "the frame after the BTW")
      expect(notifier.written.slice(shown).map(({ eventId }) => eventId)).toEqual([after.id])
      expect(await nats.settled("_INBOX.again")).toBe("done")
    } finally {
      for (const write of notifier.pending) write.resolve()
      await session.shutdown()
    }
  },
)

test("holds exactly its relay subject after registration, and no other subscription", async (optionsOn) => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const { client, registrations } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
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

test("a connection probe on the relay subject is answered, follows a session-id change, and meets no subscriber once the session closes its connection", async (optionsOn) => {
  const directory = scratchState()
  const nats = new FakeNats()
  const notifier = heldNotifier()
  const identity = new SessionIdentity(SESSION, "/tmp")
  const next = "ses_claude_next"
  const handoff = sessionHandoffFile(directory, 778)
  await writeSessionHandoff(handoff, SESSION)
  const { client, registrations } = listener((input) => noInterest(input.sessionID))
  const session = await startChannelSession(
    optionsOn(identity, directory, {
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

test("a reconnect begins a new epoch and registers it at once", async (optionsOn) => {
  const directory = scratchState()
  const nats = new FakeNats()
  const { client, registrations } = listener(() => ({ ...noInterest(), delivery: CONSUMER }))
  const session = await startChannelSession(
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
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

test("a gap the registration reports is told once, through the status path", async (optionsOn) => {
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
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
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
    const gapEventId = expect.stringMatching(new RegExp(`^retention-gap:${STREAM}:[0-9a-f-]{36}$`))
    expect(notifier.written.map((written) => written.eventId)).toEqual([gapEventId, message.id])
    const notices = notifier.written.filter((written) => written.status === true)
    expect(notices).toHaveLength(1)
    expect(notices[0]?.content).toContain("72 hours")
  } finally {
    for (const write of notifier.pending) write.resolve()
    await session.shutdown()
  }
})

const refusal = (reason: string) =>
  new EnvoyApiError({
    method: "POST",
    url: "http://127.0.0.1:4000/v1/interests/subscribe",
    status: 503,
    responseBody: JSON.stringify({ error: "refused", reason }),
  })
const withhold = (outage: InboundUnavailable) => outage.refused(refusal("repositories_unknown"))
const refuse = (outage: InboundUnavailable) => outage.refused(refusal("no_grant"))

it("GitHub topics withheld before or after a deeper outage are told as followed again once beside its end, in each such outage, and an outage without them tells only its own end", () => {
  for (const [failures, unavailable, restored] of [
    [
      [withhold, refuse],
      ["github_withheld", "refused"],
      ["refused", "github_withheld"],
    ],
    [
      [refuse, withhold],
      ["refused", "github_withheld"],
      ["refused", "github_withheld"],
    ],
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

    for (const failure of failures) failure(outage)
    expect(told.splice(0)).toEqual([...unavailable])
    outage.sessionChanged()
    outage.accepted()
    expect(told.splice(0)).toEqual([])

    for (const failure of failures) failure(outage)
    expect(told.splice(0)).toEqual([...unavailable])
    outage.sessionChanged()
    refuse(outage)
    outage.accepted()
    expect(told.splice(0)).toEqual(["refused", "refused ended"])
  }
})

it("retention_gap status at tell time; gapDisplayed at turn-start; restart after turn-start does not retell", async () => {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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

it("higher floor before turn-start: later epoch status acked and confirmed at turn-start", async () => {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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

it("acknowledged status keeps gap_pending until turn-start; crash before turn-start retells on restart", async () => {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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

it("failed status preserves gap_pending; restart retells and clears at turn-start", async () => {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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

it("stale relay ack does not clear new relay's gap_pending", async () => {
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
    optionsWithoutRecords(identity, directory, {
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

it("rejected showStatus leaves gap_pending for retell on restart", async () => {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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

it("pending status bound to relay A is not confirmed on relay B after handoff without new gap", async () => {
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
    optionsWithoutRecords(identity, directory, {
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
    expect(gapWrites).toHaveLength(1)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

it("retention gap: rising floor writes two status calls with floor-scoped eventId", async () => {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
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

    held.pending[0]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 150
    }, "gap_floor set after first ack")

    gapFloor = 201
    session.capabilitiesChanged()
    await waitFor(async () => held.written.length >= 2, "second gap status written")
    expect(held.written[1]?.eventId).toBe("retention-gap:stream-1:200")

    held.pending[1]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 200
    }, "gap_floor updated to 200")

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

it("retention gap: gap told at tell time, turn-start acks, restart retells with same eventId", async () => {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap status written")
    expect(held.written[0]?.content).toContain("72 hours")
    expect(held.written[0]?.status).toBe(true)
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    held.pending[0]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 150
    }, "gap_floor set after notification ack")

    session.observe({ kind: "turn-start", turnId: "active-turn" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === undefined
    }, "gap_pending cleared at turn-start")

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

  const nats2 = new FakeNats()
  const held2 = heldNotifier()
  const { client: client2 } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: false, consumer_start: 151 },
  }))
  const session2 = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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

it("retention gap: idle restart retells with floor-scoped eventId, host verifies row presence", async () => {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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

  const nats2 = new FakeNats()
  const held2 = heldNotifier()
  const { client: client2 } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: false, consumer_start: 151 },
  }))
  const session2 = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats2,
      notifier: held2.notifier,
      client: client2,
    }),
  )
  try {
    await waitFor(async () => held2.written.length >= 1, "retold notification")
    expect(held2.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    held2.pending[0]?.resolve()
    await settled()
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

  const nats3 = new FakeNats()
  const held3 = heldNotifier()
  const { client: client3 } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: false, consumer_start: 151 },
  }))
  const session3 = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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

it("retention gap: typed prompt path — tell-time write visible before turn, turn-start acks", async () => {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap status written at tell time")
    expect(held.written[0]?.content).toContain("72 hours")
    expect(held.written[0]?.status).toBe(true)
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    held.pending[0]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 150
    }, "gap_floor set")

    const afterTell = await readReplayState(replayStateFile(directory, SESSION))
    expect(afterTell.consumer?.gap_pending).toBe(true)

    session.observe({ kind: "turn-start", turnId: "typed-prompt-turn" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === undefined
    }, "gap_pending cleared by typed prompt turn-start")

    expect(held.written).toHaveLength(1)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

it("retention gap: rejected tell-time write defers to enqueue, deferredGapStatus preserved through rejection", async () => {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap notification written")
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    held.pending[0]?.reject(new Error("host refused the write"))
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === true
    }, "gap_pending persisted after reject")
    const afterReject = await readReplayState(replayStateFile(directory, SESSION))
    expect(afterReject.consumer?.gap_pending).toBe(true)

    session.observe({ kind: "turn-start", turnId: "turn-after-reject" })
    await settled()
    const stillPending = await readReplayState(replayStateFile(directory, SESSION))
    expect(stillPending.consumer?.gap_pending).toBe(true)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

it("retention gap: same floor retell uses same eventId across heartbeats", async () => {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "first gap status written")
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    held.pending[0]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 150
    }, "gap_floor set")

    const before = registrations.length
    session.capabilitiesChanged()
    await waitFor(async () => registrations.length > before, "heartbeat registration completed")

    expect(held.written).toHaveLength(1)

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

it("retention gap: restart before durable — hypothesis observation", async () => {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap status written")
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

  const nats2 = new FakeNats()
  const held2 = heldNotifier()
  const { client: client2 } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, gap: false, consumer_start: 151 },
  }))
  const session2 = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats2,
      notifier: held2.notifier,
      client: client2,
    }),
  )
  try {
    await waitFor(async () => held2.written.length >= 1, "retold notification after restart")
    expect(held2.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    held2.pending[0]?.resolve()
    await settled()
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

it("retention gap: stream recreation at same floor produces different eventId", async () => {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "first gap status written")
    expect(held.written[0]?.content).toContain("72 hours")
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    held.pending[0]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 150
    }, "gap_floor settled to 150")

    currentStream = "stream-2"
    gapAnswer = { gap: false }
    session.capabilitiesChanged()

    await waitFor(async () => held.written.length >= 2, "stream_recreated notice written")
    held.pending[1]?.resolve()

    gapAnswer = { gap: true, consumer_start: 151 }
    const before = registrations.length
    session.capabilitiesChanged()
    await waitFor(async () => registrations.length > before, "new stream registration completed")

    await waitFor(async () => held.written.length >= 3, "new stream gap status written")
    expect(held.written[2]?.eventId).toBe("retention-gap:stream-2:150")
    expect(held.written[2]?.eventId).not.toBe(held.written[0]?.eventId)

    held.pending[2]?.resolve()
    await settled()
    session.observe({ kind: "turn-start", turnId: "turn-after-recreation" })
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

it("retention gap: gap:true on recreation produces only stream_recreated", async () => {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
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

it("retention gap: stream switch clears deferredGapStatus so stale status does not fire on new stream", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })
  const nats = new FakeNats()
  const held = heldNotifier()

  let currentStream = STREAM
  let gapAnswer: { gap: boolean; consumer_start?: number } = { gap: true, consumer_start: 151 }

  const { client, registrations } = listener(() => ({
    ...noInterest(),
    delivery: {
      ...consumerDelivery(SESSION, { streamID: currentStream }),
      ...gapAnswer,
    },
  }))

  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap notification written")
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")
    expect(held.written[0]?.status).toBe(true)

    held.pending[0]?.reject(new Error("host refused the write"))
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === true
    }, "gap_pending persisted after reject")
    expect(held.written.length).toBe(1)

    const beforeSwitch = held.written.length
    currentStream = "stream-2"
    gapAnswer = { gap: false }
    session.capabilitiesChanged()

    await waitFor(
      async () => registrations.length >= 2 && held.written.length > beforeSwitch,
      "the stream-2 registration and stream_recreated notice",
    )
    for (const p of held.pending.slice(1)) p.resolve()
    await settled()

    const afterNotices = held.written.length
    const message = peerMessage("after-switch")
    nats.emitRelay(SESSION, {
      subject: DIRECT,
      streamID: "stream-2",
      seq: 1,
      raw: message.raw,
      reply: "_INBOX.switch",
    })
    await waitFor(
      async () => held.written.length > afterNotices,
      "message delivery write on stream-2",
    )
    held.pending[held.pending.length - 1]?.resolve()
    await waitFor(
      async () => nats.repliesOn("_INBOX.switch").includes("done"),
      "message done on stream-2",
    )

    const statusRows = held.written.filter(
      (row) => row.status === true && row.eventId === "retention-gap:stream-1:150",
    )
    expect(statusRows).toHaveLength(1)
    expect(held.written[0]).toBe(statusRows[0])

    const postSwitchStatus = held.written
      .slice(beforeSwitch)
      .filter((row) => row.status === true && row.eventId === "retention-gap:stream-1:150")
    expect(postSwitchStatus).toHaveLength(0)

    const messageRows = held.written.filter((row) => row.eventId === message.id)
    expect(messageRows).toHaveLength(1)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

it("retention gap: late rejection after stream switch cannot reinstate deferredGapStatus", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })
  const nats = new FakeNats()
  const held = heldNotifier()

  let currentStream = STREAM
  let gapAnswer: { gap: boolean; consumer_start?: number } = { gap: true, consumer_start: 151 }

  const { client, registrations } = listener(() => ({
    ...noInterest(),
    delivery: {
      ...consumerDelivery(SESSION, { streamID: currentStream }),
      ...gapAnswer,
    },
  }))

  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap notification written")
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")

    currentStream = "stream-2"
    gapAnswer = { gap: false }
    session.capabilitiesChanged()
    await waitFor(async () => registrations.length >= 2, "stream-2 registration")
    await settled()

    held.pending[0]?.reject(new Error("late rejection after switch"))
    await waitFor(
      async () => held.written.length >= 2,
      "stream_recreated notice after late rejection",
    )
    held.pending[1]?.resolve()
    await settled()

    const message = peerMessage("after-late-reject")
    nats.emitRelay(SESSION, {
      subject: DIRECT,
      streamID: "stream-2",
      seq: 1,
      raw: message.raw,
      reply: "_INBOX.late",
    })
    await waitFor(
      async () => held.written.some((row) => row.eventId === message.id),
      "message delivery after late rejection",
    )
    const msgIdx = held.written.findIndex((row) => row.eventId === message.id)
    held.pending[msgIdx]?.resolve()
    await waitFor(
      async () => nats.repliesOn("_INBOX.late").includes("done"),
      "message done after late rejection",
    )

    const postSwitchGap = held.written
      .slice(1)
      .filter((row) => row.status === true && row.eventId === "retention-gap:stream-1:150")
    expect(postSwitchGap).toHaveLength(0)

    const messageRows = held.written.filter((row) => row.eventId === message.id)
    expect(messageRows).toHaveLength(1)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

it("retention gap: same-stream deferred gap status retries at next enqueue and clears gap_pending", async () => {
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
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap notification written")
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")
    expect(held.written[0]?.status).toBe(true)

    held.pending[0]?.reject(new Error("host refused the write"))
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === true
    }, "gap_pending persisted after reject")
    expect(held.written.length).toBe(1)

    const beforeEnqueue = held.written.length
    const message = peerMessage("same-stream-after-gap")
    nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 151,
      raw: message.raw,
      reply: "_INBOX.same",
    })

    await waitFor(async () => held.written.length > beforeEnqueue, "deferred gap status write")
    held.pending[held.pending.length - 1]?.resolve()

    await waitFor(
      async () => held.written.length > beforeEnqueue + 1,
      "message delivery write after deferred gap",
    )
    held.pending[held.pending.length - 1]?.resolve()
    await waitFor(
      async () => nats.repliesOn("_INBOX.same").includes("done"),
      "message done on same stream",
    )

    const statusRows = held.written.filter(
      (row) => row.status === true && row.eventId === "retention-gap:stream-1:150",
    )
    expect(statusRows).toHaveLength(2)

    const [rejected, accepted] = statusRows
    if (!rejected || !accepted) throw new Error("expected both attempts to display the gap")
    const rejectedIndex = held.written.indexOf(rejected)
    const acceptedIndex = held.written.indexOf(accepted)
    expect(rejectedIndex).toBe(0)
    expect(acceptedIndex).toBeGreaterThan(rejectedIndex)

    const messageRows = held.written.filter((row) => row.eventId === message.id)
    expect(messageRows).toHaveLength(1)
    const delivered = messageRows[0]
    if (!delivered) throw new Error("expected the message after the gap")
    const messageIndex = held.written.indexOf(delivered)
    expect(messageIndex).toBeGreaterThan(acceptedIndex)

    session.observe({ kind: "turn-start", turnId: "deferred-gap-turn" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending !== true && s.consumer !== undefined
    }, "gap_pending cleared after deferred success and turn-start")
    const finalState = await readReplayState(replayStateFile(directory, SESSION))
    expect(finalState.consumer?.gap_pending).not.toBe(true)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

it("retention gap: same-stream re-registration does not duplicate deferred", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })
  const nats = new FakeNats()
  const held = heldNotifier()

  let gapAnswer: { gap: boolean; consumer_start?: number } = { gap: true, consumer_start: 151 }
  const { client, registrations } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, ...gapAnswer },
  }))

  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap notification written")
    held.pending[0]?.reject(new Error("refused"))
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === true
    }, "gap_pending persisted")

    gapAnswer = { gap: false }
    session.capabilitiesChanged()
    await waitFor(async () => registrations.length >= 2, "re-registration")
    await waitFor(
      async () =>
        held.written.some(
          (row) =>
            row.status === true &&
            row.eventId === "retention-gap:stream-1:150" &&
            held.written.indexOf(row) > 0,
        ),
      "retell gap status from re-registration",
    )
    const retellIdx = held.written.findIndex(
      (row, i) => i > 0 && row.status === true && row.eventId === "retention-gap:stream-1:150",
    )
    held.pending[retellIdx]?.resolve()
    await settled()

    const message = peerMessage("after-rereg")
    nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 151,
      raw: message.raw,
      reply: "_INBOX.rereg",
    })
    await waitFor(
      async () => held.written.some((row) => row.eventId === message.id),
      "message delivery write",
    )
    const msgIdx = held.written.findIndex((row) => row.eventId === message.id)
    held.pending[msgIdx]?.resolve()
    await waitFor(
      async () => nats.repliesOn("_INBOX.rereg").includes("done"),
      "message done after re-registration",
    )

    const statusRows = held.written.filter(
      (row) => row.status === true && row.eventId?.startsWith("retention-gap:stream-1"),
    )
    expect(statusRows).toHaveLength(2)
    expect(statusRows[0]?.eventId).toBe("retention-gap:stream-1:150")
    expect(statusRows[1]?.eventId).toBe("retention-gap:stream-1:150")

    const messageRows = held.written.filter((row) => row.eventId === message.id)
    expect(messageRows).toHaveLength(1)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

it("retention gap: late successful deferred retry after higher same-stream floor does not retire newer warning", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    consumer: { resume: { stream_id: STREAM, seq: 100 }, follows: {} },
  })
  const nats = new FakeNats()
  const held = heldNotifier()

  let gapAnswer: { gap: boolean; consumer_start?: number } = { gap: true, consumer_start: 151 }

  const { client, registrations } = listener(() => ({
    ...noInterest(),
    delivery: { ...CONSUMER, ...gapAnswer },
  }))

  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: held.notifier,
      client,
    }),
  )
  try {
    await waitFor(async () => held.written.length >= 1, "gap notification written")
    expect(held.written[0]?.eventId).toBe("retention-gap:stream-1:150")
    held.pending[0]?.reject(new Error("refused"))
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending === true
    }, "gap_pending persisted")

    const message = peerMessage("trigger-deferred")
    nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 151,
      raw: message.raw,
      reply: "_INBOX.trigger",
    })
    await waitFor(async () => held.written.length >= 2, "deferred gap status write held")
    expect(held.written[1]?.status).toBe(true)
    expect(held.written[1]?.eventId).toBe("retention-gap:stream-1:150")

    gapAnswer = { gap: true, consumer_start: 251 }
    session.capabilitiesChanged()
    await waitFor(async () => registrations.length >= 2, "higher-floor registration")

    held.pending[1]?.resolve()

    await waitFor(
      async () => held.written.some((row) => row.eventId === message.id),
      "message delivery write after late-resolved deferred",
    )
    const msgIdx = held.written.findIndex((row) => row.eventId === message.id)
    held.pending[msgIdx]?.resolve()
    await waitFor(async () => nats.repliesOn("_INBOX.trigger").includes("done"), "message done")

    await waitFor(
      async () =>
        held.written.some(
          (row) => row.status === true && row.eventId === "retention-gap:stream-1:250",
        ),
      "higher-floor gap notice written",
    )

    const stateBeforeTurn = await readReplayState(replayStateFile(directory, SESSION))
    expect(stateBeforeTurn.consumer?.gap_pending).toBe(true)
    session.observe({ kind: "turn-start", turnId: "early-turn" })
    await settled()
    const afterEarlyTurn = await readReplayState(replayStateFile(directory, SESSION))
    expect(afterEarlyTurn.consumer?.gap_pending).toBe(true)

    const higherIdx = held.written.findIndex(
      (row) => row.status === true && row.eventId === "retention-gap:stream-1:250",
    )
    held.pending[higherIdx]?.resolve()
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_floor === 250
    }, "gap_floor settled at 250")

    session.observe({ kind: "turn-start", turnId: "late-success-turn" })
    await waitFor(async () => {
      const s = await readReplayState(replayStateFile(directory, SESSION))
      return s.consumer?.gap_pending !== true && s.consumer !== undefined
    }, "gap_pending cleared by higher-floor acknowledgement")
    const finalState = await readReplayState(replayStateFile(directory, SESSION))
    expect(finalState.consumer?.gap_pending).not.toBe(true)
    expect(finalState.consumer?.gap_floor).toBe(250)

    const messageRows = held.written.filter((row) => row.eventId === message.id)
    expect(messageRows).toHaveLength(1)
  } finally {
    for (const write of held.pending) write.resolve()
    await session.shutdown()
  }
})

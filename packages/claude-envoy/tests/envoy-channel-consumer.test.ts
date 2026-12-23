import { expect, setSystemTime, spyOn, test } from "bun:test"
import { once } from "node:events"
import { createServer, type Socket } from "node:net"
import { join } from "node:path"
import { BUS_UNANSWERED_PREFIX, legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { INBOUND_FIRST_OPEN_BOUND_MS } from "@legion/envoy-client/inbound-outage"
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
import { DELIVERY_FAILED_LINE, startChannelSession } from "../src/envoy-channel-server"
import { createInboxNotifier, INBOX_CAPABILITIES } from "../src/legion-inbox"
import { type ModLink, ModRequestFailedError, ModRequestNotSentError } from "../src/mod-link"
import { modSession } from "../src/mod-session"
import { readReplayState, replayStateFile } from "../src/replay-state"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { createUserTurnRouter } from "../src/user-turn-router"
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

/** The line the relay writes for each offer of a frame it naks because the tmux mod did not answer
 *  the admission read. */
const ADMISSION_UNANSWERED = "waits for Claude Code's mod, which did not answer the admission read"

/** A mod link of a terminal session whose mod sends nothing while `silent()` holds, as when Claude
 *  Code is stopped: no request of it is sent. Otherwise its `session.state` reads an interactive,
 *  idle session with no unread rows, and each `session.message` is pushed to `writes` and answered
 *  as `answer` gives, else as a prompt the engine took. */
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

/** A terminal session in tmux whose one mod serves both its router and its Stop, so the relay reads
 *  the mod's unread messages before each accept (`terminalModLink`). Dispatch accepts each Send as
 *  `accept` answers, after pushing the options of each accept to `accepts`, and recovers each with
 *  a write receipt still to post, pushed to `recoveries`. */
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
  /** Offers the frame of attempt 1 of the Send `messageId` the `delivered`th time, and answers how
   *  the relay settled it. */
  const offer = async (messageId: string, delivered: number): Promise<string> => {
    const reply = `_INBOX.${messageId}-${delivered}`
    nats.emitRelay(SESSION, { ...personSend(messageId, 1), seq: 1, reply, delivered })
    return await nats.settled(reply)
  }
  return { session, notifier, accepts, recoveries, offer }
}

/** The stderr lines written while `act` runs. */
async function stderrDuring(act: () => Promise<void>): Promise<string[]> {
  const stderr = spyOn(process.stderr, "write")
  try {
    await act()
    return stderr.mock.calls.map(([chunk]) => String(chunk))
  } finally {
    stderr.mockRestore()
  }
}

// A person's Send reaches a tmux terminal session while Claude Code is stopped, so the mod answers
// nothing and the relay cannot read its unread messages before the accept. That read failing is no
// failed offer: the relay naks each offer as one it owns, with one stderr line, and the frame
// comes again. Past the third offer and inside Dispatch's minute the mod answers: the Send is
// accepted once as the person's turn and handed over once, and no failure notice is shown.
// Controls: today's give-up at the third offer (`admission-read-gives-up`); the read's failure
// counted as a failed offer (`admission-read-counted`); the relay's "a delivery failed" line beside
// its own line at each offer.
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

// The same Send, whose mod answers only past Dispatch's minute, which takes a first accept only
// within a minute of the attempt: the plugin states no late reason, Dispatch refuses the accept as
// stale, and the Send goes to the agent once as a card. Nothing is written as the person's turn,
// and no failure notice is shown. Controls: today's give-up at the third offer
// (`admission-read-gives-up`); the read's failure counted as a failed offer
// (`admission-read-counted`).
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

// A Send Dispatch accepted while the mod answered, whose first write the mod refused having
// written nothing, so its reservation stands: once the mod goes silent the relay naks its offers as
// the accepted Send's own, as before, with no admission line, and once the mod answers it is
// recovered and written once more, with no second accept and no failure notice.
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

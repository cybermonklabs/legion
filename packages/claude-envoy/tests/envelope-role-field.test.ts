import { expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import type { Envelope } from "@legion/contracts"
import { type DispatchDelivery, renderInbound } from "@legion/envoy-client/delivery"
import { createEnvoyClient } from "@legion/envoy-client/transport"
import envelopeWithoutRole from "../../contracts/fixtures/envelope-without-role.json"
import { deliveryIdentity } from "../src/channel-topics"
import {
  type ChannelSession,
  type ChannelToolRuntime,
  createChannelDelivery,
  executeEnvoyTool,
  startChannelSession,
} from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import {
  FakeNats,
  FakeNotifier,
  openDelivery,
  sessionOptions,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

// Every reader of an envelope a listener delivers in this package, given one that carries `role`:
// the field the listener stores on a message Dispatch's API sent to a role's holder for a route to
// that role, and echoes in the answer to that send. Each row reads one envelope with the field and
// without it, and checks that the reader reads every other field as before. No reader here names
// the field: each one parses with the shared renderer, the shared identity schema or the shared
// transport (`@legion/envoy-client`), whose own rows are in its `transport.test.ts`.

isolatePaneEnvironment()

const scratchState = useScratchState()
const SESSION = "ses_claude"
const AGENT = `notifications.agent.${SESSION}`
const ROLE = "legion-legion-legion-1-architect"
const ROLE_TOPIC = `notifications.role.${ROLE}`

const withoutRole = {
  ...(envelopeWithoutRole as Omit<Envelope, "role">),
  topic: AGENT,
  dedupe_key: `agent.${SESSION}.0123456789abcdef0123456789abcdef`,
} satisfies Omit<Envelope, "role">
const withRole = { ...withoutRole, role: ROLE }

test("createChannelDelivery (envoy-channel-server.ts enqueue: renderInbound, the inbox entry, the notification): a frame with the role field is written and listed as without it", async () => {
  const written = async (envelope: object) => {
    const notifier = new FakeNotifier()
    // The session's answer to a delivery on Dispatch, recorded rather than posted: a frame
    // written as a card is answered by nobody here.
    const replies: DispatchDelivery[] = []
    const delivery = createChannelDelivery({
      identity: new SessionIdentity(SESSION, "/tmp"),
      notifier,
      reply: async (target) => {
        replies.push(target)
      },
      stderr: (line) => void process.stderr.write(line),
    })
    expect(
      await delivery.enqueue({ subject: AGENT, raw: JSON.stringify(envelope) }, openDelivery),
    ).toBe(true)
    return { notifications: notifier.notifications, inbox: delivery.inbox(), replies }
  }
  const before = await written(withoutRole)

  expect(await written(withRole)).toEqual(before)
  expect(before.notifications).toHaveLength(1)
  expect(before.notifications[0]?.eventId).toBe(withoutRole.event_id)
  expect(before.notifications[0]?.content).toContain(`to: you (${SESSION})`)
  expect(before.notifications[0]?.content).toContain("message: Review the plan before noon.")
  expect(before.inbox).toEqual([
    {
      event_id: withoutRole.event_id,
      at: "2026-11-18T09:00:00Z",
      from: "ses_sender",
      summary: "Review the plan",
    },
  ])
  expect(before.replies).toEqual([])
})

test("deliveryIdentity (channel-topics.ts, DedupeIdentitySchema extended): a frame with the role field has the identity it has without it", () => {
  const before = deliveryIdentity(JSON.stringify(withoutRole))

  expect(deliveryIdentity(JSON.stringify(withRole))).toStrictEqual(before)
  expect(before).toStrictEqual({
    event_id: withoutRole.event_id,
    dedupe_key: withoutRole.dedupe_key,
    source: "agent",
    source_event_id: withoutRole.source_event_id,
    topic: AGENT,
  })
})

// A listener of this release writes `holder_epoch` on each role message it stores for a role's
// holder on the holder's own agent subject, and a role lease's writer adds `holder_generation`
// beside it: the pair. A frame with the epoch alone or with the pair is written, listed and
// identified as the same frame without them: no reader here names either field.
const { holder_epoch: _epoch, holder_generation: _generation, ...withoutEpoch } = withRole
const withEpoch = { ...withoutEpoch, holder_epoch: 1794992400000000 }
const withPair = { ...withEpoch, holder_generation: 3 }

test("createChannelDelivery and deliveryIdentity: a role frame with the holder epoch alone or the pair is written, listed and identified as without them", async () => {
  const written = async (envelope: object) => {
    const notifier = new FakeNotifier()
    const replies: DispatchDelivery[] = []
    const delivery = createChannelDelivery({
      identity: new SessionIdentity(SESSION, "/tmp"),
      notifier,
      reply: async (target) => {
        replies.push(target)
      },
      stderr: (line) => void process.stderr.write(line),
    })
    expect(
      await delivery.enqueue({ subject: AGENT, raw: JSON.stringify(envelope) }, openDelivery),
    ).toBe(true)
    return { notifications: notifier.notifications, inbox: delivery.inbox(), replies }
  }
  const before = await written(withoutEpoch)

  expect(before.notifications).toHaveLength(1)
  for (const form of [withEpoch, withPair]) {
    expect(await written(form)).toEqual(before)
    expect(deliveryIdentity(JSON.stringify(form))).toStrictEqual(
      deliveryIdentity(JSON.stringify(withoutEpoch)),
    )
  }
})

// The dead letter `internal/rolenotice` writes to a role message's sender, as
// `fixtures/role-notices/session.json` holds it: the listener's TestWriteTheRoleDeadLetterFixture
// writes it through the real builder. A role service's notice carries its complete id,
// `role-expired:<publication id>:<nonce>`, in both `event_id` and `dedupe_key`, from `source:
// envoy`, whose key names no event, so the session knows the notice by `event_id` alone.
// `read_state` is what the writer knows of whether the original message was read: the envelope
// keeps it as written, and nothing here infers anything from it.
const SENDER = "ses_infra_sender"
const sessionNotices = (
  JSON.parse(
    readFileSync(
      new URL("../../contracts/fixtures/role-notices/session.json", import.meta.url),
      "utf8",
    ),
  ) as {
    readonly cases: readonly {
      readonly name: string
      readonly subject: string
      readonly nats_msg_id: string
      readonly body: string
    }[]
  }
).cases

function sessionNotice(name: string) {
  const found = sessionNotices.find((written) => written.name === name)
  if (found === undefined) throw new Error(`session.json holds no notice named ${name}`)
  return found
}

/** What `SENDER`'s channel delivery writes and lists for the frame `raw` on `subject`. */
async function writtenToSender(subject: string, raw: string) {
  const notifier = new FakeNotifier()
  const replies: DispatchDelivery[] = []
  const delivery = createChannelDelivery({
    identity: new SessionIdentity(SENDER, "/tmp"),
    notifier,
    reply: async (target) => {
      replies.push(target)
    },
    stderr: (line) => void process.stderr.write(line),
  })
  expect(await delivery.enqueue({ subject, raw }, openDelivery)).toBe(true)
  return { notifications: notifier.notifications, inbox: delivery.inbox(), replies }
}

test("renderInbound and createChannelDelivery: a session notice keeps its read state - absent, unknown, a value no reader knows and the empty string - on the envelope it hands on, and is written and listed as without it", async () => {
  for (const [name, readState] of [
    ["expired", undefined],
    ["expired-read-state-unknown", "unknown"],
    ["expired-read-state-unfamiliar", "some-future-state"],
    ["expired-read-state-empty", ""],
  ] as const) {
    const { subject, body, nats_msg_id } = sessionNotice(name)
    const written = JSON.parse(body) as Record<string, unknown>
    const envelope = renderInbound(body, SENDER, subject).envelope

    expect<unknown>(envelope).toEqual(written)
    expect(envelope !== undefined && "read_state" in envelope).toBe(readState !== undefined)
    expect(envelope?.["read_state"]).toBe(readState)
    const { read_state: _readState, ...withoutReadState } = written
    const shown = await writtenToSender(subject, body)
    expect(await writtenToSender(subject, JSON.stringify(withoutReadState))).toEqual(shown)
    expect(shown.notifications.map((notification) => notification.eventId)).toEqual([nats_msg_id])
    expect(shown.inbox.map((entry) => entry.event_id)).toEqual([nats_msg_id])
  }
})

test("notice-event-id-carrier: deliveryIdentity reads each session notice by the complete notice id the builder wrote in event_id and dedupe_key, from envoy", () => {
  const complete = sessionNotices.filter(({ nats_msg_id }) =>
    nats_msg_id.startsWith("role-expired:"),
  )
  expect(complete.length).toBeGreaterThan(0)
  for (const { nats_msg_id, subject, body } of complete) {
    expect(deliveryIdentity(body)).toMatchObject({
      event_id: nats_msg_id,
      dedupe_key: nats_msg_id,
      source: "envoy",
      topic: subject,
    })
  }
})

/** Starts `SENDER`'s channel session on a fake connection, with the notifier it writes to. */
async function senderSession() {
  const nats = new FakeNats()
  const notifier = new FakeNotifier(nats.order)
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SENDER, "/tmp"), scratchState(), {
      connection: nats,
      notifier,
    }),
  )
  return { nats, notifier, session }
}

test("notice-event-id-distinct: the channel session's relay writes two notices of one publication under two nonces as two notifications, each under its complete id", async () => {
  const { nats, notifier, session } = await senderSession()
  try {
    const first = sessionNotice("expired")
    const second = sessionNotice("expired-another-nonce")
    nats.emitRelay(SENDER, { subject: first.subject, seq: 1, raw: first.body, reply: "_INBOX.1" })
    nats.emitRelay(SENDER, { subject: second.subject, seq: 2, raw: second.body, reply: "_INBOX.2" })

    expect(await nats.settled("_INBOX.1")).toBe("done")
    expect(await nats.settled("_INBOX.2")).toBe("done")
    expect(notifier.notifications.map((notification) => notification.eventId)).toEqual([
      first.nats_msg_id,
      second.nats_msg_id,
    ])
  } finally {
    await session.shutdown()
  }
})

test("notice-event-id-redelivery: each session notice relayed again at a new sequence is answered done and written no more", async () => {
  const { nats, notifier, session } = await senderSession()
  try {
    const first = sessionNotice("expired")
    const second = sessionNotice("expired-another-nonce")
    const again = sessionNotice("expired-redelivered")
    expect(again.nats_msg_id).toBe(first.nats_msg_id)
    nats.emitRelay(SENDER, { subject: first.subject, seq: 1, raw: first.body, reply: "_INBOX.1" })
    nats.emitRelay(SENDER, { subject: second.subject, seq: 2, raw: second.body, reply: "_INBOX.2" })
    expect(await nats.settled("_INBOX.1")).toBe("done")
    expect(await nats.settled("_INBOX.2")).toBe("done")
    nats.emitRelay(SENDER, { subject: again.subject, seq: 3, raw: again.body, reply: "_INBOX.3" })
    nats.emitRelay(SENDER, { subject: second.subject, seq: 4, raw: second.body, reply: "_INBOX.4" })

    expect(await nats.settled("_INBOX.3")).toBe("done")
    expect(await nats.settled("_INBOX.4")).toBe("done")
    expect(nats.repliesOn("_INBOX.3")).toEqual(["received", "done"])
    expect(nats.repliesOn("_INBOX.4")).toEqual(["received", "done"])
    expect(notifier.notifications.map((notification) => notification.eventId)).toEqual([
      first.nats_msg_id,
      second.nats_msg_id,
    ])
  } finally {
    await session.shutdown()
  }
})

test("the channel session's relay (channel-topics.ts deliveryIdentity, consumer-delivery.ts parseIdentity): a copy of a written frame that carries the role field is the same message, written once", async () => {
  const nats = new FakeNats()
  const notifier = new FakeNotifier(nats.order)
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), scratchState(), {
      connection: nats,
      notifier,
    }),
  )

  try {
    nats.emitRelay(SESSION, {
      subject: AGENT,
      seq: 1,
      raw: JSON.stringify(withoutRole),
      reply: "_INBOX.1",
    })
    nats.emitRelay(SESSION, {
      subject: AGENT,
      seq: 2,
      raw: JSON.stringify(withRole),
      reply: "_INBOX.2",
    })
    await waitFor(
      async () =>
        nats.repliesOn("_INBOX.1").includes("done") && nats.repliesOn("_INBOX.2").includes("done"),
      "both frames answered",
    )

    expect(notifier.notifications).toHaveLength(1)
    expect(notifier.notifications[0]?.eventId).toBe(withoutRole.event_id)
    expect(nats.repliesOn("_INBOX.1")).toEqual(["received", "done"])
    expect(nats.repliesOn("_INBOX.2")).toEqual(["received", "done"])
  } finally {
    await session.shutdown()
  }
})

/** The session the tools act for, following nothing but its own subject. */
const toolSession: ChannelSession = {
  delivery: { enqueue: async () => true, inbox: () => [] },
  topics: () => [AGENT],
  follow: async () => ({ added: [], warnings: [] }),
  unfollow: async () => ({ removed: [] }),
  rememberRole: async () => undefined,
  stopping: () => false,
  onRoleRegained: () => undefined,
  capabilitiesChanged: () => undefined,
  observe: () => undefined,
  messageOf: () => undefined,
  shutdown: async () => undefined,
}

function runtimeAnswering(answer: object, status = 200): ChannelToolRuntime {
  return {
    identity: new SessionIdentity(SESSION, process.cwd()),
    client: createEnvoyClient({
      baseUrl: "http://envoy.test",
      fetch: async () => Response.json(answer, { status }),
    }),
    session: toolSession,
    clientInstanceID: "a1b2c3d4e5f60718293a4b5c6d7e8f90",
  }
}

test("envoy_send (envoy-channel-server.ts executeEnvoyTool: the transport's send answer, sendConfirmationText): an answer with the role field gives the tool result it gives without it", async () => {
  const answer = { recipient: "ses_receiver", recipient_state: "live", state: "connected" }
  const sent = (envelope: object) =>
    executeEnvoyTool(runtimeAnswering({ ...envelope, ...answer }), "envoy_send", {
      session_id: "ses_receiver",
      message: "Review the plan",
    })
  const before = await sent(withoutRole)

  expect(await sent(withRole)).toStrictEqual(before)
  expect(before).toMatchObject({
    message: `sent ${withoutRole.event_id} to ses_receiver (live)`,
    event_id: withoutRole.event_id,
    recipient: "ses_receiver",
    recipient_state: "live",
    confirmed: true,
    state: "connected",
  })
})

for (const [label, status, answer] of [
  ["stored for the role's live holder", 200, { holder: "ses_holder", holder_state: "live" }],
  [
    "kept for the role's next holder",
    202,
    {
      holder: "ses_holder",
      holder_state: "unresponsive",
      last_seen: Date.parse("2026-11-18T08:50:00Z"),
      kept: true,
      kept_reason: "holder_lapsed",
      kept_until: Date.parse("2026-11-18T10:00:00Z"),
    },
  ],
] as const) {
  test(`envoy_publish (envoy-channel-server.ts executeEnvoyTool: the transport's publish answer, publishConfirmationText, publishResultDetails): an answer ${label} with the role field gives the tool result it gives without it`, async () => {
    const published = (envelope: object) =>
      executeEnvoyTool(
        runtimeAnswering({ ...envelope, topic: ROLE_TOPIC, ...answer }, status),
        "envoy_publish",
        { topic: ROLE_TOPIC, message: "Review the plan" },
      )
    const before = await published(withoutRole)

    expect(await published(withRole)).toStrictEqual(before)
    expect(before).toMatchObject({
      event_id: withoutRole.event_id,
      topic: ROLE_TOPIC,
      holder: "ses_holder",
      holder_state: answer.holder_state,
    })
  })
}

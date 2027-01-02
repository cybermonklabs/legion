import { expect, test } from "bun:test"
import type { Envelope } from "@legion/contracts"
import { createEnvoyClient } from "@legion/envoy-client/transport"
import envelopeWithoutRole from "../../contracts/fixtures/envelope-without-role.json"
import {
  type ChannelSession,
  type ChannelToolRuntime,
  executeEnvoyTool,
} from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import { startNative } from "./native-session"
import { isolatePaneEnvironment } from "./pane-environment"
import { SESSION } from "./stopped-session"

isolatePaneEnvironment()

const AGENT = `notifications.agent.${SESSION}`
const ROLE = "legion-legion-legion-1-architect"
const ROLE_TOPIC = `notifications.role.${ROLE}`

const withoutRole = {
  ...(envelopeWithoutRole as Omit<Envelope, "role">),
  topic: AGENT,
  dedupe_key: `agent.${SESSION}.0123456789abcdef0123456789abcdef`,
} satisfies Omit<Envelope, "role">
const withRole = { ...withoutRole, role: ROLE }

const { holder_epoch: _epoch, ...withoutEpoch } = withRole
const withEpoch = { ...withoutEpoch, holder_epoch: 1794992400000000 }

test.each([
  { what: "the role field", before: withoutRole, after: withRole },
  { what: "the holder epoch", before: withoutEpoch, after: withEpoch },
])("a message with $what is written and listed as without it, and a copy with it is the same message", async ({
  before,
  after,
}) => {
  const id = withoutRole.event_id
  const written = async (...envelopes: readonly object[]) => {
    const run = await startNative()
    const words: unknown[] = []
    for (const envelope of envelopes) {
      words.push(await run.envoy.library.give(id, JSON.stringify(envelope)))
    }
    const cards = (await run.machine.texts()).map((text) => text.replace(/^ *mark: .*\n/m, ""))
    return { words, cards, inbox: run.process.session.delivery.inbox() }
  }
  const without = await written(before)

  expect(await written(after)).toEqual(without)
  expect(await written(before, after)).toEqual({ ...without, words: ["handled", "handled-before"] })
  expect(without.cards).toHaveLength(1)
  expect(without.cards[0]).toContain(`to: you (${SESSION})`)
  expect(without.cards[0]).toContain("message: Review the plan before noon.")
  expect(without.inbox).toEqual([
    {
      event_id: id,
      at: "2026-11-18T09:00:00Z",
      from: "ses_sender (Planner)",
      summary: "Review the plan",
    },
  ])
})

const toolSession: ChannelSession = {
  delivery: { inbox: () => [] },
  topics: () => [AGENT],
  role: () => "none",
  follow: async () => ({ added: [], already: [], refused: [], warnings: [] }),
  unfollow: async () => ({ removed: [], kept: [] }),
  rememberRole: async () => undefined,
  ensureRegistered: async () => undefined,
  whileClaiming: (_role, claim) => claim(),
  stopping: () => false,
  onRoleRegained: () => undefined,
  capabilitiesChanged: () => undefined,
  observe: () => undefined,
  messageOf: () => undefined,
  registry: () => {
    throw new Error("these tools ask the session's registry for nothing")
  },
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

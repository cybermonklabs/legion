import { beforeEach, expect, setDefaultTimeout, test } from "bun:test"
import { legacyAgentSubject } from "@legion/contracts"
import { bearerCredential } from "@legion/envoy-client/bearer"
import { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { sessionConfigFile } from "@legion/envoy-client/session-settings"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import { CONTROLLER_UNMATCHED_REQUEST } from "@legion/pi-shared/controller-request"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import {
  type ChannelSession,
  postDispatchReply,
  startChannelSession,
} from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import {
  FakeNats,
  FakeNotifier,
  sessionOptions,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()
setDefaultTimeout(HANG_GUARD_MS)
beforeEach(() => useRowGuard(HANG_GUARD_MS))

const scratchState = useScratchState()
const SESSION = "ses_claude"
const REQUEST = "11111111-1111-4111-8111-111111111111"
const CARRIED = "Pause the project."
const STORED = "Raise ACME-7 to P1."

type Resource = "message" | "comment"

interface FrameOptions {
  readonly resource?: Resource
  readonly mode?: string
  readonly issue?: string | null
}

function personRequest(options: FrameOptions = {}): string {
  const resource = options.resource ?? "message"
  const actor = { id: "alice", kind: "user" }
  const attempt = 1
  const mode = options.mode ?? "steer"
  const issue = options.issue === undefined ? "ACME-7" : options.issue
  return JSON.stringify({
    event_id: "evt-request",
    source: "dispatch",
    source_event_id: "src-request",
    topic: legacyAgentSubject(SESSION),
    dedupe_key: `agent.${SESSION}.${REQUEST}:${mode}`,
    issued_at: 1_760_000_000_000,
    payload_summary: CARRIED,
    payload: JSON.stringify({
      event: {
        actor,
        issue_key: issue,
        type: `${resource}.created`,
        payload: {
          id: REQUEST,
          author: actor,
          body: CARRIED,
          issue_key: issue,
          created_at: "2026-09-30T00:00:00Z",
          in_reply_to: null,
          deliveries: [],
          target: `session:${SESSION}`,
          ...(resource === "comment"
            ? {
                artifact_id: null,
                artifact_name: "spec.md",
                reply_to: null,
                ask_id: null,
                mentions: [],
              }
            : {}),
        },
      },
      delivery:
        resource === "comment"
          ? { attempt, mode, comment_id: REQUEST, target: `session:${SESSION}` }
          : { attempt, mode },
    }),
    trace_id: "trace-request",
  })
}

function storedCopy(change: Readonly<Record<string, unknown>> = {}): Record<string, unknown> {
  return {
    id: REQUEST,
    author: { id: "alice", kind: "user" },
    body: STORED,
    created_at: "2026-09-30T00:00:00Z",
    deleted_at: null,
    edited_at: null,
    issue_key: "ACME-7",
    in_reply_to: null,
    deliveries: [
      {
        attempt: 1,
        delivery: "steer",
        session_id: SESSION,
        state: "sent",
        target: `session:${SESSION}`,
      },
    ],
    ...change,
  }
}

interface Rig extends AsyncDisposable {
  readonly nats: FakeNats
  readonly notifier: FakeNotifier
  readonly session: ChannelSession
  readonly reads: string[]
  readonly replies: { readonly path: string; readonly body: unknown }[]
  readonly prepared: string[]
  readonly relay: (seq: number, raw: string) => void
}

async function sessionRig(options: {
  readonly controller: boolean
  readonly answer?: (path: string) => Response | Promise<Response>
}): Promise<Rig> {
  const reads: string[] = []
  const replies: { path: string; body: unknown }[] = []
  const prepared: string[] = []
  const answer = options.answer ?? (() => new Response("no route", { status: 500 }))
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: keyedLayer(async (request: Request) => {
      const { pathname } = new URL(request.url)
      if (request.method === "POST") {
        replies.push({ path: pathname, body: await request.json() })
        return Response.json({})
      }
      reads.push(pathname)
      return answer(pathname)
    }),
  })
  const token = fixtureSecret("dsp")
  process.env["DISPATCH_URL"] = server.url.origin
  process.env["DISPATCH_TOKEN"] = token
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), scratchState(), {
      connection: nats,
      notifier,
      controller: options.controller,
      router: () => ({
        prepare: async ({ delivery: request }) => {
          if (request !== undefined) prepared.push(request.body)
          return undefined
        },
        observe: () => undefined,
        idle: async () => undefined,
      }),
      dispatch: async (ms) =>
        new DispatchClient(server.url.origin, bearerCredential(token), fetch, { deadlineMs: ms }),
    }),
  )
  return {
    nats,
    notifier,
    session,
    reads,
    replies,
    prepared,
    relay: (seq, raw) =>
      nats.emitRelay(SESSION, {
        subject: legacyAgentSubject(SESSION),
        seq,
        raw,
        reply: `_INBOX.${seq}`,
      }),
    [Symbol.asyncDispose]: async () => {
      await session.shutdown()
      server.stop(true)
    },
  }
}

const threadOf = (resource: Resource, copy: unknown, more: object = {}): Response =>
  Response.json({ [resource]: copy, replies: [], ...more })

test.each(["message", "comment"] as const)(
  "a controller acts on a person's %s with the words Dispatch stored, not those the frame carried",
  async (resource) => {
    await using rig = await sessionRig({
      controller: true,
      answer: () => threadOf(resource, storedCopy()),
    })
    rig.relay(1, personRequest({ resource }))
    expect(await rig.nats.settled("_INBOX.1")).toBe("done")

    expect(rig.reads).toEqual([`/api/v1/${resource}s/${REQUEST}`])
    expect(rig.notifier.notifications).toHaveLength(1)
    expect(rig.notifier.notifications[0]?.content).toContain(STORED)
    expect(rig.notifier.notifications[0]?.content).not.toContain(CARRIED)
    expect(rig.replies).toEqual([])
  },
)

test("a controller acts on a request Dispatch recorded to the session it replaced", async () => {
  await using rig = await sessionRig({
    controller: true,
    answer: () =>
      threadOf("message", storedCopy(delivery({ session_id: "ses_before" })), {
        replaced_session: "ses_before",
      }),
  })
  rig.relay(1, personRequest())
  expect(await rig.nats.settled("_INBOX.1")).toBe("done")
  expect(rig.notifier.notifications).toHaveLength(1)
  expect(rig.notifier.notifications[0]?.content).toContain(STORED)
})

test.each(["steer", "btw"])(
  "a controller's turn router is handed a person's direct %s only once its stored copy matches",
  async (mode) => {
    const recorded = delivery({ delivery: mode })
    let stored = storedCopy({ ...recorded, deleted_at: "2026-09-30T01:00:00Z" })
    await using rig = await sessionRig({
      controller: true,
      answer: () => threadOf("message", stored),
    })
    rig.relay(1, personRequest({ issue: null, mode }))
    expect(await rig.nats.settled("_INBOX.1")).toBe("done")
    expect(rig.prepared).toEqual([])

    stored = storedCopy(recorded)
    rig.relay(2, personRequest({ issue: null, mode }))
    expect(await rig.nats.settled("_INBOX.2")).toBe("done")
    expect(rig.prepared).toEqual([STORED])
  },
)

const delivery = (change: object): Readonly<Record<string, unknown>> => ({
  deliveries: [
    {
      attempt: 1,
      delivery: "steer",
      session_id: SESSION,
      state: "sent",
      target: `session:${SESSION}`,
      ...change,
    },
  ],
})

const MISMATCHES: readonly (readonly [string, Resource, object])[] = [
  ["is another message", "message", { id: "22222222-2222-4222-8222-222222222222" }],
  ["is deleted", "message", { deleted_at: "2026-09-30T01:00:00Z" }],
  ["another person wrote", "message", { author: { id: "mallory", kind: "user" } }],
  ["a session wrote", "message", { author: { id: "alice", kind: "session" } }],
  [
    "a session wrote as the person",
    "message",
    { author: { id: "alice", kind: "user", act: { session: "ses_other" } } },
  ],
  ["records no delivery", "message", { deliveries: null }],
  ["records a delivery to another session", "message", delivery({ session_id: "ses_other" })],
  ["records another attempt", "message", delivery({ attempt: 2 })],
  ["records another mode", "message", delivery({ delivery: "aside" })],
  ["records another target", "comment", delivery({ target: "session:ses_other" })],
]

test.each(MISMATCHES)(
  "a controller refuses a person's request whose stored copy %s, and shows its model nothing",
  async (_, resource, change) => {
    await using rig = await sessionRig({
      controller: true,
      answer: () => threadOf(resource, storedCopy({ ...change })),
    })
    rig.relay(1, personRequest({ resource }))
    expect(await rig.nats.settled("_INBOX.1")).toBe("done")

    expect(rig.notifier.notifications).toEqual([])
    expect(rig.replies).toMatchObject([
      {
        path: `/api/v1/${resource}s/${REQUEST}/reply`,
        body: { attempt: 1, error: CONTROLLER_UNMATCHED_REQUEST },
      },
    ])
  },
)

test.each([403, 404])(
  "a controller refuses a person's request Dispatch answers %d for",
  async (status) => {
    await using rig = await sessionRig({
      controller: true,
      answer: () => Response.json({ code: "NOT_READABLE", error: "no such message" }, { status }),
    })
    rig.relay(1, personRequest())
    expect(await rig.nats.settled("_INBOX.1")).toBe("done")

    expect(rig.notifier.notifications).toEqual([])
    expect(rig.replies).toMatchObject([
      { body: { error: "The controller could not read your request in Dispatch." } },
    ])
  },
)

test("a controller sends a request back to the relay while Dispatch cannot be read, and acts on it once it can", async () => {
  let down = true
  await using rig = await sessionRig({
    controller: true,
    answer: () =>
      down
        ? Response.json({ code: "INTERNAL", error: "the store is down" }, { status: 500 })
        : threadOf("message", storedCopy()),
  })
  rig.relay(1, personRequest())
  expect(await rig.nats.settled("_INBOX.1")).toBe("nak")
  expect(rig.notifier.notifications).toEqual([])
  expect(rig.replies).toEqual([])

  down = false
  rig.nats.emitRelay(SESSION, {
    subject: legacyAgentSubject(SESSION),
    seq: 1,
    raw: personRequest(),
    reply: "_INBOX.again",
    delivered: 2,
  })
  expect(await rig.nats.settled("_INBOX.again")).toBe("done")
  expect(rig.notifier.notifications).toHaveLength(1)
  expect(rig.notifier.notifications[0]?.content).toContain(STORED)
})

test("a controller's check holds the messages behind it, so they reach the model in order", async () => {
  const read = Promise.withResolvers<Response>()
  await using rig = await sessionRig({ controller: true, answer: () => read.promise })
  rig.relay(1, personRequest())
  rig.relay(2, agentMessage("evt-after", "Second"))
  await waitFor(async () => rig.reads.length === 1, "the stored copy to be read")
  expect(rig.notifier.notifications).toEqual([])
  read.resolve(threadOf("message", storedCopy()))
  expect(await rig.nats.settled("_INBOX.2")).toBe("done")

  expect(rig.notifier.notifications.map(({ eventId }) => eventId)).toEqual([
    "evt-request",
    "evt-after",
  ])
})

test("a controller that stops during a check sends the request back, and answers nobody", async () => {
  const read = Promise.withResolvers<Response>()
  const rig = await sessionRig({ controller: true, answer: () => read.promise })
  try {
    rig.relay(1, personRequest())
    await waitFor(async () => rig.reads.length === 1, "the stored copy to be read")
    const stopping = rig.session.shutdown()
    read.resolve(threadOf("message", storedCopy({ deleted_at: "2026-09-30T01:00:00Z" })))
    await stopping
    expect(await rig.nats.settled("_INBOX.1")).toBe("nak")
    const replyAsControl = (id: string): Promise<void> =>
      postDispatchReply(
        { id: SESSION, directory: "/tmp" },
        sessionConfigFile("claude", process.env),
        {
          resource: "message",
          id,
          attempt: 1,
          mode: "steer",
          replyPath: `/api/v1/messages/${id}/reply`,
          replyFields: {},
          issueKey: null,
          body: "",
        },
        { error: "control" },
        "test",
      )
    await replyAsControl("first")
    await replyAsControl("second")
    expect(rig.replies.map(({ path }) => path)).toEqual([
      "/api/v1/messages/first/reply",
      "/api/v1/messages/second/reply",
    ])
    expect(rig.notifier.notifications).toEqual([])
  } finally {
    await rig[Symbol.asyncDispose]()
  }
})

test("control: a session that is no controller is shown a person's request as the frame carried it", async () => {
  await using rig = await sessionRig({ controller: false })
  rig.relay(1, personRequest())
  expect(await rig.nats.settled("_INBOX.1")).toBe("done")

  expect(rig.reads).toEqual([])
  expect(rig.notifier.notifications[0]?.content).toContain(CARRIED)
})

function agentMessage(id: string, summary: string): string {
  return JSON.stringify({
    event_id: id,
    dedupe_key: id,
    source: "agent",
    source_session: "ses_architect",
    topic: legacyAgentSubject(SESSION),
    issued_at: 1_760_000_000_000,
    payload_summary: summary,
  })
}

const QUIET = JSON.stringify({
  event_id: "evt-quiet",
  source: "dispatch",
  source_event_id: "evt-quiet",
  topic: "notifications.dispatch.issue.ACME-7.comment.created",
  dedupe_key: "dispatch.evt-quiet",
  issued_at: 1,
  payload_summary: "Dispatch update",
  payload: JSON.stringify({
    id: 1,
    issue_key: "ACME-7",
    seq: 7,
    type: "comment.created",
    actor: { kind: "session", id: "ses_architect" },
    notify: false,
    created_at: "2026-12-14T00:00:00Z",
    payload: { id: "c-1", body: "Slice 3 is pushed." },
  }),
  trace_id: "trace-quiet",
})

const MALFORMED = JSON.stringify({
  event_id: "evt-malformed",
  source: "dispatch",
  payload: JSON.stringify({ delivery: { attempt: "one" } }),
})

test.each([
  ["a quiet Dispatch event", "notifications.dispatch.issue.ACME-7.comment.created", QUIET],
  ["a malformed delivery with no reply address", legacyAgentSubject(SESSION), MALFORMED],
])("a controller is shown %s, which any other session is not", async (_, subject, raw) => {
  const shownTo = async (controller: boolean): Promise<number> => {
    await using rig = await sessionRig({ controller })
    await rig.session.follow([subject])
    rig.nats.emitRelay(SESSION, { subject, seq: 1, raw, reply: "_INBOX.1" })
    expect(await rig.nats.settled("_INBOX.1")).toBe("done")
    return rig.notifier.notifications.length
  }
  expect(await shownTo(true)).toBe(1)
  expect(await shownTo(false)).toBe(0)
})

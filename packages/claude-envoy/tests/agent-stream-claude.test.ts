import { heapStats } from "bun:jsc"
import { expect, jest, test } from "bun:test"
import { join } from "node:path"
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamFrame,
  type AgentStreamMessage,
  type AgentStreamReplay,
  type AgentStreamToolResult,
  agentStreamFramesSubject,
  capAgentStreamText,
} from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import { settledInRealTime } from "@legion/test-fixtures/fake-clock"
import { settled } from "@legion/test-fixtures/wait"
import {
  type ModAppendOrigin,
  type ModCallArguments,
  type ModCallName,
  type ModCallResults,
  type ModCommandInfo,
  type ModConfigRow,
  type ModContentBlock,
  type ModEvent,
  unreadRowPrompt,
} from "../hooks/mod-protocol"
import {
  CLAUDE_EFFORT_LEVELS,
  CLAUDE_THINKING_HIDDEN,
  type ClaudeAgentStream,
  type ClaudeRowIdentity,
  claudeAgentStreamCommands,
  createClaudeAgentStream,
  type StreamInput,
  writtenCardText,
} from "../src/agent-stream-claude"
import { modSession } from "../src/mod-session"

const SESSION = "0c3b6f6e-0000-4000-8000-000000000001"
const SUBJECT = agentStreamFramesSubject(SESSION)

interface Fixture {
  readonly sessionId: string
  readonly answers: {
    readonly "session.model": string
    readonly "config.list": readonly ModConfigRow[]
    readonly "command.list": readonly ModCommandInfo[]
  }
  readonly events: readonly ModEvent[]
}

async function fixture(name: string): Promise<Fixture> {
  const body: unknown = await Bun.file(join(import.meta.dir, "fixtures", `${name}.json`)).json()
  return body as Fixture
}

interface Harness {
  readonly stream: ClaudeAgentStream
  readonly publisher: AgentStreamPublisher
  readonly published: AgentStreamFrame[]
  readonly tick: (ms: number) => void
  readonly feed: (...events: readonly ModEvent[]) => void
  readonly replay: () => AgentStreamReplay
}

interface HarnessOptions {
  readonly tagFor?: (row: string) => string | undefined
  readonly isPane?: boolean
  readonly runsCommandRow?: (row: string) => boolean
  readonly runsUnreadPrompt?: (row: string) => boolean
  readonly appendedRow?: (row: string) => boolean
  readonly noteRow?: (row: ClaudeRowIdentity) => void
}

function harness(options: HarnessOptions = {}): Harness {
  let clock = 1_000
  const now = (): number => clock
  const published: AgentStreamFrame[] = []
  const publisher = new AgentStreamPublisher({
    now,
    publish: (_subject, payload) => published.push(JSON.parse(payload) as AgentStreamFrame),
    transcriptSources: () => ({ kind: "none" }),
  })
  const stream = createClaudeAgentStream({
    isPane: options.isPane === true,
    now,
    record: (subject, message, streaming, dispatchId) =>
      publisher.record(subject, message, streaming, dispatchId),
    ...(options.noteRow === undefined ? {} : { noteRow: options.noteRow }),
    ...(options.appendedRow === undefined ? {} : { appendedRow: options.appendedRow }),
    ...(options.runsCommandRow === undefined ? {} : { runsCommandRow: options.runsCommandRow }),
    ...(options.runsUnreadPrompt === undefined
      ? {}
      : { runsUnreadPrompt: options.runsUnreadPrompt }),
    ...(options.tagFor === undefined ? {} : { tagFor: options.tagFor }),
  })
  publisher.noteViewer()
  return {
    feed: (...events) => {
      for (const event of events) stream.record(SUBJECT, event)
    },
    published,
    publisher,
    replay: () => publisher.replay(SESSION),
    stream,
    tick: (ms) => {
      clock += ms
    },
  }
}

function messages(replay: AgentStreamReplay): AgentStreamMessage[] {
  return replay.frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []))
}

function toolResults(replay: AgentStreamReplay): AgentStreamToolResult[] {
  return replay.frames.flatMap((frame) => (frame.kind === "tool-result" ? [frame.result] : []))
}

function textOf(message: AgentStreamMessage): string {
  return message.parts.flatMap((part) => (part.type === "text" ? [part.text] : [])).join("")
}

function reasoningOf(message: AgentStreamMessage): string[] {
  return message.parts.flatMap((part) => (part.type === "reasoning" ? [part.text] : []))
}

function step(
  overrides: Partial<Extract<ModEvent, { kind: "step" }>> & {
    readonly parts: Extract<ModEvent, { kind: "step" }>["parts"]
  },
): ModEvent {
  return {
    done: false,
    index: 0,
    kind: "step",
    model: "claude-sonnet-5",
    turnId: "turn-1",
    ...overrides,
  }
}

function appendRow(
  door: Extract<ModEvent, { kind: "append" }>["door"],
  content: readonly ModContentBlock[],
  overrides: Partial<Extract<ModEvent, { kind: "append" }>> = {},
): ModEvent {
  return {
    door,
    kind: "append",
    message: { content, role: "user", type: "user" },
    origin: { kind: "unclassified" },
    uuid: "row-1",
    ...overrides,
  }
}

function commandEcho(
  name: string,
  args: string,
  uuid: string,
  origin: ModAppendOrigin = { kind: "engine" },
): ModEvent {
  const text = [
    `<command-name>/${name}</command-name>`,
    `            <command-message>${name}</command-message>`,
    `            <command-args>${args}</command-args>`,
  ].join("\n")
  return appendRow("command", [{ text, type: "text" }], {
    message: {
      content: [{ text, type: "text" }],
      name: "local_command",
      role: "user",
      type: "system",
    },
    origin,
    uuid,
  })
}

function commandStdout(
  text: string,
  uuid: string,
  origin: ModAppendOrigin = { kind: "engine" },
): ModEvent {
  const wrapped = `<local-command-stdout>${text}</local-command-stdout>`
  return appendRow("command", [{ text: wrapped, type: "text" }], {
    message: {
      content: [{ text: wrapped, type: "text" }],
      name: "local_command",
      role: "user",
      type: "system",
    },
    origin,
    uuid,
  })
}

test("a streaming step's snapshots stay one message, and its text grows", () => {
  const live = harness()
  live.feed(step({ parts: [{ text: "He", type: "text" }] }))
  live.tick(200)
  live.feed(step({ parts: [{ text: "Hello th", type: "text" }] }))
  live.tick(200)
  live.feed(step({ done: true, parts: [{ text: "Hello there.", type: "text" }] }))

  const kept = messages(live.replay())
  expect(kept).toHaveLength(1)
  expect(textOf(kept[0] as AgentStreamMessage)).toBe("Hello there.")
  expect(kept[0]?.streaming).toBe(false)
  expect(kept[0]?.model).toBe("anthropic/claude-sonnet-5")
  const ids = new Set(
    live.published.flatMap((frame) => (frame.kind === "message" ? [frame.message.id] : [])),
  )
  expect(ids.size).toBe(1)
  expect(live.published.filter((frame) => frame.kind === "message")).toHaveLength(3)
})

test("two steps of one turn are two messages, and two steps in one millisecond do not collide", () => {
  const live = harness()
  live.feed(
    step({ done: true, index: 0, parts: [{ text: "first", type: "text" }] }),
    step({ done: true, index: 1, parts: [{ text: "second", type: "text" }] }),
  )

  const kept = messages(live.replay())
  expect(kept.map(textOf)).toEqual(["first", "second"])
  expect(new Set(kept.map((message) => message.id)).size).toBe(2)
  expect(kept.map((message) => message.at)).toEqual([1_000, 1_001])
})

test("a step keeps its own timestamp when another step is allocated between its snapshots", () => {
  const live = harness()
  live.feed(step({ index: 0, parts: [{ text: "a", type: "text" }] }))
  live.tick(500)
  live.feed(step({ index: 1, parts: [{ text: "b", type: "text" }] }))
  live.tick(500)
  live.feed(step({ done: true, index: 0, parts: [{ text: "a and more", type: "text" }] }))

  const kept = messages(live.replay())
  expect(kept).toHaveLength(2)
  expect(kept.map(textOf)).toEqual(["a and more", "b"])
})

test("a response row publishes nothing, so the step's answer is the only copy", () => {
  const live = harness()
  live.feed(step({ done: true, parts: [{ text: "PAPAYA", type: "text" }] }))
  live.tick(10)
  live.feed(
    appendRow("response", [{ text: "PAPAYA", type: "text" }], {
      message: {
        content: [{ text: "PAPAYA", type: "text" }],
        role: "assistant",
        type: "assistant",
      },
      origin: { kind: "model", model: "claude-sonnet-5" },
      uuid: "row-response",
    }),
  )

  const kept = messages(live.replay())
  expect(kept).toHaveLength(1)
  expect(textOf(kept[0] as AgentStreamMessage)).toBe("PAPAYA")
  expect(kept[0]?.role).toBe("assistant")
})

test("two prompts stamped in one millisecond keep separate slots", () => {
  const live = harness()
  live.feed(
    appendRow("prompt", [{ text: "first ask", type: "text" }], { uuid: "row-a" }),
    appendRow("prompt", [{ text: "second ask", type: "text" }], { uuid: "row-b" }),
  )

  const kept = messages(live.replay())
  expect(kept.map(textOf)).toEqual(["first ask", "second ask"])
  expect(kept.every((message) => message.role === "user")).toBe(true)
})

test("an old non-pane prompt remains a person message", () => {
  const live = harness()
  live.feed(
    appendRow("prompt", [{ text: "An ordinary turn.", type: "text" }], { uuid: "old-prompt" }),
  )
  expect(messages(live.replay())).toEqual([
    expect.objectContaining({
      id: "u:old-prompt",
      parts: [{ text: "An ordinary turn.", type: "text" }],
      role: "user",
    }),
  ])
})

test("a Legion pane shows a bridge task and a verified Send with the same words, live and on replay", () => {
  const live = harness({
    isPane: true,
    tagFor: (row) => (row === "sent-native" ? "dispatch-sent" : undefined),
  })
  const words = "  Start **the task**.\r\nKeep [this] literal.  "
  const blocks = [{ text: words, type: "text" }]
  live.feed(
    appendRow("prompt", blocks, { at: 1_001, uuid: "task-native" }),
    appendRow("prompt", blocks, { at: 1_002, uuid: "sent-native" }),
  )

  const shown = live.published.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []))
  expect(shown).toHaveLength(2)
  expect(shown[0]).toMatchObject({
    at: 1_001,
    id: "e:task-native",
    parts: [
      { text: "Legion:", type: "text" },
      { text: words, type: "text" },
    ],
  })
  expect(shown[0]?.dispatchMessageId).toBeUndefined()
  expect(shown[1]).toMatchObject({
    at: 1_002,
    dispatchMessageId: "dispatch-sent",
    id: "u:sent-native",
    parts: [{ text: words, type: "text" }],
    role: "user",
  })
  expect(live.published.every((frame) => frame.v === 1)).toBe(true)
  expect(messages(live.replay())).toEqual(shown)
})

test("terminal, composer, and plugin asUser prompts in a Legion pane remain person messages", () => {
  const live = harness({ isPane: true })
  const origins: ModAppendOrigin[] = [
    { kind: "user" },
    { kind: "composer" },
    { asUser: true, kind: "plugin" },
  ]
  const words = "My own words."
  for (const [index, origin] of origins.entries()) {
    live.feed(
      appendRow("prompt", [{ text: words, type: "text" }], {
        at: 1_001 + index,
        origin,
        uuid: origin.kind,
      }),
    )
  }

  const kept = messages(live.replay())
  expect(kept.map(({ id, role }) => [id, role])).toEqual([
    ["u:user", "user"],
    ["u:composer", "user"],
    ["u:plugin", "user"],
  ])
  expect(kept.map(textOf)).toEqual([words, words, words])
})

test("a person's message shows as their own, and the prompt pointing at a row it left shows nothing", () => {
  const annotations: ClaudeRowIdentity[] = []
  const live = harness({
    noteRow: (row) => void annotations.push(row),
    runsUnreadPrompt: (row) => row === "row-nudge",
    tagFor: (row) => (row === "row-sent" ? "msg-7" : undefined),
  })
  const framed = (text: string): string => `The claude-envoy plugin sent a message:\n${text}`
  const nudge = unreadRowPrompt([{ kind: "person", messageId: "msg-7", text: "ship it" }])
  live.feed(
    appendRow("prompt", [{ text: "ship it", type: "text" }], {
      origin: { asUser: true, kind: "plugin", name: "claude-envoy" },
      uuid: "row-sent",
    }),
    appendRow("prompt", [{ text: framed(nudge), type: "text" }], {
      origin: { kind: "plugin", name: "claude-envoy" },
      uuid: "row-nudge",
    }),
    appendRow("prompt", [{ text: "a plugin relayed my words", type: "text" }], {
      origin: { asUser: true, kind: "plugin", name: "sample" },
      uuid: "row-as-user",
    }),
  )

  const kept = messages(live.replay())
  expect(kept.map(textOf)).toEqual(["ship it", "a plugin relayed my words"])
  expect(kept.every((message) => message.role === "user" && !message.id.startsWith("e:"))).toBe(
    true,
  )
  expect(kept[0]?.dispatchMessageId).toBe("msg-7")
  expect(annotations).toMatchObject([
    { uuid: "row-sent", visible: true },
    { uuid: "row-nudge", visible: false },
    { uuid: "row-as-user", visible: true },
  ])
})

test("an Envoy card names its sender both during a turn and while idle", () => {
  const live = harness({
    appendedRow: (row) => row === "row-card",
    runsUnreadPrompt: (row) => row === "row-unread-prompt",
  })
  const appended =
    "envoy:\n  from: Alice\n  reply_with:\n    tool: envoy_send\n  message: The migration is approved.\n  note: Keep this sender note."
  const submitted = "envoy:\n  from: Bob\n  message: The rollback is done."
  live.feed(
    appendRow("note", [{ text: appended, type: "text" }], {
      message: {
        content: [{ text: appended, type: "text" }],
        isMeta: true,
        role: "user",
        type: "user",
      },
      origin: { kind: "plugin" },
      uuid: "row-card",
    }),
    appendRow(
      "prompt",
      [{ text: `The claude-envoy plugin sent a message:\n${submitted}`, type: "text" }],
      { origin: { kind: "plugin", name: "claude-envoy" }, uuid: "row-card-prompt" },
    ),
    appendRow(
      "prompt",
      [
        {
          text: `The claude-envoy plugin sent a message:\n${unreadRowPrompt([
            { kind: "card", text: appended },
          ])}`,
          type: "text",
        },
      ],
      { origin: { kind: "plugin", name: "claude-envoy" }, uuid: "row-unread-prompt" },
    ),
  )

  const kept = messages(live.replay())
  expect(kept.map((message) => message.id)).toEqual(["e:row-card", "e:row-card-prompt"])
  expect(kept.map((message) => message.parts)).toEqual([
    [
      { text: "Envoy message from Alice:", type: "text" },
      { text: "The migration is approved.\n\nnote: Keep this sender note.", type: "text" },
    ],
    [
      { text: "Envoy message from Bob:", type: "text" },
      { text: "The rollback is done.", type: "text" },
    ],
  ])
})

test("a Claude Dispatch event keeps its entire rendered card live and on replay", () => {
  const live = harness()
  const card = [
    "envoy:",
    "  from: fixture-author",
    "  dispatch:",
    "    owner: TEST-1",
    "    type: message.created",
    "    actor:",
    "      kind: user",
    "      id: fixture-author",
    "    payload:",
    '      body: "First line.\\n  Indented second line."',
    "  body_note: The event carried part of the source message.",
    "  note: Keep this sender note.",
    "",
    "A note after the card.",
  ].join("\n")
  live.feed(
    appendRow(
      "prompt",
      [{ text: `The claude-envoy plugin sent a message:\n${card}`, type: "text" }],
      { origin: { kind: "plugin", name: "claude-envoy" }, uuid: "row-dispatch-event" },
    ),
  )

  const kept = messages(live.replay())
  expect(kept.map(({ id, parts }) => [id, parts])).toEqual([
    [
      "e:row-dispatch-event",
      [
        { text: "Envoy message from fixture-author:", type: "text" },
        { text: card, type: "text" },
      ],
    ],
  ])
  expect(
    live.published.filter((frame) => frame.kind === "message").map((frame) => frame.message),
  ).toEqual(kept)
})

function stampedCard(uuid: string, card: string, dispatchMessageId = "dispatch-sent"): ModEvent {
  return appendRow(
    "prompt",
    [{ text: `The claude-envoy plugin sent a message:\n${card}`, type: "text" }],
    { dispatchMessageId, origin: { kind: "plugin", name: "claude-envoy" }, uuid, wrote: "message" },
  )
}

function dispatchCard(
  body: string,
  actor: { readonly id: string; readonly kind: string; readonly origin?: object },
  issue: string | null,
  cut = false,
): string {
  return renderInbound(
    JSON.stringify({
      event_id: "evt-card",
      issued_at: 1,
      payload: JSON.stringify({
        delivery: { attempt: 1, mode: "steer" },
        event: {
          actor,
          issue_key: issue,
          payload: {
            author: actor,
            body,
            ...(cut && { body_truncated: true }),
            created_at: "2026-09-12T00:00:00Z",
            deliveries: [],
            id: "55555555-5555-4555-8555-555555555555",
            in_reply_to: null,
            issue_key: issue,
            target: `session:${SESSION}`,
          },
          type: "message.created",
        },
      }),
      payload_summary: body.slice(0, 40),
      source: "dispatch",
      ...(actor.kind === "session" && { source_session: actor.id }),
      topic: `notifications.agent.${SESSION}`,
    }),
    SESSION,
  ).content
}

test.each([
  ["a person's", { id: "alice", kind: "user" }, null, "alice"],
  [
    "another session's",
    { id: "architect-session", kind: "session", origin: { session_title: "Architect" } },
    "CORE-1",
    "Architect · CORE-1",
  ],
  ["an issue's", { id: "legion", kind: "system" }, "CORE-1", "legion · CORE-1"],
] as const)(
  "a stamped card of %s message is its tagged card frame",
  (_, actor, issue, sender) => {
    const live = harness({
      appendedRow: (row) => row === "row-card",
      tagFor: (row) => (row === "row-card" ? "dispatch-sent" : undefined),
    })
    const body = "Ship the fix.\n\nThen say what changed."
    live.feed(stampedCard("row-card", dispatchCard(body, actor, issue)))

    const kept = messages(live.replay())
    expect(kept).toEqual([
      {
        at: expect.any(Number),
        dispatchMessageId: "dispatch-sent",
        id: "u:row-card",
        parts: [
          { text: `Envoy message from ${sender}:`, type: "text" },
          { text: body, type: "text" },
        ],
        role: "user",
        sender,
        streaming: false,
      },
    ])
    expect(messages({ ...live.replay(), frames: live.published })).toEqual(kept)
  },
  150_000,
)

test("a stamped card of a cut body is tagged with the cut words, its note a part of its own", () => {
  const live = harness({
    appendedRow: (row) => row === "row-card",
    tagFor: (row) => (row === "row-card" ? "dispatch-sent" : undefined),
  })
  live.feed(
    stampedCard("row-card", dispatchCard("Ship the", { id: "alice", kind: "user" }, null, true)),
  )

  const [row] = messages(live.replay())
  expect(row).toMatchObject({
    dispatchMessageId: "dispatch-sent",
    parts: [
      { text: "Envoy message from alice:", type: "text" },
      { text: "Ship the", type: "text" },
      {
        text: "body_note: the body is its first part only; read it whole with GET /api/v1/messages/55555555-5555-4555-8555-555555555555",
        type: "text",
      },
    ],
    sender: "alice",
  })
})

test("a stamped card's row carries its delivered message whole", () => {
  const live = harness({ tagFor: (row) => (row === "row-card" ? "dispatch-sent" : undefined) })
  const row = stampedCard(
    "row-card",
    dispatchCard("Ship the", { id: "alice", kind: "user" }, null, true),
  )
  if (row.kind !== "append") throw new Error("a stamped card is an append")

  expect([
    ...live.stream.appendMessages(row, 10, undefined, writtenCardText(row.message.content)),
  ]).toEqual([
    {
      content: [],
      delivered: {
        body: "Ship the",
        notes: [
          "body_note: the body is its first part only; read it whole with GET /api/v1/messages/55555555-5555-4555-8555-555555555555",
        ],
        sender: "alice",
      },
      role: "user",
      streamId: "u:row-card",
      tag: "row-card",
      timestamp: 10,
    },
  ])
})

test("a stamped card's row whose identity records an event sender is that event in the message's words", () => {
  const live = harness({ tagFor: (row) => (row === "row-card" ? "dispatch-sent" : undefined) })
  const row = stampedCard(
    "row-card",
    dispatchCard("Ship the", { id: "alice", kind: "user" }, null, true),
  )
  if (row.kind !== "append") throw new Error("a stamped card is an append")

  const [read] = live.stream.appendMessages(
    row,
    10,
    undefined,
    writtenCardText(row.message.content),
    undefined,
    { origin: "Envoy message from dispatch", role: "event" },
  )
  expect(read).toMatchObject({ origin: "Envoy message from dispatch", role: "event" })
  expect(read?.content).toEqual([
    { text: "Ship the", type: "text" },
    {
      text: "body_note: the body is its first part only; read it whole with GET /api/v1/messages/55555555-5555-4555-8555-555555555555",
      type: "text",
    },
  ])
})

function standInCard(actor: {
  readonly id: string
  readonly kind: string
  readonly origin?: object
}) {
  return renderInbound(
    JSON.stringify({
      event_id: "evt-card",
      issued_at: 1,
      payload: JSON.stringify({
        delivery: { attempt: 1, mode: "steer" },
        event: {
          actor,
          issue_key: "CORE-1",
          payload: {
            author: actor,
            created_at: "2026-09-12T00:00:00Z",
            id: "55555555-5555-4555-8555-555555555555",
            issue_key: "CORE-1",
            payload_omitted: true,
          },
          type: "message.created",
        },
      }),
      payload_summary: "CORE-1 message",
      source: "dispatch",
      ...(actor.kind === "session" && { source_session: actor.id }),
      topic: `notifications.agent.${SESSION}`,
    }),
    SESSION,
  ).content
}

const ARCHITECT = {
  id: "architect-session",
  kind: "session",
  origin: { session_title: "Architect" },
}

test.each([
  ["an empty body", dispatchCard("", ARCHITECT, "CORE-1")],
  ["a stand-in with no body", standInCard(ARCHITECT)],
] as const)(
  "a stamped card of another session's message with %s is an event under its sender, live and after a restart",
  (_, card) => {
    const annotations: ClaudeRowIdentity[] = []
    const live = harness({
      appendedRow: (row) => row === "row-card",
      noteRow: (row) => void annotations.push(row),
      tagFor: (row) => (row === "row-card" ? "dispatch-sent" : undefined),
    })
    const row = stampedCard("row-card", card)
    live.feed(row)

    const [drawn] = messages(live.replay())
    expect(drawn?.id).toBe("e:row-card")
    expect(drawn?.role).toBe("user")
    expect(drawn?.dispatchMessageId).toBeUndefined()
    expect(drawn?.sender).toBeUndefined()
    expect(drawn?.parts[0]).toEqual({ text: "Envoy message from architect-session:", type: "text" })

    const [identity] = annotations
    if (identity === undefined || row.kind !== "append") throw new Error("the row was not drawn")
    const restarted = harness({
      tagFor: (uuid) => (uuid === "row-card" ? "dispatch-sent" : undefined),
    })
    const read = [
      ...restarted.stream.appendMessages(
        row,
        identity.at,
        undefined,
        writtenCardText(row.message.content),
        identity.dispatchMessageId,
        identity.sender,
      ),
    ]
    expect(read).toMatchObject([
      { id: "row-card", origin: "Envoy message from architect-session", role: "event" },
    ])
    expect(read[0]).not.toHaveProperty("sender")
  },
  150_000,
)

// If this test fails because it is brittle, delete it.
test("a stamped card of a million characters is its message's tagged row within a second", () => {
  const live = harness({
    appendedRow: (row) => row === "row-card",
    tagFor: (row) => (row === "row-card" ? "dispatch-sent" : undefined),
  })
  const card = [
    "envoy:",
    "  from: dispatch",
    "  dispatch:",
    "    owner: TEST-1",
    "    type: message.created",
    "    actor:",
    "      kind: session",
    "      id: architect-session",
    "    payload:",
    `      body: ${"x".repeat(1_000_000)}`,
  ].join("\n")
  const started = performance.now()
  live.feed(stampedCard("row-card", card))
  const took = performance.now() - started
  const [row] = messages(live.replay())
  expect(row).toMatchObject({
    dispatchMessageId: "dispatch-sent",
    id: "u:row-card",
    role: "user",
    sender: "session:architec… · TEST-1",
  })
  const body = row?.parts[1]
  expect(body?.type === "text" ? body.text : "").toStartWith("xxxxxxxx")
  expect(took).toBeLessThan(1_000)
})

test("a card carrying the unread prompt's own words is drawn for the person", async () => {
  const session = modSession({
    link: {
      connected: () => true,
      request: <N extends ModCallName>(call: N): Promise<ModCallResults[N]> =>
        call === "session.message"
          ? (Promise.resolve({ as: "prompt" }) as Promise<ModCallResults[N]>)
          : Promise.reject(new Error(`no answer for ${call}`)),
    },
    warn: () => undefined,
  })
  const live = harness({ runsUnreadPrompt: (row) => session.runsUnreadPrompt(row) })
  const card = [
    "Dispatch message from carol: the reviewer asked why a message sent",
    unreadRowPrompt([{ kind: "card", text: "the deploy is done" }]),
  ].join("\n\n")
  const framed = `The claude-envoy plugin sent a message:\n${card}`

  const showing = session.show({ content: [{ text: card, type: "text" }], text: card })
  const row = appendRow("prompt", [{ text: framed, type: "text" }], {
    origin: { kind: "plugin", name: "claude-envoy" },
    uuid: "row-card-prompt",
    wrote: "message",
  })
  session.observe(row)
  live.feed(row)
  await showing

  expect(session.runsUnreadPrompt("row-card-prompt")).toBe(false)
  expect(messages(live.replay()).map(textOf)).toEqual([`Envoy message:${framed}`])
})

test("Claude plugin notes and notices show their words, and a claimed Dispatch user row stays tagged", async () => {
  const session = modSession({
    link: {
      connected: () => true,
      request: <N extends ModCallName>(call: N): Promise<ModCallResults[N]> =>
        call === "session.message"
          ? (Promise.resolve({ as: "row", uuid: "row-card" }) as Promise<ModCallResults[N]>)
          : Promise.reject(new Error(`no answer for ${call}`)),
    },
    warn: () => undefined,
  })
  const live = harness({
    appendedRow: (row) => session.appendedRow(row),
    tagFor: (row) => (row === "row-person" ? "stored-dispatch-message" : undefined),
  })
  const feed = (event: ModEvent): void => {
    session.observe(event)
    live.feed(event)
  }
  const card = "envoy:\n  from: Alice\n  message: The migration is approved."
  const theirs = "<system-reminder>The repository's branch is main.</system-reminder>"

  feed({ kind: "turn-start", turnId: "turn-1" })
  await session.show({ content: [{ text: card, type: "text" }], text: card })
  feed(
    appendRow("note", [{ text: card, type: "text" }], {
      message: {
        content: [{ text: card, type: "text" }],
        isMeta: true,
        role: "user",
        type: "user",
      },
      origin: { kind: "plugin", name: "claude-envoy" },
      uuid: "row-card",
      wrote: "message",
    }),
  )
  const person = [{ text: "These are the person's words.", type: "text" as const }]
  feed(
    appendRow("note", person, {
      message: { content: person, isMeta: true, role: "user", type: "user" },
      origin: { kind: "plugin", name: "claude-envoy" },
      uuid: "row-person",
      wrote: "message",
    }),
  )
  feed(
    appendRow("note", [{ text: theirs, type: "text" }], {
      message: {
        content: [{ text: theirs, type: "text" }],
        isMeta: true,
        role: "user",
        type: "user",
      },
      origin: { kind: "plugin", name: "spike-mod3p" },
      uuid: "row-theirs",
    }),
  )
  feed(
    appendRow("prompt", [{ text: "A foreign plugin started this turn.", type: "text" }], {
      origin: { kind: "plugin", name: "sample" },
      uuid: "row-plugin-prompt",
    }),
  )
  feed(
    appendRow("notice", [{ text: "Public plugin announcement", type: "text" }], {
      origin: { kind: "plugin", name: "sample" },
      uuid: "row-public",
    }),
  )

  const kept = messages(live.replay())
  expect(kept.map((message) => [message.id, message.dispatchMessageId])).toEqual([
    ["e:row-card", undefined],
    ["u:row-person", "stored-dispatch-message"],
    ["e:row-theirs", undefined],
    ["e:row-plugin-prompt", undefined],
    ["e:row-public", undefined],
  ])
  expect(kept.map((message) => message.parts)).toEqual([
    [
      { text: "Envoy message from Alice:", type: "text" },
      { text: "The migration is approved.", type: "text" },
    ],
    person,
    [
      { text: "Claude Code plugin spike-mod3p:", type: "text" },
      { text: theirs, type: "text" },
    ],
    [
      { text: "Claude Code plugin sample:", type: "text" },
      { text: "A foreign plugin started this turn.", type: "text" },
    ],
    [
      { text: "Claude Code plugin sample:", type: "text" },
      { text: "Public plugin announcement", type: "text" },
    ],
  ])
  expect(
    live.published.filter((frame) => frame.kind === "message").map((frame) => frame.message),
  ).toEqual(kept)
})

test("a long Claude plugin notice keeps all its words live and in replay", () => {
  const live = harness()
  const text = "The plugin wrote:\n" + "a line of context\n".repeat(5_000) + "the final words."
  live.feed(
    appendRow(
      "notice",
      [{ text, type: "text" }, { type: "image" }, { text: "after the image", type: "text" }],
      { origin: { kind: "plugin", name: "sample" }, uuid: "long-notice" },
    ),
  )
  expect(messages(live.replay())).toEqual([
    expect.objectContaining({
      id: "e:long-notice",
      parts: [
        { text: "Claude Code plugin sample:", type: "text" },
        { text: `${text}\n[image]\nafter the image`, type: "text" },
      ],
    }),
  ])
  expect(live.replay().frames).toEqual(
    live.published.map((frame) => {
      if (frame.kind !== "message" && frame.kind !== "tool-result") return frame
      const { publishedAt: _publishedAt, ...rest } = frame
      return rest
    }),
  )
})

test("a card appended during a turn is drawn when its row arrives before the append answers", async () => {
  const appending = Promise.withResolvers<ModCallResults["session.message"]>()
  const session = modSession({
    link: {
      connected: () => true,
      request: <N extends ModCallName>(call: N): Promise<ModCallResults[N]> =>
        call === "session.message"
          ? (appending.promise as unknown as Promise<ModCallResults[N]>)
          : Promise.reject(new Error(`no answer for ${call}`)),
    },
    warn: () => undefined,
  })
  const live = harness({ appendedRow: (row) => session.appendedRow(row) })
  const feed = (event: ModEvent): void => {
    session.observe(event)
    live.feed(event)
  }
  const card = "Dispatch message from alice: the migration is approved."

  feed({ kind: "turn-start", turnId: "turn-1" })
  const showing = session.show({ content: [{ text: card, type: "text" }], text: card })
  feed(
    appendRow("note", [{ text: card, type: "text" }], {
      message: {
        content: [{ text: card, type: "text" }],
        isMeta: true,
        role: "user",
        type: "user",
      },
      origin: { kind: "plugin", name: "claude-envoy" },
      uuid: "row-card",
      wrote: "message",
    }),
  )

  expect(messages(live.replay()).map(textOf)).toEqual([`Envoy message:${card}`])
  appending.resolve({ as: "row", uuid: "row-card" })
  await showing
})

test("a command stays personal and a model note names its model", () => {
  const live = harness()
  live.feed(
    appendRow("command", [{ text: "/compact", type: "text" }], { uuid: "row-command" }),
    appendRow("note", [{ text: "the session compacted", type: "text" }], {
      message: {
        content: [{ text: "the session compacted", type: "text" }],
        role: "assistant",
        type: "assistant",
      },
      origin: { kind: "model", model: "sample-model" },
      uuid: "row-note",
    }),
  )

  expect(messages(live.replay()).map((message) => [message.id, textOf(message)])).toEqual([
    ["u:row-command", "/compact"],
    ["e:row-note", "Claude Code model sample-model:the session compacted"],
  ])
})

test("a command's caveat row records nothing and its output shows as Claude Code's words", () => {
  const live = harness()
  const caveat =
    "<local-command-caveat>The command below was run directly in Claude Code, not sent to you as a request, and its output goes straight to the user. It's recorded here as context for later messages.</local-command-caveat>"
  const stdout = "<local-command-stdout>Total cost:            $0.0993</local-command-stdout>"
  live.feed(
    appendRow("command", [{ text: caveat, type: "text" }], {
      message: {
        content: [{ text: caveat, type: "text" }],
        isMeta: true,
        role: "user",
        type: "user",
      },
      origin: { kind: "plugin", name: "claude-envoy" },
      uuid: "row-caveat",
    }),
    appendRow("command", [{ text: stdout, type: "text" }], {
      message: {
        content: [{ text: stdout, type: "text" }],
        name: "local_command",
        type: "system",
      },
      uuid: "row-stdout",
    }),
  )

  expect(messages(live.replay()).map((message) => [message.id, message.parts])).toEqual([
    [
      "e:row-stdout",
      [
        { text: "Claude Code command output:", type: "text" },
        { text: "Total cost:            $0.0993", type: "text" },
      ],
    ],
  ])
})

test("a command a person ran shows as the plain command line they typed", () => {
  const live = harness()
  live.feed(commandEcho("usage", "", "row-usage"), commandEcho("effort", "low", "row-effort"))

  const kept = messages(live.replay())
  expect(kept.map((message) => [message.role, textOf(message)])).toEqual([
    ["user", "/usage"],
    ["user", "/effort low"],
  ])
  expect(kept[0]?.parts).toEqual([{ text: "/usage", type: "text" }])
})

// If this test fails because it is brittle, delete it.
test.each([
  [
    "stdout",
    "<local-command-stdout>Set model to claude-haiku-4-5</local-command-stdout>",
    "Set model to claude-haiku-4-5",
  ],
  [
    "stderr",
    "<local-command-stderr>Unknown skill: deploy-preview</local-command-stderr>",
    "Unknown skill: deploy-preview",
  ],
] as const)(
  "a slash command's %s shows under Claude Code with its words alone",
  (_label, text, words) => {
    const live = harness()
    live.feed(
      commandEcho("model", "haiku", "row-model"),
      appendRow("command", [{ text, type: "text" }], {
        message: { content: [{ text, type: "text" }], name: "local_command", type: "system" },
        origin: { kind: "unclassified" },
        uuid: "row-model-output",
      }),
    )

    expect(messages(live.replay()).map((message) => [message.id, message.parts])).toEqual([
      ["u:row-model", [{ text: "/model haiku", type: "text" }]],
      [
        "e:row-model-output",
        [
          { text: "Claude Code command output:", type: "text" },
          { text: words, type: "text" },
        ],
      ],
    ])
    expect(JSON.stringify(live.published)).not.toContain("<local-command-")
  },
  150_000,
)

function bashRow(text: string, uuid: string): ModEvent {
  return appendRow("command", [{ text, type: "text" }], { origin: { kind: "unclassified" }, uuid })
}

test("a person's `!` command shows as the line they typed and its output under Claude Code", () => {
  const live = harness()
  const quoted = "Why does <bash-stdout>ok</bash-stdout> show here?"
  live.feed(
    bashRow("<bash-input>cat notes.txt missing.txt</bash-input>", "row-bash-input"),
    bashRow(
      "<bash-stdout>remember the milk</bash-stdout><bash-stderr>cat: missing.txt: No such file or directory</bash-stderr>",
      "row-bash-output",
    ),
    appendRow("prompt", [{ text: quoted, type: "text" }], {
      origin: { kind: "composer" },
      uuid: "row-quoted",
    }),
  )

  expect(messages(live.replay()).map((message) => [message.id, message.parts])).toEqual([
    ["u:row-bash-input", [{ text: "!cat notes.txt missing.txt", type: "text" }]],
    [
      "e:row-bash-output",
      [
        { text: "Claude Code bash output:", type: "text" },
        { text: "remember the milk\ncat: missing.txt: No such file or directory", type: "text" },
      ],
    ],
    ["u:row-quoted", [{ text: quoted, type: "text" }]],
  ])
})

const commandShapes = [
  ["a `!` command's line", "<bash-input>ls</bash-input>", ["u", "!ls"]],
  [
    "a `!` command's output",
    "<bash-stdout>PROBE-BASH-OUT</bash-stdout><bash-stderr></bash-stderr>",
    ["e", "Claude Code bash output:PROBE-BASH-OUT"],
  ],
  [
    "a slash command's output",
    "<local-command-stdout>Set model to sonnet</local-command-stdout>",
    ["e", "Claude Code command output:Set model to sonnet"],
  ],
  [
    "a slash command's echo",
    "<command-name>/model</command-name>\n            <command-message>model</command-message>\n            <command-args>sonnet</command-args>",
    ["u", "/model sonnet"],
  ],
] as const
test.each(commandShapes)(
  "a person's words of the whole shape of %s stay theirs, typed or submitted, and Claude Code's own row of them stays Claude Code's",
  (_label, words, [ownKind, ownText]) => {
    const live = harness()
    const block = [{ text: words, type: "text" }]
    live.feed(
      appendRow("command", block, { origin: { kind: "composer" }, uuid: "row-typed" }),
      appendRow("command", block, { submitted: true, uuid: "row-sdk" }),
      appendRow("command", block, { origin: { kind: "engine" }, uuid: "row-own" }),
    )

    expect(
      messages(live.replay()).map((message) => [message.id, message.role, textOf(message)]),
    ).toEqual([
      ["u:row-typed", "user", words],
      ["u:row-sdk", "user", words],
      [`${ownKind}:row-own`, "user", ownText],
    ])
  },
  150_000,
)

test("a pane's submitted prompt of a `!` command's output's shape shows under Legion with all of its words", () => {
  const pane = harness({ isPane: true })
  const words = "<bash-stdout>PROBE-BASH-OUT</bash-stdout><bash-stderr></bash-stderr>"
  pane.feed(
    appendRow("command", [{ text: words, type: "text" }], { submitted: true, uuid: "row-bridge" }),
    bashRow(words, "row-bash-output"),
  )

  expect(messages(pane.replay()).map((message) => [message.id, message.parts])).toEqual([
    [
      "e:row-bridge",
      [
        { text: "Legion:", type: "text" },
        { text: words, type: "text" },
      ],
    ],
    [
      "e:row-bash-output",
      [
        { text: "Claude Code bash output:", type: "text" },
        { text: "PROBE-BASH-OUT", type: "text" },
      ],
    ],
  ])
})

// If this test fails because it is brittle, delete it.
test.each([
  [
    "a command that failed",
    "<bash-stderr>Command failed: spawn /bin/bash ENOENT</bash-stderr>",
    "Command failed: spawn /bin/bash ENOENT",
  ],
  [
    "a command sent for another folder",
    "<bash-stderr>Not run: this command was sent for a different folder than the one the session is in now. Ask Claude to run it instead.</bash-stderr>",
    "Not run: this command was sent for a different folder than the one the session is in now. Ask Claude to run it instead.",
  ],
  [
    "a command sent from outside the terminal",
    "<bash-stdout>built</bash-stdout><bash-stderr>warning: 2 deprecations</bash-stderr><bash-exit-code>0</bash-exit-code>",
    "built\nwarning: 2 deprecations",
  ],
  [
    "an interrupted command",
    "<bash-stdout></bash-stdout><bash-stderr>[interrupted]</bash-stderr><bash-exit-code>130</bash-exit-code>",
    "[interrupted]",
  ],
  [
    "a command that printed to stdout alone",
    "<bash-stdout>hello</bash-stdout><bash-stderr></bash-stderr>",
    "hello",
  ],
  [
    "a command whose stdout holds `&`, `<` and `>`",
    "<bash-stdout>a &lt; b &amp;&amp; c &gt; d</bash-stdout><bash-stderr></bash-stderr>",
    "a < b && c > d",
  ],
  [
    "a command whose stdout holds an entity",
    "<bash-stdout>write &amp;lt; for a less-than sign</bash-stdout><bash-stderr></bash-stderr>",
    "write &lt; for a less-than sign",
  ],
  [
    "a command whose stderr holds `<` and `>`",
    "<bash-stdout></bash-stdout><bash-stderr>cat: &lt;none&gt;: No such file or directory</bash-stderr>",
    "cat: <none>: No such file or directory",
  ],
  [
    "a command whose long output Claude Code saved to a file",
    "<bash-stdout><persisted-output>\nOutput too large (1.2MB). Full output saved to: /home/person/.claude/projects/-work/tool-results/bash-1.txt\n\nPreview (first 2KB):\nline 1 &lt;kept&gt; &amp; as printed\nline 2\n...\n</persisted-output></bash-stdout><bash-stderr></bash-stderr>",
    "Output too large (1.2MB). Full output saved to: /home/person/.claude/projects/-work/tool-results/bash-1.txt\n\nPreview (first 2KB):\nline 1 &lt;kept&gt; &amp; as printed\nline 2\n...",
  ],
  [
    "a command sent as pasted text, in its stdout",
    '<bash-stdout>\n\n<pasted_content id="1a2b">\nbuilt &amp; tested\n</pasted_content id="1a2b">\n</bash-stdout><bash-stderr></bash-stderr>',
    "built & tested",
  ],
  [
    "a command sent as pasted text, in its stderr",
    '<bash-stdout></bash-stdout><bash-stderr>\n\n<pasted_content id="9f0e">\ncat: &lt;none&gt;: No such file or directory\n</pasted_content id="9f0e">\n</bash-stderr>',
    "cat: <none>: No such file or directory",
  ],
  [
    "a command sent as pasted text whose long output Claude Code saved to a file",
    '<bash-stdout>\n\n<pasted_content id="c3d4">\n<persisted-output>\nOutput too large (1.2MB). Full output saved to: /home/person/.claude/projects/-work/tool-results/bash-1.txt\n\nPreview (first 2KB):\nline 1 &lt;kept&gt;\n</persisted-output>\n</pasted_content id="c3d4">\n</bash-stdout><bash-stderr></bash-stderr>',
    "Output too large (1.2MB). Full output saved to: /home/person/.claude/projects/-work/tool-results/bash-1.txt\n\nPreview (first 2KB):\nline 1 &lt;kept&gt;",
  ],
] as const)(
  "the output of %s shows under Claude Code with its words alone",
  (_label, text, words) => {
    const live = harness()
    live.feed(bashRow(text, "row-bash-output"))

    expect(messages(live.replay()).map((message) => [message.id, message.parts])).toEqual([
      [
        "e:row-bash-output",
        [
          { text: "Claude Code bash output:", type: "text" },
          { text: words, type: "text" },
        ],
      ],
    ])
    expect(JSON.stringify(live.published)).not.toMatch(
      /<\/?(?:bash-|persisted-output>|pasted_content)/,
    )
  },
  150_000,
)

test.each([
  [
    "an open tag whose id is not four hex digits, before a whole block",
    '\n\n<pasted_content id="12g4">\nbuilt\n</pasted_content id="12g4">\n\n\n<pasted_content id="1a2b">\ntested\n</pasted_content id="1a2b">\n',
    '<pasted_content id="12g4">\nbuilt\n</pasted_content id="12g4">\ntested',
  ],
  [
    "an open tag that no line break follows",
    '\n\n<pasted_content id="1a2b">built\n</pasted_content id="1a2b">\n',
    '<pasted_content id="1a2b">built\n</pasted_content id="1a2b">',
  ],
  [
    "a block with no close tag, before a whole block",
    '\n\n<pasted_content id="1a2b">\nbuilt\n\n\n<pasted_content id="3c4d">\ntested\n</pasted_content id="3c4d">\n',
    '<pasted_content id="1a2b">\nbuilt\n\n\n<pasted_content id="3c4d">\ntested\n</pasted_content id="3c4d">',
  ],
  [
    "two whole blocks",
    '\n\n<pasted_content id="1a2b">\nbuilt\n</pasted_content id="1a2b">\n\n<pasted_content id="3c4d">\ntested\n</pasted_content id="3c4d">\n',
    "builttested",
  ],
  [
    "two whole blocks with words between them",
    '\n\n<pasted_content id="1a2b">\nbuilt\n</pasted_content id="1a2b">\n\nand then\n\n<pasted_content id="3c4d">\ntested\n</pasted_content id="3c4d">\n',
    "builtand thentested",
  ],
] as const)(
  "the pasted output of a `!` command with %s shows as Claude Code's own view reads it",
  (_label, stdout, words) => {
    const live = harness()
    live.feed(
      bashRow(
        `<bash-stdout>${stdout}</bash-stdout><bash-stderr></bash-stderr>`,
        "row-pasted-output",
      ),
    )

    expect(messages(live.replay()).map((message) => [message.id, message.parts])).toEqual([
      [
        "e:row-pasted-output",
        [
          { text: "Claude Code bash output:", type: "text" },
          { text: words, type: "text" },
        ],
      ],
    ])
  },
  150_000,
)

// If this test fails because it is brittle, delete it.
test("a `!` command's output of 1,500,000 characters shows under Claude Code within 1,000 ms", () => {
  const live = harness()
  const printed = "build step done\n".repeat(93_750)
  expect(printed).toHaveLength(1_500_000)
  const started = performance.now()
  live.feed(
    bashRow(`<bash-stdout>${printed}</bash-stdout><bash-stderr></bash-stderr>`, "row-long-output"),
  )
  const shown = messages(live.replay())
  const took = performance.now() - started

  expect(shown.map((message) => [message.id, message.parts])).toEqual([
    [
      "e:row-long-output",
      [
        { text: "Claude Code bash output:", type: "text" },
        {
          text: capAgentStreamText(printed.trim(), AGENT_STREAM_LIMITS.partChars),
          type: "text",
        },
      ],
    ],
  ])
  expect(took).toBeLessThan(1_000)
})

// If this test fails because it is brittle, delete it.
test("a `!` command's output of 1,000,002 characters in 10,000 pasted blocks shows under Claude Code within 1,000 ms", () => {
  const live = harness()
  const words = "y".repeat(44)
  const printed = `\n\n${`<pasted_content id="1a2b">\n${words}\n</pasted_content id="1a2b">\n`.repeat(10_000)}`
  expect(printed).toHaveLength(1_000_002)
  const started = performance.now()
  live.feed(
    bashRow(
      `<bash-stdout>${printed}</bash-stdout><bash-stderr></bash-stderr>`,
      "row-pasted-blocks",
    ),
  )
  const shown = messages(live.replay())
  const took = performance.now() - started

  expect(shown.map((message) => [message.id, message.parts])).toEqual([
    [
      "e:row-pasted-blocks",
      [
        { text: "Claude Code bash output:", type: "text" },
        {
          text: capAgentStreamText(words.repeat(10_000), AGENT_STREAM_LIMITS.partChars),
          type: "text",
        },
      ],
    ],
  ])
  expect(took).toBeLessThan(1_000)
})

// If this test fails because it is brittle, delete it.
test("a pasted row of 656,014 characters of nested output tags is read within 1,000 ms", () => {
  const live = harness()
  const pasted = `<bash-stdout>${"</bash-stdout><bash-stderr>".repeat(16_000)}${"</bash-stderr>".repeat(16_000)}x`
  expect(pasted).toHaveLength(656_014)
  const started = performance.now()
  live.feed(bashRow(pasted, "row-nested-tags"))
  const shown = messages(live.replay())
  const took = performance.now() - started

  expect(shown.map((message) => [message.id, message.role])).toEqual([
    ["u:row-nested-tags", "user"],
  ])
  expect(took).toBeLessThan(1_000)
})

// If this test fails because it is brittle, delete it.
test("a command output of 1,020,045 characters that opens 20,000 control strings is read within 1,000 ms", () => {
  const live = harness()
  const printed = `\u0090${"x".repeat(50)}`.repeat(20_000)
  const row = `<local-command-stdout>${printed}</local-command-stdout>`
  expect(row).toHaveLength(1_020_045)
  const started = performance.now()
  live.feed(bashRow(row, "row-open-strings"))
  const shown = messages(live.replay())
  const took = performance.now() - started

  expect(shown.map((message) => [message.id, message.parts])).toEqual([
    [
      "e:row-open-strings",
      [
        { text: "Claude Code command output:", type: "text" },
        {
          text: capAgentStreamText("x".repeat(1_000_000), AGENT_STREAM_LIMITS.partChars),
          type: "text",
        },
      ],
    ],
  ])
  expect(took).toBeLessThan(1_000)
})

const quotedTags = [
  ["a `!` command's line", "<bash-input>ls</bash-input> explain this"],
  ["a `!` command's output", "<bash-stderr>ENOENT</bash-stderr> what does this mean?"],
  [
    "a slash command's output",
    "<local-command-stdout>Set model to sonnet</local-command-stdout> why?",
  ],
  ["two `!` command lines", "<bash-input>ls</bash-input> or <bash-input>ls -a</bash-input>"],
  [
    "two `!` command outputs",
    "<bash-stdout>a</bash-stdout> is this the same as <bash-stdout>b</bash-stdout>",
  ],
  [
    "two slash command outputs",
    "<local-command-stdout>a</local-command-stdout> is this the same as <local-command-stdout>b</local-command-stdout>",
  ],
] as const
test.each(quotedTags)(
  "a person's words after %s they quoted stay their own whole message",
  (_label, words) => {
    const live = harness({ tagFor: (row) => (row === "row-sent" ? "dispatch-sent" : undefined) })
    live.feed(
      appendRow("command", [{ text: words, type: "text" }], {
        origin: { kind: "composer" },
        uuid: "row-typed",
      }),
      appendRow("command", [{ text: words, type: "text" }], {
        origin: { asUser: true, kind: "plugin", name: "claude-envoy" },
        uuid: "row-sent",
      }),
      appendRow("command", [{ text: words, type: "text" }], { uuid: "row-unsubmitted" }),
    )

    expect(
      messages(live.replay()).map((message) => [
        message.id,
        message.role,
        message.dispatchMessageId,
        message.parts,
      ]),
    ).toEqual([
      ["u:row-typed", "user", undefined, [{ text: words, type: "text" }]],
      ["u:row-sent", "user", "dispatch-sent", [{ text: words, type: "text" }]],
      ["u:row-unsubmitted", "user", undefined, [{ text: words, type: "text" }]],
    ])
  },
  150_000,
)

test("a Dispatch Send whose whole text is a `!` command's output stays the person's tagged row", () => {
  const live = harness({ tagFor: (row) => (row === "row-sent" ? "dispatch-sent" : undefined) })
  const words = "<bash-stderr>ENOENT</bash-stderr>"
  live.feed(
    appendRow("command", [{ text: words, type: "text" }], {
      origin: { asUser: true, kind: "plugin", name: "claude-envoy" },
      uuid: "row-sent",
    }),
  )

  expect(
    messages(live.replay()).map((message) => [
      message.id,
      message.role,
      message.dispatchMessageId,
      message.parts,
    ]),
  ).toEqual([["u:row-sent", "user", "dispatch-sent", [{ text: words, type: "text" }]]])
})

// biome-ignore lint/suspicious/noControlCharactersInRegex: control bytes are what it looks for.
const CONTROL_BYTE = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/

function stringsIn(value: unknown): string[] {
  if (typeof value === "string") return [value]
  return typeof value === "object" && value !== null ? Object.values(value).flatMap(stringsIn) : []
}

test.each([
  [
    "a slash command's output",
    "<local-command-stdout>\u001b[1mContext Usage\u001b[22m\n\u001b[38;5;244m⛁ 12k tokens\u001b[39m</local-command-stdout>",
    "Claude Code command output",
    "Context Usage\n⛁ 12k tokens",
  ],
  [
    "a `!` command's output",
    "<bash-stdout>\u001b[32mok\u001b[0m \u001b]8;;https://example.com/log\u0007log\u001b]8;;\u0007</bash-stdout><bash-stderr>\u001b[31mwarning\u001b[0m</bash-stderr>",
    "Claude Code bash output",
    "ok log\nwarning",
  ],
  [
    "an OSC title with a space",
    "<local-command-stdout>\u001b]0;Claude Code\u0007Context Usage</local-command-stdout>",
    "Claude Code command output",
    "Context Usage",
  ],
  [
    "an OSC 8 link whose URL holds `+` and `,`, ended by ST",
    "<bash-stdout>\u001b]8;;https://example.com/a+b,c\u001b\\log\u001b]8;;\u001b\\</bash-stdout>",
    "Claude Code bash output",
    "log",
  ],
  [
    "a CSI colour with colon parameters",
    "<local-command-stdout>\u001b[38:2::255:0:0mred\u001b[39m</local-command-stdout>",
    "Claude Code command output",
    "red",
  ],
  [
    "an escape whose removal leaves a CSI",
    "<local-command-stdout>\u001b\u001b(B[31mred</local-command-stdout>",
    "Claude Code command output",
    "red",
  ],
  [
    "a character set escape",
    "<bash-stdout>\u001b(Bplain</bash-stdout>",
    "Claude Code bash output",
    "plain",
  ],
  [
    "an 8-bit CSI colour",
    "<bash-stdout>\u009b31mred\u009b0m</bash-stdout>",
    "Claude Code bash output",
    "red",
  ],
  [
    "an 8-bit OSC title",
    "<local-command-stdout>\u009d0;t\u009cContext Usage</local-command-stdout>",
    "Claude Code command output",
    "Context Usage",
  ],
  [
    "a saved and restored cursor",
    "<bash-stdout>\u001b7saved\u001b8</bash-stdout>",
    "Claude Code bash output",
    "saved",
  ],
  [
    "a DCS string",
    "<bash-stdout>\u001bP1$r0m\u001b\\done</bash-stdout>",
    "Claude Code bash output",
    "done",
  ],
] as const)(
  "%s shows its words without the terminal's escape codes",
  (_label, text, origin, words) => {
    const live = harness()
    live.feed(appendRow("command", [{ text, type: "text" }], { uuid: "row-coloured" }))

    expect(messages(live.replay()).map((message) => [message.id, message.parts])).toEqual([
      [
        "e:row-coloured",
        [
          { text: `${origin}:`, type: "text" },
          { text: words, type: "text" },
        ],
      ],
    ])
    expect(stringsIn(live.published).filter((text) => CONTROL_BYTE.test(text))).toEqual([])
  },
  150_000,
)

test("a `!` command with a picture put before it shows the picture, then the line typed", () => {
  const live = harness()
  live.feed(
    appendRow(
      "command",
      [
        { source: { data: "bm90IGEgcGljdHVyZQ==", type: "base64" }, type: "image" },
        { text: "<bash-input>file shot.png</bash-input>", type: "text" },
      ],
      { origin: { kind: "unclassified" }, uuid: "row-bash-picture" },
    ),
  )

  expect(messages(live.replay()).map((message) => [message.id, message.parts])).toEqual([
    [
      "u:row-bash-picture",
      [
        { text: "[image]", type: "text" },
        { text: "!file shot.png", type: "text" },
      ],
    ],
  ])
})

test("a command typed at the terminal shows although its origin is the run's own", async () => {
  const ran = Promise.withResolvers<ModCallResults["command.run"]>()
  const session = modSession({
    commandOutputMs: 500,
    link: {
      connected: () => true,
      request: <N extends ModCallName>(call: N): Promise<ModCallResults[N]> =>
        call === "command.run"
          ? (ran.promise as unknown as Promise<ModCallResults[N]>)
          : Promise.reject(new Error(`no answer for ${call}`)),
    },
    warn: () => undefined,
  })
  const live = harness({ runsCommandRow: (row) => session.runsCommandRow(row) })
  const feed = (event: ModEvent): void => {
    session.observe(event)
    live.feed(event)
  }

  const printed = session.runCommand("cost", "")
  ran.resolve({ text: "Total cost:            $0.0993" })
  expect(await printed).toBe("Total cost:            $0.0993")

  feed(commandEcho("usage", "", "row-usage", { kind: "engine" }))
  feed(commandEcho("config", "", "row-config", { kind: "engine" }))

  expect(messages(live.replay()).map((message) => [message.role, textOf(message)])).toEqual([
    ["user", "/config"],
  ])
})

test.each(["ordinary", "recovered"] as const)(
  "a %s command hides its early or late echo without hiding terminal commands",
  async (kind) => {
    for (const early of [true, false]) {
      const finishing = Promise.withResolvers<ModCallResults["composer.run"]>()
      const requested = Promise.withResolvers<string>()
      const resultRead = Promise.withResolvers<void>()
      const answers: Partial<{ [N in ModCallName]: ModCallResults[N] }> = {
        "command.run": { stopped: true },
        "composer.prepare": {},
        "composer.ready": { ready: true },
        "composer.finish": { kind: "command" },
      }
      const session = modSession({
        link: {
          connected: () => true,
          request: <N extends ModCallName>(
            call: N,
            args: ModCallArguments[N],
          ): Promise<ModCallResults[N]> => {
            if (call === "composer.run" || (call === "command.run" && kind === "ordinary")) {
              const owned = args as ModCallArguments["composer.run"]
              requested.resolve(owned.token)
              return finishing.promise as unknown as Promise<ModCallResults[N]>
            }
            const answer = answers[call]
            return answer === undefined
              ? Promise.reject(new Error(`no answer for ${call}`))
              : Promise.resolve(answer)
          },
        },
        warn: () => undefined,
        pane: {
          verify: async () => undefined,
          key: async (_, { ready, current, beforeWrite }) => {
            if (!(await ready()) || !current()) return false
            beforeWrite()
            return true
          },
        },
      })
      const live = harness({ runsCommandRow: (row) => session.runsCommandRow(row) })
      const feed = (event: ModEvent): void => {
        session.observe(event)
        live.feed(event)
      }
      const output = (): void => {
        feed(commandEcho("usage", "", "row-recovered-usage"))
        feed(commandStdout("Total cost:            $0.0993", "row-recovered-stdout"))
      }

      feed(commandEcho("help", "", "row-terminal-before"))
      const printed = session.runCommand("cost", "", "/cost")
      try {
        const token = await settled("the command request reaching the fake link", requested.promise)
        jest.useFakeTimers()
        jest.advanceTimersByTime(3_001)
        feed(commandEcho("config", "", "row-terminal-panel"))
        if (early) {
          feed({ kind: "command-complete", token })
          output()
        }
        finishing.resolve({
          get text() {
            resultRead.resolve()
            return ""
          },
        })
        if (!early) {
          await settledInRealTime(
            "the product's read of the native result's text",
            resultRead.promise,
          )
          feed({ kind: "command-complete", token })
          output()
        }
        expect(await printed).toBe("Total cost:            $0.0993")
        feed(commandEcho("config", "", "row-terminal-after"))

        expect(session.runsCommandRow("row-recovered-usage")).toBe(true)
        expect(messages(live.replay()).map((message) => [message.role, textOf(message)])).toEqual([
          ["user", "/help"],
          ["user", "/config"],
          ["user", "Claude Code command output:Total cost:            $0.0993"],
          ["user", "/config"],
        ])
      } finally {
        jest.useRealTimers()
        finishing.resolve({})
      }
    }
  },
  150_000,
)

test("a command typed at the terminal shows while a command this session ran is still waiting", () => {
  const waiting = Promise.withResolvers<ModCallResults["command.run"]>()
  const session = modSession({
    commandOutputMs: 500,
    link: {
      connected: () => true,
      request: <N extends ModCallName>(call: N): Promise<ModCallResults[N]> =>
        call === "command.run"
          ? (waiting.promise as unknown as Promise<ModCallResults[N]>)
          : Promise.reject(new Error(`no answer for ${call}`)),
    },
    warn: () => undefined,
  })
  const live = harness({ runsCommandRow: (row) => session.runsCommandRow(row) })
  const feed = (event: ModEvent): void => {
    session.observe(event)
    live.feed(event)
  }

  void session.runCommand("cost", "")
  feed(commandEcho("config", "", "row-config"))
  feed(commandStdout("Set model to sonnet", "row-config-stdout"))

  expect(messages(live.replay()).map((message) => [message.role, textOf(message)])).toEqual([
    ["user", "/config"],
    ["user", "Claude Code command output:Set model to sonnet"],
  ])
})

test("a terminal rename keeps its command echo and the separate engine note's words", () => {
  const live = harness()
  const reminder =
    '<system-reminder>\nThe user named this session "m1 rename probe". This may indicate the session\'s focus or intent.\n</system-reminder>'
  live.feed(
    commandEcho("rename", "m1 rename probe", "row-rename"),
    commandStdout("Session renamed to: m1 rename probe", "row-rename-stdout"),
    appendRow("note", [{ text: reminder, type: "text" }], {
      message: {
        content: [{ text: reminder, type: "text" }],
        isMeta: true,
        role: "user",
        type: "user",
      },
      origin: { kind: "engine" },
      uuid: "row-rename-reminder",
    }),
  )

  expect(messages(live.replay()).map((message) => message.parts)).toEqual([
    [{ text: "/rename m1 rename probe", type: "text" }],
    [
      { text: "Claude Code command output:", type: "text" },
      { text: "Session renamed to: m1 rename probe", type: "text" },
    ],
    [
      { text: "Claude Code:", type: "text" },
      { text: reminder, type: "text" },
    ],
  ])
})

test("a pane's seeded rename draws only Claude Code's output of it", () => {
  const caveat =
    "<local-command-caveat>The command below was run directly in Claude Code, not sent to you as a request, and its output goes straight to the user. It's recorded here as context for later messages.</local-command-caveat>"
  const pane = harness({ isPane: true })
  pane.feed(
    appendRow("command", [{ text: caveat, type: "text" }], {
      message: {
        content: [{ text: caveat, type: "text" }],
        isMeta: true,
        role: "user",
        type: "user",
      },
      origin: { kind: "unclassified" },
      uuid: "row-pane-caveat",
    }),
    commandEcho("rename", "legion/INFRA-1026 worker", "row-pane-rename", {
      kind: "unclassified",
    }),
    commandStdout("Session renamed to: legion/INFRA-1026 worker", "row-pane-stdout"),
  )

  expect(messages(pane.replay()).map((message) => [message.id, textOf(message)])).toEqual([
    [
      "e:row-pane-stdout",
      "Claude Code command output:Session renamed to: legion/INFRA-1026 worker",
    ],
  ])
})

test("a notice-door picture shows its source, exact words, and an image placeholder, never bytes", () => {
  const live = harness()
  const words = "  See **this**.\r\nKeep this line.  "
  const imageData = "bm90IGEgcGljdHVyZQ=="
  live.feed(
    appendRow(
      "notice",
      [
        { text: words, type: "text" },
        { source: { data: imageData, type: "base64" }, type: "image" },
      ],
      { uuid: "row-notice-picture" },
    ),
  )

  const replay = live.replay()
  expect(messages(replay)).toEqual([
    expect.objectContaining({
      id: "e:row-notice-picture",
      parts: [
        { text: "Claude Code:", type: "text" },
        { text: `${words}\n[image]`, type: "text" },
      ],
    }),
  ])
  expect(JSON.stringify(live.published)).not.toContain(imageData)
  expect(JSON.stringify(replay)).not.toContain(imageData)
})

test("an unclassified pane prompt with a direct inbox picture keeps its ordinary parts", () => {
  const live = harness({ isPane: true })
  live.feed(
    appendRow(
      "prompt",
      [
        { text: "Look at this", type: "text" },
        { source: { data: "bm90IGEgcGljdHVyZQ==", type: "base64" }, type: "image" },
      ],
      { at: 1_001, uuid: "row-inbox-picture" },
    ),
  )

  expect(messages(live.replay())).toEqual([
    expect.objectContaining({
      id: "u:row-inbox-picture",
      parts: [
        { text: "Look at this", type: "text" },
        { text: "[image]", type: "text" },
      ],
      role: "user",
    }),
  ])
})

test("a person's message with a picture keeps the person's text as a part of its own", () => {
  const live = harness({ tagFor: () => "m1" })
  live.feed(
    appendRow(
      "prompt",
      [
        { text: "Look at this", type: "text" },
        { source: { data: "…", type: "base64" }, type: "image" },
      ],
      { origin: { asUser: true, kind: "plugin" }, uuid: "row-picture" },
    ),
  )

  const kept = messages(live.replay())
  expect(kept).toHaveLength(1)
  expect(kept[0]?.dispatchMessageId).toBe("m1")
  expect(kept[0]?.parts).toEqual([
    { text: "Look at this", type: "text" },
    { text: "[image]", type: "text" },
  ])
})

const PATH_NOTE = "[Image: source: /work/picture.png]"
const SIZED_PATH_NOTE =
  "[Image: source: /work/second.png, original 3000x2000, displayed at 1500x1000. Multiply coordinates by 2.00 to map to original image.]"
const BARE_PATH_NOTE = "[Image source: /work/picture.png]"
const SIZE_NOTE =
  "[Image: original 3000x2000, displayed at 1500x1000. Multiply coordinates by 2.00 to map to original image.]"
const OTHER_SIZE_NOTE =
  "[Image: original 1000x750, displayed at 800x600. Multiply coordinates by 1.25 to map to original image.]"

function pictureRows(
  notes: readonly string[],
  door: Extract<ModEvent, { kind: "append" }>["door"],
  origin: ModAppendOrigin,
): ModEvent[] {
  const content = notes.map((text) => ({ text, type: "text" as const }))
  return [
    appendRow(
      "prompt",
      [
        { text: "What colour is this picture?", type: "text" },
        ...notes.map(() => ({ source: { data: "…", type: "base64" }, type: "image" })),
      ],
      { origin: { asUser: true, kind: "plugin" }, uuid: "row-picture" },
    ),
    appendRow(door, content, {
      message: { content, isMeta: true, role: "user", type: "user" },
      origin,
      uuid: "row-notes",
    }),
  ]
}

// If this test fails because it is brittle, delete it.
test.each([
  ["a note of where it put a picture's bytes", [PATH_NOTE]],
  ["a note of where it put a picture's bytes without its sizes", [BARE_PATH_NOTE]],
  ["notes of where it put two pictures' bytes", [BARE_PATH_NOTE, PATH_NOTE]],
] as const)(
  "Claude Code's row of %s records nothing",
  (_label, notes) => {
    const live = harness({ tagFor: (row) => (row === "row-picture" ? "m1" : undefined) })
    live.feed(...pictureRows(notes, "note", { kind: "engine" }))

    expect(messages(live.replay()).map((message) => message.id)).toEqual(["u:row-picture"])
    expect(JSON.stringify(live.published)).not.toContain("/work/")
  },
  150_000,
)

// If this test fails because it is brittle, delete it.
test.each([
  ["a note of a picture's sizes alone", [SIZE_NOTE], "note", { kind: "engine" }, SIZE_NOTE],
  [
    "notes of two pictures, one of where it put the bytes and one of sizes alone",
    [PATH_NOTE, SIZE_NOTE],
    "note",
    { kind: "engine" },
    SIZE_NOTE,
  ],
  [
    "notes of two pictures' sizes alone",
    [SIZE_NOTE, OTHER_SIZE_NOTE],
    "note",
    { kind: "engine" },
    `${SIZE_NOTE}\n${OTHER_SIZE_NOTE}`,
  ],
  [
    "notes of two pictures, one of where it put the bytes and one of sizes alone, by the prompt door under the person's origin",
    [BARE_PATH_NOTE, SIZE_NOTE],
    "prompt",
    { kind: "user" },
    SIZE_NOTE,
  ],
  [
    "a note of where it put a picture's bytes joined with its sizes, whose sizes alone show",
    [SIZED_PATH_NOTE],
    "note",
    { kind: "engine" },
    SIZE_NOTE,
  ],
  [
    "notes of two pictures, one of where it put the bytes and one of where it put them joined with their sizes",
    [BARE_PATH_NOTE, SIZED_PATH_NOTE],
    "note",
    { kind: "engine" },
    SIZE_NOTE,
  ],
] as const)(
  "Claude Code's row of %s shows as Claude Code's, with no note of where it put any bytes",
  (_label, notes, door, origin, words) => {
    const live = harness({ tagFor: (row) => (row === "row-picture" ? "m1" : undefined) })
    live.feed(...pictureRows(notes, door, origin))

    expect(
      messages(live.replay()).flatMap((message) =>
        message.id === "u:row-picture" ? [] : [[message.id, message.parts]],
      ),
    ).toEqual([
      [
        "e:row-notes",
        [
          { text: "Claude Code:", type: "text" },
          { text: words, type: "text" },
        ],
      ],
    ])
    expect(JSON.stringify(live.published)).not.toContain("/work/")
  },
  150_000,
)

test.each([
  ["a note of where it put a picture's bytes", PATH_NOTE],
  ["a note of where it put a picture's bytes without its sizes", BARE_PATH_NOTE],
  ["a note of a picture's sizes alone", SIZE_NOTE],
] as const)(
  "a tagged Send and typed text of %s keep the person's rows and tag",
  (_label, words) => {
    const live = harness({ tagFor: (row) => (row === "row-send" ? "m1" : undefined) })
    const content = [{ text: words, type: "text" as const }]
    live.feed(
      appendRow("prompt", content, {
        message: { content, isMeta: true, role: "user", type: "user" },
        origin: { asUser: true, kind: "plugin" },
        uuid: "row-send",
      }),
      appendRow("prompt", content, { origin: { kind: "user" }, uuid: "row-typed" }),
    )

    const shown = live.published.flatMap((frame) =>
      frame.kind === "message" ? [frame.message] : [],
    )
    expect(
      shown.map(({ dispatchMessageId, id, parts, role }) => ({
        dispatchMessageId,
        id,
        parts,
        role,
      })),
    ).toEqual([
      { dispatchMessageId: "m1", id: "u:row-send", parts: content, role: "user" },
      { dispatchMessageId: undefined, id: "u:row-typed", parts: content, role: "user" },
    ])
    expect(messages(live.replay())).toEqual(shown)
  },
  150_000,
)

// If this test fails because it is brittle, delete it.
test.each([
  ["1,000,017", "a picture note", "[Image: source: /", "a"],
  ["1,000,016", "a picture note without sizes", "[Image source: /", "a"],
  [
    "1,000,076",
    "a picture size note whose multiplier is 1,000,000 digits",
    "[Image: original 3000x2000, displayed at 1500x1000. Multiply coordinates by ",
    "2",
  ],
] as const)(
  "an isMeta row of %s characters that opens %s and never closes it is read within 1,000 ms",
  (characters, _shape, opening, filler) => {
    const live = harness()
    const words = `${opening}${filler.repeat(1_000_000)}`
    expect(words.length.toLocaleString("en-US")).toBe(characters)
    const content = [{ text: words, type: "text" as const }]
    const started = performance.now()
    live.feed(
      appendRow("note", content, {
        message: { content, isMeta: true, role: "user", type: "user" },
        origin: { kind: "engine" },
        uuid: "row-open-note",
      }),
    )
    const shown = messages(live.replay())
    const took = performance.now() - started

    expect(shown).toHaveLength(1)
    const said = shown[0]?.parts.findLast((part) => part.type === "text")
    expect(said?.type === "text" ? said.text.slice(0, 20) : "").toBe(words.slice(0, 20))
    expect(took).toBeLessThan(1_000)
  },
  150_000,
)

test("a line typed while a turn runs shows the person's words and none of the wrapper", () => {
  const live = harness({ tagFor: () => "m1" })
  const typed = "TYPED-AT-TERMINAL-h1: say the word CEDAR when you can."
  const wrapped = [
    "<system-reminder>",
    "The user sent a new message while you were working:",
    typed,
    "",
    "This is how Claude Code surfaces messages the user sends mid-turn — within the running turn, often alongside the next tool result, rather than as a separate conversation turn. Address the message above as you continue this turn.",
    "</system-reminder>",
  ].join("\n")
  live.feed(
    appendRow("delivery", [{ text: wrapped, type: "text" }], {
      message: {
        content: [{ text: wrapped, type: "text" }],
        name: "queued_command",
        role: "user",
        type: "attachment",
      },
      origin: { kind: "composer" },
      uuid: "row-typed",
    }),
  )

  const kept = messages(live.replay())
  expect(kept).toHaveLength(1)
  expect(kept[0]?.role).toBe("user")
  expect(kept[0]?.parts).toEqual([{ text: typed, type: "text" }])
})

test("a peer session's delivery keeps its words and has its own source", () => {
  const live = harness()
  const peer =
    "<system-reminder>\nAnother Claude session sent a message while you were working:\nping\n</system-reminder>"
  live.feed(
    appendRow("delivery", [{ text: peer, type: "text" }], {
      message: { content: [{ text: peer, type: "text" }], role: "user", type: "attachment" },
      origin: { kind: "peer" },
      uuid: "row-peer",
    }),
  )

  expect(messages(live.replay()).map((message) => message.id)).toEqual(["e:row-peer"])
  expect(messages(live.replay()).map((message) => message.parts)).toEqual([
    [
      { text: "Claude Code peer session:", type: "text" },
      { text: peer, type: "text" },
    ],
  ])
})

function notificationText(inside: string, after = ""): string {
  return [
    "<task-notification>",
    "<task-id>sample-task</task-id>",
    "<output-file>/private/task-output-path</output-file>",
    "<status>completed</status>",
    `${inside}</task-notification>${after}`,
  ].join("\n")
}

function queuedNotification(
  text: string,
  overrides: Partial<Extract<ModEvent, { kind: "append" }>> = {},
) {
  return appendRow("delivery", [{ text, type: "text" }], {
    message: { content: [{ text, type: "text" }], name: "queued_command", type: "attachment" },
    uuid: "row-queued",
    ...overrides,
  })
}

function shownParts(live: Harness): unknown[] {
  return messages(live.replay()).map((message) => [message.id, message.role, ...message.parts])
}

test("a queued task notification shows its summary alone, under Claude Code's task notification", () => {
  const live = harness()
  live.feed(queuedNotification(notificationText("<summary>The job finished.</summary>\n")))
  expect(shownParts(live)).toEqual([
    [
      "e:row-queued",
      "user",
      { text: "Claude Code task notification:", type: "text" },
      { text: "The job finished.", type: "text" },
    ],
  ])
  expect(JSON.stringify(live.published)).not.toContain("task-output-path")
})

test("a task notification with no summary shows its source alone", () => {
  const live = harness()
  live.feed(queuedNotification(notificationText("")))
  expect(shownParts(live)).toEqual([
    ["e:row-queued", "user", { text: "Claude Code task notification:", type: "text" }],
  ])
  expect(JSON.stringify(live.published)).not.toContain("task-output-path")
})

test("words after a task notification's close tag never become its summary", () => {
  const live = harness()
  live.feed(
    queuedNotification(
      notificationText("", "\nLast output:\n<summary>Words the shell printed.</summary>"),
    ),
  )
  expect(shownParts(live)).toEqual([
    ["e:row-queued", "user", { text: "Claude Code task notification:", type: "text" }],
  ])
  expect(JSON.stringify(live.published)).not.toContain("Words the shell printed")
})

test("a named sender that quotes a whole task notification keeps its row and its words", () => {
  const live = harness()
  const text = `Here is what my shell said:\n${notificationText("<summary>Build passed.</summary>\n")}`
  live.feed(queuedNotification(text, { origin: { kind: "peer" }, uuid: "row-peer-quote" }))
  expect(shownParts(live)).toEqual([
    [
      "e:row-peer-quote",
      "user",
      { text: "Claude Code peer session:", type: "text" },
      { text, type: "text" },
    ],
  ])
})

test("a person's delivery that quotes a task notification stays the person's row", () => {
  const live = harness()
  const text = notificationText("<summary>I pasted this.</summary>\n")
  live.feed(queuedNotification(text, { origin: { kind: "composer" }, uuid: "row-person-quote" }))
  expect(shownParts(live)).toEqual([["u:row-person-quote", "user", { text, type: "text" }]])
})

test("a delivery a Dispatch message names keeps its words, task notification or not", () => {
  const live = harness({
    tagFor: (row) => (row === "row-tagged" ? "dispatch-message-1" : undefined),
  })
  const text = notificationText("<summary>Sent through Dispatch.</summary>\n")
  live.feed(queuedNotification(text, { uuid: "row-tagged" }))
  const [shown] = messages(live.replay())
  expect(shown === undefined ? "" : textOf(shown)).toContain("Sent through Dispatch.")
  expect(shown === undefined ? "" : textOf(shown)).toContain("<task-notification>")
})

test("an engine attachment goes out with its sender and without the mod's words", () => {
  const live = harness()
  const words = "Raw attachment words the transcript keeps private."
  live.feed(
    appendRow("delivery", [{ text: words, type: "text" }], {
      message: {
        content: [{ text: words, type: "text" }],
        name: "mcp_resource",
        type: "attachment",
      },
      origin: { kind: "engine" },
      uuid: "row-attachment",
    }),
  )
  expect(shownParts(live)).toEqual([
    ["e:row-attachment", "user", { text: "Claude Code:", type: "text" }],
  ])
  expect(JSON.stringify(live.published)).not.toContain(words)
})

test("a row with nothing to show records nothing, and the rows around it still publish", () => {
  const live = harness()
  live.feed(
    appendRow("prompt", [{ text: "is 391 prime?", type: "text" }], { uuid: "row-prompt" }),
    appendRow("notice", [], {
      message: { content: [], name: "turn_duration", type: "system" },
      origin: { kind: "engine" },
      uuid: "row-duration",
    }),
    appendRow("notice", [{ text: "", type: "text" }], {
      message: { content: [{ text: "", type: "text" }], type: "system" },
      origin: { kind: "engine" },
      uuid: "row-blank",
    }),
    appendRow("notice", [{ text: "the Stop hook was skipped", type: "text" }], {
      message: {
        content: [{ text: "the Stop hook was skipped", type: "text" }],
        name: "informational",
        type: "system",
      },
      origin: { kind: "engine" },
      uuid: "row-notice",
    }),
    appendRow("tool-result", [{ content: [], tool_use_id: "toolu_1", type: "tool_result" }], {
      origin: { kind: "tool", tool: "Bash" },
      uuid: "row-result",
    }),
  )

  const replayed = live.replay()
  expect(messages(replayed).map((message) => message.parts)).toEqual([
    [{ text: "is 391 prime?", type: "text" }],
    [
      { text: "Claude Code:", type: "text" },
      { text: "the Stop hook was skipped", type: "text" },
    ],
  ])
  expect(toolResults(replayed).map((result) => [result.toolCallId, result.output])).toEqual([
    ["toolu_1", ""],
  ])
})

function heldHeap(): number {
  for (let pass = 0; pass < 3; pass += 1) Bun.gc(true)
  return heapStats().heapSize
}

test("a tool result row keeps only what the view shows of its output, so rows that wait to publish stay small, and the view shows them as it shows whole outputs", () => {
  const RESULT_CHARS = 512 * 1024
  const output = (index: number) =>
    `${index} `.padEnd(RESULT_CHARS, String.fromCharCode(65 + (index % 26)))
  const held: [string, StreamInput, boolean, string | undefined][] = []
  const stream = createClaudeAgentStream({
    isPane: false,
    now: () => 1_000,
    record: (subject, message, streaming, dispatchId) => {
      held.push([subject, message as StreamInput, streaming, dispatchId])
      return undefined
    },
  })
  const before = heldHeap()
  for (let index = 0; index < 32; index += 1) {
    stream.record(
      SUBJECT,
      appendRow(
        "tool-result",
        [{ content: output(index), tool_use_id: `toolu_${index}`, type: "tool_result" }],
        { origin: { kind: "tool", tool: "Bash" }, uuid: `row-${index}` },
      ),
    )
  }
  const holding = heldHeap() - before
  expect(held).toHaveLength(32)
  expect(holding).toBeLessThan(4 * 1024 * 1024)
  for (const [, message] of held) {
    const content = "content" in message ? message.content : undefined
    expect(typeof content === "string" ? content.length : Number.NaN).toBeLessThanOrEqual(
      AGENT_STREAM_LIMITS.toolChars + AGENT_STREAM_TRUNCATION_SUFFIX.length,
    )
  }
  const drawn = (whole: boolean) => {
    const publisher = new AgentStreamPublisher({
      now: () => 1_000,
      publish: () => undefined,
      transcriptSources: () => ({ kind: "none" }),
    })
    publisher.noteViewer()
    for (const [index, [subject, message, streaming, dispatchId]] of held.entries()) {
      publisher.record(
        subject,
        whole ? { ...message, content: output(index) } : message,
        streaming,
        dispatchId,
      )
    }
    return toolResults(publisher.replay(SESSION))
  }
  const shown = drawn(false)
  expect(shown).toHaveLength(32)
  expect(shown).toEqual(drawn(true))
})

test("Claude tool messages show their words, and an engine delivery its source alone, before the response", () => {
  const live = harness()
  const toolContext = [
    { text: "Sample tool context", type: "text" },
    { input: { opaque: "fixture-private-data" }, type: "tool_reference" },
    { source: { data: "fixture-image-bytes" }, type: "image" },
  ]
  const engineContext = [{ text: "Sample runtime delivery", type: "text" }]
  live.feed(
    appendRow("tool-message", toolContext, {
      message: { content: toolContext, isMeta: true, type: "user" },
      origin: { kind: "tool", tool: "SampleTool" },
      uuid: "tool-message",
    }),
    appendRow("delivery", engineContext, {
      message: { content: engineContext, isMeta: true, type: "attachment" },
      origin: { kind: "engine" },
      uuid: "engine-delivery",
    }),
    step({ done: true, parts: [{ text: "I saw the contexts.", type: "text" }] }),
  )
  const kept = messages(live.replay())
  expect(kept.map((message) => message.id)).toEqual([
    "e:tool-message",
    "e:engine-delivery",
    "a:turn-1:0",
  ])
  expect(kept.map((message) => message.parts)).toEqual([
    [
      { text: "Claude Code tool SampleTool:", type: "text" },
      { text: "Sample tool context\n[image]", type: "text" },
    ],
    [{ text: "Claude Code:", type: "text" }],
    [{ text: "I saw the contexts.", type: "text" }],
  ])
  const wire = JSON.stringify(live.published)
  expect(wire).not.toContain("fixture-private-data")
  expect(wire).not.toContain("fixture-image-bytes")
  expect(
    live.published.filter((frame) => frame.kind === "message").map((frame) => frame.message),
  ).toEqual(kept)
})

// If this test fails because it is brittle, delete it.
test("a thinking block with no text publishes one fixed sentence, once per step", () => {
  const live = harness()
  live.feed(
    step({
      done: true,
      parts: [
        { text: "", type: "reasoning" },
        { text: "", type: "reasoning" },
        { text: "done", type: "text" },
      ],
    }),
  )

  const kept = messages(live.replay())
  expect(reasoningOf(kept[0] as AgentStreamMessage)).toEqual([CLAUDE_THINKING_HIDDEN])
  expect(CLAUDE_THINKING_HIDDEN).toContain("showThinkingSummaries")
  expect(CLAUDE_THINKING_HIDDEN.split(". ")).toHaveLength(1)
  expect(CLAUDE_THINKING_HIDDEN.endsWith(".")).toBe(true)
})

test("a thinking block with text publishes the text", () => {
  const live = harness()
  live.feed(step({ done: true, parts: [{ text: "I will check 17 × 23.", type: "reasoning" }] }))

  expect(reasoningOf(messages(live.replay())[0] as AgentStreamMessage)).toEqual([
    "I will check 17 × 23.",
  ])
})

test("a real 2.1.310 turn replays as the prompt, three steps and two tool results", async () => {
  const recorded = await fixture("claude-2.1.310-turn")
  const annotations: ClaudeRowIdentity[] = []
  const live = harness({ noteRow: (row) => void annotations.push(row) })
  for (const event of recorded.events) {
    live.feed(event)
    live.tick(1)
  }
  const replay = live.replay()
  const kept = messages(replay)

  expect(kept.map((message) => message.role)).toEqual([
    "user",
    "assistant",
    "assistant",
    "assistant",
  ])
  const steps = annotations.flatMap(({ stepId }) => (stepId === undefined ? [] : [stepId]))
  const [, first, second, third] = kept
  if (first === undefined || second === undefined || third === undefined) {
    throw new Error("Expected three assistant steps")
  }
  expect(steps.map((id) => `a:${id}`)).toEqual([first.id, first.id, second.id, third.id, third.id])
  expect(textOf(kept[0] as AgentStreamMessage)).toContain("is 391 prime?")
  expect(textOf(kept[3] as AgentStreamMessage)).toBe(
    "No, 391 is not prime, because it equals 17 × 23.",
  )
  expect(reasoningOf(kept[1] as AgentStreamMessage)).toEqual([CLAUDE_THINKING_HIDDEN])
  expect(reasoningOf(kept[3] as AgentStreamMessage)).toEqual([CLAUDE_THINKING_HIDDEN])

  const calls = kept.flatMap((message) =>
    message.parts.flatMap((part) => (part.type === "tool-call" ? [part] : [])),
  )
  const results = toolResults(replay)
  expect(calls.map((call) => call.toolName)).toEqual(["Read", "Read"])
  expect(results.map((result) => result.toolCallId)).toEqual(calls.map((call) => call.toolCallId))
  expect(results[0]?.isError).toBe(false)
  expect(results[0]?.output).toContain("hello from present.txt")
  expect(results[1]?.isError).toBe(true)
  expect(results[1]?.output).toContain("File does not exist.")
  expect(results.map((result) => result.toolName)).toEqual(["Read", "Read"])
  expect(calls[0]?.argsText).toContain('"file_path"')
})

test("a real 2.1.310 turn with thinking summaries replays the summaries themselves", async () => {
  const recorded = await fixture("claude-2.1.310-thinking-summaries")
  const live = harness()
  for (const event of recorded.events) {
    live.feed(event)
    live.tick(1)
  }

  const thought = messages(live.replay()).flatMap(reasoningOf)
  expect(thought.length).toBeGreaterThan(0)
  expect(thought).not.toContain(CLAUDE_THINKING_HIDDEN)
  expect(thought[0]).toContain("present.txt")
})

test("a partly streamed tool call shows the arguments as they arrived", () => {
  const live = harness()
  live.feed(
    step({
      parts: [{ args: '{"file_', id: "toolu_1", name: "Read", type: "tool-call" }],
    }),
  )

  const parts = messages(live.replay())[0]?.parts ?? []
  expect(parts[0]?.type).toBe("tool-call")
  expect(parts[0]?.type === "tool-call" ? parts[0].argsText : "").toContain("file_")
})

// If this test fails because it is brittle, delete it.
test("the settings frame reports the models a pick can send and the level the step named", async () => {
  const recorded = await fixture("claude-2.1.310-turn")
  const live = harness()
  const rows = recorded.answers["config.list"]

  expect(live.stream.settings(undefined, undefined)).toEqual({ reported: false })

  const before = live.stream.settings("claude-opus-5-5", rows)
  expect(before.reported).toBe(true)
  if (!before.reported) throw new Error("the settings were not reported")
  expect(before.model).toBe("anthropic/claude-opus-5-5")
  expect(before.models).toEqual([
    "anthropic/default",
    "anthropic/sonnet",
    "anthropic/opus",
    "anthropic/haiku",
    "anthropic/fable",
    "anthropic/best",
    "anthropic/sonnet[1m]",
    "anthropic/opus[1m]",
    "anthropic/fable[1m]",
    "anthropic/opusplan",
  ])
  expect(before.thinking).toEqual({ level: null, levels: CLAUDE_EFFORT_LEVELS })

  for (const event of recorded.events) live.feed(event)
  const after = live.stream.settings("claude-opus-5-5", rows)
  if (!after.reported) throw new Error("the settings were not reported")
  expect(after.thinking).toEqual({ level: "max", levels: CLAUDE_EFFORT_LEVELS })
})

// If this test fails because it is brittle, delete it.
test("a thinking pick is the level the header shows at once, until a step reports it back", async () => {
  const recorded = await fixture("claude-2.1.310-turn")
  const live = harness()
  const rows = recorded.answers["config.list"]

  const before = live.stream.settings("claude-opus-5-5", rows)
  if (!before.reported) throw new Error("the settings were not reported")
  expect(before.thinking).toEqual({ level: null, levels: CLAUDE_EFFORT_LEVELS })

  for (const event of recorded.events) live.feed(event)
  const ran = live.stream.settings("claude-opus-5-5", rows)
  if (!ran.reported) throw new Error("the settings were not reported")
  expect(ran.thinking).toEqual({ level: "max", levels: CLAUDE_EFFORT_LEVELS })

  live.stream.pickedEffort("low")
  const picked = live.stream.settings("claude-opus-5-5", rows)
  if (!picked.reported) throw new Error("the settings were not reported")
  expect(picked.thinking).toEqual({ level: "low", levels: CLAUDE_EFFORT_LEVELS })

  live.feed(
    step({
      done: true,
      effort: "low",
      index: 0,
      model: "claude-opus-5-5",
      parts: [{ text: "ready", type: "text" }],
      turnId: "turn-2",
    }),
  )
  const reported = live.stream.settings("claude-opus-5-5", rows)
  if (!reported.reported) throw new Error("the settings were not reported")
  expect(reported.thinking).toEqual({ level: "low", levels: CLAUDE_EFFORT_LEVELS })
})

// If this test fails because it is brittle, delete it.
test("a model pick keeps the effort the mod puts on every later request in the header", async () => {
  const recorded = await fixture("claude-2.1.310-turn")
  const live = harness()
  const rows = recorded.answers["config.list"]

  for (const event of recorded.events) live.feed(event)
  live.stream.pickedEffort("low")
  live.feed(
    step({
      done: true,
      effort: "low",
      index: 0,
      model: "claude-opus-5-5",
      parts: [{ text: "ready", type: "text" }],
      turnId: "turn-2",
    }),
  )

  const switched = live.stream.settings("claude-sonnet-4-5", rows)
  if (!switched.reported) throw new Error("the settings were not reported")
  expect(switched.thinking).toEqual({ level: "low", levels: CLAUDE_EFFORT_LEVELS })
})

test("a model that reports no effort has no thinking to adjust", async () => {
  const recorded = await fixture("claude-2.1.310-no-effort")
  const live = harness()
  for (const event of recorded.events) live.feed(event)

  const settings = live.stream.settings(
    recorded.answers["session.model"],
    recorded.answers["config.list"],
  )
  if (!settings.reported) throw new Error("the settings were not reported")
  expect(settings.model).toBe("anthropic/claude-sonnet-4-5")
  expect(settings.thinking).toBeNull()
})

test("a step of a model that reports no effort ends a thinking pick", async () => {
  const recorded = await fixture("claude-2.1.310-no-effort")
  const live = harness()
  const rows = recorded.answers["config.list"]
  const model = recorded.answers["session.model"]

  live.stream.pickedEffort("low")
  const picked = live.stream.settings(model, rows)
  if (!picked.reported) throw new Error("the settings were not reported")
  expect(picked.thinking).toEqual({ level: "low", levels: CLAUDE_EFFORT_LEVELS })

  for (const event of recorded.events) live.feed(event)
  const reported = live.stream.settings(model, rows)
  if (!reported.reported) throw new Error("the settings were not reported")
  expect(reported.thinking).toBeNull()
})

// If this test fails because it is brittle, delete it.
test("a step of another model answers nothing about the one the session runs now", async () => {
  const recorded = await fixture("claude-2.1.310-no-effort")
  const live = harness()
  for (const event of recorded.events) live.feed(event)

  const settings = live.stream.settings("claude-opus-5-5", recorded.answers["config.list"])
  if (!settings.reported) throw new Error("the settings were not reported")
  expect(settings.thinking).toEqual({ level: null, levels: CLAUDE_EFFORT_LEVELS })
})

// If this test fails because it is brittle, delete it.
test("the commands frame maps each source, drops an untypable name and marks nothing terminal", async () => {
  const recorded = await fixture("claude-2.1.310-no-effort")
  const listed = claudeAgentStreamCommands([
    ...recorded.answers["command.list"],
    { description: "a name nobody can type", name: "two words", source: "user" },
    { description: "an MCP prompt", name: "server:prompt", source: "mcp" },
    { description: "a leading slash", name: "/slashed", source: "user" },
  ])

  expect(listed.some((command) => command.name === "two words")).toBe(false)
  expect(listed.some((command) => command.terminalOnly === true)).toBe(false)
  expect(listed.find((command) => command.name === "slashed")?.source).toBe("prompt")
  expect(listed.find((command) => command.name === "server:prompt")?.source).toBe("prompt")
  expect(listed.find((command) => command.name === "compact")?.source).toBe("builtin")
  expect(listed.find((command) => command.name === "claude-envoy:dispatch")?.source).toBe(
    "extension",
  )
  expect(listed).toHaveLength(recorded.answers["command.list"].length + 2)
})

test("a reset forgets the conversation and the level the session was running at", () => {
  const live = harness()
  live.feed(step({ done: true, effort: "high", parts: [{ text: "before", type: "text" }] }))
  const rows: readonly ModConfigRow[] = [
    {
      isLocked: false,
      key: "model",
      kind: "choice",
      label: "Model",
      options: ["sonnet", "opus"],
      provider: { plugin: "engine", tier: "core" },
      value: "Default (recommended)",
    },
  ]
  const before = live.stream.settings("claude-sonnet-5", rows)
  if (!before.reported) throw new Error("the settings were not reported")
  expect(before.thinking).toEqual({ level: "high", levels: CLAUDE_EFFORT_LEVELS })

  live.publisher.reset()
  live.stream.reset()
  live.publisher.noteViewer()
  expect(messages(live.replay())).toEqual([])
  const after = live.stream.settings("claude-sonnet-5", rows)
  if (!after.reported) throw new Error("the settings were not reported")
  expect(after.thinking).toEqual({ level: null, levels: CLAUDE_EFFORT_LEVELS })
})

test("a runtime notice in a pane's rows says it is a notice, live and in a replay, while words a peer, a channel or an unrecorded sender wrote carry no kind", () => {
  const live = harness({ isPane: true })
  const append = (
    uuid: string,
    door: Extract<ModEvent, { kind: "append" }>["door"],
    origin: ModAppendOrigin,
    words: string,
    type: "attachment" | "user" = "user",
  ): ModEvent => ({
    at: 1_000,
    door,
    kind: "append",
    message: { content: [{ text: words, type: "text" }], role: "user", type },
    origin,
    uuid,
  })
  live.feed(
    append("hook", "notice", { event: "SessionStart", kind: "hook" }, "Hook words."),
    append("plugin", "note", { kind: "plugin", name: "helper" }, "Plugin words."),
    append("engine", "note", { kind: "engine" }, "Engine words.", "attachment"),
    append(
      "task",
      "delivery",
      { kind: "unclassified" },
      "<task-notification>\n<task-id>t1</task-id>\n<status>completed</status>\n<summary>Done.</summary>\n</task-notification>",
    ),
    append("peer", "delivery", { kind: "peer" }, "Peer words."),
    append("channel", "delivery", { kind: "channel", server: "chat" }, "Channel words."),
    append("unknown", "notice", { kind: "unclassified" }, "Unknown words."),
  )
  const expected = [
    ["e:hook", "notice"],
    ["e:plugin", "notice"],
    ["e:engine", "notice"],
    ["e:task", "notice"],
    ["e:peer", null],
    ["e:channel", null],
    ["e:unknown", null],
  ]
  const kinds = (frames: readonly AgentStreamFrame[]) =>
    frames.flatMap((frame) =>
      frame.kind === "message" ? [[frame.message.id, frame.message.eventKind ?? null]] : [],
    )
  expect(kinds(live.published)).toEqual(expected)
  expect(kinds(live.replay().frames)).toEqual(expected)
})

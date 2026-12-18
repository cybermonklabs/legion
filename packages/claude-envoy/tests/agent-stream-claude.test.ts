/**
 * What a viewer of the Agents page sees of a Claude Code session: the mapper from the mod's
 * events onto the shared publisher (`../src/agent-stream-claude`), driven here by the events a
 * real Claude Code 2.1.310 session sent (`./fixtures`, recorded by the link's own harness) and by
 * the few shapes a recording cannot reach.
 *
 * Every assertion is over the replay a viewer would be answered with, never over which function
 * called which.
 */

import { expect, jest, test } from "bun:test"
import { join } from "node:path"
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamFrame,
  type AgentStreamMessage,
  type AgentStreamReplay,
  type AgentStreamToolResult,
  agentStreamFramesSubject,
  capAgentStreamText,
} from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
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
  writtenCardText,
} from "../src/agent-stream-claude"
import type { PaneRowSender } from "../src/legion-inbox"
import { modSession } from "../src/mod-session"
import {
  PANE_SENDER_LEGION,
  PANE_SENDER_NOT_RECORDED,
  taskNotificationText,
} from "./agent-stream-harness"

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
  readonly paneSender?: (row: string) => PaneRowSender
}

/** A publisher a viewer is already watching, with a clock the test moves itself: a real one would
 *  make a step's allocated timestamp unpredictable, and the slot is the timestamp. */
function harness(options: HarnessOptions = {}): Harness {
  let clock = 1_000
  const now = (): number => clock
  const published: AgentStreamFrame[] = []
  const publisher = new AgentStreamPublisher({
    now,
    publish: (_subject, payload) => published.push(JSON.parse(payload) as AgentStreamFrame),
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
    ...(options.paneSender === undefined ? {} : { paneSender: options.paneSender }),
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

/** The echo row Claude Code writes of a slash command, as 2.1.310 records it: one text block
 *  naming the command, the message it carries and its arguments, newline-separated, with every
 *  tag after the first indented (the transcripts `COMMAND_OUTPUT_TAGS` names in
 *  `../src/claude-rows`).
 *
 *  `origin` says nothing about who ran it, and the default is what a terminal writes: measured
 *  on live Claude Code 2.1.310 (INFRA-1026), a `/config` a person typed and the `/usage` echo
 *  of a run this session made both carried `{"kind":"engine"}`, a run's echo in a Legion pane
 *  carried `{"kind":"plugin"}`, and the pane's own seeded command carried
 *  `{"kind":"unclassified"}`. The row Claude Code writes carries `type: "system"` and
 *  `name: "local_command"` with it. */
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

/** The output row Claude Code writes behind a command's echo: one text block wrapped in
 *  `<local-command-stdout>`, `type: "system"`, `name: "local_command"`, measured on live
 *  Claude Code 2.1.310 beside the echo above (INFRA-1026). */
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
  // Three frames on the wire, all of them the same message: the viewer replaces it in place.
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

// The bridge's report names the task as its own prompt, and the router's record names the Send
// of the very same words (`./pane-rows.test.ts` drives both records end to end).
test("a Legion pane shows a bridge task and a verified Send with the same words, live and on replay", () => {
  const live = harness({
    isPane: true,
    paneSender: (row) => (row === "task-native" ? { kind: "bridge" } : { kind: "unrecorded" }),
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
      { text: `${PANE_SENDER_LEGION}:`, type: "text" },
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
    // The session claims the row of the prompt it submitted at the row that turn never read
    // (`../src/mod-session`, `runsUnreadPrompt`), which is how this view knows the row from a
    // person's own prompt.
    runsUnreadPrompt: (row) => row === "row-nudge",
    tagFor: (row) => (row === "row-sent" ? "msg-7" : undefined),
  })
  // What Claude Code puts in front of the text a plugin submitted without `asUser`, measured on
  // 2.1.310. Such a prompt quotes rows of the conversation this view has already drawn, so
  // nothing is drawn for the prompt itself (`unreadRowPrompt`, `../hooks/mod-protocol`).
  const framed = (text: string): string => `The claude-envoy plugin sent a message:\n${text}`
  const nudge = unreadRowPrompt([{ kind: "person", messageId: "msg-7", text: "ship it" }])
  live.feed(
    // Measured on 2.1.310: a submit with `asUser` carries it on the row's origin, and the
    // plugin's own prompt is framed as the plugin speaking.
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
  // Tagged with the Dispatch message it is, so the page shows it once rather than beside the
  // copy Dispatch stored.
  expect(kept[0]?.dispatchMessageId).toBe("msg-7")
  expect(annotations).toMatchObject([
    { uuid: "row-sent", visible: true },
    { uuid: "row-nudge", visible: false },
    { uuid: "row-as-user", visible: true },
  ])
})

// An Envoy card reaches the conversation in one of two shapes, and the view draws each of them
// once.
//
// During a turn it is the row `$.session.append` writes: by the `note` door, `isMeta: true`,
// which the engine sets on a row a plugin appends (`SessionAppendArgs`,
// `../hooks/claude-mod.d.ts`), reported by the mod itself because Claude Code does not re-enter
// a mod's own `session.append` hook for it (`../hooks/mod.ts`), under the mod's plugin origin.
// (`/legion/scratch/tmp/t-term-uz/config/projects/-legion-scratch-tmp-t-term-uz-cwd/9bdfebc9-06e5-496a-ad93-06105d0af932.jsonl:167`,
// the HAZEL card delivered while a turn ran). That row is all such a card ever becomes - no
// prompt of its own carries it - so a view that drew nothing of an `isMeta` row showed the
// model answering a message the viewer never saw (INFRA-1026 review). The session says which
// `isMeta` row is its own by the uuid its append answered with (`appendedRow`).
//
// While the session is idle it is the prompt itself, submitted without `asUser` and stored
// nowhere else (`../src/mod-session`, `show`), which reaches the view as a `prompt`-door row
// under Claude Code's own framing. Drawn, because it is the card; the prompt at rows a turn
// never read is the one such prompt that is not, and the session claims that row by its uuid
// too (`runsUnreadPrompt`, the test above).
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
    // The prompt at a row a turn never read quotes rows this view has already drawn, so it
    // draws nothing, though it comes by the same door under the same origin.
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

/** The card the mod wrote as row `uuid` for the Dispatch message `card` delivers, stamped with
 *  that message (`ModEvent`'s `dispatchMessageId`), as Claude Code frames a prompt the plugin
 *  submitted. */
function stampedCard(uuid: string, card: string, dispatchMessageId = "dispatch-sent"): ModEvent {
  return appendRow(
    "prompt",
    [{ text: `The claude-envoy plugin sent a message:\n${card}`, type: "text" }],
    { dispatchMessageId, origin: { kind: "plugin", name: "claude-envoy" }, uuid, wrote: "message" },
  )
}

/** A Dispatch message card as `renderInbound` writes it, by `actor`, on `issue` where it has one,
 *  holding `body`; `cut` says the event carried only that first part of it. */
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

// The card the mod wrote as a row and stamped with the Dispatch message it delivers is that
// message's tagged frame, whoever wrote it: the heading naming who wrote it, then the body, each a
// part of its own, and the sender beside the tag, as Oh My Pi and Codex publish it.
test.each([
  ["a person's", { id: "alice", kind: "user" }, null, "alice"],
  [
    "another session's",
    { id: "architect-session", kind: "session", origin: { session_title: "Architect" } },
    "CORE-1",
    "Architect · CORE-1",
  ],
  ["an issue's", { id: "legion", kind: "system" }, "CORE-1", "legion · CORE-1"],
] as const)("a stamped card of %s message is its tagged card frame", (_, actor, issue, sender) => {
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
})

// A card whose body the session could not read whole still delivers the message: its body part is
// the part the event carried, and the note that says so travels as a part of its own.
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

// The row hands the publisher the delivered message whole, never laid out as text blocks for the
// publisher to read back by position (`HostMessage.delivered` in `@legion/pi-shared/agent-stream`).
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

// A row an earlier live view drew as an event keeps that sender when the transcript is read: its
// delivered message's words become the event's words.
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

/** The stand-in Dispatch's outbox publishes for a message the bus refused whole, as
 *  `renderInbound` writes its card: the message's id and author, and no body. */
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

// A card that names its Dispatch message but holds none of its body has nothing the page can
// check against its stored copy, so it is the card it is, under the sender its heading names, as
// Oh My Pi and Codex draw it: never a tagged user row, which the page draws as the viewer's own.
// A read of the transcript draws it from the sender the live view recorded.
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

    // After a restart the session's claim of the row is gone; the router's record of the message
    // and the row's identity are what a read of the transcript has.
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
)

// The card the mod wrote as a row and stamped with the Dispatch message it delivers is read twice:
// for the card the row's one text block holds (`writtenCardText`), and for what that card says
// (`agentStreamCard`, which every host shares). Both read a row of a million characters within a
// second, and the row is the message's tagged card frame.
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

// A card's text is whatever Envoy delivered, and a card can carry the words the prompt at
// unread rows is built from: a review of this plugin's code, or a message quoting one, holds
// them (`../hooks/mod-protocol`, `unreadRowPrompt`). The rule before this one read those words off
// the row, so such a card reached the model and was drawn for nobody, and the prompt's wording
// was a contract with this mapper that no test of the wording could keep (INFRA-1026 review,
// round ten). The session says which prompt row is its own prompt at unread rows by the uuid
// Claude Code wrote the row under, and claims no other.
test("a card carrying the unread prompt's own words is drawn for the person", async () => {
  // The mod answers with the prompt the idle session took, which is what the card's frame
  // rests on (`../hooks/mod-protocol`, `ModCallResults["session.message"]`).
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
    // The stamp the mod puts on the row it wrote for one message, which is not the stamp it
    // puts on the prompt at unread rows (`../hooks/mod-protocol`, `ModEvent`'s `wrote`).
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
  const text = `The plugin wrote:\n${"a line of context\n".repeat(5_000)}the final words.`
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
  // Only a live send carries `publishedAt`.
  expect(live.replay().frames).toEqual(
    live.published.map((frame) => {
      if (frame.kind !== "message" && frame.kind !== "tool-result") return frame
      const { publishedAt: _publishedAt, ...rest } = frame
      return rest
    }),
  )
})

// The order of the live stack, which the test above cannot show: the row's event and the result
// of the call that wrote the row cross — the mod holds an event behind a post already in flight
// while a result goes out on a fetch of its own (`../hooks/mod.ts`, `flush`) — so the server can
// read the row while that call is still unanswered, and a claim made from its answer is not
// there yet. Driven live on real Claude
// Code 2.1.310 against this stack, a card delivered into a running turn reached the model and
// was drawn nowhere in the view at all (INFRA-1026 k2, session
// 1cdb849c-cfa4-458f-91a9-6f2c09653222). The session claims the row as it handles the row's
// own event, and the server hands it every event before the view records it
// (`../src/envoy-channel-server`), so the claim is in place when the mapper asks.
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

  // A turn is running, so the card is a row of the conversation rather than a prompt.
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

// One command a person ran writes three rows by the `command` door: the caveat saying the
// command's output went to the person rather than to the model, the echo of what was typed, and
// the output itself (measured on 2.1.310 with this plugin's own mod running `/usage`). Recorded
// as they stand, the caveat and the output draw a person the raw tags inside the agent's
// conversation. The output is words Claude Code wrote itself, which the model reads: they show
// under Claude Code without their tags, and the caveat shows nowhere.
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
    // The output row's own type is `user` in some runs and `system` in others, so the tag its
    // text starts with is the only thing that says it is the command's output.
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

// A slash command's output is words Claude Code writes itself and the model reads, by stdout or
// stderr, under no origin of its own (`unclassified`): `/model haiku` writes `Set model to …`
// this way. It shows under Claude Code, without its tags.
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
)

/** A row of a `!` command as the mod relays it: door `command`, a `user` row whose one text block
 *  is what Claude Code wrote (`processBashCommand`, measured in the 2.1.310 bundle). Claude Code
 *  writes both rows of a `!` command with no origin of their own, which the `command` door relays
 *  as `unclassified`, and calls no `prompt.submit` for either (measured on 2.1.311). */
function bashRow(text: string, uuid: string): ModEvent {
  return appendRow("command", [{ text, type: "text" }], { origin: { kind: "unclassified" }, uuid })
}

// A `!` command a person runs in bash mode writes their line and then Claude Code's own row of
// what it printed. Words a person typed that hold the same tags by another door stay their own
// message as they wrote it.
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

// Claude Code files a prompt whose text starts with one of its command tags by the `command`
// door, so a person's words of the whole shape of one of its own rows reach the view by the door
// and, for an SDK client's prompt, the origin of that row. What tells them apart is who caused the
// row: the composer's origin, or the `prompt.submit` the mod saw for it (`submitted`), which no
// row of Claude Code's own has. Those words are the sender's, every one of them; the same words
// Claude Code wrote itself show as its row.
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
)

// In a Legion pane the bridge hands Claude Code its tasks as SDK prompts, and reports each one as
// its own; one that starts with a command tag comes by the `command` door, and is still Legion's,
// with every word. A submitted prompt of the same shape that no report names takes the stated
// unknown, never Legion and never Claude Code's own output.
test("a pane's submitted prompt of a `!` command's output's shape shows under Legion with all of its words where the bridge reports it", () => {
  const pane = harness({
    isPane: true,
    paneSender: (row) => (row === "row-bridge" ? { kind: "bridge" } : { kind: "unrecorded" }),
  })
  const words = "<bash-stdout>PROBE-BASH-OUT</bash-stdout><bash-stderr></bash-stderr>"
  pane.feed(
    appendRow("command", [{ text: words, type: "text" }], { submitted: true, uuid: "row-bridge" }),
    appendRow("command", [{ text: words, type: "text" }], {
      submitted: true,
      uuid: "row-stranger",
    }),
    bashRow(words, "row-bash-output"),
  )

  expect(messages(pane.replay()).map((message) => [message.id, message.parts])).toEqual([
    [
      "e:row-bridge",
      [
        { text: `${PANE_SENDER_LEGION}:`, type: "text" },
        { text: words, type: "text" },
      ],
    ],
    [
      "e:row-stranger",
      [
        { text: `${PANE_SENDER_NOT_RECORDED}:`, type: "text" },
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

// Each other row Claude Code writes of what a `!` command printed, measured in the 2.1.310
// bundle: stderr alone where the command failed or was not run, and an exit code after stdout
// and stderr where the command came from outside the terminal. Measured in the 2.1.311 bundle,
// `&`, `<` and `>` in each value are written as entities, which Claude Code's own view turns
// back once; an output too long for the row is saved to a file, and stdout is the path and
// a preview as printed, in `<persisted-output>`, which that view shows without those tags; and a
// command sent as pasted text has each value that holds words in `<pasted_content id="…">`, which
// that view takes off first.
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
)

// Claude Code's own view reads a value that starts with a pasted block for each whole block in
// it, and leaves the rest as written (`withoutPastedContent`): an open tag whose id is not four
// lowercase hex digits, or that no line break follows, is read on past; a block with no close
// tag ends the reading; and each whole block stands as its words, with up to two line breaks
// on either side of it taken off, so blocks and the words between them join.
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
)

// A `!` command can print far more than a row of the page holds, and the row Claude Code writes
// of it is as long. It is still that command's output, shown under Claude Code up to the page's
// limit, and never drawn as a message of the person's; and the reader runs in the session's Envoy
// server, live and again at each replay, so it reads the row in time that grows with its length.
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

// The pasted blocks of a `!` command's output are read in one pass, each search starting where
// the last one ended, so an output of many blocks is read in time that grows with its length.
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

// The reader of a `!` command's output runs in the session's Envoy server, live and again at each
// replay, over every row of the `command` door that no person or client submitted, so its time
// grows with the row's length and no faster. A row that starts with `<bash-stdout>` and holds its
// close tag, each followed by `<bash-stderr>`, many times over is no output of Claude Code's.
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

// The escape-code strip runs over every word of a command's output, so its time grows with the
// output's length and no faster: an output that opens many 8-bit device control strings (U+0090)
// and ends none is read as fast as one that opens one.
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

// Claude Code files any user row whose last text starts with one of its command tags by the
// `command` door, under the row's own origin: `composer` for words a person typed, a plugin's
// `asUser` for a Dispatch Send. Only a row whose whole text is the shape Claude Code writes is
// its row - all but the echo of a slash command, whose tags are read wherever they are in its
// text (`claudeEchoedCommandLine`) - and a tag whose value holds that tag's own open or close tag
// is a person's words between two tags they quoted.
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
      // A row that no person or client submitted is read as Claude Code's only where its whole
      // text is one of Claude Code's own shapes, and this one is not.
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
)

// A Send's row is tagged with the Dispatch message it is (`tagFor`), so whatever its words look
// like, a person sent it: even text that is all the shape of Claude Code's own output row.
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

/** Any control byte a terminal acts on rather than prints, but a newline and a tab. */
// biome-ignore lint/suspicious/noControlCharactersInRegex: control bytes are what it looks for.
const CONTROL_BYTE = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/

/** Every string `value` holds, at any depth. */
function stringsIn(value: unknown): string[] {
  if (typeof value === "string") return [value]
  return typeof value === "object" && value !== null ? Object.values(value).flatMap(stringsIn) : []
}

// What a terminal command printed carries the terminal's escape codes: colours, its title, links
// in OSC 8, a character set, a saved cursor, a device's reply, each in its 7-bit or 8-bit form
// (a terminal's `/context` row holds its drawing of the table, `../src/mod-session`,
// `resultOutput`). A reader of the page is shown the words without them, and without any
// control byte a terminal acts on rather than prints.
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
)

// Claude Code writes a `!` command's line after whatever the person put before it in the
// prompt, such as a pasted picture (`processBashCommand`'s `precedingInputBlocks`, measured in
// the 2.1.310 bundle), by the command door under origin `unclassified`, as it writes every
// `!` line (measured on 2.1.311). The person's row keeps the picture, as every other row of
// theirs does.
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

// A person's `/` message from Dispatch runs as `$.command.run`, and the row Claude Code writes
// of it echoes the command it ran rather than the one they sent: `/cost` ran as `/usage`, and
// `/model anthropic/haiku` as `/model haiku`, both measured live on 2.1.310 (INFRA-1026).
// Drawn, that row is a second message the person never wrote, beside Dispatch's stored copy of
// the one they did send, which is what the Agents page shows next to this stream. The rows of a
// run arrive after the call that asked for it has answered
// (`/legion/scratch/tmp/infra-1026-spike/logs/mod2.jsonl:35-42`: the result at t=…345207, the
// echo at …345297), so the run claims the first echo row inside a second of its own answer,
// rather than one by the command it names.
test("the echo of a command this session ran shows nothing, and one typed at the terminal shows", async () => {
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
  feed(commandEcho("config", "", "row-config"))

  expect(messages(live.replay()).map((message) => [message.role, textOf(message)])).toEqual([
    ["user", "/config"],
  ])
})

// The rule before this one told a person's own terminal command from the echo of a run this
// session asked for by `origin.kind`, taking `unclassified` for the person's. Driven on a real
// Claude Code 2.1.310 terminal session, that value never appears: a `/config` the person typed
// while a Dispatch `/cost` was outstanding carried `{"kind":"engine"}`, the same as the `/usage`
// echo of the run itself, and so did a `/config` typed at an idle terminal and a plugin-run
// `/context` echo (read at the mod event, the one place the value exists, with one logging line
// added to a copy of the built plugin; the view's consequences reproduced on the untouched
// build). So that rule hid the person's command and drew the run's echo in its place, which is
// the defect it set out to remove, and the person's `/cost` reply carried the other command's
// output. Whatever tells the two apart, the person's own command must reach the view
// (INFRA-1026).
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

  // Both rows carry the origin a 2.1.310 terminal really writes.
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
        const token = await requested.promise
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
          await resultRead.promise
          feed({ kind: "command-complete", token })
          output()
        }
        expect(await printed).toBe("Total cost:            $0.0993")
        feed(commandEcho("config", "", "row-terminal-after"))

        expect(session.runsCommandRow("row-recovered-usage")).toBe(true)
        // The run's output is Claude Code's own row, which the model reads, so it shows under
        // Claude Code although the run's echo does not.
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
)

// A run whose `$.command.run` has not been answered has written no row of its own yet, so a row
// that arrives while it waits belongs to whoever typed it. Measured on live Claude Code 2.1.310
// (INFRA-1026): a Dispatch `/cost` asked at 08:09:56.390 opened a dialog at the terminal and
// had written no row 36 seconds later, when the person typed `/config` there - and the rule
// before this one handed that run the person's echo and output rows, so their command vanished
// from the view.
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

// A `/rename` typed at a terminal leaves three rows, measured on live Claude Code 2.1.310
// (INFRA-1026) at 08:29:23: the echo by the `command` door (`{"kind":"engine"}`,
// `type: "system"`, `name: "local_command"`) at .018, its `<local-command-stdout>` row at .048,
// and at .070 a row by the `note` door - `{"kind":"engine"}`, `type: "user"`, `isMeta: true` -
// whose whole text is the `<system-reminder>` naming the session. Drawn, that reminder is
// model-facing XML under the person's name: the live view showed it as a message of theirs
// beside the command they typed.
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

// A Legion pane is named before anything else happens in it: the daemon's bridge types
// `/rename <title>` into the session's input
// (`packages/daemon/internal/claudebridge/bridge.go`, lines 210-213), and Claude Code runs it
// as the command it is. Measured on live 2.1.310 in a pane (INFRA-1026): the caveat row
// (`{"kind":"unclassified"}`, `isMeta: true`), the echo (`{"kind":"unclassified"}`) and the
// `<local-command-stdout>` row (`{"kind":"engine"}`), and no prompt row at all. The pane being
// named is no message of a person's: neither its caveat nor its echo is drawn, and its output,
// which Claude Code wrote itself and the model reads, shows under Claude Code.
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

// A person's Send that carries a picture goes into a pane as its text and an image block; the
// pane's record of the Send's line names its row, which keeps its ordinary parts. The same row
// that no record names takes the stated unknown, with its words and a placeholder for the picture.
test("an unclassified pane prompt with a direct inbox picture keeps its ordinary parts where a Send's record names it", () => {
  const live = harness({
    isPane: true,
    paneSender: (row) =>
      row === "row-inbox-picture"
        ? { dispatchMessageId: "dispatch-picture", kind: "send" }
        : { kind: "unrecorded" },
  })
  const content = [
    { text: "Look at this", type: "text" },
    { source: { data: "bm90IGEgcGljdHVyZQ==", type: "base64" }, type: "image" },
  ]
  live.feed(
    appendRow("prompt", content, { at: 1_001, uuid: "row-inbox-picture" }),
    appendRow("prompt", content, { at: 1_002, uuid: "row-unrecorded-picture" }),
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
    expect.objectContaining({
      id: "e:row-unrecorded-picture",
      parts: [
        { text: `${PANE_SENDER_NOT_RECORDED}:`, type: "text" },
        { text: "Look at this\n[image]", type: "text" },
      ],
    }),
  ])
})

// A person's message that carries a picture reaches the session as the person's own text and the
// picture beside it. The page hides Dispatch's stored copy of that message only where the row the
// session streamed says what the person wrote, so the person's text has to stay a part of its
// own, as it does by every other door: flattened with the picture into one
// "Look at this\n[image]" part it matches no stored message, and the message shows twice
// (INFRA-1026).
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

// The pinned 2.1.311 binary's `T5` (byte 248159044) writes one note per picture a person sent,
// and `hs` (byte 257666393) writes all of a prompt's notes as one user row, a text block each,
// with `isMeta`; `uvr` (byte 260368404) forwards that flag but not `turnCompanion` to the live
// hook. `Ie` (byte 253267248) gives the row no `promptId`, `promptSource` or `origin`, so `H`
// (byte 272852530) files it by the `note` door and `I` (byte 272851714) under the engine's origin.
const PATH_NOTE = "[Image: source: /work/picture.png]"
const SIZED_PATH_NOTE =
  "[Image: source: /work/second.png, original 3000x2000, displayed at 1500x1000. Multiply coordinates by 2.00 to map to original image.]"
const BARE_PATH_NOTE = "[Image source: /work/picture.png]"
const SIZE_NOTE =
  "[Image: original 3000x2000, displayed at 1500x1000. Multiply coordinates by 2.00 to map to original image.]"
const OTHER_SIZE_NOTE =
  "[Image: original 1000x750, displayed at 800x600. Multiply coordinates by 1.25 to map to original image.]"

/** A person's Send of a picture for each of `notes`, which `tagFor` names as `row-picture`, and
 *  the row of Claude Code's notes beside those pictures, a text block each, by `door` under
 *  `origin`. */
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

test.each([
  ["a note of where it put a picture's bytes", [PATH_NOTE]],
  ["a note of where it put a picture's bytes without its sizes", [BARE_PATH_NOTE]],
  ["notes of where it put two pictures' bytes", [BARE_PATH_NOTE, PATH_NOTE]],
] as const)("Claude Code's row of %s records nothing", (_label, notes) => {
  const live = harness({ tagFor: (row) => (row === "row-picture" ? "m1" : undefined) })
  live.feed(...pictureRows(notes, "note", { kind: "engine" }))

  expect(messages(live.replay()).map((message) => message.id)).toEqual(["u:row-picture"])
  expect(JSON.stringify(live.published)).not.toContain("/work/")
})

// The person's origin by the prompt door is one case, to show that what the row's blocks are
// decides, not the door or origin the row arrives by.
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
)

// The picture-note check reads the whole text of each block of every untagged `isMeta` row, live
// and again at each replay, so its time grows with the row's length and no faster. A row that
// opens a note's shape and never closes it is no note, and the view draws it: this checks that it
// shows, and not as whose row.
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
    // A row's words are its last text part, whoever's row the view draws it as: a person's row
    // holds no other part, and Claude Code's names its source in a part before them.
    const said = shown[0]?.parts.findLast((part) => part.type === "text")
    expect(said?.type === "text" ? said.text.slice(0, 20) : "").toBe(words.slice(0, 20))
    expect(took).toBeLessThan(1_000)
  },
)

// A line a person types at the terminal while a turn is running reaches the view by the
// `delivery` door, inside framing Claude Code wrote for the model (`../src/claude-rows`,
// `claudeMidTurnMessage`). Measured on 2.1.310, where typing one sentence mid-turn wrote
// `origin.kind: "composer"`, `type: "attachment"`, `name: "queued_command"` and that one text
// block
// (`/legion/scratch/tmp/t-term-h1/config/projects/-legion-scratch-tmp-t-term-h1-cwd/b6411755-7568-4608-93a5-1db3c839e038.jsonl:70`).
// Recorded as it stands, it draws the tags and Claude Code's note to the model where the person
// wrote one sentence (INFRA-1026).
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

// A `<system-reminder>` of any other kind is not that wrapper, and the view draws it as it draws
// any other text row. Measured on 2.1.310: a peer session's message comes by the same `delivery`
// door (`origin.kind: "peer"`), carrying an announcement of its own
// (`/legion/scratch/tmp/infra-1026-spike/logs/mod3-q1q3q5.jsonl:223`). This pins the behaviour
// the mid-turn reader leaves alone (INFRA-1026).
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

/** The local path a task notification's output file names, which no frame may show. */
const TASK_OUTPUT_PATH = "/private/task-output-path"

/** A task notification Claude Code delivers mid-turn as a queued command, by the delivery door. */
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

/** An attachment the engine delivers as row `uuid`, holding `content`. */
function engineAttachment(uuid: string, content: readonly ModContentBlock[]) {
  return appendRow("delivery", content, {
    message: { content, name: "mcp_resource", type: "attachment" },
    origin: { kind: "engine" },
    uuid,
  })
}

function shownParts(live: Harness): unknown[] {
  return messages(live.replay()).map((message) => [message.id, message.role, ...message.parts])
}

test("a queued task notification shows its summary alone, under Claude Code's task notification", () => {
  const live = harness()
  live.feed(
    queuedNotification(taskNotificationText("sample-task", TASK_OUTPUT_PATH, "The job finished.")),
  )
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
  live.feed(queuedNotification(taskNotificationText("sample-task", TASK_OUTPUT_PATH, undefined)))
  expect(shownParts(live)).toEqual([
    ["e:row-queued", "user", { text: "Claude Code task notification:", type: "text" }],
  ])
  expect(JSON.stringify(live.published)).not.toContain("task-output-path")
})

test("words after a task notification's close tag never become its summary", () => {
  const live = harness()
  live.feed(
    queuedNotification(
      taskNotificationText(
        "sample-task",
        TASK_OUTPUT_PATH,
        undefined,
        "\nLast output:\n<summary>Words the shell printed.</summary>",
      ),
    ),
  )
  expect(shownParts(live)).toEqual([
    ["e:row-queued", "user", { text: "Claude Code task notification:", type: "text" }],
  ])
  expect(JSON.stringify(live.published)).not.toContain("Words the shell printed")
})

// Only Claude Code's own notification holds one of its fields inside the wrapper: a field tag
// after the close tag is words like any other.
test("a field tag after a wrapper's close tag makes no row a task notification", () => {
  const live = harness()
  const text = "<task-notification>\n<summary>X</summary>\n</task-notification> <status>"
  live.feed(queuedNotification(text))
  expect(shownParts(live)).toEqual([
    ["e:row-queued", "user", { text: "Claude Code:", type: "text" }, { text, type: "text" }],
  ])
})

test("a named sender that quotes a whole task notification keeps its row and its words", () => {
  const live = harness()
  const text = `Here is what my shell said:\n${taskNotificationText("sample-task", TASK_OUTPUT_PATH, "Build passed.")}`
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
  const text = taskNotificationText("sample-task", TASK_OUTPUT_PATH, "I pasted this.")
  live.feed(queuedNotification(text, { origin: { kind: "composer" }, uuid: "row-person-quote" }))
  expect(shownParts(live)).toEqual([["u:row-person-quote", "user", { text, type: "text" }]])
})

test("a delivery a Dispatch message names keeps its words, task notification or engine attachment", () => {
  const live = harness({
    tagFor: (row) =>
      row === "row-tagged" || row === "row-tagged-attachment" ? `message-of-${row}` : undefined,
  })
  const text = taskNotificationText("sample-task", TASK_OUTPUT_PATH, "Sent through Dispatch.")
  const words = "Words a person sent, word for word."
  live.feed(
    queuedNotification(text, { uuid: "row-tagged" }),
    engineAttachment("row-tagged-attachment", [{ text: words, type: "text" }]),
  )
  const [notification, attachment] = messages(live.replay())
  expect(notification === undefined ? "" : textOf(notification)).toContain("<task-notification>")
  expect(attachment === undefined ? "" : textOf(attachment)).toContain(words)
})

test("an engine attachment goes out with its sender and without the mod's words", () => {
  const live = harness()
  const words = "Raw attachment words the transcript keeps private."
  live.feed(engineAttachment("row-attachment", [{ text: words, type: "text" }]))
  expect(shownParts(live)).toEqual([
    ["e:row-attachment", "user", { text: "Claude Code:", type: "text" }],
  ])
  expect(JSON.stringify(live.published)).not.toContain(words)
})

test("an engine attachment with nothing to show draws no row", () => {
  const live = harness()
  live.feed(
    engineAttachment("row-no-blocks", []),
    engineAttachment("row-blank", [{ text: "", type: "text" }]),
  )
  expect(shownParts(live)).toEqual([])
})

test("a row with nothing to show records nothing, and the rows around it still publish", () => {
  const live = harness()
  live.feed(
    appendRow("prompt", [{ text: "is 391 prime?", type: "text" }], { uuid: "row-prompt" }),
    // What Claude Code's engine writes after every turn: a system row by the `notice` door,
    // named `turn_duration`, carrying no content blocks (measured on 2.1.310). Published, it is
    // an empty bubble per turn.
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

  // The prompt, then one assistant message per step. Each response block annotates the
  // step that was streaming when it arrived, without publishing a separate message.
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
  // Claude Code sent both thinking blocks without text, so each step that thought says why once.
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

  // A person picks low. Claude Code reports an effort only on a request of its own and the
  // session is idle, so the pick is what the header shows, from now rather than from the next
  // turn.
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

// The mod puts the effort it was last told to set on every later request that names an effort of
// its own (`../hooks/mod`, `turn.step`), and only another pick changes it. So a person who picks
// a model after picking a level is still thinking at that level until a step of that model says
// otherwise, and the header says so: falling back to the model's default would tell the person a
// level the requests do not carry (INFRA-1026).
test("a model pick keeps the effort the mod puts on every later request in the header", async () => {
  const recorded = await fixture("claude-2.1.310-turn")
  const live = harness()
  const rows = recorded.answers["config.list"]

  // The session ran at max on claude-opus-5-5; a person picked low, and the next step reported it.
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

  // The person now picks another model. No step of that model has run, and the mod still sets
  // low on a request that names an effort of its own, so low is the level in force.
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

// Measured live on 2.1.310 and rejected by the tester: after a thinking pick of `low` with
// `claude-haiku-4-5` in force the header read `low` while the session's next request carried no
// effort at all. A step tells the truth about the request it ran, so a step whose own effort is
// not the picked one - another level, or none at all - ends the pick (INFRA-1026).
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

test("a step of another model answers nothing about the one the session runs now", async () => {
  const recorded = await fixture("claude-2.1.310-no-effort")
  const live = harness()
  for (const event of recorded.events) live.feed(event)

  const settings = live.stream.settings("claude-opus-5-5", recorded.answers["config.list"])
  if (!settings.reported) throw new Error("the settings were not reported")
  expect(settings.thinking).toEqual({ level: null, levels: CLAUDE_EFFORT_LEVELS })
})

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
  // The recording's own list: 52 of Claude Code's own and 7 this plugin registers.
  expect(listed.find((command) => command.name === "compact")?.source).toBe("builtin")
  expect(listed.find((command) => command.name === "claude-envoy:dispatch")?.source).toBe(
    "extension",
  )
  expect(listed).toHaveLength(recorded.answers["command.list"].length + 2)
})

test("a conversation past the history limit keeps the newest messages", () => {
  const live = harness()
  const over = AGENT_STREAM_LIMITS.historyMessages + 20
  for (let index = 0; index < over; index += 1) {
    live.feed(step({ done: true, index, parts: [{ text: `step ${index}`, type: "text" }] }))
    live.tick(1)
  }

  const kept = messages(live.replay())
  expect(kept).toHaveLength(AGENT_STREAM_LIMITS.historyMessages)
  expect(textOf(kept[0] as AgentStreamMessage)).toBe(
    `step ${over - AGENT_STREAM_LIMITS.historyMessages}`,
  )
  expect(textOf(kept[kept.length - 1] as AgentStreamMessage)).toBe(`step ${over - 1}`)
})

test("a conversation past the byte budget answers inside it, newest first", () => {
  const live = harness()
  const wide = "x".repeat(AGENT_STREAM_LIMITS.partChars)
  for (let index = 0; index < 60; index += 1) {
    live.feed(step({ done: true, index, parts: [{ text: `${index}:${wide}`, type: "text" }] }))
    live.tick(1)
  }

  const replay = live.replay()
  const bytes = new TextEncoder().encode(JSON.stringify(replay.frames)).length
  expect(bytes).toBeLessThanOrEqual(AGENT_STREAM_LIMITS.historyBytes)
  const kept = messages(replay)
  expect(kept.length).toBeLessThan(60)
  expect(textOf(kept[kept.length - 1] as AgentStreamMessage).startsWith("59:")).toBe(true)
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

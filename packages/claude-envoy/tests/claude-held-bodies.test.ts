import { heapStats } from "bun:jsc"
import { expect, test } from "bun:test"
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  agentStreamFramesSubject,
} from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import { AGENT_STREAM_RING_BYTES, AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import type { ModEvent } from "../hooks/mod-protocol"
import { createClaudeAgentStream, type StreamInput } from "../src/agent-stream-claude"
import { ClaudePlacement } from "../src/claude-placement"
import { claudeToolDescriber } from "../src/claude-tool-kinds"
import { readClaudeTranscriptEvent } from "../src/claude-transcript-events"

const AT = Date.parse("2026-12-31T00:00:00.000Z")
const SESSION = "0c3b6f6e-0000-4000-8000-000000000001"
const SUBJECT = agentStreamFramesSubject(SESSION)
const AUDITED_CHARS = 46_514
const HELD_BYTES = 2 * AGENT_STREAM_RING_BYTES
const WIDE_CHARS = 128 * 1024
const WIDE_ROWS = 32
const FITTING_ROWS = Math.floor(HELD_BYTES / (2 * WIDE_CHARS)) - 1
const HEAP_MARGIN = 512 * 1024
const SHOWN_ARGUMENT_CHARS = AGENT_STREAM_LIMITS.toolChars + AGENT_STREAM_LIMITS.toolTitleChars
const WRITE_CHARS = 2 * 1024 * 1024
const WRITES = 8
const CALL_CHARS = 64 * 1024
const CALL_ROWS = 256
const FITTING_CALLS = Math.floor(HELD_BYTES / (4 * SHOWN_ARGUMENT_CHARS + 4_096))
const ESCAPED_MARK = JSON.stringify(AGENT_STREAM_TRUNCATION_SUFFIX).slice(1, -1)

interface DrawnPart {
  readonly argsText?: string
  readonly kind?: string
  readonly text?: string
  readonly title?: string
  readonly type: string
  readonly view?: { readonly command?: string }
}

interface DrawnMessage {
  readonly id: string
  readonly parts: readonly DrawnPart[]
}

function heap(): number {
  for (let pass = 0; pass < 3; pass += 1) Bun.gc(true)
  return heapStats().heapSize
}

function viewed() {
  const published: string[] = []
  const publisher = new AgentStreamPublisher({
    describeTools: claudeToolDescriber(),
    now: () => AT,
    publish: (_subject, payload) => {
      published.push(payload)
    },
    transcriptSources: () => ({ kind: "none" }),
  })
  publisher.noteViewer()
  const placement = new ClaudePlacement({
    framesSubject: () => SUBJECT,
    noteRow: () => undefined,
    publisher: {
      backfill: (subject, rows) => publisher.backfill(subject, rows),
      record: (subject, message, streaming, dispatchId, source) =>
        publisher.record(subject, message, streaming, dispatchId, source),
      reposition: (subject, key, position) => publisher.reposition(subject, key, position),
    },
    recordedPlace: () => undefined,
  })
  const drawn = (): DrawnMessage[] =>
    published.flatMap((payload) => {
      const frame = JSON.parse(payload) as {
        readonly kind: string
        readonly message?: DrawnMessage
      }
      return frame.kind === "message" && frame.message !== undefined ? [frame.message] : []
    })
  const words = () => drawn().map((message) => message.parts.at(-1)?.text)
  return { drawn, placement, words }
}

test("a task notification read from the transcript gives the view its whole summary, and the view draws it whole within a frame", () => {
  const summary = `${"done ".repeat(9_300)}end of summary`
  expect(summary).toHaveLength(AUDITED_CHARS)
  const event = readClaudeTranscriptEvent(
    {
      message: {
        content: `<task-notification>\n<task-id>t1</task-id>\n<status>completed</status>\n<summary>${summary}</summary>\n</task-notification>`,
        role: "user",
      },
      origin: { kind: "task-notification" },
      promptSource: "system",
      turnOrigin: "task_notification",
      type: "user",
    },
    "e:notified",
    AT,
  )
  expect(event?.origin).toBe("Claude Code task notification")
  expect(event?.content).toBe(summary)
  if (event === undefined) throw new Error("the notification gave no event")
  const view = viewed()
  view.placement.record({ event, position: { at: AT } })
  expect(view.words()).toEqual([summary])
})

function live(cards = false) {
  const view = viewed()
  const stream = createClaudeAgentStream({
    isPane: false,
    now: () => AT,
    record: (subject, message, streaming, dispatchId, source) =>
      view.placement.publish([
        subject,
        message,
        streaming,
        dispatchId,
        view.placement.anchor(message, source),
        false,
      ]),
    ...(cards && { appendedRow: () => true, tagFor: (row: string) => `dispatch-${row}` }),
  })
  return { ...view, stream }
}

const HOOK_END = "END OF HOOK NOTICE"

function hookNotice(uuid: string, chars: number): Extract<ModEvent, { kind: "append" }> {
  return {
    at: AT,
    door: "notice",
    kind: "append",
    message: {
      content: [{ text: `${"H".repeat(chars - HOOK_END.length)}${HOOK_END}`, type: "text" }],
      role: "user",
      type: "user",
    },
    origin: { event: "Stop", kind: "hook" },
    uuid,
  }
}

function body(index: number, chars: number): string {
  return `${index} `.padEnd(chars, String.fromCharCode(65 + (index % 26)))
}

function heldMessage(index: number, chars: number): StreamInput {
  if (index % 4 === 3) {
    return {
      content: body(index, chars),
      id: `e:held-${index}`,
      origin: "Claude Code",
      role: "event",
      timestamp: AT + index,
    }
  }
  return {
    content:
      index % 4 === 0
        ? body(index, chars)
        : [
            { text: body(index, chars), type: "text" },
            ...(index % 4 === 2 ? [{ thinking: body(index + 100, chars), type: "thinking" }] : []),
          ],
    role: index % 4 === 2 ? "assistant" : "user",
    streamId: `held-${index}`,
    timestamp: AT + index,
  }
}

function wideWords(index: number): string {
  return `${index} `.padEnd(WIDE_CHARS, "\u03a9")
}

function wide(index: number): StreamInput {
  return {
    content: wideWords(index),
    id: `e:wide-${index}`,
    origin: "Claude Code",
    role: "event",
    timestamp: AT + index,
  }
}

function publishAll(
  placement: ClaudePlacement,
  message: (index: number) => StreamInput,
  count: number,
  line = "line",
): void {
  for (let index = 0; index < count; index += 1) {
    placement.publish([SUBJECT, message(index), false, undefined, `${line}-${index}`, false])
  }
}

function placeAll(placement: ClaudePlacement, count: number, line = "line"): void {
  for (let index = 0; index < count; index += 1) {
    placement.place(`${line}-${index}`, AT, true, false)
  }
}

function heldAndDirect(message: (index: number) => StreamInput, count: number) {
  const held = viewed()
  publishAll(held.placement, message, count)
  const waiting = held.drawn()
  placeAll(held.placement, count)
  const direct = viewed()
  placeAll(direct.placement, count)
  publishAll(direct.placement, message, count)
  return { direct: direct.drawn(), held: held.drawn(), waiting }
}

test("a hook notice of 46,514 characters that waits for its transcript line draws as the one placed at once", () => {
  const direct = live()
  direct.placement.place("hook-notice", AT, true, false)
  direct.stream.record(SUBJECT, hookNotice("hook-notice", AUDITED_CHARS))
  const held = live()
  held.stream.record(SUBJECT, hookNotice("hook-notice", AUDITED_CHARS))
  expect(held.drawn()).toEqual([])
  held.placement.place("hook-notice", AT, true, false)
  expect(held.words()).toEqual([`${"H".repeat(AUDITED_CHARS - HOOK_END.length)}${HOOK_END}`])
  expect(held.drawn()).toEqual(direct.drawn())
})

test("a held row of any kind, up to and past the size of a frame, draws as the row placed at once", () => {
  const { direct, held, waiting } = heldAndDirect(
    (index) =>
      heldMessage(index, index === 15 ? AGENT_STREAM_LIMITS.historyBytes + 4_096 : AUDITED_CHARS),
    16,
  )
  expect(waiting).toEqual([])
  expect(held).toHaveLength(16)
  expect(held).toEqual(direct)
})

test("a held row past what a frame can show takes no more of the budget than a frame, so the rows held before it draw whole", () => {
  const { direct, held } = heldAndDirect(
    (index) => heldMessage(index, index === 3 ? 6 * AGENT_STREAM_LIMITS.historyBytes : WIDE_CHARS),
    4,
  )
  expect(held).toHaveLength(4)
  expect(held).toEqual(direct)
})

test("held rows past the budget keep the heap within it, the oldest show the truncation mark, and the newest draw as rows placed at once", () => {
  const held = viewed()
  const before = heap()
  publishAll(held.placement, wide, WIDE_ROWS)
  const waiting = heap() - before
  expect(held.drawn()).toEqual([])
  expect(waiting).toBeLessThan(HELD_BYTES + HEAP_MARGIN)
  placeAll(held.placement, WIDE_ROWS)
  const direct = viewed()
  placeAll(direct.placement, WIDE_ROWS)
  publishAll(direct.placement, wide, WIDE_ROWS)
  const shown = held.words()
  const whole = direct.words()
  expect(shown).toHaveLength(WIDE_ROWS)
  expect(whole).toEqual(Array.from({ length: WIDE_ROWS }, (_, index) => wideWords(index)))
  const same = shown.map((words, index) => words === whole[index])
  const firstWhole = same.indexOf(true)
  expect(firstWhole).toBeGreaterThan(0)
  expect(same.slice(firstWhole)).not.toContain(false)
  expect(WIDE_ROWS - firstWhole).toBeGreaterThanOrEqual(FITTING_ROWS)
  for (const [index, words] of shown.slice(0, firstWhole).entries()) {
    const full = whole[index] ?? ""
    expect(words?.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true)
    expect(words?.length).toBeLessThan(full.length)
    expect(full.startsWith(words?.slice(0, -AGENT_STREAM_TRUNCATION_SUFFIX.length) ?? "-")).toBe(
      true,
    )
  }
  expect(held.drawn().slice(firstWhole)).toEqual(direct.drawn().slice(firstWhole))
})

test("held rows give back their share of the budget when they are placed or replaced", () => {
  const view = viewed()
  publishAll(view.placement, wide, WIDE_ROWS)
  placeAll(view.placement, WIDE_ROWS)
  const later = (index: number) => wide(WIDE_ROWS + index)
  for (let copy = 0; copy < 8; copy += 1) publishAll(view.placement, later, FITTING_ROWS, "later")
  placeAll(view.placement, FITTING_ROWS, "later")
  expect(view.words().slice(WIDE_ROWS)).toEqual(
    Array.from({ length: FITTING_ROWS }, (_, index) => wideWords(WIDE_ROWS + index)),
  )
})

function parsed(args: unknown): unknown {
  return JSON.parse(JSON.stringify(args))
}

function fileText(index: number, chars: number): string {
  return `${index} `.padEnd(chars, "x\n")
}

function toolCall(index: number, name: string, args: unknown): StreamInput {
  return {
    content: [{ arguments: parsed(args), id: `call-${index}`, name, type: "toolCall" }],
    role: "assistant",
    streamId: `call-${index}`,
    timestamp: AT + index,
  }
}

function calls(index: number): readonly (readonly [string, unknown])[] {
  const words = fileText(index, CALL_CHARS)
  const path = `/src/file-${index}.ts`
  return [
    ["Edit", { file_path: path, new_string: words, old_string: words.toUpperCase() }],
    [
      "MultiEdit",
      {
        edits: [
          { new_string: words, old_string: path },
          { new_string: "b", old_string: "a" },
        ],
        file_path: path,
      },
    ],
    ["Bash", { command: words, description: "Print the file" }],
    ["Bash", { command: `${" ".repeat(SHOWN_ARGUMENT_CHARS + 100)}${words}` }],
    [
      "Agent",
      {
        description: `${" ".repeat(AGENT_STREAM_LIMITS.toolChars - 10)}${words}`,
        prompt: words,
        subagent_type: "scout",
      },
    ],
    [
      "TodoWrite",
      {
        todos: [
          { activeForm: words, content: words, status: "in_progress" },
          { activeForm: "b", content: "b", status: "pending" },
        ],
      },
    ],
    ["Grep", { path: "/src", pattern: words }],
    ["mcp__envoy__send", { body: words, nested: { list: [1, true, null, words] }, to: "peer" }],
    ["Bash", words],
  ]
}

const CALL_KINDS = calls(0).length
const DEEP_LEVELS = 200_000

function deepCall(index: number): StreamInput {
  const words = JSON.stringify(fileText(index, CALL_CHARS))
  return {
    content: [
      {
        arguments: JSON.parse(`${"[".repeat(DEEP_LEVELS)}${words}${"]".repeat(DEEP_LEVELS)}`),
        id: `call-${index}`,
        name: "mcp__deep__call",
        type: "toolCall",
      },
    ],
    role: "assistant",
    streamId: `call-${index}`,
    timestamp: AT + index,
  }
}

function heldCall(index: number): StreamInput {
  if (index < WRITES) {
    return toolCall(index, "Write", {
      content: fileText(index, WRITE_CHARS),
      file_path: `/src/file-${index}.md`,
    })
  }
  const [name, args] = calls(index)[index - WRITES] ?? ["Bash", ""]
  return toolCall(index, name, args)
}

test("held tool calls, among them Write calls of 2 MiB, keep only what the view draws and draw as the calls placed at once", () => {
  const rows = WRITES + CALL_KINDS
  const held = viewed()
  const before = heap()
  publishAll(held.placement, heldCall, rows)
  const waiting = heap() - before
  expect(held.drawn()).toEqual([])
  expect(waiting).toBeLessThan(HELD_BYTES + HEAP_MARGIN)
  placeAll(held.placement, rows)
  const direct = viewed()
  placeAll(direct.placement, rows)
  publishAll(direct.placement, heldCall, rows)
  const whole = direct.drawn()
  expect(new Set(whole.map((message) => message.parts[0]?.kind))).toEqual(
    new Set(["edit", "execute", "subagent", "plan", "search", "other"]),
  )
  expect(whole[WRITES + 3]?.parts[0]?.view?.command?.startsWith("  ")).toBe(true)
  expect(whole[WRITES + 4]?.parts[0]?.title).toHaveLength(AGENT_STREAM_LIMITS.toolTitleChars)
  expect(held.drawn()).toHaveLength(rows)
  expect(held.drawn()).toEqual(whole)
})

test("a held tool call nested deeper than the view's arguments text reaches draws as the call placed at once", () => {
  const { direct, held, waiting } = heldAndDirect(deepCall, 1)
  expect(waiting).toEqual([])
  expect(held).toHaveLength(1)
  expect(held[0]?.parts[0]?.argsText?.startsWith("[\n  [\n    [")).toBe(true)
  expect(held).toEqual(direct)
})

function edited(index: number): StreamInput {
  const words = fileText(index, CALL_CHARS)
  const path = `/src/file-${index}.ts`
  return index % 2 === 0
    ? toolCall(index, "Write", { content: words, file_path: path })
    : toolCall(index, "Edit", {
        file_path: path,
        new_string: words,
        old_string: words.toUpperCase(),
        replace_all: false,
      })
}

test("held Write and Edit calls past the budget keep the heap within it, the oldest show the truncation mark, and the newest draw as the calls placed at once", () => {
  const held = viewed()
  const before = heap()
  publishAll(held.placement, edited, CALL_ROWS)
  const waiting = heap() - before
  expect(held.drawn()).toEqual([])
  expect(waiting).toBeLessThan(HELD_BYTES + HEAP_MARGIN)
  placeAll(held.placement, CALL_ROWS)
  const direct = viewed()
  placeAll(direct.placement, CALL_ROWS)
  publishAll(direct.placement, edited, CALL_ROWS)
  const shown = held.drawn()
  const whole = direct.drawn()
  expect(shown).toHaveLength(CALL_ROWS)
  const same = shown.map((message, index) => Bun.deepEquals(message, whole[index]))
  const firstWhole = same.indexOf(true)
  expect(firstWhole).toBeGreaterThan(0)
  expect(same.slice(firstWhole)).not.toContain(false)
  expect(CALL_ROWS - firstWhole).toBeGreaterThanOrEqual(FITTING_CALLS)
  for (const [index, message] of shown.slice(0, firstWhole).entries()) {
    const cut = message.parts[0]?.argsText ?? ""
    const at = cut.indexOf(ESCAPED_MARK)
    const title = message.parts[0]?.title ?? ""
    expect(at > 0 || title.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX.trim())).toBe(true)
    const full = whole[index]?.parts[0]?.argsText ?? ""
    expect(full.startsWith(at > 0 ? cut.slice(0, at) : cut)).toBe(true)
  }
})

const CARD_ROWS = 128
const CARD_CHARS = 31_990
const FITTING_CARDS = Math.floor(HELD_BYTES / (2 * CARD_CHARS + 4_096))
const ARCHITECT = { id: "architect-session", kind: "session" }

function cardBody(index: number): string {
  return `${index} `.padEnd(CARD_CHARS, "\u03a9")
}

function dispatchCard(uuid: string, words: string): Extract<ModEvent, { kind: "append" }> {
  const card = renderInbound(
    JSON.stringify({
      event_id: `evt-${uuid}`,
      issued_at: 1,
      payload: JSON.stringify({
        delivery: { attempt: 1, mode: "steer" },
        event: {
          actor: ARCHITECT,
          issue_key: "CORE-1",
          payload: {
            author: ARCHITECT,
            body: words,
            created_at: "2026-12-31T00:00:00Z",
            deliveries: [],
            id: "55555555-5555-4555-8555-555555555555",
            in_reply_to: null,
            issue_key: "CORE-1",
            target: `session:${SESSION}`,
          },
          type: "message.created",
        },
      }),
      payload_summary: words.slice(0, 40),
      source: "dispatch",
      source_session: ARCHITECT.id,
      topic: `notifications.agent.${SESSION}`,
    }),
    SESSION,
  ).content
  return {
    at: AT,
    dispatchMessageId: `dispatch-${uuid}`,
    door: "prompt",
    kind: "append",
    message: {
      content: [{ text: `The claude-envoy plugin sent a message:\n${card}`, type: "text" }],
      role: "user",
      type: "user",
    },
    origin: { kind: "plugin", name: "claude-envoy" },
    uuid,
    wrote: "message",
  }
}

function heldCardBytes(count: number, tagged: boolean): number {
  const held = live(tagged)
  for (let index = 0; index < count; index += 1) {
    held.stream.record(SUBJECT, dispatchCard(`card-${index}`, cardBody(index)))
  }
  const waiting = heap()
  expect(held.drawn()).toEqual([])
  held.placement.reset()
  return waiting - heap()
}

function cardsHeldAndDirect(count: number, tagged: boolean) {
  const held = live(tagged)
  for (let index = 0; index < count; index += 1) {
    held.stream.record(SUBJECT, dispatchCard(`card-${index}`, cardBody(index)))
  }
  const drawnWhileWaiting = held.drawn()
  for (let index = 0; index < count; index += 1)
    held.placement.place(`card-${index}`, AT, true, false)
  const direct = live(tagged)
  for (let index = 0; index < count; index += 1) {
    direct.placement.place(`card-${index}`, AT, true, false)
    direct.stream.record(SUBJECT, dispatchCard(`card-${index}`, cardBody(index)))
  }
  return { direct: direct.drawn(), drawnWhileWaiting, held: held.drawn() }
}

test.each([
  ["a tagged Dispatch message", true],
  ["an untagged Dispatch card", false],
] as const)(
  "held rows of %s keep their words within the held budget: the heap stays within it, the oldest show the truncation mark, and the newest draw as rows placed at once",
  (_, tagged) => {
    expect(heldCardBytes(CARD_ROWS, tagged)).toBeLessThan(HELD_BYTES + HEAP_MARGIN)
    const { direct, drawnWhileWaiting, held } = cardsHeldAndDirect(CARD_ROWS, tagged)
    expect(drawnWhileWaiting).toEqual([])
    const whole = direct.map((message) => message.parts.at(-1)?.text ?? "")
    expect(whole.filter((words, index) => !words.includes(cardBody(index)))).toEqual([])
    if (tagged)
      expect(whole).toEqual(Array.from({ length: CARD_ROWS }, (_, index) => cardBody(index)))
    expect(held).toHaveLength(CARD_ROWS)
    const same = held.map((message, index) => Bun.deepEquals(message, direct[index]))
    const firstWhole = same.indexOf(true)
    expect(firstWhole).toBeGreaterThan(0)
    expect(same.slice(firstWhole)).not.toContain(false)
    expect(CARD_ROWS - firstWhole).toBeGreaterThanOrEqual(FITTING_CARDS)
    for (const [index, message] of held.slice(0, firstWhole).entries()) {
      const words = message.parts.at(-1)?.text ?? ""
      expect(message.parts[0]).toEqual(direct[index]?.parts[0])
      expect(words.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true)
      expect(whole[index]?.startsWith(words.slice(0, -AGENT_STREAM_TRUNCATION_SUFFIX.length))).toBe(
        true,
      )
    }
  },
)

function delivered(index: number, where: "body" | "notes"): StreamInput {
  const words = wideWords(index)
  return {
    content: [],
    delivered: {
      body: where === "body" ? words : `${index}`,
      notes: where === "notes" ? [`note: ${index}`, words] : [],
      sender: "Architect",
    },
    role: "user",
    streamId: `delivered-${index}`,
    timestamp: AT + index,
  }
}

test.each(["body", "notes"] as const)(
  "held Dispatch messages with their words in the %s keep them within the held budget: the oldest show the truncation mark, and the newest draw as messages placed at once",
  (where) => {
    const { direct, held, waiting } = heldAndDirect((index) => delivered(index, where), WIDE_ROWS)
    expect(waiting).toEqual([])
    expect(direct.map((message) => message.parts.at(-1)?.text)).toEqual(
      Array.from({ length: WIDE_ROWS }, (_, index) => wideWords(index)),
    )
    expect(held).toHaveLength(WIDE_ROWS)
    const same = held.map((message, index) => Bun.deepEquals(message, direct[index]))
    const firstWhole = same.indexOf(true)
    expect(firstWhole).toBeGreaterThan(0)
    expect(same.slice(firstWhole)).not.toContain(false)
    expect(WIDE_ROWS - firstWhole).toBeGreaterThanOrEqual(FITTING_ROWS)
    for (const [index, message] of held.slice(0, firstWhole).entries()) {
      const words = message.parts.at(-1)?.text ?? ""
      expect(words.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true)
      expect(
        wideWords(index).startsWith(words.slice(0, -AGENT_STREAM_TRUNCATION_SUFFIX.length)),
      ).toBe(true)
    }
  },
)

const PROMPTS = 24
const PROMPT_CHARS = 100_000

function composerPrompt(index: number): Extract<ModEvent, { kind: "append" }> {
  return {
    at: AT,
    door: "prompt",
    kind: "append",
    message: {
      content: [{ text: body(index, PROMPT_CHARS), type: "text" }],
      role: "user",
      type: "user",
    },
    origin: { kind: "composer" },
    uuid: `prompt-${index}`,
  }
}

test("24 prompts of 100,000 characters that wait for their transcript lines draw as the prompts placed at once", () => {
  const direct = live()
  for (let index = 0; index < PROMPTS; index += 1) {
    direct.placement.place(`prompt-${index}`, AT + index, true, false)
    direct.stream.record(SUBJECT, composerPrompt(index))
  }
  const held = live()
  for (let index = 0; index < PROMPTS; index += 1)
    held.stream.record(SUBJECT, composerPrompt(index))
  expect(held.drawn()).toEqual([])
  for (let index = 0; index < PROMPTS; index += 1) {
    held.placement.place(`prompt-${index}`, AT + index, true, false)
  }
  const whole = direct.drawn()
  expect(whole.map((message) => message.parts.map((part) => part.text?.length))).toEqual(
    Array.from({ length: PROMPTS }, () => [
      AGENT_STREAM_LIMITS.partChars + AGENT_STREAM_TRUNCATION_SUFFIX.length,
    ]),
  )
  expect(held.drawn()).toEqual(whole)
})

function conversation(index: number): StreamInput {
  const words = body(index, PROMPT_CHARS)
  return {
    content:
      index % 3 === 0
        ? words
        : [
            ...(index % 3 === 2
              ? [{ thinking: body(index + 100, PROMPT_CHARS), type: "thinking" }]
              : []),
            { text: words, type: "text" },
          ],
    role: index % 3 === 2 ? "assistant" : "user",
    streamId: `conversation-${index}`,
    timestamp: AT + index,
  }
}

test("held prompts and replies keep each text and thinking part only as far as the view draws it, so 24 rows of 100,000-character parts draw as rows placed at once", () => {
  const { direct, held, waiting } = heldAndDirect(conversation, PROMPTS)
  expect(waiting).toEqual([])
  expect(direct.flatMap((message) => message.parts.map((part) => part.text?.length))).toEqual(
    Array.from({ length: PROMPTS }, (_, index) => (index % 3 === 2 ? 2 : 1)).flatMap((parts) =>
      Array.from(
        { length: parts },
        () => AGENT_STREAM_LIMITS.partChars + AGENT_STREAM_TRUNCATION_SUFFIX.length,
      ),
    ),
  )
  expect(held).toHaveLength(PROMPTS)
  expect(held).toEqual(direct)
})

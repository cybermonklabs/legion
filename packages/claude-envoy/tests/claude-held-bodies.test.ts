import { heapStats } from "bun:jsc"
import { expect, test } from "bun:test"
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  agentStreamFramesSubject,
} from "@legion/contracts"
import { AGENT_STREAM_RING_BYTES, AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import type { ModEvent } from "../hooks/mod-protocol"
import { createClaudeAgentStream, type StreamInput } from "../src/agent-stream-claude"
import { ClaudePlacement } from "../src/claude-placement"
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

interface DrawnMessage {
  readonly id: string
  readonly parts: readonly { readonly text?: string; readonly type: string }[]
}

function heap(): number {
  for (let pass = 0; pass < 3; pass += 1) Bun.gc(true)
  return heapStats().heapSize
}

function viewed() {
  const published: string[] = []
  const publisher = new AgentStreamPublisher({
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

function live() {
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

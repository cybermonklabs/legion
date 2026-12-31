import { heapStats } from "bun:jsc"
import { expect, test } from "bun:test"
import {
  AGENT_STREAM_LIMITS,
  agentStreamFramesSubject,
  capAgentStreamText,
} from "@legion/contracts"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import type { StreamInput } from "../src/agent-stream-claude"
import { ClaudePlacement } from "../src/claude-placement"
import { readClaudeTranscriptEvent } from "../src/claude-transcript-events"

const AT = Date.parse("2026-12-31T00:00:00.000Z")
const SESSION = "0c3b6f6e-0000-4000-8000-000000000001"
const SUBJECT = agentStreamFramesSubject(SESSION)
const AUDITED_CHARS = 46_514
const BODY_CHARS = 512 * 1024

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

function body(index: number, chars = BODY_CHARS): string {
  return `${index} `.padEnd(chars, String.fromCharCode(65 + (index % 26)))
}

function heldMessage(index: number): StreamInput {
  if (index % 4 === 3) {
    return {
      content: body(index, AGENT_STREAM_LIMITS.historyBytes + 4_096),
      id: `e:held-${index}`,
      origin: "Claude Code",
      role: "event",
      timestamp: AT + index,
    }
  }
  return {
    content:
      index % 4 === 0
        ? body(index)
        : [
            { text: body(index), type: "text" },
            ...(index % 4 === 2 ? [{ thinking: body(index + 100), type: "thinking" }] : []),
          ],
    role: index % 4 === 2 ? "assistant" : "user",
    streamId: `held-${index}`,
    timestamp: AT + index,
  }
}

function projected(message: StreamInput): StreamInput {
  return message.role === "event" && typeof message.content === "string"
    ? { ...message, content: capAgentStreamText(message.content, AGENT_STREAM_LIMITS.partChars) }
    : message
}

function publishHeld(placement: ClaudePlacement, as = (message: StreamInput) => message): void {
  for (let index = 0; index < 16; index += 1) {
    placement.publish([SUBJECT, as(heldMessage(index)), false, undefined, `line-${index}`, false])
  }
}

test("a held row of any kind keeps only what the view shows of its words, and the view then shows it as it shows the row the stream made", () => {
  const held = viewed()
  const before = heap()
  publishHeld(held.placement)
  const waiting = heap() - before
  expect(held.drawn()).toEqual([])
  expect(waiting).toBeLessThan(4 * 1024 * 1024)
  for (let index = 0; index < 16; index += 1) held.placement.place(`line-${index}`, AT, true, false)
  const direct = viewed()
  for (let index = 0; index < 16; index += 1)
    direct.placement.place(`line-${index}`, AT, true, false)
  publishHeld(direct.placement, projected)
  const shown = held.drawn()
  expect(shown).toHaveLength(16)
  expect(shown).toEqual(direct.drawn())
})

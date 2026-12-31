import { heapStats } from "bun:jsc"
import { expect, test } from "bun:test"
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  agentStreamFramesSubject,
} from "@legion/contracts"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import type { StreamInput } from "../src/agent-stream-claude"
import {
  ClaudePlacement,
  type ClaudePlacementOptions,
  type ProjectedRow,
} from "../src/claude-placement"

const AT = Date.parse("2026-12-31T00:00:00.000Z")
const SESSION = "0c3b6f6e-0000-4000-8000-000000000001"
const SUBJECT = agentStreamFramesSubject(SESSION)
const RESULT_CHARS = 512 * 1024

test("a row the mod sends again while its transcript line has no place is held once, as its newest copy, in the order it first came", () => {
  const recorded: StreamInput[] = []
  const publisher = {
    backfill: () => undefined,
    record: (_subject: string, message: StreamInput) => {
      recorded.push(message)
      return true
    },
    reposition: () => undefined,
  } as unknown as ClaudePlacementOptions["publisher"]
  const placement = new ClaudePlacement({
    framesSubject: () => "frames",
    noteRow: () => undefined,
    publisher,
    recordedPlace: () => undefined,
  })
  const row = (streamId: string, words: string): ProjectedRow => [
    "frames",
    { content: words, role: "user", streamId, timestamp: AT },
    false,
    undefined,
    "row-1",
    false,
  ]
  placement.publish(row("u:row-1", "copy 0"))
  placement.publish(row("u:card-1", "the card"))
  for (let copy = 1; copy < 1_000; copy += 1) placement.publish(row("u:row-1", `copy ${copy}`))
  placement.place("row-1", AT, true, false)
  expect(recorded.map((message) => ("content" in message ? message.content : undefined))).toEqual([
    "copy 999",
    "the card",
  ])
})

function viewed() {
  const publisher = new AgentStreamPublisher({
    now: () => AT,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  })
  publisher.noteViewer()
  const sent: StreamInput[] = []
  const placement = new ClaudePlacement({
    framesSubject: () => SUBJECT,
    noteRow: () => undefined,
    publisher: {
      backfill: (subject, rows) => publisher.backfill(subject, rows),
      record: (subject, message, streaming, dispatchId, source) => {
        sent.push(message as StreamInput)
        return publisher.record(subject, message, streaming, dispatchId, source)
      },
      reposition: (subject, key, position) => publisher.reposition(subject, key, position),
    },
    recordedPlace: () => undefined,
  })
  const results = () =>
    publisher
      .replay(SESSION)
      .frames.flatMap((frame) => (frame.kind === "tool-result" ? [frame.result] : []))
  const chars = () =>
    sent.reduce(
      (sum, message) => sum + (typeof message.content === "string" ? message.content.length : 0),
      0,
    )
  return { chars, placement, results, sent }
}

function publishResults(placement: ClaudePlacement): void {
  for (const copy of [0, 1]) {
    for (let index = 0; index < 16; index += 1) {
      placement.publish([
        SUBJECT,
        {
          content: Buffer.alloc(RESULT_CHARS, 65 + index + copy).toString("ascii"),
          isError: false,
          role: "toolResult",
          timestamp: AT,
          toolCallId: `toolu_${index}`,
          toolName: "Bash",
        },
        false,
        undefined,
        "parallel-results",
        false,
      ])
    }
  }
}

function heap(): number {
  for (let pass = 0; pass < 3; pass += 1) Bun.gc(true)
  return heapStats().heapSize
}

test("tool results that wait for their transcript line hold only what the view shows of each, and the view then shows them as it shows whole ones", () => {
  const held = viewed()
  const before = heap()
  publishResults(held.placement)
  const waiting = heap() - before
  expect(held.sent).toEqual([])
  expect(waiting).toBeLessThan((16 * RESULT_CHARS) / 4)
  held.placement.place("parallel-results", AT, true, false)
  const direct = viewed()
  direct.placement.place("parallel-results", AT, true, false)
  publishResults(direct.placement)
  expect(direct.chars()).toBe(32 * RESULT_CHARS)
  expect(held.sent).toHaveLength(16)
  expect(held.chars()).toBeLessThanOrEqual(
    16 * (AGENT_STREAM_LIMITS.toolChars + AGENT_STREAM_TRUNCATION_SUFFIX.length),
  )
  const shown = held.results()
  expect(shown).toHaveLength(16)
  expect(shown[15]?.output.startsWith("Q".repeat(AGENT_STREAM_LIMITS.toolChars))).toBe(true)
  expect(shown).toEqual(direct.results())
})

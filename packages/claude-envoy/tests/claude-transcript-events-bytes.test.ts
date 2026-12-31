import { expect, test } from "bun:test"
import { appendFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamMessage,
  agentStreamFramesSubject,
} from "@legion/contracts"
import {
  AGENT_STREAM_RING_BYTES,
  type AgentStreamEvent,
  AgentStreamPublisher,
  type PositionedAgentStreamEvent,
} from "@legion/pi-shared/agent-stream"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { followClaudeTranscriptEvents } from "../src/claude-transcript-events"

const SESSION = "0c3b6f6e-0000-4000-8000-000000000001"
const STAMP = new Date(1_000).toISOString()
const temp = temporaryDirectories("claude-events-bytes-")
const { historyBytes } = AGENT_STREAM_LIMITS

const utf8 = (event: AgentStreamEvent): number => Buffer.byteLength(JSON.stringify(event))

function compactions(summaries: readonly string[], first = 0): string {
  let parent: string | null = first === 0 ? null : `summary-${first - 1}`
  return summaries
    .flatMap((summary, offset) => {
      const index = first + offset
      const boundary = {
        content: "Conversation compacted",
        parentUuid: parent,
        sessionId: SESSION,
        subtype: "compact_boundary",
        timestamp: STAMP,
        type: "system",
        uuid: `boundary-${index}`,
      }
      parent = `summary-${index}`
      const saved = {
        isCompactSummary: true,
        message: { content: summary, role: "user" },
        parentUuid: boundary.uuid,
        sessionId: SESSION,
        timestamp: STAMP,
        type: "user",
        uuid: parent,
      }
      return [boundary, saved]
    })
    .map((row) => `${JSON.stringify(row)}\n`)
    .join("")
}

async function follow(lines: string) {
  const path = join(temp(), `${SESSION}.jsonl`)
  await writeFile(path, lines)
  let at = 0
  const recorded: PositionedAgentStreamEvent[] = []
  const caughtUp = Promise.withResolvers<readonly PositionedAgentStreamEvent[]>()
  const follower = followClaudeTranscriptEvents({
    backfill: (rows) => caughtUp.resolve(rows),
    configDir: temp(),
    discover: async () => path,
    failed: () => caughtUp.reject(new Error("the follower failed")),
    place: () => {
      at += 1
      return { at }
    },
    ready: Promise.resolve(),
    record: (row) => recorded.push(row),
    sessionId: SESSION,
    warn: (warning) => caughtUp.reject(new Error(warning)),
  })
  if (follower === undefined) throw new Error("Expected a follower")
  return { backfilled: await caughtUp.promise, follower, path, recorded }
}

function shown(event: AgentStreamEvent): AgentStreamMessage[] {
  const publisher = new AgentStreamPublisher({
    now: () => 1_000,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  })
  publisher.noteViewer()
  publisher.record(agentStreamFramesSubject(SESSION), event, false, undefined)
  return publisher
    .replay(SESSION)
    .frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []))
}

function expectCutAsShown(event: AgentStreamEvent | undefined, whole: string): void {
  const original: AgentStreamEvent = {
    content: whole,
    eventKind: "compaction",
    id: "boundary-1",
    origin: "Claude Code compaction",
    role: "event",
    timestamp: Date.parse(STAMP),
  }
  if (typeof event?.content !== "string") throw new Error("Expected words")
  const { content } = event
  expect(event).toEqual({ ...original, content })
  expect(content.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true)
  const kept = content.slice(0, -AGENT_STREAM_TRUNCATION_SUFFIX.length)
  expect(whole.startsWith(kept)).toBe(true)
  const view = shown(event)
  const text = view.flatMap(({ parts }) => parts.map((part) => ("text" in part ? part.text : "")))
  expect(text.join("").length).toBeGreaterThan(historyBytes / 8)
  expect(view).toEqual(shown(original))
  expect(Buffer.byteLength(kept)).toBeLessThanOrEqual(historyBytes)
  expect(Buffer.byteLength(kept)).toBeGreaterThan(historyBytes - 4)
}

test("the events a first read finds wait within the view's budget in UTF-8 bytes, oldest dropped first", async () => {
  const summaries = Array.from(
    { length: 180 },
    (_, index) => `result ${index}${"字".repeat(8_000)}`,
  )
  expect(summaries.join("").length).toBeLessThan(AGENT_STREAM_RING_BYTES)
  expect(Buffer.byteLength(summaries.join(""))).toBeGreaterThan(AGENT_STREAM_RING_BYTES)
  const { backfilled, follower } = await follow(compactions(summaries))
  try {
    const bytes = backfilled.reduce((sum, { event }) => sum + utf8(event), 0)
    expect(bytes).toBeLessThanOrEqual(AGENT_STREAM_RING_BYTES)
    const first = 180 - backfilled.length
    expect(first).toBeGreaterThan(0)
    expect(backfilled.map(({ event }) => event.id)).toEqual(
      Array.from({ length: backfilled.length }, (_, index) => `boundary-${first + index}`),
    )
    expect(backfilled.map(({ event }) => event.content)).toEqual(summaries.slice(first))
    const older = {
      ...backfilled[0]?.event,
      content: summaries[first - 1],
      id: `boundary-${first - 1}`,
    }
    expect(bytes + utf8(older as AgentStreamEvent)).toBeGreaterThan(AGENT_STREAM_RING_BYTES)
  } finally {
    follower.stop()
  }
})

test.each([
  ["ASCII", "b".repeat(2_200_000)],
  ["non-ASCII", "字".repeat(800_000)],
])(
  "a first read cuts a %s event over the budget by itself to what a frame shows, and the view shows it as it shows the whole event",
  async (_name, whole) => {
    expect(Buffer.byteLength(whole)).toBeGreaterThan(AGENT_STREAM_RING_BYTES)
    const { backfilled, follower } = await follow(compactions(["small", whole]))
    try {
      expect(backfilled.map(({ event }) => event.id)).toEqual(["boundary-0", "boundary-1"])
      expect(backfilled[0]?.event.content).toBe("small")
      expect(backfilled.reduce((sum, { event }) => sum + utf8(event), 0)).toBeLessThanOrEqual(
        AGENT_STREAM_RING_BYTES,
      )
      expectCutAsShown(backfilled[1]?.event, whole)
    } finally {
      follower.stop()
    }
  },
)

test("an event the transcript adds after the first read is cut the same way before it is recorded", async () => {
  const whole = "b".repeat(2_200_000)
  const { follower, path, recorded } = await follow(compactions(["small"]))
  try {
    await appendFile(path, compactions([whole], 1))
    await follower.flush()
    expect(recorded.map(({ event }) => event.id)).toEqual(["boundary-1"])
    expectCutAsShown(recorded[0]?.event, whole)
  } finally {
    follower.stop()
  }
})

test("a first read drops an event whose own fields pass the budget, which the view cannot show", async () => {
  const id = "x".repeat(AGENT_STREAM_RING_BYTES)
  const row = {
    attachment: { type: "prefix_delta" },
    parentUuid: null,
    sessionId: SESSION,
    timestamp: STAMP,
    type: "attachment",
    uuid: id,
  }
  const { backfilled, follower } = await follow(`${compactions(["small"])}${JSON.stringify(row)}\n`)
  try {
    expect(backfilled.map(({ event }) => event.id)).toEqual(["boundary-0"])
    expect(
      shown({
        content: "The request prefix or system prompt changed.",
        eventKind: "notice",
        id,
        origin: "Claude Code prefix_delta",
        role: "event",
        timestamp: Date.parse(STAMP),
      }),
    ).toEqual([])
  } finally {
    follower.stop()
  }
})

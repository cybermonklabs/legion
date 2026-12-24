/**
 * What the channel server's agent stream (`../src/agent-stream-runner`) publishes for a real
 * Claude Code 2.1.310 turn whose thinking the session showed, read from the mod events that
 * session sent (`fixtures/claude-2.1.310-thinking-summaries.json`) while a viewer watched.
 * `fixtures/claude/thinking-summaries.frames.json` holds those frames and the replay a viewer that
 * reconnects is answered with, which packages/dispatch/e2e/agent-reasoning-open.e2e.ts draws.
 * `UPDATE_CLAUDE_FRAMES=1` rewrites it, and `bunx biome format --write` then lays it out as the
 * repository's formatter does, which changes no value the test compares.
 */

import { beforeAll, expect, test } from "bun:test"
import { readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamFrame,
  type AgentStreamMessage,
  type AgentStreamReplay,
} from "@legion/contracts"
import type { ModCommandInfo, ModConfigRow, ModEvent } from "../hooks/mod-protocol"
import { claudeStepStreamId } from "../src/agent-stream-claude"
import { replayRequest, running, settle, watchRequest } from "./agent-stream-harness"

const FIXTURES = join(import.meta.dir, "fixtures")
const FRAMES = join(FIXTURES, "claude", "thinking-summaries.frames.json")

interface Recording {
  readonly sessionId: string
  readonly answers: {
    readonly "session.model": string
    readonly "config.list": readonly ModConfigRow[]
    readonly "command.list": readonly ModCommandInfo[]
  }
  readonly events: readonly ModEvent[]
}

const recording: Recording = JSON.parse(
  readFileSync(join(FIXTURES, "claude-2.1.310-thinking-summaries.json"), "utf8"),
)

interface Published {
  readonly live: readonly AgentStreamFrame[]
  readonly replay: AgentStreamReplay
}

let published: Published

beforeAll(async () => {
  let clock = 1_794_614_360_000
  const host = running(undefined, recording.sessionId, { now: () => clock }, recording.answers)
  try {
    await host.control(recording.sessionId, watchRequest)
    for (const event of recording.events) {
      // The recording keeps no arrival times. One snapshot interval apart, every snapshot the mod
      // sent passes the publisher's throttle, so the live frames show the thinking as it grew.
      clock += AGENT_STREAM_LIMITS.snapshotIntervalMs
      host.mod.push(event)
      await settle()
    }
    await host.control(recording.sessionId, replayRequest, "_INBOX.thinking")
    const replay = host.answered("_INBOX.thinking")
    if (replay === undefined || "kind" in replay)
      throw new Error("the session answered the replay request with no replay")
    published = { live: host.frames(recording.sessionId), replay }
    if (process.env["UPDATE_CLAUDE_FRAMES"] === "1")
      writeFileSync(FRAMES, `${JSON.stringify(published, null, 2)}\n`)
  } finally {
    host.runner.stop()
    host.mod.close()
  }
})

function messages(frames: readonly AgentStreamFrame[]): AgentStreamMessage[] {
  return frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []))
}

test("publishes the committed frames and replay without writing a fixture during a normal run", () => {
  expect(
    published,
    "UPDATE_CLAUDE_FRAMES=1 bun test tests/claude-thinking-frames.test.ts, then bunx biome format --write tests/fixtures/claude/thinking-summaries.frames.json, rewrites the fixture",
  ).toEqual(JSON.parse(readFileSync(FRAMES, "utf8")))
})

test("each step's thinking goes out as one message whose words grow while it streams and stay once it is done", () => {
  const steps = recording.events.flatMap((event) =>
    event.kind === "step" && event.done ? [event] : [],
  )
  expect(steps).toHaveLength(2)
  for (const step of steps) {
    const words = step.parts.flatMap((part) => (part.type === "reasoning" ? [part.text] : []))
    expect(words).toHaveLength(1)
    expect(words[0]?.length).toBeGreaterThan(0)
    const sent = messages(published.live).filter(
      (message) => message.id === claudeStepStreamId(`${step.turnId}:${step.index}`),
    )
    expect(sent.at(-1)?.streaming).toBe(false)
    expect(sent.slice(0, -1).every((message) => message.streaming)).toBe(true)
    const thought = sent.map((message) =>
      message.parts.flatMap((part) => (part.type === "reasoning" ? [part.text] : [])).join(""),
    )
    expect(thought.at(-1)).toBe(words[0])
    for (const [index, text] of thought.slice(1).entries())
      expect(text.startsWith(thought[index] ?? "")).toBe(true)
    expect(new Set(thought.slice(0, -1).filter(Boolean)).size).toBeGreaterThan(1)
  }
})

test("a viewer that reconnects is answered with each message as it last went out live", () => {
  const last = new Map(messages(published.live).map((message) => [message.id, message]))
  expect(messages(published.replay.frames)).toEqual([...last.values()])
})

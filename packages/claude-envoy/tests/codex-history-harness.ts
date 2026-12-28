import { readFileSync } from "node:fs"
import { join } from "node:path"
import {
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts"
import { until } from "@legion/test-fixtures/wait"
import { startCodexAgentStream } from "../src/codex/codex-agent-stream"
import { followRollout } from "../src/codex/codex-history"
import {
  type CodexInboxItem,
  inboxContext,
  putInbox,
  recordQueued,
  takeInbox,
} from "../src/codex/codex-inbox"
import type { TranscriptFollower } from "../src/transcript-follower"
import { historyRequest, watchRequest } from "./agent-stream-harness"
import { FakeNats } from "./channel-session-harness"

export const SESSION = "codex-history"
export const NOW = 1_794_614_360_000
export const FIXTURES = join(import.meta.dir, "fixtures", "codex")
export const kinds = readFileSync(join(FIXTURES, "rollout-kinds.jsonl"), "utf8")
  .trimEnd()
  .split("\n")

export const AFTER_KINDS = Date.parse("2026-11-13T23:59:30.000Z")

export function reply(name: string, index: number): string {
  return JSON.stringify({
    timestamp: new Date(AFTER_KINDS + index).toISOString(),
    type: "response_item",
    payload: {
      type: "message",
      role: "assistant",
      id: name,
      content: [{ type: "output_text", text: `Reply ${name}: déjà vu — 返信.` }],
    },
  })
}

export function padding(count: number, from = 0): string[] {
  return Array.from({ length: count }, (_, index) => reply(`padding-${index}`, from + index))
}

export function rollout(lines: readonly string[]): string {
  return `${lines.join("\n")}\n`
}

const HOOK_ITEMS: readonly CodexInboxItem[] = [
  {
    content:
      "Mid-turn Dispatch words\nA person wrote to you from Dispatch (message quoted):\nNot an item boundary\nenvoy: is a word here\n\nThe sentence envoy: is not a card.",
    dispatchMessageId: "dispatch-hook",
  },
  {
    content:
      "envoy:\n  from: dispatch\n  dispatch:\n    type: issue.updated\n    payload:\n      issue_key: EXAMPLE-1\n      body: Mid-turn card about /work/new-project",
    eventId: "event-hook-card",
  },
]
const IDLE_ENVOY =
  "envoy:\n  from: peer-session\n  message: Idle Envoy words\n  note: sender note\n  body_note: body note"
const IDLE_DISPATCH = "Idle Dispatch words"

export async function keepDeliveries(directory: string): Promise<void> {
  for (const item of HOOK_ITEMS) await putInbox(directory, item)
  const context = inboxContext((await takeInbox(directory, "hook")).map(({ item }) => item))
  if (!kinds.some((line) => JSON.parse(line).payload.content?.[0]?.text === context)) {
    throw new Error("the hook context is not the committed rollout's")
  }
  recordQueued(directory, "01a1d759-e820-7d5e-9a41-6c0e3b2f8a17", IDLE_ENVOY, {
    content: IDLE_ENVOY,
    eventId: "event-idle",
  })
  recordQueued(directory, "01a1d759-f248-7b21-8c3d-4e5f60718293", IDLE_DISPATCH, {
    content: IDLE_DISPATCH,
    dispatchMessageId: "dispatch-idle",
    eventId: "event-send",
  })
}

export type RowFrame = Extract<AgentStreamFrame, { kind: "message" | "tool-result" }>

export function rows(frames: readonly AgentStreamFrame[]): RowFrame[] {
  return frames.filter(
    (frame): frame is RowFrame => frame.kind === "message" || frame.kind === "tool-result",
  )
}

export function keyOf(frame: RowFrame): string {
  return frame.kind === "message" ? frame.message.id : `t:${frame.result.toolCallId}`
}

export function shown(frame: RowFrame): unknown {
  return frame.kind === "message" ? frame.message : frame.result
}

export function older(pages: readonly AgentStreamHistoryPage[]): RowFrame[] {
  return pages.toReversed().flatMap((page) => rows(page.frames))
}

const MAX_PAGES = 10

export function viewer(now = NOW, codexStarted?: number) {
  const nats = new FakeNats()
  const warnings: string[] = []
  const warn = (text: string): void => {
    warnings.push(text)
  }
  const stream = startCodexAgentStream({
    connection: nats,
    now: () => now,
    sessionId: SESSION,
    warn,
    ...(codexStarted === undefined ? {} : { codexStarted }),
  })
  let follower: TranscriptFollower | undefined
  let asked = 0
  const frames = (session = SESSION): AgentStreamFrame[] =>
    nats.published
      .filter((entry) => entry.subject === agentStreamFramesSubject(session))
      .map((entry) => JSON.parse(new TextDecoder().decode(entry.data)))
  const send = (body: object, reply: string, session = SESSION): void =>
    nats.emit(agentStreamControlSubject(session), JSON.stringify(body), reply)
  const ask = async <T>(body: object, session = SESSION): Promise<T> => {
    asked += 1
    const reply = `_INBOX.${asked}`
    send(body, reply, session)
    return JSON.parse(await until(`the answer on ${reply}`, () => nats.repliesOn(reply)[0]))
  }
  return {
    nats,
    stream,
    warnings,
    frames,
    send,
    ask,
    async follow(path: string, stateDirectory: string, sessionId = SESSION): Promise<void> {
      follower?.stop()
      const following = followRollout({
        path,
        pollMs: 20,
        sessionId,
        stateDirectory,
        stream,
        warn,
      })
      follower = following
      await following.read()
    },
    async read(): Promise<void> {
      await follower?.read()
    },
    async watch(session = SESSION): Promise<void> {
      nats.emit(agentStreamControlSubject(session), JSON.stringify(watchRequest))
      await until(`a viewer watches ${session}`, () =>
        frames(session).some((frame) => frame.kind === "settings"),
      )
    },
    async pages(
      before: string | null | undefined,
      session = SESSION,
    ): Promise<AgentStreamHistoryPage[]> {
      const read: AgentStreamHistoryPage[] = []
      for (let cursor = before; typeof cursor === "string"; ) {
        if (read.length === MAX_PAGES) throw new Error(`more than ${MAX_PAGES} pages`)
        const page = await ask<AgentStreamHistoryPage>(historyRequest(cursor), session)
        read.push(page)
        cursor = page.earlier
      }
      return read
    },
    async stop(): Promise<void> {
      follower?.stop()
      stream.stop()
      await nats.close()
    },
  }
}

export const RUNNING_OUTPUT =
  "Chunk ID: 7c1e2a\nWall time: 10.0012 seconds\nProcess running with session ID 7\nOriginal token count: 4\nOutput:\nrunning 12 tests\n"

export function callPartIn(frames: readonly RowFrame[], callId: string) {
  for (const frame of frames.toReversed()) {
    if (frame.kind !== "message") continue
    const part = frame.message.parts.find(
      (each) => each.type === "tool-call" && each.toolCallId === callId,
    )
    if (part?.type === "tool-call") return part
  }
  return undefined
}

export function callStatusIn(frames: readonly RowFrame[], callId: string): string | undefined {
  return callPartIn(frames, callId)?.status
}

export function resultStatusIn(frames: readonly RowFrame[], callId: string): string | undefined {
  const frame = frames.findLast(
    (each) => each.kind === "tool-result" && each.result.toolCallId === callId,
  )
  return frame?.kind === "tool-result" ? frame.result.status : undefined
}

export const INTERRUPT = readFileSync(join(FIXTURES, "rollout-0.171.0-interrupt.jsonl"), "utf8")
  .trimEnd()
  .split("\n")
export const ENDED_COMMAND = "call_vCGvArBTRMe34oRM15TC0Anu"
export const ENDED_POLL = "call_75cCV4VK0CstipqJkZHBPZI8"
export const CUT_COMMAND = "call_OXGynW24ASmD6xNOVaR70dCj"
export const CUT_POLL = "call_VSy2cRmVByMg2wHf7fk1GtQo"

export const NEAR_STOPPED_OUTPUTS = [
  ["write_stdin", "aborted by the user after 45.0s"],
  ["write_stdin", "aborted by user after 45s"],
  ["write_stdin", "Aborted by user after 45.0s"],
  ["write_stdin", "aborted by user after 45.0s, then resumed"],
  ["exec_command", "Wall time: 45 seconds\naborted by user"],
  ["write_stdin", "aborted before dispatch."],
] as const

export function interruptWith(output: string, toolName = "write_stdin"): string[] {
  return INTERRUPT.map((raw) => {
    const line = JSON.parse(raw)
    if (line.payload.call_id !== CUT_POLL) return raw
    if (line.payload.type === "function_call_output") {
      return JSON.stringify({ ...line, payload: { ...line.payload, output } })
    }
    return line.payload.type === "function_call"
      ? JSON.stringify({ ...line, payload: { ...line.payload, name: toolName } })
      : raw
  })
}

export const OTHER_STOPPED_OUTPUTS = [
  ["exec_command", "Wall time: 45.0 seconds\naborted by user"],
  ["write_stdin", "aborted before dispatch"],
] as const

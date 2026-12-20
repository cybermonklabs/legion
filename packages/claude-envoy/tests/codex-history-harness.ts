/**
 * What `codex-history.test.ts` and `codex-subagent-pages.test.ts` share: a Codex host's live view
 * that follows a rollout as the server does and answers its control subject, the committed
 * rollout and the lines written after it, the deliveries its inbox keeps, and the readers of the
 * frames the host publishes.
 */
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
import type { TranscriptFollower } from "../src/codex/codex-transcript"
import { historyRequest, watchRequest } from "./agent-stream-harness"
import { FakeNats } from "./channel-session-harness"

export const SESSION = "codex-history"
/** The hosts' clock: a viewer's watch never runs out within a test. */
export const NOW = 1_794_614_360_000
export const FIXTURES = join(import.meta.dir, "fixtures", "codex")
export const kinds = readFileSync(join(FIXTURES, "rollout-kinds.jsonl"), "utf8")
  .trimEnd()
  .split("\n")

/** When the rows after the committed rollout start: after its last line. */
export const AFTER_KINDS = Date.parse("2026-11-13T23:59:30.000Z")

/** An assistant reply, `name`, the `index`th dated line after the committed rollout. Its words
 *  hold characters of two and three bytes, so a line's place in bytes is not its place in
 *  characters. */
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

/** `count` replies after the committed rollout, from its `from`th dated line. */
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

/** Keeps in the inbox `directory` what the plugin keeps when it delivers the committed rollout's
 *  messages, as codex-conversation-kinds.test.ts does: the hook context of `inbox-wrapper`, and
 *  the two lines it queued while the session was idle, under the client ids those lines carry. */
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

/** The row a frame shows, as the page keys it. */
export function keyOf(frame: RowFrame): string {
  return frame.kind === "message" ? frame.message.id : `t:${frame.result.toolCallId}`
}

/** What a frame shows of its row: everything but the frame's own number on the wire. */
export function shown(frame: RowFrame): unknown {
  return frame.kind === "message" ? frame.message : frame.result
}

/** The rows of `pages`, the first page newest, oldest first. */
export function older(pages: readonly AgentStreamHistoryPage[]): RowFrame[] {
  return pages.toReversed().flatMap((page) => rows(page.frames))
}

/** A page count no rollout here reaches: past it a cursor repeats. */
const MAX_PAGES = 10

/** A Codex host's live view on a fake NATS connection, which follows a rollout as the server does
 *  (`followRollout`) and answers its control subject; its process began to follow the session at
 *  `now`, and the Codex process it serves started at `codexStarted`, where that is given. */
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
    /** Follows the rollout at `path` of the session `sessionId`, whose inbox is under the plugin
     *  state directory `stateDirectory`, from its first line, after the one it followed, as the
     *  server does at a `/new`, and waits until it has read all of it. */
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
    /** Waits until the follower has read what is in its rollout now. */
    async read(): Promise<void> {
      await follower?.read()
    },
    async watch(session = SESSION): Promise<void> {
      nats.emit(agentStreamControlSubject(session), JSON.stringify(watchRequest))
      await until(`a viewer watches ${session}`, () =>
        frames(session).some((frame) => frame.kind === "settings"),
      )
    },
    /** Each page of older rows from the cursor `before` on, until a page names no cursor. */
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

/** The output Codex gives `exec_command` while its process runs on: its header, with the
 *  process's session id above `Output:` (core/src/tools/context.rs:555-577 at rust-v0.171.0). */
export const RUNNING_OUTPUT =
  "Chunk ID: 7c1e2a\nWall time: 10.0012 seconds\nProcess running with session ID 7\nOriginal token count: 4\nOutput:\nrunning 12 tests\n"

/** The part of the call `callId` in the last frame of `frames` that holds it. */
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

/** The status the part of the call `callId` goes out with in the last frame of `frames` that
 *  holds it. */
export function callStatusIn(frames: readonly RowFrame[], callId: string): string | undefined {
  return callPartIn(frames, callId)?.status
}

/** The status of the result of the call `callId` in the last frame of `frames` that holds it. */
export function resultStatusIn(frames: readonly RowFrame[], callId: string): string | undefined {
  const frame = frames.findLast(
    (each) => each.kind === "tool-result" && each.result.toolCallId === callId,
  )
  return frame?.kind === "tool-result" ? frame.result.status : undefined
}

/**
 * Two turns of a recorded Codex 0.171.0 session. In the first, `exec_command` runs a command on
 * (`ENDED_COMMAND`) and a `write_stdin` (`ENDED_POLL`) waits for it until it ends. In the second
 * (from line 23), another command runs on (`CUT_COMMAND`), the person's stop cuts the
 * `write_stdin` that polls it (`CUT_POLL`), whose output Codex writes as `aborted by user after
 * 45.0s` (line 35), and ends the turn (`turn_aborted`, line 38); that command ends at the last
 * line.
 */
export const INTERRUPT = readFileSync(join(FIXTURES, "rollout-0.171.0-interrupt.jsonl"), "utf8")
  .trimEnd()
  .split("\n")
export const ENDED_COMMAND = "call_vCGvArBTRMe34oRM15TC0Anu"
export const ENDED_POLL = "call_75cCV4VK0CstipqJkZHBPZI8"
export const CUT_COMMAND = "call_OXGynW24ASmD6xNOVaR70dCj"
export const CUT_POLL = "call_VSy2cRmVByMg2wHf7fk1GtQo"

/** Outputs close to those Codex writes for a call a stop cut, but not them, each with the tool
 *  whose form it is close to: other words, no decimal, a capital, those words with more after
 *  them, an `exec_command`'s wall time with no decimal, and a full stop after `aborted before
 *  dispatch`. */
export const NEAR_STOPPED_OUTPUTS = [
  ["write_stdin", "aborted by the user after 45.0s"],
  ["write_stdin", "aborted by user after 45s"],
  ["write_stdin", "Aborted by user after 45.0s"],
  ["write_stdin", "aborted by user after 45.0s, then resumed"],
  ["exec_command", "Wall time: 45 seconds\naborted by user"],
  ["write_stdin", "aborted before dispatch."],
] as const

/** `INTERRUPT` with the cut call's output (line 35) written as `output` and its tool named
 *  `toolName`, whose default is the recorded call's own. */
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

/** The other outputs Codex writes for a stopped call (core/src/tools/parallel.rs:516-524 at
 *  rust-v0.171.0), with the tool that writes each form. */
export const OTHER_STOPPED_OUTPUTS = [
  ["exec_command", "Wall time: 45.0 seconds\naborted by user"],
  ["write_stdin", "aborted before dispatch"],
] as const

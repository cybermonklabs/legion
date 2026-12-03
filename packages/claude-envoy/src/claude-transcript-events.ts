import { AGENT_STREAM_LIMITS, capAgentStreamText } from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import type {
  AgentStreamEvent,
  AgentStreamPosition,
  PositionedAgentStreamEvent,
} from "@legion/pi-shared/agent-stream"
import { followTranscript, type TranscriptFollower } from "./codex/codex-transcript"
import { waitForTranscript } from "./legion-claim"

// Only Claude's own runtime UUID can name a file, not a fixed Envoy identity or a path.
const SESSION_UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

const ATTACHMENT_NAMES: Readonly<Record<string, string>> = {
  agent_listing_delta: "agent list change",
  date: "date context",
  deferred_tools_delta: "tool list change",
  environment: "environment context",
  mcp_instructions_delta: "MCP instructions change",
  model: "model identity",
  remote_session_change: "remote session change",
  session_context: "session context",
  skill_listing: "skill list change",
  total_tokens_reminder: "token count",
}

/** A guarded attachment sometimes also appears as a mod notice or delivery. */
export function isSupplementalAttachment(name: string | undefined): boolean {
  return (
    name !== undefined &&
    (name === "hook_additional_context" || Object.hasOwn(ATTACHMENT_NAMES, name))
  )
}

function fields(value: unknown): Record<string, unknown> | undefined {
  return value !== null && typeof value === "object"
    ? (value as Record<string, unknown>)
    : undefined
}

/** Project only main-loop events whose conversation record is not supplied by the mod. */
function readEvent(
  row: Record<string, unknown>,
  id: string,
  timestamp: number,
): AgentStreamEvent | undefined {
  const base = { role: "event", id, timestamp } as const

  if (row["type"] === "user") {
    // Claude persists the input to the follow-up turn here. The raw queue and SDK notice are
    // transport records of the same event. A person can type the same words, but not this origin.
    const message = fields(row["message"])
    if (
      row["promptSource"] === "system" &&
      row["turnOrigin"] === "task_notification" &&
      fields(row["origin"])?.["kind"] === "task-notification" &&
      message?.["role"] === "user" &&
      typeof message["content"] === "string"
    ) {
      // The other fields in this wrapper are task bookkeeping, including a local output path.
      const summary = /^<summary>([^\r\n]*)<\/summary>\r?$/m.exec(message["content"])?.[1]
      return {
        ...base,
        origin: "Claude Code task notification",
        ...(summary !== undefined && {
          content: capAgentStreamText(summary, AGENT_STREAM_LIMITS.partChars),
        }),
      }
    }
    return undefined
  }

  if (row["type"] === "system" && row["subtype"] === "compact_boundary") {
    // Do not expose the compacted transcript or the separate summary prompt.
    return { ...base, origin: "Claude Code compaction" }
  }
  if (row["type"] !== "attachment") return undefined
  const attachment = fields(row["attachment"])
  const type = attachment?.["type"]
  if (attachment === undefined || typeof type !== "string") return undefined
  if (type === "hook_additional_context") {
    // hookName can contain a path or command. Only the host's hook event name goes on the wire.
    const event = attachment["hookEvent"]
    const hook =
      typeof event === "string" && /^[A-Za-z][A-Za-z0-9]{0,63}$/.test(event) ? ` ${event}` : ""
    return { ...base, origin: `Claude Code${hook} hook context` }
  }
  const name = Object.hasOwn(ATTACHMENT_NAMES, type) ? ATTACHMENT_NAMES[type] : undefined
  if (name === undefined) return undefined
  // The other allowed attachments carry model-only data, including some private file or tool
  // metadata. A label is enough to show what entered the conversation without copying that data.
  const text = type === "model" || type === "total_tokens_reminder" ? attachment["text"] : undefined
  return {
    ...base,
    origin: `Claude Code ${name}`,
    ...(typeof text === "string" && {
      content: capAgentStreamText(text, AGENT_STREAM_LIMITS.partChars),
    }),
  }
}

export interface ClaudeTranscriptFollower {
  /** Cancel discovery as well as an open file follower. */
  stop(): void
  /** Read through the current journal head once discovery and initial catch-up have finished. */
  flush(): Promise<void> | undefined
}

export function followClaudeTranscriptEvents(
  configDir: string,
  sessionId: string,
  place: (uuid: string, sortAt: number) => AgentStreamPosition | undefined,
  record: (row: PositionedAgentStreamEvent) => void,
  backfill: (rows: readonly PositionedAgentStreamEvent[]) => void,
  warn: (message: string) => void,
  discover: typeof waitForTranscript = waitForTranscript,
): ClaudeTranscriptFollower | undefined {
  if (!SESSION_UUID.test(sessionId)) return undefined
  const abort = new AbortController()
  let follower: TranscriptFollower | undefined
  let sortAt = Number.NEGATIVE_INFINITY
  let initial: Map<string, PositionedAgentStreamEvent> | undefined = new Map()
  void discover(configDir, sessionId, abort.signal)
    .then((path) => {
      if (abort.signal.aborted) return
      follower = followTranscript(
        path,
        (line) => {
          if (abort.signal.aborted) return
          let raw: unknown
          try {
            raw = JSON.parse(line)
          } catch {
            return
          }
          const row = fields(raw)
          if (
            row === undefined ||
            row["sessionId"] !== sessionId ||
            row["isSidechain"] === true ||
            row["agentId"] !== undefined ||
            typeof row["timestamp"] !== "string"
          ) {
            return
          }
          const timestamp = Date.parse(row["timestamp"])
          if (!Number.isFinite(timestamp)) return
          sortAt = Math.max(sortAt, timestamp)
          const id = row["uuid"]
          if (typeof id !== "string" || id === "") return
          // `place` is called in file order for every candidate, even when no event is exposed.
          const position = place(id, sortAt)
          if (position === undefined) return
          const event = readEvent(row, id, timestamp)
          if (event === undefined) return
          if (initial === undefined) {
            record({ event, position })
            return
          }
          if (initial.has(event.id)) return
          initial.set(event.id, { event, position })
          if (initial.size > AGENT_STREAM_LIMITS.historyMessages) {
            const oldest = initial.keys().next()
            if (!oldest.done) initial.delete(oldest.value)
          }
        },
        {
          name: "Claude Code",
          warn: (message) => {
            if (!abort.signal.aborted) warn(message)
          },
        },
      )
      return follower.caughtUp.then(() => {
        if (abort.signal.aborted || initial === undefined) return
        const caughtUp = [...initial.values()]
        initial = undefined
        backfill(caughtUp)
      })
    })
    .catch((error: unknown) => {
      if (!abort.signal.aborted) {
        warn(`could not find this Claude Code session's transcript: ${messageFor(error)}`)
      }
    })
  return {
    stop() {
      initial = undefined
      abort.abort()
      follower?.stop()
    },
    flush: () => (initial === undefined ? follower?.flush() : undefined),
  }
}

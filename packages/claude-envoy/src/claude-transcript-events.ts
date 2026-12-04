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
  invoked_skills: "invoked skills",
  mcp_instructions_delta: "MCP instructions change",
  model: "model identity",
  remote_session_change: "remote session change",
  session_context: "session context",
  skill_listing: "skill list change",
  task_reminder: "task reminder",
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

/** The outer journal row keeps the words Claude rendered separately from attachment metadata. */
function renderedText(value: unknown): string | undefined {
  if (!Array.isArray(value)) return undefined
  const { partChars } = AGENT_STREAM_LIMITS
  let content = ""
  for (const block of value as readonly unknown[]) {
    const text = fields(block)?.["content"]
    if (typeof text !== "string" || text === "") continue
    if (content !== "") content += "\n"
    content += capAgentStreamText(text, partChars - content.length)
    if (content.length >= partChars) break
  }
  return content === "" ? undefined : content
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

  if (row["type"] !== "attachment") return undefined
  const attachment = fields(row["attachment"])
  const type = attachment?.["type"]
  if (attachment === undefined || typeof type !== "string") return undefined
  let origin: string
  if (type === "hook_additional_context") {
    // hookName can contain a path or command. Only the host's hook event name goes on the wire.
    const event = attachment["hookEvent"]
    const hook =
      typeof event === "string" && /^[A-Za-z][A-Za-z0-9]{0,63}$/.test(event) ? ` ${event}` : ""
    origin = `Claude Code${hook} hook context`
  } else {
    const name = Object.hasOwn(ATTACHMENT_NAMES, type) ? ATTACHMENT_NAMES[type] : undefined
    if (name === undefined) return undefined
    origin = `Claude Code ${name}`
  }
  const rendered = renderedText(row["rendered"])
  if (rendered !== undefined) return { ...base, origin, content: rendered }
  // Older model and token records can keep the words themselves in the attachment.
  const text = type === "model" || type === "total_tokens_reminder" ? attachment["text"] : undefined
  return {
    ...base,
    origin,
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
  let compaction: PositionedAgentStreamEvent | undefined
  const emit = (row: PositionedAgentStreamEvent): void => {
    if (initial === undefined) {
      record(row)
      return
    }
    const { id } = row.event
    if (initial.has(id)) return
    initial.set(id, row)
    if (initial.size > AGENT_STREAM_LIMITS.historyMessages) {
      const oldest = initial.keys().next()
      if (!oldest.done) initial.delete(oldest.value)
    }
  }
  const finishCompaction = (text?: string): void => {
    if (compaction === undefined) return
    const { event, position } = compaction
    compaction = undefined
    const content =
      text === undefined ? undefined : capAgentStreamText(text, AGENT_STREAM_LIMITS.partChars)
    emit({ event: content === undefined ? event : { ...event, content }, position })
  }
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
          if (row["type"] === "user" && row["isCompactSummary"] === true) {
            if (compaction !== undefined && row["parentUuid"] === compaction.event.id) {
              const message = fields(row["message"])
              const text = message?.["content"]
              if (message?.["role"] === "user" && typeof text === "string") finishCompaction(text)
            }
            return
          }
          if (row["type"] === "system" && row["subtype"] === "compact_boundary") {
            if (compaction?.event.id === id) return
            finishCompaction()
            // Claude writes the summary separately. Publish once, with the boundary's position
            // and timestamp, even when the summary is written later or stamped earlier.
            compaction = {
              event: { id, origin: "Claude Code compaction", role: "event", timestamp },
              position,
            }
            return
          }
          if (compaction !== undefined && row["parentUuid"] === compaction.event.id) {
            finishCompaction()
          }
          const event = readEvent(row, id, timestamp)
          if (event !== undefined) emit({ event, position })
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
      compaction = undefined
      abort.abort()
      follower?.stop()
    },
    flush: () => (initial === undefined ? follower?.flush() : undefined),
  }
}

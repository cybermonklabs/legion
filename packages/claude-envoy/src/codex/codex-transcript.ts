import { createHash } from "node:crypto"
import { type FSWatcher, watch } from "node:fs"
import { open } from "node:fs/promises"
import { join } from "node:path"
import { PICTURE_PLACEHOLDER } from "@legion/contracts"
import { envoyCardEvent } from "../envoy-card-event"
import { readInboxContext } from "./codex-inbox"
import { threadIdShape } from "./codex-thread-id"

/**
 * What a Codex session's transcript says, one line at a time.
 *
 * Codex appends each session to one JSON-lines file as it runs (`<Codex home>/sessions/<date>/
 * rollout-<time>-<session id>.jsonl`; every hook is handed its path as `transcript_path`). Each
 * line is `{timestamp, ordinal?, type, payload}`. Model-facing response items, inter-agent
 * messages and compaction summaries become conversation rows, including runtime instructions
 * and hook deliveries. A person's turn comes from a completed UserMessage that is neither an Envoy
 * card nor a realtime delegation, or from a Dispatch message the plugin's hook delivered. Turn
 * boundaries and settings update session state; bookkeeping and the system prompt never become
 * rows.
 * Unknown response kinds are ignored. Measured on Codex CLI 0.154.0.
 */
export type CodexTranscriptEvent =
  | { readonly kind: "turn-started"; readonly turnId: string; readonly at: number }
  | { readonly kind: "turn-ended"; readonly turnId: string | undefined; readonly at: number }
  | { readonly kind: "paths"; readonly values: readonly unknown[] }
  | {
      readonly kind: "settings"
      readonly model: string
      readonly effort: string | null
      readonly at: number
    }
  | {
      readonly kind: "user"
      readonly id: string
      readonly text: string
      readonly at: number
      readonly dispatchMessageId?: string
    }
  | {
      readonly kind: "event"
      readonly id: string
      readonly origin: string
      readonly content?: string
      readonly card?: true
      readonly at: number
    }
  | { readonly kind: "assistant"; readonly id: string; readonly text: string; readonly at: number }
  | { readonly kind: "reasoning"; readonly id: string; readonly text: string; readonly at: number }
  | {
      readonly kind: "tool-call"
      readonly id: string
      readonly callId: string
      readonly name: string
      readonly arguments: string
      readonly at: number
    }
  | {
      readonly kind: "tool-result"
      readonly callId: string
      readonly output: string
      readonly at: number
    }

type Json = Record<string, unknown>

function record(value: unknown): Json | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Json)
    : undefined
}

function text(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined
}

function contentText(content: unknown): string {
  if (typeof content === "string") return content
  if (!Array.isArray(content)) return ""
  const pieces: string[] = []
  for (const part of content) {
    const piece = text(record(part)?.["text"])
    if (piece !== undefined) pieces.push(piece)
  }
  return pieces.join("\n")
}

/** A tool call's output as text: Codex writes a string, or a list of content parts. */
function outputText(output: unknown): string {
  if (typeof output === "string") return output
  const asRecord = record(output)
  if (asRecord !== undefined) return contentText(asRecord["content"] ?? asRecord["body"])
  return contentText(output)
}

function lineTime(line: Json, fallback: number): number {
  const stamp = text(line["timestamp"])
  const parsed = stamp === undefined ? Number.NaN : Date.parse(stamp)
  return Number.isFinite(parsed) ? parsed : fallback
}

/** Codex's content annotations are positional, one kind per content item. */
function contentKinds(payload: Json): string[] | undefined {
  const kinds = record(payload["internal_chat_message_metadata_passthrough"])?.[
    "content_item_kinds"
  ]
  return Array.isArray(kinds)
    ? kinds.filter((kind): kind is string => typeof kind === "string")
    : undefined
}

function contextOrigin(kind: string): string {
  switch (kind) {
    case "environments.environment_context":
      return "Codex environment"
    case "agents_md.instructions":
      return "Codex AGENTS.md instructions"
    case "shell.user_command":
      return "Codex shell command"
    case "generic.turn_aborted":
      return "Codex turn interrupted"
    case "multi_agent.subagent_notification":
    case "multi_agent.inter_agent_message":
    case "multi_agent.inter_agent_completion_message":
      return "Codex agent message"
    case "compaction.summary":
      return "Codex compaction"
    default:
      return "Codex context"
  }
}

/** The legacy text matchers in Codex core/src/context/contextual_user_message.rs (0.154.0).
 *  Unmatched text is left to item_completed/UserMessage, not guessed to be context. */
function legacyContextOrigin(words: string): string | undefined {
  const trimmed = words.trim()
  const lower = trimmed.toLowerCase()
  const marked: readonly [string, string, string][] = [
    ["# agents.md instructions", "</instructions>", "Codex AGENTS.md instructions"],
    ["<environment_context>", "</environment_context>", "Codex environment"],
    ["<user_shell_command>", "</user_shell_command>", "Codex shell command"],
    ["<turn_aborted>", "</turn_aborted>", "Codex turn interrupted"],
    ["<subagent_notification>", "</subagent_notification>", "Codex agent message"],
    ["<recommended_plugins>", "</recommended_plugins>", "Codex context"],
    ["<skill>", "</skill>", "Codex context"],
  ]
  for (const [start, end, origin] of marked) {
    if (lower.startsWith(start) && lower.endsWith(end)) return origin
  }
  if (/^<hook_prompt\s+hook_run_id="[^"]*[^\s"][^"]*">[\s\S]*<\/hook_prompt>$/.test(trimmed)) {
    return "Codex hook prompt"
  }
  const external = /^<external_([^>]+)>/.exec(trimmed)
  if (external !== null && trimmed.endsWith(`</external_${external[1]}>`)) return "Codex context"
  if (
    /^<codex_internal_context source="[a-z][a-z0-9_]*">[\s\S]*<\/codex_internal_context>$/.test(
      trimmed,
    ) ||
    (trimmed.startsWith("<goal_context>") && trimmed.endsWith("</goal_context>")) ||
    trimmed.startsWith(
      "Warning: The maximum number of unified exec processes you can keep open is",
    ) ||
    (trimmed.startsWith("Warning: apply_patch was requested via ") &&
      trimmed.endsWith("Use the apply_patch tool instead of exec_command.")) ||
    trimmed.startsWith("Warning: Your account was flagged for potentially high-risk cyber activity")
  ) {
    return "Codex context"
  }
  return undefined
}

function agentOrigin(author: unknown): string {
  return typeof author === "string" && author !== ""
    ? `Codex agent message from ${author}`
    : "Codex agent message"
}

/** Codex 0.154.0 submits a realtime conversation's handoff to the agent as typed user input
 *  (core/src/session/turn_input.rs `route_realtime_text_input`), so its completed UserMessage is
 *  the whole `RealtimeDelegation` block (core/src/context/realtime_delegation.rs), not the person's
 *  words. */
function isRealtimeDelegation(words: string): boolean {
  const trimmed = words.trim()
  return trimmed.startsWith("<realtime_delegation>") && trimmed.endsWith("</realtime_delegation>")
}

/** The Envoy card `card` that the words `words` hold, as the row it becomes. */
function cardEvent(
  card: { readonly origin: string; readonly content: string | undefined },
  words: string,
  id: string,
  at: number,
): CodexTranscriptEvent {
  return { at, card: true, content: card.content ?? words, id, kind: "event", origin: card.origin }
}

/** Each message of a hook's context as its row, or undefined where `words` is no hook context. */
function inboxEvents(words: string, id: string, at: number): CodexTranscriptEvent[] | undefined {
  return readInboxContext(words)?.map((item, index): CodexTranscriptEvent => {
    const itemId = `${id}:${index}`
    if (item.dispatchMessageId !== undefined) {
      return {
        at,
        dispatchMessageId: item.dispatchMessageId,
        id: itemId,
        kind: "user",
        text: item.content,
      }
    }
    const card = envoyCardEvent(item.content)
    return card === undefined
      ? { at, content: item.content, id: itemId, kind: "event", origin: "Codex hook" }
      : cardEvent(card, item.content, itemId, at)
  })
}

/** Whether a context item holds the model's base or personality prompt: by its own kind, or, on
 *  a rollout with no kinds, by the tag Codex renders it in. Codex writes those tags only in
 *  developer messages (core/src/context/model_switch_instructions.rs:22-24,
 *  personality_spec_instructions.rs:20-22), so in a user item they are a person's words. */
function holdsPrompt(role: "developer" | "user", words: string, kind: string | undefined): boolean {
  const start = words.trimStart()
  return (
    kind === "model.base_instructions" ||
    kind === "model_switch.instructions" ||
    kind === "personality.spec_instructions" ||
    (role === "developer" &&
      (start.startsWith("<model_switch>") || start.startsWith("<personality_spec>")))
  )
}

/** A developer or user message's rows: one per content item, in the message's order, each judged
 *  by its own kind. Codex writes one kind per item (core/src/context_manager/updates.rs:12-30) and
 *  puts several items in one message: a full context render writes most of its developer items as
 *  one message, giving a few their own, and all its user items as another
 *  (core/src/session/mod.rs:4114-4157), and a turn's world-state changes merge each run of items
 *  of one role into one message (updates.rs:32-60).
 *  - A `user.` item is the person's own input, as Codex itself reads it
 *    (core/src/context_manager/history_user_authorization.rs:69-73), and its completed
 *    UserMessage is its row. A `user.audio` item is the person's sound, which has no text and so
 *    no row, or the text Codex puts in its place when it could not prepare it
 *    (utils/audio/src/lib.rs:90-101), which shows as Codex context.
 *  - An item that holds a prompt shows only its heading.
 *  - A developer item is a hook's context or Codex instructions, split into the plugin's inbox
 *    messages where it holds them. A user item is named by its kind, or, where Codex wrote none or
 *    `unknown` (a hook prompt in 0.154.0), by Codex's own text matchers.
 *  A message of one item keeps the message's id; a bundle's item is `<id>:<its place>`. */
function contextEvents(
  role: "developer" | "user",
  content: unknown,
  kinds: readonly string[] | undefined,
  id: string,
  at: number,
): CodexTranscriptEvent[] {
  const items: readonly unknown[] =
    typeof content === "string" ? [{ text: content }] : Array.isArray(content) ? content : []
  return items.flatMap((item, index): CodexTranscriptEvent[] => {
    const kind = kinds?.[index]
    if (kind?.startsWith("user.") && kind !== "user.audio") return []
    const words = text(record(item)?.["text"])
    if (words === undefined) return []
    const itemId = items.length === 1 ? id : `${id}:${index}`
    if (holdsPrompt(role, words, kind)) {
      return [{ at, id: itemId, kind: "event", origin: "Codex instructions changed" }]
    }
    if (role === "developer") {
      const origin = kind === "hooks.additional_context" ? "Codex hook" : "Codex instructions"
      return (
        inboxEvents(words, itemId, at) ?? [
          { at, content: words, id: itemId, kind: "event", origin },
        ]
      )
    }
    const origin =
      kind === undefined || kind === "unknown" ? legacyContextOrigin(words) : contextOrigin(kind)
    return origin === undefined ? [] : [{ at, content: words, id: itemId, kind: "event", origin }]
  })
}

export function transcriptEvents(raw: string, now: number = Date.now()): CodexTranscriptEvent[] {
  let parsed: unknown
  try {
    parsed = JSON.parse(raw)
  } catch {
    return []
  }
  const line = record(parsed)
  const payload = record(line?.["payload"])
  if (line === undefined || payload === undefined) return []
  const at = lineTime(line, now)
  // No process-local counter or clock enters an identity, including on old, unnumbered rollouts.
  let entryId = text(payload["id"])
  const id = (): string =>
    (entryId ??=
      typeof line["ordinal"] === "number"
        ? `codex-line-${line["ordinal"]}`
        : `codex-${text(line["timestamp"]) ?? "undated"}-${createHash("sha256").update(raw).digest("hex").slice(0, 16)}`)
  const event = (origin: string, content?: string): CodexTranscriptEvent[] => [
    { at, id: id(), kind: "event", origin, ...(content === undefined ? {} : { content }) },
  ]
  const kind = text(payload["type"])
  switch (line["type"]) {
    case "session_meta":
      return [{ kind: "paths", values: [payload["cwd"]] }]
    case "event_msg": {
      if (kind === "task_started") {
        const turnId = text(payload["turn_id"])
        return turnId === undefined ? [] : [{ at, kind: "turn-started", turnId }]
      }
      if (kind === "task_complete" || kind === "turn_aborted") {
        return [{ at, kind: "turn-ended", turnId: text(payload["turn_id"]) }]
      }
      if (kind === "item_completed") {
        const item = record(payload["item"])
        if (item?.["type"] !== "UserMessage") return []
        const itemId = text(item["id"]) ?? id()
        const words = contentText(item["content"])
        if (isRealtimeDelegation(words)) {
          return [
            { at, content: words, id: itemId, kind: "event", origin: "Codex realtime delegation" },
          ]
        }
        const card = envoyCardEvent(words)
        return card === undefined
          ? [{ at, id: itemId, kind: "user", text: words }]
          : [cardEvent(card, words, itemId, at)]
      }
      return []
    }
    case "turn_context": {
      const paths: CodexTranscriptEvent = {
        kind: "paths",
        values: [
          payload["cwd"],
          ...(Array.isArray(payload["workspace_roots"]) ? payload["workspace_roots"] : []),
        ],
      }
      const model = text(payload["model"])
      if (model === undefined) return [paths]
      const settings = record(record(payload["collaboration_mode"])?.["settings"])
      const effort = text(settings?.["reasoning_effort"]) ?? text(payload["effort"]) ?? null
      return [paths, { at, effort, kind: "settings", model }]
    }
    case "inter_agent_communication":
      return event(agentOrigin(payload["author"]), text(payload["content"]))
    case "compacted":
      return event("Codex compaction", text(payload["message"]))
    case "response_item": {
      if (kind === "message") {
        const kinds = contentKinds(payload)
        const role = payload["role"]
        if (role === "developer" || role === "user") {
          return contextEvents(role, payload["content"], kinds, id(), at)
        }
        if (role !== "assistant") return []
        const words = contentText(payload["content"])
        if (
          kinds?.some(
            (kind) =>
              kind === "multi_agent.inter_agent_message" ||
              kind === "multi_agent.inter_agent_completion_message",
          )
        ) {
          return event(agentOrigin(payload["author"]), words)
        }
        return [{ at, id: id(), kind: "assistant", text: words }]
      }
      if (kind === "agent_message") {
        return event(agentOrigin(payload["author"]), contentText(payload["content"]))
      }
      if (kind === "compaction" || kind === "compaction_summary" || kind === "context_compaction") {
        return event("Codex compaction")
      }
      if (kind === "configuration_update") {
        const effort = text(record(payload["reasoning"])?.["effort"])
        return event(
          "Codex configuration update",
          effort === undefined ? undefined : `Reasoning effort: ${effort}`,
        )
      }
      if (kind === "reasoning") {
        const summary = contentText(payload["summary"])
        return summary === "" ? [] : [{ at, id: id(), kind: "reasoning", text: summary }]
      }
      if (kind === "function_call" || kind === "custom_tool_call") {
        const callId = text(payload["call_id"])
        if (callId === undefined) return []
        const args = payload["arguments"] ?? payload["input"]
        return [
          {
            arguments: typeof args === "string" ? args : JSON.stringify(args ?? {}),
            at,
            callId,
            id: id(),
            kind: "tool-call",
            name: text(payload["name"]) ?? "tool",
          },
        ]
      }
      if (
        kind === "local_shell_call" ||
        kind === "tool_search_call" ||
        kind === "web_search_call" ||
        kind === "image_generation_call"
      ) {
        const args =
          kind === "tool_search_call"
            ? { execution: payload["execution"], arguments: payload["arguments"] }
            : kind === "image_generation_call"
              ? { revised_prompt: payload["revised_prompt"] }
              : payload["action"]
        const callId = text(payload["call_id"]) ?? id()
        const call: CodexTranscriptEvent = {
          arguments: JSON.stringify(args ?? {}),
          at,
          callId,
          id: id(),
          kind: "tool-call",
          name: kind.slice(0, -"_call".length),
        }
        // A hosted call is one rollout item that holds its own outcome; a shell or search call's
        // output is an item of its own, read below.
        if (kind === "web_search_call") {
          return [call, { at, callId, kind: "tool-result", output: text(payload["status"]) ?? "" }]
        }
        if (kind === "image_generation_call") {
          const output =
            payload["result"] === undefined ? (text(payload["status"]) ?? "") : PICTURE_PLACEHOLDER
          return [call, { at, callId, kind: "tool-result", output }]
        }
        return [call]
      }
      if (
        kind === "function_call_output" ||
        kind === "custom_tool_call_output" ||
        kind === "tool_search_output"
      ) {
        const callId = text(payload["call_id"])
        if (callId === undefined) return []
        const output =
          kind === "tool_search_output"
            ? JSON.stringify({
                status: payload["status"],
                execution: payload["execution"],
                tools: payload["tools"],
              })
            : outputText(payload["output"])
        return [{ at, callId, kind: "tool-result", output }]
      }
      return []
    }
    default:
      return []
  }
}

export interface TranscriptFollower {
  stop(): void
  /** Reads what is available now, sharing any read already in progress. */
  flush(): Promise<void>
  readonly caughtUp: boolean
  /** Calls once after the initial read or stop. The returned function cancels the call. */
  onCaughtUp(callback: () => void): () => void
}

const TRANSCRIPT_POLL_MS = 500

/**
 * Hands every line of the transcript at `path` to `onLine`, from its first line, then each line
 * Codex appends, whole lines only: a line still being written waits for its newline. A file that
 * does not exist yet is waited for. Change notifications wake it early; a poll covers a
 * filesystem that sends none.
 */
export function followTranscript(
  path: string,
  onLine: (line: string) => void,
  options: {
    readonly pollMs?: number
    readonly warn?: (text: string) => void
    readonly name?: string
  } = {},
): TranscriptFollower {
  const pollMs = options.pollMs ?? TRANSCRIPT_POLL_MS
  let offset = 0
  let partial = ""
  let stopped = false
  let reading: Promise<void> | undefined
  let again = false
  let watcher: FSWatcher | undefined
  let caughtUp = false
  const catchUpCallbacks = new Set<() => void>()
  const decoder = new TextDecoder()
  const finishCatchUp = (): void => {
    if (caughtUp) return
    caughtUp = true
    for (const callback of catchUpCallbacks) {
      catchUpCallbacks.delete(callback)
      callback()
    }
  }

  const read = async (): Promise<void> => {
    if (stopped) return
    try {
      do {
        again = false
        let handle: Awaited<ReturnType<typeof open>> | undefined
        try {
          handle = await open(path, "r")
        } catch {
          return
        }
        try {
          const { size } = await handle.stat()
          if (size < offset) {
            offset = 0
            partial = ""
          }
          while (offset < size && !stopped) {
            const buffer = new Uint8Array(Math.min(size - offset, 1 << 20))
            const { bytesRead } = await handle.read(buffer, 0, buffer.length, offset)
            if (bytesRead === 0) break
            offset += bytesRead
            partial += decoder.decode(buffer.subarray(0, bytesRead), { stream: true })
            let newline = partial.indexOf("\n")
            while (newline >= 0) {
              const line = partial.slice(0, newline)
              partial = partial.slice(newline + 1)
              if (line.trim() !== "" && !stopped) onLine(line)
              newline = partial.indexOf("\n")
            }
          }
          finishCatchUp()
        } finally {
          await handle.close()
        }
        if (watcher === undefined && !stopped) {
          try {
            watcher = watch(path, () => void flush())
            watcher.on("error", () => undefined)
          } catch {
            // No change notifications here: the poll below reads the file anyway.
          }
        }
      } while (again && !stopped)
    } catch (error) {
      options.warn?.(
        `could not read the ${options.name ?? "Codex"} transcript ${path}: ${String(error)}`,
      )
    } finally {
      reading = undefined
    }
  }

  const flush = (): Promise<void> => {
    if (reading === undefined) reading = read()
    else again = true
    return reading
  }
  const timer = setInterval(() => void flush(), pollMs)
  timer.unref?.()
  void flush()
  return {
    get caughtUp() {
      return caughtUp
    },
    onCaughtUp: (callback) => {
      if (caughtUp) {
        callback()
        return () => undefined
      }
      catchUpCallbacks.add(callback)
      return () => {
        catchUpCallbacks.delete(callback)
      }
    },
    flush,
    stop: () => {
      stopped = true
      clearInterval(timer)
      watcher?.close()
      finishCatchUp()
    },
  }
}

const TURN_CWD_CHUNK_BYTES = 256 * 1024
/** The longest line `latestTurnCwd` keeps whole; a `turn_context` line is a few kilobytes. */
const TURN_CWD_LINE_MAX_BYTES = 1024 * 1024

/**
 * The directory the session's newest turn ran in, from the last `turn_context` line of its
 * transcript (`payload.cwd`, which Codex writes at every turn, measured on 0.154.0): where a
 * `/cd` moved the session, and not the directory `SessionStart` named. It reads the file back
 * from its end a chunk at a time until it meets such a line, so a long turn costs only the reads
 * it takes to pass it. Undefined when the file cannot be read or holds no such line.
 */
export async function latestTurnCwd(transcriptPath: string | null): Promise<string | undefined> {
  if (transcriptPath === null) return undefined
  let handle: Awaited<ReturnType<typeof open>> | undefined
  try {
    handle = await open(transcriptPath, "r")
    let end = (await handle.stat()).size
    // The bytes after the earliest newline read so far: the start of a line a later chunk completes.
    let carry = Buffer.alloc(0)
    // Set once that line has grown past `TURN_CWD_LINE_MAX_BYTES`: no `turn_context` is that long,
    // so the rest of it is skipped rather than copied at every chunk.
    let dropping = false
    while (end > 0) {
      const length = Math.min(end, TURN_CWD_CHUNK_BYTES)
      const chunk = Buffer.alloc(length)
      await handle.read(chunk, 0, length, end - length)
      end -= length
      const joined = dropping ? chunk : Buffer.concat([chunk, carry])
      const firstNewline = end === 0 ? -1 : joined.indexOf(10)
      if (firstNewline < 0 && end > 0) {
        if (!dropping && joined.length > TURN_CWD_LINE_MAX_BYTES) dropping = true
        carry = dropping ? Buffer.alloc(0) : joined
        continue
      }
      const stop = dropping ? Math.max(joined.lastIndexOf(10), 0) : joined.length
      dropping = false
      const whole = joined
        .subarray(firstNewline + 1, Math.max(stop, firstNewline + 1))
        .toString("utf8")
        .split("\n")
      carry = firstNewline < 0 ? Buffer.alloc(0) : joined.subarray(0, firstNewline)
      for (let index = whole.length - 1; index >= 0; index--) {
        const cwd = turnContextCwd(whole[index] ?? "")
        if (cwd !== undefined) return cwd
      }
    }
    return undefined
  } catch {
    return undefined
  } finally {
    await handle?.close().catch(() => undefined)
  }
}

function turnContextCwd(line: string): string | undefined {
  if (!line.includes('"turn_context"')) return undefined
  try {
    const parsed = JSON.parse(line) as { type?: unknown; payload?: { cwd?: unknown } }
    return parsed.type === "turn_context" && typeof parsed.payload?.cwd === "string"
      ? parsed.payload.cwd
      : undefined
  } catch {
    return undefined
  }
}

/**
 * The transcript of thread `threadId` under the Codex home `home`: Codex writes each session to
 * `sessions/<yyyy>/<mm>/<dd>/rollout-<time>-<thread id>.jsonl` (measured on 0.154.0). The newest
 * such file when there are several; null when there is none or the id is not a thread id's shape.
 * A found path is kept for the life of the process, since the scan reads the whole tree.
 */
const foundTranscripts = new Map<string, string>()
const missedTranscripts = new Map<string, number>()
/** How long a thread `findTranscript` found no transcript for is not looked for again. */
const TRANSCRIPT_MISS_MS = 30_000

export async function findTranscript(home: string, threadId: string): Promise<string | null> {
  if (!threadIdShape(threadId)) return null
  const key = `${home}\0${threadId}`
  const known = foundTranscripts.get(key)
  if (known !== undefined) return known
  // A thread with no transcript (a fork's) is looked for again only after a while, not at every
  // call, since the scan reads the whole tree.
  const missed = missedTranscripts.get(key)
  if (missed !== undefined && Date.now() - missed < TRANSCRIPT_MISS_MS) return null
  const glob = new Bun.Glob(`**/rollout-*-${threadId}.jsonl`)
  const found: string[] = []
  try {
    for await (const file of glob.scan({ absolute: true, cwd: join(home, "sessions") })) {
      found.push(file)
    }
  } catch {
    return null
  }
  const newest = found.sort().at(-1)
  // A thread's transcript keeps its path, so a found one is not searched for again.
  if (newest !== undefined) foundTranscripts.set(key, newest)
  else missedTranscripts.set(key, Date.now())
  return newest ?? null
}

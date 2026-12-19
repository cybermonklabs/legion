import { fileURLToPath } from "node:url"
import { contentText, finite, type Json, record, text } from "./codex-json"

/** A call as Codex records it once run (`item_completed`, protocol/src/items.rs), with when it
 *  ran where the record says. */
export type CodexToolItem = {
  readonly startedAt?: number
  readonly endedAt?: number
} & (
  | {
      readonly type: "command"
      /** The script of a shell's `-c` or `-lc` argument vector, else the vector joined. */
      readonly command: string
      readonly cwd?: string
      readonly output: string
      readonly exitCode?: number
      readonly status?: string
    }
  | {
      readonly type: "file-change"
      readonly changes: readonly CodexFileChange[]
      readonly status?: string
    }
  | { readonly type: "image-view"; readonly path: string }
  | {
      readonly type: "collab"
      /** `spawn_agent`, `wait`, `close_agent` or another of Codex's multi-agent tools. */
      readonly tool: string
      readonly status?: string
      readonly prompt?: string
      readonly agents: readonly CodexAgentRecord[]
    }
  | {
      /** A call of an MCP server's tool (`McpToolCall`), or of a tool a client of the app server
       *  declared (`DynamicToolCall`), with the texts of its result joined. */
      readonly type: "mcp" | "dynamic"
      /** The MCP server, or the client's namespace where it names one. */
      readonly server?: string
      readonly tool: string
      readonly arguments: unknown
      readonly status?: string
      readonly output: string
      /** The result says the call failed (`isError`, `success: false` or an error). */
      readonly failed?: true
    }
  | {
      readonly type: "web-search"
      readonly query?: string
      readonly url?: string
      /** The record of the model's hosted search (`HOSTED`). */
      readonly hosted?: true
    }
  | {
      readonly type: "image-generation"
      readonly status?: string
      readonly prompt?: string
      /** The record of the model's hosted picture (`HOSTED`). */
      readonly hosted?: true
    }
  | { readonly type: "sleep" }
  | {
      /** What a multi-agent V2 tool did to the subagent `thread` (`SubAgentActivity`, at
       *  rust-v0.171.0): `started` by `spawn_agent`, `interacted` by `followup_task` or
       *  `send_message` and `interrupted` by `interrupt_agent`, each under its call's id
       *  (core/src/tools/handlers/multi_agents_v2/spawn.rs:162-174, message_tool.rs:86-98,
       *  interrupt_agent.rs:62-74); `completed` once the subagent's turn completed, under an id of
       *  its own (core/src/agent/control/completion.rs:51-83). `path` is the subagent's place in
       *  the session's tree of agents (`/root/<task>`). */
      readonly type: "subagent"
      readonly activity: "started" | "interacted" | "interrupted" | "completed"
      readonly thread: string
      readonly path?: string
    }
)

/** One file a patch changed, as Codex records it (`FileChange`, protocol/src/protocol.rs). */
export interface CodexFileChange {
  readonly path: string
  readonly change: "add" | "delete" | "update"
  /** The file's content for an added or deleted file, its unified diff for an updated one. */
  readonly text: string
}

/** A subagent a multi-agent call names: its thread, its nickname and, where the call reports it,
 *  its state (`AgentStatus`: `pending_init`, `running`, `completed`, `errored`, `shutdown`,
 *  `not_found`) with the words a finished one ended with. */
export interface CodexAgentRecord {
  readonly thread: string
  readonly nickname?: string
  readonly status?: string
  readonly message?: string
}

/** A Rust `Duration` as Codex writes it (`{secs, nanos}`), in milliseconds. */
function durationMs(value: unknown): number | undefined {
  const duration = record(value)
  const secs = finite(duration?.["secs"])
  const nanos = finite(duration?.["nanos"])
  return secs === undefined || nanos === undefined ? undefined : secs * 1000 + nanos / 1e6
}

/** The command a command record ran: the script of a shell's `-c` or `-lc` argument vector, as
 *  Codex runs each model command (`/bin/bash -lc <script>`), else the vector joined. */
export function commandLine(argv: unknown): string | undefined {
  if (typeof argv === "string") return argv
  if (!Array.isArray(argv) || argv.length === 0 || !argv.every((arg) => typeof arg === "string")) {
    return undefined
  }
  const [, flag, script] = argv as string[]
  if (argv.length === 3 && (flag === "-c" || flag === "-lc") && script !== undefined) return script
  return argv.join(" ")
}

/** A path as a record names it, a command's directory or a viewed picture's file: a `file://` URL
 *  in 0.171.0, read as the path it names, and any other text as the path it is. */
function localPath(value: unknown): string | undefined {
  const written = text(value)
  if (written === undefined || !written.startsWith("file://")) return written
  try {
    return fileURLToPath(written)
  } catch {
    return written
  }
}

/** The files a file-change record lists, by path: an added or deleted file with its content,
 *  an updated one with its unified diff (`FileChange`, protocol/src/protocol.rs). */
function fileChanges(value: unknown): CodexFileChange[] {
  const changes: CodexFileChange[] = []
  for (const [path, raw] of Object.entries(record(value) ?? {})) {
    const change = record(raw)
    const type = change?.["type"]
    const written = text(type === "update" ? change?.["unified_diff"] : change?.["content"])
    if ((type === "add" || type === "delete" || type === "update") && written !== undefined) {
      changes.push({ change: type, path, text: written })
    }
  }
  return changes
}

/** The subagents a multi-agent record names, each once, in the order it names them, with the
 *  nickname and the state the record gives. A state is a word (`running`) or an object of one
 *  word that holds the words a finished subagent ended with (`{"completed": …}`). */
function agentRecords(item: Json): CodexAgentRecord[] {
  const nicknames = new Map<string, string>()
  for (const raw of Array.isArray(item["receiver_agents"]) ? item["receiver_agents"] : []) {
    const agent = record(raw)
    const thread = text(agent?.["thread_id"])
    const nickname = text(agent?.["agent_nickname"])
    if (thread !== undefined && nickname !== undefined) nicknames.set(thread, nickname)
  }
  const states = record(item["agents_states"]) ?? {}
  const threads = new Set<string>()
  for (const raw of Array.isArray(item["receiver_thread_ids"]) ? item["receiver_thread_ids"] : []) {
    if (typeof raw === "string") threads.add(raw)
  }
  for (const thread of [...nicknames.keys(), ...Object.keys(states)]) threads.add(thread)
  return [...threads].map((thread) => {
    const state = states[thread]
    const nickname = nicknames.get(thread)
    const [status, words] =
      typeof state === "string"
        ? [state, undefined]
        : (Object.entries(record(state) ?? {})[0] ?? [undefined, undefined])
    const message = text(words)
    return {
      thread,
      ...(nickname !== undefined && { nickname }),
      ...(status !== undefined && { status }),
      ...(message !== undefined && { message }),
    }
  })
}

/** The record of a call Codex ran that an `item_completed` holds, written on a line of the time
 *  `lineAt` where the line holds one, or undefined for a kind of record that is no call this reader
 *  shows. Its times are the record's own, else its end at the line's time and its start its
 *  duration before. */
export function toolItem(
  item: Json,
  payload: Json,
  lineAt: number | undefined,
): CodexToolItem | undefined {
  const endedAt = finite(payload["completed_at_ms"]) ?? lineAt
  const ran = durationMs(item["duration"])
  const startedAt =
    finite(payload["started_at_ms"]) ??
    (endedAt === undefined || ran === undefined ? undefined : endedAt - ran)
  const times = {
    ...(startedAt !== undefined && { startedAt }),
    ...(endedAt !== undefined && { endedAt }),
  }
  const status = text(item["status"])
  switch (item["type"]) {
    case "CommandExecution": {
      const command = commandLine(item["command"])
      if (command === undefined) return undefined
      const cwd = localPath(item["cwd"])
      const exitCode = item["exit_code"]
      return {
        ...times,
        command,
        output: text(item["aggregated_output"]) ?? "",
        type: "command",
        ...(cwd !== undefined && { cwd }),
        ...(typeof exitCode === "number" && Number.isSafeInteger(exitCode) && { exitCode }),
        ...(status !== undefined && { status }),
      }
    }
    case "FileChange":
      return {
        ...times,
        changes: fileChanges(item["changes"]),
        type: "file-change",
        ...(status !== undefined && { status }),
      }
    case "ImageView": {
      const path = localPath(item["path"])
      return path === undefined ? undefined : { ...times, path, type: "image-view" }
    }
    case "CollabAgentToolCall": {
      const tool = text(item["tool"])
      if (tool === undefined) return undefined
      const prompt = text(item["prompt"])
      return {
        ...times,
        agents: agentRecords(item),
        tool,
        type: "collab",
        ...(prompt !== undefined && { prompt }),
        ...(status !== undefined && { status }),
      }
    }
    case "McpToolCall":
    case "DynamicToolCall": {
      const tool = text(item["tool"])
      if (tool === undefined) return undefined
      const mcp = item["type"] === "McpToolCall"
      const server = text(mcp ? item["server"] : item["namespace"])
      const result = record(item["result"])
      const parts = mcp ? result?.["content"] : item["content_items"]
      const error = mcp ? text(record(item["error"])?.["message"]) : text(item["error"])
      const failed =
        status === "failed" ||
        error !== undefined ||
        (mcp ? result?.["isError"] === true : item["success"] === false)
      return {
        ...times,
        arguments: item["arguments"],
        output: error ?? contentText(parts),
        tool,
        type: mcp ? "mcp" : "dynamic",
        ...(server !== undefined && { server }),
        ...(status !== undefined && { status }),
        ...(failed && { failed: true as const }),
      }
    }
    case "WebSearch":
      return { ...times, ...webSearch(item), ...HOSTED, type: "web-search" }
    case "ImageGeneration":
      return { ...imageGeneration(item, text(item["revised_prompt"]), times), ...HOSTED }
    case "SubAgentActivity":
      return subagentActivity(item, times)
    case "Extension":
      switch (item["kind"]) {
        case "web.search":
          return { ...times, ...webSearch(item), type: "web-search" }
        case "image_gen.generation":
          return imageGeneration(item, text(item["revisedPrompt"]), times)
        case "clock.sleep":
          return { ...times, type: "sleep" }
        default:
          return undefined
      }
    default:
      return undefined
  }
}

/**
 * Marks the record of a call the model made of a hosted tool, its web search or its picture:
 * Codex makes a `WebSearch` or an `ImageGeneration` record only of the hosted call's response item
 * (core/src/event_mapping.rs:232-258, protocol/src/items.rs:70-85 at rust-v0.171.0), and a
 * paginated rollout writes the record before that response item, under its id
 * (core/src/stream_events_utils.rs:429-466). A code-mode script's search or picture is an
 * extension's record instead (`Extension`).
 */
const HOSTED = { hosted: true } as const

/** A web search's words and the page it opened, as Codex records them in its own record
 *  (`WebSearch`, protocol/src/items.rs:403-416) or in the web search extension's
 *  (ext/items/src/web_search.rs:13-46 at rust-v0.171.0). */
function webSearch(item: Json): { readonly query?: string; readonly url?: string } {
  const query = text(item["query"])
  const url = text(record(item["action"])?.["url"])
  return {
    ...(query !== undefined && query.trim() !== "" && { query }),
    ...(url !== undefined && url !== "" && { url }),
  }
}

function imageGeneration(
  item: Json,
  prompt: string | undefined,
  times: { readonly startedAt?: number; readonly endedAt?: number },
): Extract<CodexToolItem, { readonly type: "image-generation" }> {
  const status = text(item["status"])
  return {
    ...times,
    type: "image-generation",
    ...(status !== undefined && { status }),
    ...(prompt !== undefined && prompt.trim() !== "" && { prompt }),
  }
}

const SUBAGENT_ACTIVITIES = ["started", "interacted", "interrupted", "completed"] as const

/** A `SubAgentActivity` record, of a paginated rollout's `item_completed` or of a legacy
 *  rollout's own event (protocol/src/legacy_events.rs:451-463 at rust-v0.171.0). */
export function subagentActivity(
  fields: Json,
  times: { readonly startedAt?: number; readonly endedAt?: number },
): CodexToolItem | undefined {
  const activity = SUBAGENT_ACTIVITIES.find((name) => name === fields["kind"])
  const thread = text(fields["agent_thread_id"])
  const path = text(fields["agent_path"])
  return activity === undefined || thread === undefined
    ? undefined
    : { ...times, activity, thread, type: "subagent", ...(path !== undefined && { path }) }
}

import { fileURLToPath } from "node:url"
import { contentText, finite, type Json, record, text } from "./codex-json"

export type CodexToolItem = {
  readonly startedAt?: number
  readonly endedAt?: number
} & (
  | {
      readonly type: "command"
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
      readonly tool: string
      readonly status?: string
      readonly prompt?: string
      readonly agents: readonly CodexAgentRecord[]
    }
  | {
      readonly type: "mcp" | "dynamic"
      readonly server?: string
      readonly tool: string
      readonly arguments: unknown
      readonly status?: string
      readonly output: string
      readonly failed?: true
    }
  | {
      readonly type: "web-search"
      readonly query?: string
      readonly url?: string
      readonly hosted?: true
    }
  | {
      readonly type: "image-generation"
      readonly status?: string
      readonly prompt?: string
      readonly hosted?: true
    }
  | { readonly type: "sleep" }
  | {
      readonly type: "subagent"
      readonly activity: "started" | "interacted" | "interrupted" | "completed"
      readonly thread: string
      readonly path?: string
    }
)

export interface CodexFileChange {
  readonly path: string
  readonly change: "add" | "delete" | "update"
  readonly text: string
}

export interface CodexAgentRecord {
  readonly thread: string
  readonly nickname?: string
  readonly status?: string
  readonly message?: string
}

function durationMs(value: unknown): number | undefined {
  const duration = record(value)
  const secs = finite(duration?.["secs"])
  const nanos = finite(duration?.["nanos"])
  return secs === undefined || nanos === undefined ? undefined : secs * 1000 + nanos / 1e6
}

export function commandLine(argv: unknown): string | undefined {
  if (typeof argv === "string") return argv
  if (!Array.isArray(argv) || argv.length === 0 || !argv.every((arg) => typeof arg === "string")) {
    return undefined
  }
  const [, flag, script] = argv as string[]
  if (argv.length === 3 && (flag === "-c" || flag === "-lc") && script !== undefined) return script
  return argv.join(" ")
}

function localPath(value: unknown): string | undefined {
  const written = text(value)
  if (written === undefined || !written.startsWith("file://")) return written
  try {
    return fileURLToPath(written)
  } catch {
    return written
  }
}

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

const HOSTED = { hosted: true } as const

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

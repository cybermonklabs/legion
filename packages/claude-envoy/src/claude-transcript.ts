import { createReadStream } from "node:fs"
import { appendFile, mkdir } from "node:fs/promises"
import { join } from "node:path"
import type {
  AgentStreamHistoryRead,
  AgentStreamHistorySource,
} from "@legion/pi-shared/agent-stream"
import type { ModAppendDoor, ModContentBlock } from "../hooks/mod-protocol"
import {
  CLAUDE_PROVIDER,
  CLAUDE_THINKING_HIDDEN,
  type ClaudeAgentStream,
  type ClaudeRowIdentity,
  type ClaudeStreamMessage,
} from "./agent-stream-claude"
import { claudeEchoedCommandLine, claudeMidTurnMessage, isCommandBookkeeping } from "./claude-rows"
import { findClaudeTranscript } from "./claude-session"

interface TranscriptOptions {
  readonly configDir: string
  readonly sessionId: string
  readonly appendMessages: ClaudeAgentStream["appendMessages"]
  readonly tagFor?: (uuid: string) => string | undefined
  readonly warn: (text: string) => void
}

type TranscriptRead = AgentStreamHistoryRead & { readonly messages: Iterable<ClaudeStreamMessage> }

export interface ClaudeTranscript extends AgentStreamHistorySource {
  read(): Promise<TranscriptRead | undefined>
  noteRow(identity: ClaudeRowIdentity): void
}

type JsonObject = Record<string, unknown>

function isObject(value: unknown): value is JsonObject {
  return typeof value === "object" && value !== null && !Array.isArray(value)
}

function isBlock(value: unknown): value is ModContentBlock {
  return isObject(value) && typeof value["type"] === "string"
}

function contentOf(value: unknown): ModContentBlock[] {
  if (typeof value === "string") return [{ text: value, type: "text" }]
  return Array.isArray(value) ? value.filter(isBlock) : []
}

async function* jsonLines(path: string): AsyncGenerator<JsonObject> {
  let rest = ""
  for await (const chunk of createReadStream(path, { encoding: "utf8" })) {
    const text = rest + chunk
    let start = 0
    for (let end = text.indexOf("\n"); end !== -1; end = text.indexOf("\n", start)) {
      const line = text.slice(start, end)
      start = end + 1
      try {
        const row: unknown = JSON.parse(line)
        if (isObject(row)) yield row
      } catch {
        // A malformed line cannot identify a turn. Also leave any incomplete tail to the next read.
      }
    }
    rest = text.slice(start)
  }
}

interface NativeRow {
  readonly uuid: string
  readonly at: number
  readonly type: "assistant" | "user" | "attachment" | "system"
  readonly parent: string | undefined
  readonly logicalParent: string | undefined
  readonly data: JsonObject
}

async function activeChain(path: string, sessionId: string): Promise<NativeRow[]> {
  const rows = new Map<string, NativeRow>()
  let leaf: string | undefined
  for await (const data of jsonLines(path)) {
    const { isSidechain, parentUuid, logicalParentUuid, timestamp, type, uuid } = data
    if (data["sessionId"] !== sessionId || isSidechain === true || data["agentId"] !== undefined) {
      continue
    }
    if (type !== "assistant" && type !== "user" && type !== "attachment" && type !== "system") {
      continue
    }
    if (typeof uuid !== "string" || typeof timestamp !== "string") continue
    if (
      parentUuid !== null &&
      typeof parentUuid !== "string" &&
      typeof logicalParentUuid !== "string"
    ) {
      continue
    }
    const at = Date.parse(timestamp)
    if (!Number.isFinite(at)) continue
    rows.set(uuid, {
      at,
      data,
      logicalParent: typeof logicalParentUuid === "string" ? logicalParentUuid : undefined,
      parent: typeof parentUuid === "string" ? parentUuid : undefined,
      type,
      uuid,
    })
    leaf = uuid
  }
  const chain: NativeRow[] = []
  while (leaf !== undefined) {
    const row = rows.get(leaf)
    if (row === undefined) break
    rows.delete(leaf)
    chain.push(row)
    // A compaction boundary starts a new physical chain but still links to its older conversation.
    leaf = row.parent ?? row.logicalParent
  }
  return chain.reverse()
}

interface ResponseGroup {
  readonly id: string
  readonly model: string | undefined
  readonly blocks: {
    readonly index: number
    readonly content: ModContentBlock[]
    readonly summarized: boolean
  }[]
  identity?: ClaudeRowIdentity
}

/** Group the API response, not the JSONL rows. A response row usually holds just one block. */
function assistantParts(group: ResponseGroup): ClaudeStreamMessage["content"] {
  const content: Exclude<ClaudeStreamMessage["content"], string>[number][] = []
  let hiddenThinkingShown = false
  for (const row of group.blocks.sort((left, right) => left.index - right.index)) {
    for (const block of row.content) {
      if (block.type === "text" && typeof block["text"] === "string") {
        if (block["text"] !== "") content.push({ text: block["text"], type: "text" })
      } else if (block.type === "thinking" || block.type === "redacted_thinking") {
        const thinking = row.summarized && block["thinking"]
        if (typeof thinking === "string" && thinking !== "") {
          content.push({ thinking, type: "thinking" })
        } else if (!hiddenThinkingShown) {
          hiddenThinkingShown = true
          content.push({ thinking: CLAUDE_THINKING_HIDDEN, type: "thinking" })
        }
      } else if (block.type === "tool_use" && typeof block["id"] === "string") {
        content.push({
          arguments: block["input"],
          id: block["id"],
          name: typeof block["name"] === "string" ? block["name"] : "tool",
          type: "toolCall",
        })
      }
    }
  }
  return content
}

function* transcriptMessages(
  chain: NativeRow[],
  identities: ReadonlyMap<string, ClaudeRowIdentity>,
  options: TranscriptOptions,
): Generator<ClaudeStreamMessage> {
  const groups = new Map<string, ResponseGroup>()
  const responses = new Map<string, ResponseGroup>()
  const tools = new Map<string, string>()
  for (const row of chain) {
    if (row.type !== "assistant" || row.data["isMeta"] === true) continue
    const message = row.data["message"]
    if (!isObject(message) || message["role"] !== "assistant") continue
    const { id, model } = message
    if (typeof id !== "string" || id === "" || model === "<synthetic>") continue
    let group = groups.get(id)
    if (group === undefined) {
      group = { blocks: [], id, model: typeof model === "string" ? model : undefined }
      groups.set(id, group)
      responses.set(row.uuid, group)
    }
    const identity = identities.get(row.uuid)
    if (group.identity === undefined && identity?.stepId !== undefined) group.identity = identity
    const content = contentOf(message["content"])
    for (const block of content) {
      if (
        block.type === "tool_use" &&
        typeof block["id"] === "string" &&
        typeof block["name"] === "string"
      ) {
        tools.set(block["id"], block["name"])
      }
    }
    const index = row.data["apiBlockIndex"]
    group.blocks.push({
      content,
      index: typeof index === "number" ? index : group.blocks.length,
      summarized: row.data["thinkingDisplay"] === "summarized",
    })
  }

  const usedSteps = new Set<string>()
  let lastAt = 0
  for (const row of chain) {
    const group = responses.get(row.uuid)
    const stepId = group?.identity?.stepId
    const kept = stepId !== undefined && !usedSteps.has(stepId) ? group?.identity : undefined
    const identity = row.type === "assistant" ? kept : identities.get(row.uuid)
    // Keep native append order for records stamped in the same millisecond.
    const at = identity?.at ?? Math.max(row.at, lastAt + 0.001)
    if (row.type === "assistant") {
      if (group === undefined) continue
      const content = assistantParts(group)
      if (content.length === 0) continue
      if (kept?.stepId !== undefined) usedSteps.add(kept.stepId)
      lastAt = Math.max(lastAt, at)
      yield {
        content,
        ...(group.model === undefined ? {} : { model: group.model }),
        provider: CLAUDE_PROVIDER,
        role: "assistant",
        streamId: kept?.stepId ?? `native:${group.id}`,
        timestamp: at,
      }
      continue
    }
    if (identity?.visible === false || row.data["isCompactSummary"] === true) continue
    const visible =
      identity?.visible ?? (options.tagFor?.(row.uuid) === undefined ? undefined : true)
    const isMeta = row.data["isMeta"] === true
    const append = { kind: "append", uuid: row.uuid } as const
    const user = { ...(isMeta && { isMeta }), role: "user", type: row.type } as const
    let content: ModContentBlock[]
    let door: ModAppendDoor
    if (row.type === "user") {
      const message = row.data["message"]
      if (!isObject(message) || message["role"] !== "user") continue
      content = contentOf(message["content"])
      const results = content.filter((block) => block.type === "tool_result")
      if (results.length > 0) {
        for (const block of results) {
          const callId = block["tool_use_id"]
          const tool = typeof callId === "string" ? tools.get(callId) : undefined
          for (const result of options.appendMessages(
            {
              ...append,
              door: "tool-result",
              message: { ...user, content: [block] },
              origin: { kind: "tool", ...(tool === undefined ? {} : { tool }) },
            },
            at,
            visible,
          )) {
            lastAt = Math.max(lastAt, at)
            yield result
          }
        }
        continue
      }
      const command = claudeEchoedCommandLine(content)
      if (command === undefined && isCommandBookkeeping(content)) continue
      const standaloneText = content.length === 1 ? content[0]?.["text"] : undefined
      const source = row.data["promptSource"]
      if (
        visible !== true &&
        (source === "plugin" ||
          (source === undefined &&
            typeof standaloneText === "string" &&
            standaloneText.trimStart().startsWith("<system-reminder>") &&
            claudeMidTurnMessage(standaloneText) === undefined))
      ) {
        continue
      }
      door = command === undefined ? "prompt" : "command"
    } else if (row.type === "system" && row.data["subtype"] === "local_command") {
      content = contentOf(row.data["content"])
      if (claudeEchoedCommandLine(content) === undefined) continue
      door = "command"
    } else if (row.type === "attachment") {
      const attachment = row.data["attachment"]
      if (!isObject(attachment) || attachment["type"] !== "queued_command") continue
      // The native rendered entry wraps a queued user message in Claude Code's reminder.
      const rendered = row.data["rendered"]
      const first: unknown = Array.isArray(rendered) ? rendered[0] : undefined
      content = isObject(first) ? contentOf(first["content"]) : []
      const text = content[0]?.["text"]
      if (typeof text !== "string" || claudeMidTurnMessage(text) === undefined) continue
      door = "delivery"
    } else {
      continue
    }
    for (const message of options.appendMessages(
      { ...append, door, message: { ...user, content }, origin: { kind: "unclassified" } },
      at,
      visible,
    )) {
      lastAt = Math.max(lastAt, at)
      yield message
    }
  }
}

async function readIdentities(path: string): Promise<Map<string, ClaudeRowIdentity>> {
  const identities = new Map<string, ClaudeRowIdentity>()
  try {
    for await (const { at, stepId, uuid, visible } of jsonLines(path)) {
      if (typeof uuid !== "string" || typeof at !== "number" || !Number.isFinite(at)) continue
      identities.set(uuid, {
        at,
        ...(typeof stepId === "string" && { stepId }),
        uuid,
        ...(typeof visible === "boolean" && { visible }),
      })
    }
  } catch {
    // A transcript can predate the index. Native row and response IDs still work in that case.
  }
  return identities
}

export function createClaudeTranscript(options: TranscriptOptions): ClaudeTranscript {
  const { configDir, sessionId } = options
  const projects = join(configDir, "projects")
  // No text, provider request IDs, or model inputs are written here. One annotation per native
  // row reconciles the ID sent before Claude Code had assigned the response a transcript UUID.
  const index = join(projects, `.${sessionId}.envoy-stream.jsonl`)
  let pending = new Map<string, ClaudeRowIdentity>()
  let writing: ReadonlyMap<string, ClaudeRowIdentity> | undefined
  let reading: Promise<TranscriptRead | undefined> | undefined
  let prepared = false
  let path: string | undefined

  const flush = async (): Promise<void> => {
    const batch = pending
    pending = new Map()
    writing = batch
    try {
      if (!prepared) {
        await mkdir(projects, { mode: 0o700, recursive: true })
        prepared = true
      }
      const lines = [...batch.values()].map((entry) => JSON.stringify(entry)).join("\n")
      await appendFile(index, `${lines}\n`, { mode: 0o600 })
    } catch {
      options.warn("the live view could not write this Claude session's row identities")
    } finally {
      writing = undefined
    }
    if (pending.size > 0) void flush()
  }

  return {
    noteRow(identity) {
      if (!/^[\w-]+$/.test(sessionId)) return
      pending.set(identity.uuid, identity)
      // A concurrent transcript read must also see rows whose identity is still on its way to disk.
      if (writing === undefined) void flush()
    },
    read() {
      if (reading !== undefined) return reading
      reading = (async () => {
        path ??= await findClaudeTranscript(configDir, sessionId)
        if (path === undefined) return { messages: [] }
        const chain = await activeChain(path, sessionId)
        const inFlight = writing
        const identities = await readIdentities(index)
        for (const batch of [inFlight, writing, pending]) {
          if (batch === undefined) continue
          for (const [uuid, identity] of batch) identities.set(uuid, identity)
        }
        return {
          dispatchMessageIdOf: (message: unknown) =>
            isObject(message) && typeof message["tag"] === "string"
              ? options.tagFor?.(message["tag"])
              : undefined,
          // Multiple viewers can consume the same outstanding read. Each gets its own iterator.
          messages: {
            [Symbol.iterator]: () => transcriptMessages(chain, identities, options),
          },
        }
      })()
        .catch(() => undefined)
        .finally(() => {
          reading = undefined
        })
      return reading
    },
  }
}

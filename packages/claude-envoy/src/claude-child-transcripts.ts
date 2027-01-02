import { open, readdir, readFile } from "node:fs/promises"
import { basename, dirname, join } from "node:path"
import type { AgentStreamHistoryPage } from "@legion/contracts"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import type { AgentStreamHistorySource } from "@legion/pi-shared/agent-stream"
import { AgentStreamChildren } from "@legion/pi-shared/agent-stream-children"
import type { ClaudeAgentStream } from "./agent-stream-claude"
import { type Fields, fields, WORK_ROWS_MAX } from "./agent-work"
import { rememberBoundedEntry } from "./bounded-set"
import type { ChildFollower } from "./child-followers"
import { claudeToolDescriber } from "./claude-tool-kinds"
import {
  type ClaudeTranscript,
  type ClaudeTranscriptRead,
  createClaudeTranscript,
} from "./claude-transcript"
import { followTranscript } from "./codex/codex-transcript"

type ChildMessage = ClaudeTranscriptRead["messages"][number]

export interface ClaudeChildOptions {
  readonly path: string
  readonly hold: () => () => void
  readonly row: (row: Fields) => void
  readonly warn: (text: string) => void
  readonly pollMs?: number
}

export interface ClaudeChildPagesOptions {
  readonly appendMessages: ClaudeAgentStream["appendMessages"]
  readonly canShowNativeAppend: ClaudeAgentStream["canShowNativeAppend"]
  readonly configDir: string
  readonly warn: (text: string) => void
}

const CHILD_AGENT_ID = "[\\w-]{1,128}"
const CHILD_AGENT = new RegExp(`^${CHILD_AGENT_ID}$`)
const CHILD_META = new RegExp(`^agent-(${CHILD_AGENT_ID})\\.meta\\.json$`)

export function claudeChildTranscript(transcript: string, agentId: string): string | undefined {
  if (!CHILD_AGENT.test(agentId)) return undefined
  return join(
    dirname(transcript),
    basename(transcript, ".jsonl"),
    "subagents",
    `agent-${agentId}.jsonl`,
  )
}

export async function readClaudeChildCalls(
  transcript: string,
  known: (agentId: string) => boolean,
  warn: (text: string) => void,
): Promise<readonly (readonly [agentId: string, toolUseId: string])[]> {
  const directory = join(dirname(transcript), basename(transcript, ".jsonl"), "subagents")
  const names = await readdir(directory).catch((error: NodeJS.ErrnoException) => {
    if (error.code !== "ENOENT") {
      warn(`the live view could not list this session's subagent records — ${messageFor(error)}`)
    }
    return []
  })
  const calls: (readonly [string, string])[] = []
  for (const name of names) {
    const agentId = CHILD_META.exec(name)?.[1]
    if (agentId === undefined || known(agentId)) continue
    const meta = await readFile(join(directory, name), "utf8").catch(() => undefined)
    let read: unknown
    try {
      read = meta === undefined ? undefined : JSON.parse(meta)
    } catch {
      read = undefined
    }
    const toolUseId = fields(read)?.["toolUseId"]
    if (typeof toolUseId === "string" && toolUseId !== "") calls.push([agentId, toolUseId])
  }
  return calls
}

export async function readClaudeChildRows(
  transcript: string,
  agentId: string,
  row: (row: Fields) => void,
): Promise<void> {
  const path = claudeChildTranscript(transcript, agentId)
  const file =
    path === undefined
      ? undefined
      : await open(path).catch((error: unknown) => {
          if (hasErrnoCode(error, "ENOENT")) return undefined
          throw error
        })
  if (file === undefined) return
  try {
    for await (const line of file.readLines()) {
      let raw: unknown
      try {
        raw = JSON.parse(line)
      } catch {
        continue
      }
      const read = fields(raw)
      if (read !== undefined) row(read)
    }
  } finally {
    await file.close()
  }
}

export function followClaudeChild(options: ClaudeChildOptions): ChildFollower {
  let reading: (() => void) | undefined = options.hold()
  const readEnded = (): void => {
    const done = reading
    reading = undefined
    try {
      done?.()
    } catch (error) {
      options.warn(`the live view could not send a subagent's lists — ${messageFor(error)}`)
    }
  }
  const follower = followTranscript(
    options.path,
    (line) => {
      let raw: unknown
      try {
        raw = JSON.parse(line)
      } catch {
        return
      }
      const row = fields(raw)
      if (row !== undefined) options.row(row)
    },
    {
      caughtUp: readEnded,
      name: "Claude Code subagent",
      warn: options.warn,
      ...(options.pollMs === undefined ? {} : { pollMs: options.pollMs }),
    },
  )
  return {
    stop: () => {
      follower.stop()
      readEnded()
    },
  }
}

function childSource(transcript: ClaudeTranscript): AgentStreamHistorySource<unknown> {
  return {
    read: async () => {
      const read = await transcript.read()
      if (read === undefined) return undefined
      return {
        messages: read.messages,
        positionOf: (message) => read.positionOf?.(message as ChildMessage),
        withMessageBodies: (use) =>
          read.withMessageBodies((materialize) =>
            use((message) => materialize(message as ChildMessage)),
          ),
      }
    },
  }
}

export class ClaudeChildPages {
  readonly #options: ClaudeChildPagesOptions
  readonly #children = new AgentStreamChildren({ describeTools: () => claudeToolDescriber() })
  readonly #sources = new Map<string, AgentStreamHistorySource<unknown>>()
  #record: { readonly transcript: string; readonly sessionId: string } | undefined
  #generation = 0

  constructor(options: ClaudeChildPagesOptions) {
    this.#options = options
  }

  reads(transcript: string, sessionId: string): void {
    this.#record = { sessionId, transcript }
  }

  cursor(agentId: string): string | undefined {
    const record = this.#record
    if (record === undefined) return undefined
    const path = claudeChildTranscript(record.transcript, agentId)
    if (path === undefined) return undefined
    let source = this.#sources.get(path)
    if (source === undefined) {
      source = childSource(
        createClaudeTranscript({
          appendMessages: this.#options.appendMessages,
          canShowNativeAppend: this.#options.canShowNativeAppend,
          child: { agentId, path },
          configDir: this.#options.configDir,
          sessionId: record.sessionId,
          warn: this.#options.warn,
        }),
      )
      rememberBoundedEntry(this.#sources, path, source, WORK_ROWS_MAX)
    }
    return this.#children.cursor(path, source)
  }

  owns(before: string): boolean {
    return this.#children.owns(before)
  }

  async history(sessionId: string, before: string): Promise<AgentStreamHistoryPage | undefined> {
    const generation = this.#generation
    const page = await this.#children.history(sessionId, before)
    return this.#generation === generation ? page : undefined
  }

  clear(): void {
    this.#generation += 1
    this.#children.clear()
    this.#sources.clear()
    this.#record = undefined
  }
}

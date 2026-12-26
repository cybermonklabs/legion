import { statSync } from "node:fs"
import { readdir, readFile, stat } from "node:fs/promises"
import { dirname, join } from "node:path"
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamHistoryPage,
  type AgentStreamStartedChild,
  type AgentStreamSubagent,
  type AgentStreamSubagentState,
  agentStreamChildrenView,
  agentStreamSubagentEnded,
  capAgentStreamLine,
  capAgentStreamText,
} from "@legion/contracts"
import type { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import type { AgentWork, AgentWorkEnd } from "@legion/pi-shared/agent-work"
import { rememberBounded, rememberBoundedEntry } from "@legion/pi-shared/bounded-set"
import { ForgottenChildren } from "@legion/pi-shared/forgotten-children"
import type { ModContentBlock } from "../hooks/mod-protocol"
import {
  CLAUDE_PROVIDER,
  CLAUDE_THINKING_HIDDEN,
  type ClaudeStreamMessage,
  type ClaudeStreamPart,
  claudeCallPart,
  claudeResponseStreamId,
  claudeRowStreamId,
  partOf,
} from "./agent-stream-claude"
import { claudeRowText } from "./claude-rows"
import { subagentTaskNotification } from "./claude-task-notifications"
import {
  CLAUDE_MONITOR_TOOL,
  claudeCallFields,
  claudeImages,
  fieldsOf,
  firstLine,
  holdsImage,
  isClaudeSubagentTool,
  readClaudeImageLocator,
  stringOf,
} from "./claude-tool-kinds"
import { claudeResponseRow, claudeTurnEnds } from "./claude-transcript-events"
import { type FileLine, fileLineAt, fileLines, type LineAt, PictureRows } from "./file-lines"
import { timeOf, when } from "./record-times"
import { followTranscript, type TranscriptFollower } from "./transcript-follower"

export const RECORDS_MAX = 512

const SUBAGENTS_POLL_MS = 500

const AGENT_ID = /^[\w-]{1,128}$/
const META_FILE = /^agent-([\w-]{1,128})\.meta\.json$/

const WATCH_TASK = /^Monitor started \(task ([\w-]{1,128}),/m
const AGENT_TASK = /^agentId: ([\w-]{1,128})/m

const COMMAND_STARTS: readonly { readonly opening: RegExp; readonly task: RegExp }[] = [
  {
    opening: /^Command running in background\b/,
    task: /^Command running in background with ID: ([\w-]{1,128})\./,
  },
  {
    opening: /^Command did not complete within its\b/,
    task: /^Command did not complete within its \d+s timeout and was moved to the background \(ID: ([\w-]{1,128})\)\./,
  },
  {
    opening: /^Command was manually backgrounded by user\b/,
    task: /^Command was manually backgrounded by user with ID: ([\w-]{1,128})\./,
  },
  {
    opening: /^Command was moved to the background\b/,
    task: /^Command was moved to the background \(ID: ([\w-]{1,128})\) so that a message that arrived while it was running can reach you;/,
  },
]

export interface CallRecord {
  readonly name: string
  readonly input: unknown
  readonly at?: number
}

export interface ChildBackgroundWork {
  readonly task: string | undefined
  readonly watch: boolean
}

export interface ClaudeNoticeRow {
  readonly uuid: string
  readonly at: number | undefined
  readonly text: string
}

interface StartRecord {
  readonly title: string | undefined
  readonly agent: string | undefined
  readonly background: boolean
  readonly at: number | undefined
  readonly restored: boolean
}

function startRecord(input: unknown, at: number | undefined, restored: boolean): StartRecord {
  const args = fieldsOf(input)
  return {
    agent: stringOf(args?.["subagent_type"]),
    at,
    background: args?.["run_in_background"] === true,
    restored,
    title: firstLine(args?.["description"]) ?? firstLine(args?.["prompt"]),
  }
}

export interface ClaudeChild {
  readonly id: string
  title: string | undefined
  agent: string | undefined
  live: boolean
  toolCount: number
  readonly seen: Set<string>
  readonly calls: Map<string, CallRecord>
  activity: string | undefined
  follower: TranscriptFollower | undefined
  reading: boolean
  closedAt: number | undefined
  next: number
  readonly imageRows: PictureRows
}

async function readMeta(
  directory: string,
  agentId: string,
): Promise<Record<string, unknown> | undefined> {
  const body = await readFile(join(directory, `agent-${agentId}.meta.json`), "utf8").catch(
    () => undefined,
  )
  try {
    return body === undefined ? undefined : fieldsOf(JSON.parse(body))
  } catch {
    return undefined
  }
}

function resultsAlone(message: Record<string, unknown> | undefined): boolean {
  const content = message?.["content"]
  return (
    Array.isArray(content) &&
    content.length > 0 &&
    content.every((block) => fieldsOf(block)?.["type"] === "tool_result")
  )
}

function childBackgroundWork(call: CallRecord, content: unknown): ChildBackgroundWork | undefined {
  const text = claudeRowText(content)
  if (call.name === CLAUDE_MONITOR_TOOL) return { task: WATCH_TASK.exec(text)?.[1], watch: true }
  const background = fieldsOf(call.input)?.["run_in_background"] === true
  if (call.name === "Bash") {
    const start = COMMAND_STARTS.find(({ opening }) => opening.test(text))
    if (start === undefined && !background) return undefined
    return { task: start?.task.exec(text)?.[1], watch: false }
  }
  return background && isClaudeSubagentTool(call.name)
    ? { task: AGENT_TASK.exec(text)?.[1], watch: false }
    : undefined
}

function childMessages(
  rows: readonly Record<string, unknown>[],
  agentId: string,
  linked: (toolCallId: string) => string | undefined,
): ClaudeStreamMessage[] {
  const messages: ClaudeStreamMessage[] = []
  const names = new Map<string, string>()
  const responses = new Map<string, { parts: ClaudeStreamPart[]; hidden: boolean }>()
  for (const row of rows) {
    if (row["isSidechain"] !== true || row["agentId"] !== agentId) continue
    const timestamp = timeOf(row["timestamp"])
    if (row["type"] === "assistant") {
      const read = claudeResponseRow(row)
      if (read === undefined) continue
      let response = responses.get(read.id)
      if (response === undefined) {
        response = { hidden: false, parts: [] }
        responses.set(read.id, response)
        messages.push({
          content: response.parts,
          ...(read.model === undefined ? {} : { model: read.model }),
          provider: CLAUDE_PROVIDER,
          role: "assistant",
          streamId: claudeResponseStreamId(read.id),
          timestamp,
        })
      }
      const summarized = row["thinkingDisplay"] === "summarized"
      for (const block of read.blocks) {
        const { id, name, text, thinking, type } = block
        if (type === "text" && typeof text === "string" && text !== "") {
          response.parts.push({ text, type: "text" })
        } else if (type === "thinking" || type === "redacted_thinking") {
          if (summarized && typeof thinking === "string" && thinking !== "") {
            response.parts.push({ thinking, type: "thinking" })
          } else if (!response.hidden) {
            response.hidden = true
            response.parts.push({ thinking: CLAUDE_THINKING_HIDDEN, type: "thinking" })
          }
        } else if (type === "tool_use" && typeof id === "string") {
          response.parts.push(claudeCallPart(block as ModContentBlock, timestamp))
          if (typeof name === "string") names.set(id, name)
        }
      }
      continue
    }
    if (row["type"] !== "user" || row["isMeta"] === true) continue
    const content = fieldsOf(row["message"])?.["content"]
    const blocks: ModContentBlock[] =
      typeof content === "string"
        ? [{ text: content, type: "text" }]
        : Array.isArray(content)
          ? content.flatMap((value) => {
              const block = fieldsOf(value)
              return typeof block?.["type"] === "string" ? [block as ModContentBlock] : []
            })
          : []
    const results = blocks.filter(
      (block) => block.type === "tool_result" && typeof block["tool_use_id"] === "string",
    )
    const uuid = stringOf(row["uuid"])
    for (const block of results) {
      const toolCallId = block["tool_use_id"] as string
      const toolName = names.get(toolCallId)
      const images =
        uuid === undefined
          ? undefined
          : claudeImages({ agentId, uuid }, toolCallId, block["content"])
      const child = linked(toolCallId)
      messages.push({
        content: claudeRowText(block["content"]),
        isError: block["is_error"] === true,
        role: "toolResult",
        timestamp,
        toolCallId,
        ...(toolName === undefined ? {} : { toolName }),
        ...(images === undefined ? {} : { images }),
        ...(child === undefined ? {} : { resultView: agentStreamChildrenView([child]) }),
      })
    }
    if (results.length > 0 || uuid === undefined) continue
    const parts = blocks.map(partOf).filter((part) => part.type !== "text" || part.text !== "")
    if (parts.length === 0) continue
    const images = claudeImages({ agentId, uuid }, undefined, content)
    messages.push({
      content: parts,
      role: "user",
      streamId: claudeRowStreamId("user", uuid),
      tag: uuid,
      timestamp,
      ...(images === undefined ? {} : { images }),
    })
  }
  return messages
}

export interface ClaudeSubagentsOptions {
  readonly sessionId: string
  readonly work: AgentWork<ClaudeChild>
  readonly publisher: Pick<AgentStreamPublisher, "adapterPage" | "mintCursor">
  readonly warn: (text: string) => void
  readonly pollMs?: number
  readonly changed: () => void
  readonly callResult: (
    call: CallRecord,
    toolCallId: string,
    failed: boolean,
    at: number | undefined,
    live: boolean,
  ) => void
  readonly jobStarted: (
    agentId: string,
    toolCallId: string,
    work: ChildBackgroundWork,
    at: number | undefined,
  ) => void
  readonly notice: (text: string, at: number | undefined) => void
  readonly named: (row: ClaudeNoticeRow) => void
}

export class ClaudeSubagents {
  readonly #options: ClaudeSubagentsOptions
  readonly #forgotten: ForgottenChildren<ClaudeChild>
  readonly #starts = new Map<string, StartRecord>()
  readonly #callChildren = new Map<string, string>()
  readonly #unclaimed = new Map<
    string,
    {
      readonly toolCallId: string | undefined
      readonly end: AgentWorkEnd
      readonly at: number | undefined
      readonly waits: boolean
      readonly rows: readonly ClaudeNoticeRow[]
    }
  >()
  readonly #metaCalls = new Map<string, string>()
  #directory: string | undefined
  #caughtUp = false
  #stopped = false
  #poll: ReturnType<typeof setInterval> | undefined
  #scanning = false

  constructor(options: ClaudeSubagentsOptions) {
    this.#options = options
    this.#forgotten = new ForgottenChildren(
      options.work,
      (id, child, state) => this.#entry(id, child, state),
      (id) =>
        this.#directory === undefined ? undefined : join(this.#directory, `agent-${id}.jsonl`),
    )
  }

  transcript(path: string): void {
    this.#directory = join(dirname(path), this.#options.sessionId, "subagents")
    for (const { facts } of this.#options.work.children()) this.#follow(facts)
    this.#watchSubagents()
  }

  caughtUp(): void {
    this.#caughtUp = true
    void this.#scan()
  }

  stop(): void {
    this.#stopped = true
    clearInterval(this.#poll)
    this.#poll = undefined
    for (const { facts, id } of this.#options.work.children()) this.forget(id, facts, false)
  }

  forget(id: string, child: ClaudeChild, pastLimit: boolean): void {
    child.follower?.stop()
    child.follower = undefined
    this.#forgotten.forgot(id, child, pastLimit)
  }

  started(toolCallId: string, input: unknown, at: number | undefined): void {
    rememberBoundedEntry(
      this.#starts,
      toolCallId,
      startRecord(input, at, !this.#caughtUp),
      RECORDS_MAX,
    )
    this.#watchSubagents()
  }

  result(
    toolCallId: string,
    toolUseResult: unknown,
    failed: boolean,
    at: number | undefined,
  ): string | undefined {
    const start = this.#starts.get(toolCallId)
    this.#starts.delete(toolCallId)
    const record = fieldsOf(toolUseResult)
    const named = stringOf(record?.["agentId"])
    const id =
      named !== undefined && AGENT_ID.test(named) ? named : this.#callChildren.get(toolCallId)
    if (id === undefined) return undefined
    this.#link(id, toolCallId, undefined, start, at)
    const background =
      start?.background === true ||
      record?.["status"] === "async_launched" ||
      record?.["isAsync"] === true
    if (failed || !background) this.#end(id, failed ? "failed" : "completed", at)
    return id
  }

  childOf(toolCallId: string): string | undefined {
    return this.#callChildren.get(toolCallId)
  }

  resumed(value: unknown, toolCallId: string, at: number | undefined): void {
    const id = stringOf(value)
    if (id !== undefined) this.#options.work.resumed(id, toolCallId, at)
  }

  tookNextRun(id: string, toolCallId: string): void {
    rememberBoundedEntry(this.#callChildren, toolCallId, id, RECORDS_MAX)
    const child = this.#options.work.facts(id)
    if (child !== undefined) {
      child.closedAt = undefined
      child.follower?.stop()
      child.follower = undefined
      child.reading = false
      this.#follow(child)
    }
    this.#options.changed()
  }

  notified(
    toolCallId: string | undefined,
    task: string | undefined,
    end: AgentWorkEnd,
    at: number | undefined,
    waits: boolean,
    row?: ClaudeNoticeRow,
  ): void {
    const id = this.childNamed(toolCallId, task)
    if (id === undefined) {
      if (task !== undefined) {
        const kept = this.#unclaimed.get(task)?.rows ?? []
        const rows = row === undefined ? kept : [...kept, row].slice(-RECORDS_MAX)
        rememberBoundedEntry(
          this.#unclaimed,
          task,
          { at, end, rows, toolCallId, waits },
          RECORDS_MAX,
        )
      }
      return
    }
    if (end !== "completed" || !waits) {
      this.#end(id, end, at)
      return
    }
    if (this.#options.work.running(id, at)) this.#options.changed()
  }

  childNamed(toolCallId: string | undefined, task: string | undefined): string | undefined {
    if (task !== undefined && this.#options.work.linked(task)) return task
    return toolCallId === undefined ? undefined : this.#callChildren.get(toolCallId)
  }

  stopped(task: string, at: number | undefined): boolean {
    if (!this.#options.work.linked(task)) return false
    this.#end(task, "incomplete", at)
    return true
  }

  list(): AgentStreamSubagent[] {
    const { activityChars, entryChars } = AGENT_STREAM_TOOL_LIMITS
    return this.#options.work
      .children()
      .map(({ endedAt, facts: child, id, startedAt, state, toolCallId }) => {
        const transcript = this.#options.publisher.mintCursor(`s:${id}`)
        return {
          id,
          toolCallId,
          title: capAgentStreamText(child.title ?? child.agent ?? id, entryChars),
          ...(child.agent === undefined ? {} : { agent: capAgentStreamLine(child.agent) }),
          state,
          ...(startedAt === undefined ? {} : { startedAt }),
          ...(endedAt === undefined ? {} : { endedAt }),
          toolCount: child.toolCount,
          ...(child.activity === undefined
            ? {}
            : { activity: capAgentStreamText(child.activity, activityChars) }),
          ...(transcript === undefined ? {} : { transcript }),
        }
      })
  }

  startedChild(id: string): AgentStreamStartedChild | undefined {
    return this.#forgotten.started(id)
  }

  #entry(id: string, child: ClaudeChild, state: AgentStreamSubagentState): AgentStreamStartedChild {
    const transcript = this.#options.publisher.mintCursor(`s:${id}`)
    return {
      id,
      title: child.title ?? child.agent ?? id,
      ...(child.agent === undefined ? {} : { agent: child.agent }),
      state,
      ...(transcript === undefined ? {} : { transcript }),
    }
  }

  async page(sessionID: string, rest: string): Promise<AgentStreamHistoryPage | undefined> {
    const [agentId, endText, ...extra] = rest.split(":")
    const { publisher, work } = this.#options
    const path = agentId === undefined ? undefined : this.#forgotten.path(agentId)
    const end = endText === undefined ? undefined : Number(endText)
    if (
      agentId === undefined ||
      path === undefined ||
      extra.length > 0 ||
      (end !== undefined && !(Number.isSafeInteger(end) && end >= 0))
    ) {
      return undefined
    }
    const read = await this.#childFile(path)
    if (read === undefined) return undefined
    const messages = childMessages(read.rows, agentId, (toolCallId) => {
      const id = this.#callChildren.get(toolCallId)
      return id !== undefined && work.linked(id) ? id : undefined
    })
    const handed = messages.slice(0, end ?? messages.length)
    const state = work.state(agentId)?.state
    const { page, start } = publisher.adapterPage(
      sessionID,
      handed,
      (start) => publisher.mintCursor(`s:${agentId}:${start}`),
      state !== undefined && agentStreamSubagentEnded(state),
    )
    const child = work.facts(agentId)
    const kept = new Set<string>()
    for (const { images } of child === undefined ? [] : handed.slice(start)) {
      for (const { locator } of images ?? []) {
        const uuid = readClaudeImageLocator(locator)?.row.uuid
        const at = uuid === undefined ? undefined : read.pictures.get(uuid)
        if (uuid === undefined || at === undefined || kept.has(uuid)) continue
        kept.add(uuid)
        child?.imageRows.keep(uuid, fileLineAt(at.body, at.start))
      }
    }
    return page
  }

  async imageRow(
    agentId: string,
    uuid: string,
  ): Promise<{ readonly path: string; readonly line: FileLine } | undefined> {
    const child = this.#options.work.facts(agentId)
    const path = this.#forgotten.path(agentId)
    if (path === undefined) return undefined
    const kept = child?.imageRows.line(uuid)
    if (kept !== undefined) return { line: kept, path }
    const at = (await this.#childFile(path))?.pictures.get(uuid)
    if (at === undefined) return undefined
    const line = fileLineAt(at.body, at.start)
    child?.imageRows.keep(uuid, line)
    return { line, path }
  }

  async #childFile(path: string): Promise<
    | {
        readonly rows: Record<string, unknown>[]
        readonly pictures: Map<string, LineAt>
      }
    | undefined
  > {
    const body = await readFile(path).catch(() => undefined)
    if (body === undefined) return undefined
    const rows: Record<string, unknown>[] = []
    const pictures = new Map<string, LineAt>()
    for (const line of fileLines(body)) {
      let row: Record<string, unknown> | undefined
      try {
        row = fieldsOf(JSON.parse(body.toString("utf8", line.start, line.start + line.body.length)))
      } catch {
        row = undefined
      }
      if (row === undefined) continue
      rows.push(row)
      const uuid = stringOf(row["uuid"])
      const content = fieldsOf(row["message"])?.["content"]
      if (uuid !== undefined && Array.isArray(content) && holdsImage(content)) {
        pictures.set(uuid, line)
      }
    }
    return { pictures, rows }
  }

  #link(
    agentId: string,
    toolCallId: string,
    agentType: string | undefined,
    start: StartRecord | undefined,
    at: number | undefined,
  ): ClaudeChild | undefined {
    const { work } = this.#options
    const known = work.facts(agentId)
    if (known !== undefined) {
      if (known.agent === undefined && agentType !== undefined) {
        known.agent = agentType
        this.#options.changed()
      }
      return known
    }
    rememberBoundedEntry(this.#callChildren, toolCallId, agentId, RECORDS_MAX)
    const live = start === undefined ? this.#caughtUp : !start.restored
    const omitted = work.omitted
    const child = work.child(
      agentId,
      toolCallId,
      () => ({
        activity: undefined,
        agent: agentType ?? start?.agent,
        calls: new Map(),
        closedAt: undefined,
        follower: undefined,
        id: agentId,
        imageRows: new PictureRows(),
        live,
        next: 0,
        reading: false,
        seen: new Set(),
        title: start?.title,
        toolCount: 0,
      }),
      when(start?.at ?? at),
    )
    if (child !== undefined) this.#follow(child)
    if (child !== undefined || work.omitted !== omitted) this.#options.changed()
    const notice = child === undefined ? undefined : this.#unclaimed.get(agentId)
    if (notice !== undefined) {
      this.#unclaimed.delete(agentId)
      this.notified(notice.toolCallId, agentId, notice.end, notice.at, notice.waits)
      for (const row of notice.rows) this.#options.named(row)
    }
    return child
  }

  #end(id: string, state: AgentWorkEnd, at: number | undefined): void {
    const { work } = this.#options
    if (!work.ended(id, { state, ...when(at) })) return
    this.#options.changed()
    const child = work.facts(id)
    if (child === undefined || work.state(id)?.state === "running") return
    child.closedAt = this.#fileSize(child)
    this.#unfollow(child)
  }

  #follow(child: ClaudeChild): void {
    const directory = this.#directory
    if (child.follower !== undefined || child.reading || directory === undefined || this.#stopped) {
      return
    }
    const path = join(directory, `agent-${child.id}.jsonl`)
    child.reading = true
    void stat(path)
      .then(
        (found) => found.size,
        () => 0,
      )
      .then((held) => {
        if (
          this.#stopped ||
          this.#options.work.facts(child.id) !== child ||
          child.follower !== undefined
        ) {
          return
        }
        const follower = followTranscript(
          path,
          (line, at) => {
            if (at.start < child.next || at.start >= (child.closedAt ?? Number.POSITIVE_INFINITY)) {
              return
            }
            child.next = at.start + 1
            this.#childLine(child, line, at.start >= held)
          },
          { name: "Claude Code subagent", warn: this.#options.warn },
        )
        child.follower = follower
        void follower.read().then(() => {
          if (child.follower !== follower) return
          child.reading = false
          this.#options.changed()
          if (child.closedAt !== undefined) this.#unfollow(child)
        })
      })
  }

  #fileSize(child: ClaudeChild): number {
    if (this.#directory === undefined) return Number.POSITIVE_INFINITY
    try {
      return statSync(join(this.#directory, `agent-${child.id}.jsonl`)).size
    } catch {
      return Number.POSITIVE_INFINITY
    }
  }

  #unfollow(child: ClaudeChild): void {
    const follower = child.follower
    if (follower === undefined || child.reading) return
    void follower.read().then(() => {
      if (child.follower !== follower || child.closedAt === undefined) return
      follower.stop()
      child.follower = undefined
    })
  }

  #childLine(child: ClaudeChild, line: string, written: boolean): void {
    const { work } = this.#options
    if (this.#stopped || work.facts(child.id) !== child) return
    let parsed: unknown
    try {
      parsed = JSON.parse(line)
    } catch {
      return
    }
    const row = fieldsOf(parsed)
    if (row === undefined || row["isSidechain"] !== true || row["agentId"] !== child.id) return
    const time = timeOf(row["timestamp"])
    if (written) child.live = true
    const message = fieldsOf(row["message"])
    const notice = subagentTaskNotification(row)
    if (
      time !== undefined &&
      (row["type"] === "assistant" ||
        (row["type"] === "user" &&
          (notice !== undefined ||
            (row["isMeta"] !== true && !claudeTurnEnds(row) && !resultsAlone(message)))))
    ) {
      work.running(child.id, time)
    }
    if (notice !== undefined) this.#options.notice(notice, time)
    this.#options.changed()
    const content = message?.["content"]
    if (!Array.isArray(content)) return
    for (const value of content) {
      const block = fieldsOf(value)
      if (block === undefined) continue
      const { id, input, name, text } = block
      if (row["type"] === "assistant") {
        if (block["type"] === "text" && typeof text === "string" && text.trim() !== "") {
          child.activity = firstLine(text)
        } else if (
          block["type"] === "tool_use" &&
          typeof id === "string" &&
          typeof name === "string"
        ) {
          if (child.seen.has(id)) continue
          rememberBounded(child.seen, id, RECORDS_MAX)
          child.toolCount += 1
          child.activity = claudeCallFields(name, input).title ?? name
          rememberBoundedEntry(child.calls, id, { ...when(time), input, name }, RECORDS_MAX)
        }
      } else if (row["type"] === "user") {
        const toolCallId = block["tool_use_id"]
        if (block["type"] !== "tool_result" || typeof toolCallId !== "string") continue
        const failed = block["is_error"] === true
        const call = child.calls.get(toolCallId)
        child.calls.delete(toolCallId)
        const started =
          failed || call === undefined ? undefined : childBackgroundWork(call, block["content"])
        const own =
          call !== undefined &&
          isClaudeSubagentTool(call.name) &&
          started?.task !== undefined &&
          AGENT_ID.test(started.task)
            ? started.task
            : undefined
        if (call !== undefined && own !== undefined) {
          const restored = !(child.live && this.#caughtUp)
          this.#link(own, toolCallId, undefined, startRecord(call.input, call.at, restored), time)
        } else if (started !== undefined) {
          this.#options.jobStarted(child.id, toolCallId, started, time)
        }
        if (call !== undefined) {
          this.#options.callResult(call, toolCallId, failed, time, child.live && this.#caughtUp)
        }
      }
    }
  }

  #watchSubagents(): void {
    if (this.#stopped || this.#directory === undefined) return
    void this.#scan()
    if (this.#poll !== undefined || !this.#watching()) return
    this.#poll = setInterval(() => void this.#scan(), this.#options.pollMs ?? SUBAGENTS_POLL_MS)
    this.#poll.unref?.()
  }

  #watching(): boolean {
    for (const start of this.#starts.values()) if (!start.restored) return true
    return false
  }

  async #scan(): Promise<void> {
    const directory = this.#directory
    if (this.#scanning || this.#stopped || directory === undefined) return
    this.#scanning = true
    try {
      const names = await readdir(directory).catch(() => [] as string[])
      for (const name of names) {
        const agentId = META_FILE.exec(name)?.[1]
        if (agentId === undefined) continue
        const known = this.#options.work.facts(agentId)
        if (known === undefined ? this.#options.work.linked(agentId) : known.agent !== undefined) {
          continue
        }
        const named = this.#metaCalls.get(agentId)
        if (known === undefined && named !== undefined && !this.#starts.has(named)) continue
        const meta = await readMeta(directory, agentId)
        const toolCallId = stringOf(meta?.["toolUseId"])
        if (this.#stopped || toolCallId === undefined) continue
        rememberBoundedEntry(this.#metaCalls, agentId, toolCallId, RECORDS_MAX)
        const start = this.#starts.get(toolCallId)
        if (known === undefined && start === undefined) continue
        const child = this.#link(
          agentId,
          toolCallId,
          stringOf(meta?.["agentType"]),
          start,
          undefined,
        )
        if (child !== undefined) child.title ??= firstLine(meta?.["description"])
      }
    } finally {
      this.#scanning = false
    }
    if (this.#poll !== undefined && !this.#watching()) {
      clearInterval(this.#poll)
      this.#poll = undefined
    }
  }
}
